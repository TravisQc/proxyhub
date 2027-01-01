package detection

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"

	"github.com/taliove/proxyhub/internal/jobs"
	"github.com/taliove/proxyhub/internal/subscription"
)

const (
	batchLatencySingletonKey = "batch_latency"
	batchLatencyConcurrency  = 16
)

// ErrBatchLatencyRunning 同属主已有批量延迟测试任务在运行时返回。
var ErrBatchLatencyRunning = errors.New("batch latency test already running")

// BatchLatencyEvent 批量测试延迟事件:每节点完成推进度。
type BatchLatencyEvent struct {
	Phase     string `json:"phase"` // "node_done" | "node_error" | "done" | "cancelled"
	NodeKey   string `json:"node_key,omitempty"`
	NodeName  string `json:"node_name,omitempty"`
	Available bool   `json:"available,omitempty"`
	Latency   int    `json:"latency,omitempty"`
	Current   int    `json:"current,omitempty"`
	Total     int    `json:"total,omitempty"`
	Error     string `json:"error,omitempty"`
}

type batchLatencyParams struct {
	NodeKeys []string `json:"node_keys"`
	Scope    string   `json:"scope,omitempty"`
	UserID   int64    `json:"user_id,omitempty"`
}

// LatencyRunner 单节点延迟测量器(只测连通性与延迟,不做下载/上传测速)。
type LatencyRunner func(ctx context.Context, node *subscription.Node) TestResult

type batchLatencyKind struct {
	run         LatencyRunner
	onComplete  func(userID int64, node *subscription.Node, result TestResult)
	onErr       func(error)
	concurrency int
	nodes       sync.Map // examNodeRef -> *subscription.Node
}

func (k *batchLatencyKind) Name() string    { return batchLatencySingletonKey }
func (k *batchLatencyKind) Resumable() bool { return false }

func (k *batchLatencyKind) CancelEvent() (json.RawMessage, bool) {
	b, err := json.Marshal(BatchLatencyEvent{Phase: "cancelled"})
	if err != nil {
		if k.onErr != nil {
			k.onErr(fmt.Errorf("batch_latency: marshal cancel event: %w", err))
		}
		return nil, false
	}
	return b, true
}

func (k *batchLatencyKind) Run(ctx context.Context, params json.RawMessage, _ string, emit func(json.RawMessage), progress func(string)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if k.run == nil {
		return fmt.Errorf("batch_latency: runner not configured")
	}
	var p batchLatencyParams
	if err := json.Unmarshal(params, &p); err != nil {
		return fmt.Errorf("batch_latency: unmarshal params: %w", err)
	}

	// 任务不可续跑:结束后清理本次旁路持有的活节点(含凭证),避免长期滞留内存。
	defer func() {
		for _, nk := range p.NodeKeys {
			k.nodes.Delete(examNodeRef{userID: p.UserID, nodeKey: nk})
		}
	}()

	total := len(p.NodeKeys)
	if total == 0 {
		k.emitEvent(emit, BatchLatencyEvent{Phase: "done", Current: 0, Total: 0})
		return nil
	}

	conc := k.concurrency
	if conc <= 0 {
		conc = batchLatencyConcurrency
	}
	sem := make(chan struct{}, conc)
	var progressMu sync.Mutex
	completed := 0
	var deferredErr error
	reportDone := func() int {
		progressMu.Lock()
		defer progressMu.Unlock()
		completed++
		cur := completed
		if progress != nil {
			progress(strconv.Itoa(cur))
		}
		return cur
	}

	var wg sync.WaitGroup

loop:
	for _, nodeKey := range p.NodeKeys {
		select {
		case <-ctx.Done():
			break loop
		case sem <- struct{}{}:
		}

		wg.Add(1)
		go func(nk string) {
			defer wg.Done()
			defer func() { <-sem }()

			if ctx.Err() != nil {
				return
			}

			v, ok := k.nodes.Load(examNodeRef{userID: p.UserID, nodeKey: nk})
			if !ok {
				cur := reportDone()
				k.emitEvent(emit, BatchLatencyEvent{
					Phase:   "node_error",
					NodeKey: nk,
					Current: cur,
					Total:   total,
					Error:   "node not found in memory pool",
				})
				return
			}

			node := v.(*subscription.Node)
			res := k.run(ctx, node)
			if ctx.Err() != nil {
				return
			}

			if res.Cancelled {
				cancel()
				return
			}
			if res.Retryable {
				progressMu.Lock()
				if deferredErr == nil {
					deferredErr = fmt.Errorf("batch_latency: probe deferred: %s", res.Error)
				}
				cur := completed
				progressMu.Unlock()
				k.emitEvent(emit, BatchLatencyEvent{Phase: "node_error", NodeKey: nk, NodeName: node.Name, Current: cur, Total: total, Error: res.Error})
				return
			}

			if k.onComplete != nil {
				k.onComplete(p.UserID, node, res)
			}

			cur := reportDone()
			k.emitEvent(emit, BatchLatencyEvent{
				Phase:     "node_done",
				NodeKey:   nk,
				NodeName:  node.Name,
				Available: res.Available,
				Latency:   res.Latency,
				Current:   cur,
				Total:     total,
				Error:     res.Error,
			})
		}(nodeKey)
	}

	wg.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if deferredErr != nil {
		return deferredErr
	}

	k.emitEvent(emit, BatchLatencyEvent{Phase: "done", Current: total, Total: total})
	return nil
}

func (k *batchLatencyKind) OnComplete(key string, runErr error) {}

func (k *batchLatencyKind) emitEvent(emit func(json.RawMessage), ev BatchLatencyEvent) {
	if emit == nil {
		return
	}
	b, err := json.Marshal(ev)
	if err != nil {
		if k.onErr != nil {
			k.onErr(fmt.Errorf("batch_latency: marshal event: %w", err))
		}
		return
	}
	emit(b)
}

// BatchLatencyJobManager 批量测试延迟任务管理器:按属主分片单例,并发测延迟并写回节点池与 DB。
type BatchLatencyJobManager struct {
	mgr     *jobs.Manager
	kind    *batchLatencyKind
	startMu sync.Mutex
}

type BatchLatencyJobOption func(*batchLatencyJobConfig)

type batchLatencyJobConfig struct {
	store       *jobs.Store
	onErr       func(error)
	concurrency int
}

func WithBatchLatencyJobStore(st *jobs.Store) BatchLatencyJobOption {
	return func(c *batchLatencyJobConfig) { c.store = st }
}

func WithBatchLatencyErrorHandler(h func(error)) BatchLatencyJobOption {
	return func(c *batchLatencyJobConfig) { c.onErr = h }
}

func WithBatchLatencyConcurrency(n int) BatchLatencyJobOption {
	return func(c *batchLatencyJobConfig) { c.concurrency = n }
}

func NewBatchLatencyJobManager(
	run LatencyRunner,
	onComplete func(userID int64, node *subscription.Node, result TestResult),
	opts ...BatchLatencyJobOption,
) *BatchLatencyJobManager {
	cfg := batchLatencyJobConfig{}
	for _, o := range opts {
		o(&cfg)
	}
	k := &batchLatencyKind{
		run:         run,
		onComplete:  onComplete,
		onErr:       cfg.onErr,
		concurrency: cfg.concurrency,
	}
	mopts := []jobs.Option{jobs.WithBufferCap(512)}
	if cfg.onErr != nil {
		mopts = append(mopts, jobs.WithErrorHandler(cfg.onErr))
	}
	mgr := jobs.NewManager(cfg.store, mopts...)
	mgr.Register(k)
	return &BatchLatencyJobManager{mgr: mgr, kind: k}
}

func (m *BatchLatencyJobManager) StartFor(userID int64, nodeKeys []string, nodes []*subscription.Node, scope string) (string, error) {
	ctx := jobs.WithRequest(context.Background(), jobs.Request{Scope: jobs.ScopePrivate, ActorUserID: userID})
	return m.StartRequestFor(ctx, userID, nodeKeys, nodes, scope)
}

// StartRequestFor retains the actor independently of the effective owner.
func (m *BatchLatencyJobManager) StartRequestFor(ctx context.Context, userID int64, nodeKeys []string, nodes []*subscription.Node, scope string) (string, error) {
	m.startMu.Lock()
	defer m.startMu.Unlock()

	// 同属主已有运行中任务时明确拒单(409),防止并发覆盖旁路节点或静默吞掉请求。
	if len(m.mgr.RunningKeysFor(userID, m.kind.Name())) > 0 {
		return "", ErrBatchLatencyRunning
	}

	params, err := json.Marshal(batchLatencyParams{NodeKeys: nodeKeys, Scope: scope, UserID: userID})
	if err != nil {
		return "", fmt.Errorf("batch_latency: marshal params: %w", err)
	}

	for _, n := range nodes {
		m.kind.nodes.Store(examNodeRef{userID: userID, nodeKey: n.NodeKey()}, n)
	}

	// OpenForceFor:已收口的旧任务(5 分钟 TTL 内)必须丢弃重开,确保连续两次点击"测试延迟"都会真正执行。
	key := batchLatencySingletonKey
	request := jobs.RequestFromContext(ctx)
	request.Scope = jobs.ScopePrivate
	sub, err := m.mgr.OpenForceScoped(request, userID, m.kind.Name(), key, params)
	if err != nil {
		for _, n := range nodes {
			m.kind.nodes.Delete(examNodeRef{userID: userID, nodeKey: n.NodeKey()})
		}
		return "", err
	}
	sub.Close()
	return key, nil
}

func (m *BatchLatencyJobManager) CancelFor(userID int64, key string) bool {
	return m.mgr.CancelFor(userID, m.kind.Name(), key)
}

func (m *BatchLatencyJobManager) RecoverInterrupted() error {
	return m.mgr.RecoverOwn()
}
