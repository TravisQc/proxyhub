package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// Scope separates execution visibility from the actor who requested it.
type Scope string

const (
	ScopePrivate Scope = "private"
	ScopeShared  Scope = "shared"
)

// Request is attribution for an execution or a parent waiting for it.
type Request struct {
	Scope       Scope `json:"scope"`
	ActorUserID int64 `json:"actor_user_id"`
	ParentJobID int64 `json:"parent_job_id,omitempty"`
}

type requestContextKey struct{}

// OpenScoped merges shared work across actors while private jobs retain owners.
func (m *Manager) OpenScoped(request Request, ownerUserID int64, kind, key string, params json.RawMessage) (*Subscription, error) {
	return m.openScoped(request, ownerUserID, kind, key, params, false)
}

// OpenForceScoped reopens completed work while preserving owner and actor.
func (m *Manager) OpenForceScoped(request Request, ownerUserID int64, kind, key string, params json.RawMessage) (*Subscription, error) {
	return m.openScoped(request, ownerUserID, kind, key, params, true)
}

// OpenIDForceScoped returns the execution ID while keeping owner and actor separate.
func (m *Manager) OpenIDForceScoped(request Request, ownerUserID int64, kind, key string, params json.RawMessage) (int64, bool, error) {
	j, started, err := m.startScoped(request, ownerUserID, kind, key, params, true)
	if err != nil {
		return 0, false, err
	}
	return j.id, started, nil
}

func (m *Manager) openScoped(request Request, ownerUserID int64, kind, key string, params json.RawMessage, force bool) (*Subscription, error) {
	j, _, err := m.startScoped(request, ownerUserID, kind, key, params, force)
	if err != nil {
		return nil, err
	}
	replay, live, unsub := j.subscribe(m.bufferCap)
	return &Subscription{Replay: replay, Live: live, unsub: unsub}, nil
}

// AttachShared never creates an execution and records an attaching actor.
func (m *Manager) AttachShared(request Request, kind, key string) (*Subscription, error) {
	m.mu.Lock()
	j, ok := m.jobs[jobID{scope: ScopeShared, kind: kind, key: key}]
	m.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("jobs: shared execution not found")
	}
	if m.store != nil {
		if err := m.store.AttachRequest(j.id, request); err != nil {
			return nil, err
		}
	}
	replay, live, unsub := j.subscribe(m.bufferCap)
	return &Subscription{Replay: replay, Live: live, unsub: unsub}, nil
}

// CancelShared requires authorization at the administrative call site.
func (m *Manager) CancelShared(kind, key string) bool {
	m.mu.Lock()
	j, ok := m.jobs[jobID{scope: ScopeShared, kind: kind, key: key}]
	m.mu.Unlock()
	return ok && j.requestCancel()
}

// WithRequest preserves attribution without coupling execution to a waiter.
func WithRequest(ctx context.Context, request Request) context.Context {
	return context.WithValue(ctx, requestContextKey{}, request)
}

func RequestFromContext(ctx context.Context) Request {
	request, _ := ctx.Value(requestContextKey{}).(Request)
	return request
}

func (s *Store) InsertScoped(request Request, ownerUserID int64, kind, key string, params json.RawMessage) (int64, error) {
	return s.insertScoped(request, ownerUserID, kind, key, params, StatusRunning)
}

func (s *Store) InsertQueued(request Request, ownerUserID int64, kind, key string, params json.RawMessage) (int64, error) {
	return s.insertScoped(request, ownerUserID, kind, key, params, StatusQueued)
}

func (s *Store) insertScoped(request Request, ownerUserID int64, kind, key string, params json.RawMessage, status Status) (int64, error) {
	if request.Scope == "" {
		request.Scope = ScopePrivate
	}
	if request.Scope != ScopePrivate && request.Scope != ScopeShared {
		return 0, fmt.Errorf("jobs: invalid scope")
	}
	if request.Scope == ScopeShared {
		ownerUserID = 0
	}
	if len(params) == 0 {
		params = json.RawMessage("null")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("begin scoped job: %w", err)
	}
	defer tx.Rollback()
	now := time.Now()
	result, err := tx.Exec(`INSERT INTO jobs (kind,key,params_json,status,cursor,created_at,updated_at,user_id,scope,actor_user_id) VALUES (?,?,?,?,'',?,?,?,?,?)`, kind, key, string(params), string(status), now, now, ownerUserID, string(request.Scope), request.ActorUserID)
	if err != nil {
		return 0, fmt.Errorf("insert scoped job: %w", err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("scoped job id: %w", err)
	}
	if request.ActorUserID > 0 || request.ParentJobID > 0 {
		if _, err := tx.Exec(`INSERT INTO job_requests (job_id,requester_user_id,parent_job_id,created_at) VALUES (?,?,?,?)`, id, request.ActorUserID, request.ParentJobID, now); err != nil {
			return 0, fmt.Errorf("attribute scoped job: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit scoped job: %w", err)
	}
	return id, nil
}

// AttachRequest records each parent without exposing its parameters.
func (s *Store) AttachRequest(jobID int64, request Request) error {
	if jobID <= 0 || (request.ActorUserID <= 0 && request.ParentJobID <= 0) {
		return nil
	}
	_, err := s.db.Exec(`INSERT OR IGNORE INTO job_requests (job_id,requester_user_id,parent_job_id,created_at) VALUES (?,?,?,?)`, jobID, request.ActorUserID, request.ParentJobID, time.Now())
	if err != nil {
		return fmt.Errorf("attach job request: %w", err)
	}
	return nil
}

// Requests is internal attribution; HTTP callers must not expose parent identities.
func (s *Store) Requests(jobID int64) ([]Request, error) {
	rows, err := s.db.Query(`SELECT requester_user_id,parent_job_id FROM job_requests WHERE job_id=? ORDER BY requester_user_id,parent_job_id`, jobID)
	if err != nil {
		return nil, fmt.Errorf("load job requests: %w", err)
	}
	defer rows.Close()
	var requests []Request
	for rows.Next() {
		request := Request{Scope: ScopeShared}
		if err := rows.Scan(&request.ActorUserID, &request.ParentJobID); err != nil {
			return nil, fmt.Errorf("scan job request: %w", err)
		}
		requests = append(requests, request)
	}
	return requests, rows.Err()
}

// AttachmentFlags identifies shared work this actor joined after another actor
// created it. It exposes no requester, parent, or request-count information.
func (s *Store) AttachmentFlags(actorUserID int64) (map[int64]bool, error) {
	flags := make(map[int64]bool)
	if actorUserID <= 0 {
		return flags, nil
	}
	rows, err := s.db.Query(`SELECT DISTINCT j.id FROM jobs j JOIN job_requests r ON r.job_id=j.id WHERE j.scope=? AND r.requester_user_id=? AND j.actor_user_id<>?`, string(ScopeShared), actorUserID, actorUserID)
	if err != nil {
		return nil, fmt.Errorf("load shared job attachments: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var jobID int64
		if err := rows.Scan(&jobID); err != nil {
			return nil, fmt.Errorf("scan shared job attachment: %w", err)
		}
		flags[jobID] = true
	}
	return flags, rows.Err()
}

// InterruptShared closes executions whose live probe context died on restart.
func (s *Store) InterruptShared(kind string) error {
	_, err := s.db.Exec(`UPDATE jobs SET status=?, updated_at=? WHERE scope=? AND kind=? AND status IN (?,?)`, string(StatusInterrupted), time.Now(), string(ScopeShared), kind, string(StatusRunning), string(StatusQueued))
	if err != nil {
		return fmt.Errorf("interrupt shared jobs: %w", err)
	}
	return nil
}
