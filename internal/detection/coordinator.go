package detection

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/taliove/proxyhub/internal/jobs"
)

var (
	ErrProbeQueueFull    = errors.New("detection: probe queue full; retry later")
	ErrCoordinatorClosed = errors.New("detection: coordinator closed")
)

const sharedProbeJobKind = "shared_probe"
const defaultProbeConcurrency = 20
const defaultProbeQueueCapacity = 1024
const probeEventCapacity = 512

// ProbeRequest contains only public identity and technical context.
type ProbeRequest struct {
	NodeID         string `json:"node_id"`
	Kind           string `json:"kind"`
	OptionsVersion string `json:"options_version"`
	ActorUserID    int64  `json:"-"`
	ParentJobID    int64  `json:"-"`
}

type probeKey struct{ node, kind, version string }
type ProbeRunner func(context.Context, func(any)) (any, error)

type ProbeInfo struct {
	JobID          int64     `json:"job_id"`
	NodeID         string    `json:"node_id"`
	Kind           string    `json:"kind"`
	OptionsVersion string    `json:"options_version"`
	Status         string    `json:"status"`
	CreatedAt      time.Time `json:"created_at"`
	StartedAt      time.Time `json:"started_at,omitempty"`
	CompletedAt    time.Time `json:"completed_at,omitempty"`
}

type probeExecution struct {
	mu            sync.Mutex
	info          ProbeInfo
	ctx           context.Context
	cancel        context.CancelFunc
	done          chan struct{}
	result        any
	err           error
	events        []json.RawMessage
	terminalEvent json.RawMessage
	listeners     map[int]chan json.RawMessage
	nextListener  int
}

// ProbeHandle is a waiter; cancelling its context never cancels the execution.
type ProbeHandle struct{ execution *probeExecution }

func (h *ProbeHandle) Info() ProbeInfo {
	h.execution.mu.Lock()
	defer h.execution.mu.Unlock()
	return h.execution.info
}

func (h *ProbeHandle) Wait(ctx context.Context) (any, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-h.execution.done:
		h.execution.mu.Lock()
		defer h.execution.mu.Unlock()
		return h.execution.result, h.execution.err
	}
}

// Subscribe atomically replays progress and attaches a live event reader.
func (h *ProbeHandle) Subscribe() ([]json.RawMessage, <-chan json.RawMessage, func()) {
	e := h.execution
	e.mu.Lock()
	defer e.mu.Unlock()
	replay := append([]json.RawMessage(nil), e.events...)
	ch := make(chan json.RawMessage, probeEventCapacity)
	select {
	case <-e.done:
		close(ch)
		return replay, ch, func() {}
	default:
	}
	id := e.nextListener
	e.nextListener++
	e.listeners[id] = ch
	var once sync.Once
	return replay, ch, func() {
		once.Do(func() {
			e.mu.Lock()
			defer e.mu.Unlock()
			if c, ok := e.listeners[id]; ok {
				delete(e.listeners, id)
				close(c)
			}
		})
	}
}

// Coordinator merges only in-flight executions and budgets actual probes.
// Parent orchestration never owns a probe permit while waiting for children.
type Coordinator struct {
	mu             sync.Mutex
	executions     map[probeKey]*probeExecution
	capacity       int
	workers        chan struct{}
	permits        chan struct{}
	waiting        int
	queueCapacity  int
	closed         bool
	closedSignal   chan struct{}
	store          *jobs.Store
	resultObserver func(ProbeInfo, any) error
}

// SetResultObserver persists successful public observations independently of
// waiting parents. It runs once before completion and must not retain result.
func (c *Coordinator) SetResultObserver(observer func(ProbeInfo, any) error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resultObserver = observer
}

func NewCoordinator(concurrent, queueCapacity int, store *jobs.Store) *Coordinator {
	concurrent = max(1, concurrent)
	queueCapacity = max(0, queueCapacity)
	return &Coordinator{executions: make(map[probeKey]*probeExecution), capacity: concurrent + queueCapacity, workers: make(chan struct{}, concurrent), permits: make(chan struct{}, concurrent), queueCapacity: queueCapacity, store: store, closedSignal: make(chan struct{})}
}

var defaultCoordinator atomic.Pointer[Coordinator]

func init() {
	defaultCoordinator.Store(NewCoordinator(defaultProbeConcurrency, defaultProbeQueueCapacity, nil))
}

func DefaultCoordinator() *Coordinator { return defaultCoordinator.Load() }
func SetDefaultCoordinator(c *Coordinator) {
	if c != nil {
		defaultCoordinator.Store(c)
	}
}

// OptionsVersion deterministically identifies effective, server-owned settings.
func OptionsVersion(options any) (string, error) {
	data, err := json.Marshal(options)
	if err != nil {
		return "", fmt.Errorf("encode probe options: %w", err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func (c *Coordinator) Submit(request ProbeRequest, run ProbeRunner) (*ProbeHandle, error) {
	if request.NodeID == "" || request.Kind == "" || request.OptionsVersion == "" || run == nil {
		return nil, errors.New("detection: incomplete probe request")
	}
	key := probeKey{request.NodeID, request.Kind, request.OptionsVersion}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, ErrCoordinatorClosed
	}
	if e, ok := c.executions[key]; ok {
		if c.store != nil {
			if err := c.store.AttachRequest(e.info.JobID, request.attribution()); err != nil {
				return nil, err
			}
		}
		return &ProbeHandle{execution: e}, nil
	}
	if len(c.executions) >= c.capacity {
		return nil, ErrProbeQueueFull
	}
	e, err := c.newExecution(request)
	if err != nil {
		return nil, err
	}
	c.executions[key] = e
	go c.execute(key, e, run)
	return &ProbeHandle{execution: e}, nil
}

func (r ProbeRequest) attribution() jobs.Request {
	return jobs.Request{Scope: jobs.ScopeShared, ActorUserID: r.ActorUserID, ParentJobID: r.ParentJobID}
}

func (c *Coordinator) newExecution(r ProbeRequest) (*probeExecution, error) {
	var jobID int64
	if c.store != nil {
		params, err := json.Marshal(r)
		if err != nil {
			return nil, err
		}
		jobID, err = c.store.InsertQueued(r.attribution(), 0, sharedProbeJobKind, r.NodeID+"/"+r.Kind+"/"+r.OptionsVersion, params)
		if err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithCancel(jobs.WithRequest(context.Background(), r.attribution()))
	return &probeExecution{info: ProbeInfo{JobID: jobID, NodeID: r.NodeID, Kind: r.Kind, OptionsVersion: r.OptionsVersion, Status: "queued", CreatedAt: time.Now()}, ctx: ctx, cancel: cancel, done: make(chan struct{}), listeners: make(map[int]chan json.RawMessage)}, nil
}

func (c *Coordinator) execute(key probeKey, e *probeExecution, run ProbeRunner) {
	var result any
	var err error
	defer func() {
		if recover() != nil {
			err = errors.New("detection: probe execution failed")
		}
		if e.ctx.Err() != nil {
			err = e.ctx.Err()
		}
		c.finish(key, e, result, err)
	}()
	select {
	case c.workers <- struct{}{}:
		defer func() { <-c.workers }()
		if c.store != nil {
			if persistErr := c.store.Finish(e.info.JobID, jobs.StatusRunning); persistErr != nil {
				err = persistErr
				return
			}
		}
		e.mu.Lock()
		e.info.Status = "running"
		e.info.StartedAt = time.Now()
		startedAt := e.info.StartedAt
		e.mu.Unlock()
		ctx := context.WithValue(e.ctx, executionContextKey{}, startedAt)
		result, err = run(ctx, e.emit)
		if err == nil && e.ctx.Err() == nil {
			c.mu.Lock()
			observer := c.resultObserver
			c.mu.Unlock()
			if observer != nil {
				e.mu.Lock()
				info := e.info
				e.mu.Unlock()
				info.CompletedAt = time.Now()
				if observeErr := observer(info, result); observeErr != nil {
					err = errors.New("detection: persist shared observation failed")
				}
			}
		}
	case <-e.ctx.Done():
		err = e.ctx.Err()
	}
}

func (e *probeExecution) emit(value any) {
	data, err := json.Marshal(value)
	if err != nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	var envelope struct {
		Phase string `json:"phase"`
	}
	if json.Unmarshal(data, &envelope) == nil && envelope.Phase == "done" {
		e.terminalEvent = data
		return
	}
	e.publishLocked(data)
}

func (e *probeExecution) publishLocked(data json.RawMessage) {
	if len(e.events) == probeEventCapacity {
		copy(e.events, e.events[1:])
		e.events = e.events[:probeEventCapacity-1]
	}
	e.events = append(e.events, data)
	for _, ch := range e.listeners {
		select {
		case ch <- data:
		default:
		}
	}
}

func (c *Coordinator) finish(key probeKey, e *probeExecution, result any, err error) {
	status := jobs.StatusDone
	if err != nil {
		status = jobs.StatusFailed
	}
	if errors.Is(err, context.Canceled) {
		status = jobs.StatusCancelled
	}
	if c.store != nil {
		if persistErr := c.store.Finish(e.info.JobID, status); persistErr != nil {
			err = errors.Join(err, persistErr)
			if status == jobs.StatusDone {
				status = jobs.StatusFailed
			}
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	e.result = result
	e.err = err
	e.info.Status = string(status)
	e.info.CompletedAt = time.Now()
	if err == nil && len(e.terminalEvent) != 0 {
		e.publishLocked(e.terminalEvent)
	}
	e.terminalEvent = nil
	delete(c.executions, key)
	close(e.done)
	for id, ch := range e.listeners {
		close(ch)
		delete(e.listeners, id)
	}
	e.cancel()
}

// Cancel is an administrative operation; callers must enforce super-admin auth.
func (c *Coordinator) Cancel(nodeID, kind, version string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.executions[probeKey{nodeID, kind, version}]
	if ok {
		e.cancel()
	}
	return ok
}

func (c *Coordinator) Running() []ProbeInfo {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]ProbeInfo, 0, len(c.executions))
	for _, e := range c.executions {
		e.mu.Lock()
		out = append(out, e.info)
		e.mu.Unlock()
	}
	return out
}

func (c *Coordinator) RecoverInterrupted() error {
	if c.store == nil {
		return nil
	}
	return c.store.InterruptShared(sharedProbeJobKind)
}

func (c *Coordinator) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.closed = true
	close(c.closedSignal)
	for _, e := range c.executions {
		e.cancel()
	}
}

type executionContextKey struct{}

// ProbeStartedAt is the execution clock used to order late writebacks.
func ProbeStartedAt(ctx context.Context) time.Time {
	if at, ok := ctx.Value(executionContextKey{}).(time.Time); ok {
		return at
	}
	return time.Time{}
}
