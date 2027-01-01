package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/taliove/proxyhub/internal/detection"
	"github.com/taliove/proxyhub/internal/store"
	"github.com/taliove/proxyhub/internal/subscription"
)

func TestHandleBatchLatency_SharedSelectionStaleAndPrivateCancel(t *testing.T) {
	srv, st := newTestServer(t, nil)
	adminID := seedSuperAdmin(t, st)
	userBID := seedQuotaUser(t, st, "bob", 5, 5)

	activeNode := &subscription.Node{Name: "A1", Type: "http", Server: "a1.example.com", Port: 443, Source: "ap", UserID: adminID}
	staleNode := &subscription.Node{Name: "A2", Type: "http", Server: "a2.example.com", Port: 443, Source: "ap", UserID: adminID, Stale: true}
	bobNode := &subscription.Node{Name: "B1", Type: "http", Server: "b1.example.com", Port: 443, Source: "ap", UserID: userBID}

	srv.nodes.(*fakeNodes).nodes = []*subscription.Node{activeNode, staleNode, bobNode}

	var called atomic.Int32
	block := make(chan struct{})
	started := make(chan struct{}, 4)
	srv.detectionService = &DetectionService{}
	srv.batchLatencyJobs = detection.NewBatchLatencyJobManager(
		func(ctx context.Context, _ *subscription.Node) detection.TestResult {
			called.Add(1)
			started <- struct{}{}
			select {
			case <-block:
			case <-ctx.Done():
			}
			return detection.TestResult{Available: true, Latency: 25, Mode: "real"}
		},
		srv.onBatchLatencyComplete,
		detection.WithBatchLatencyJobStore(st.Jobs()),
	)

	adminScope := UserScope{UserID: adminID, Role: store.RoleSuperAdmin}
	bobScope := UserScope{UserID: userBID, Role: store.RoleUser}

	reqWithBody := func(method, path, body string, scope UserScope) *http.Request {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		return req.WithContext(ContextWithUserScope(req.Context(), scope))
	}

	// Shared selection spans contributors and deduplicates repeated IDs.
	body, _ := json.Marshal(map[string]any{
		"node_keys": []string{activeNode.NodeKey(), activeNode.NodeKey(), bobNode.NodeKey()},
	})
	rec := httptest.NewRecorder()
	srv.handleBatchLatency(rec, reqWithBody(http.MethodPost, "/api/nodes/latency/batch", string(body), adminScope))
	if rec.Code != http.StatusOK {
		t.Fatalf("start status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode resp: %v", err)
	}
	if total := int(resp["total"].(float64)); total != 2 {
		t.Errorf("total = %d, want 2 shared nodes after deduplication", total)
	}
	<-started

	// 2. Bob cannot cancel admin's running batch_latency job
	rec = httptest.NewRecorder()
	srv.handleBatchLatencyCancel(rec, reqWithBody(http.MethodPost, "/api/nodes/latency/batch/cancel", `{}`, bobScope))
	if rec.Code != http.StatusConflict {
		t.Errorf("bob cancel admin job status = %d, want 409", rec.Code)
	}

	// 3. Admin cancels own running job via /api/jobs/{kind}/{key}/cancel
	rec = httptest.NewRecorder()
	cancelReq := reqWithBody(http.MethodPost, "/api/jobs/batch_latency/batch_latency/cancel", `{}`, adminScope)
	cancelReq.SetPathValue("kind", "batch_latency")
	cancelReq.SetPathValue("key", "batch_latency")
	srv.handleCancelJob(rec, cancelReq)
	if rec.Code != http.StatusOK {
		t.Errorf("admin handleCancelJob status = %d, body = %s", rec.Code, rec.Body.String())
	}

	// 4. Empty node_keys tests all non-stale nodes (excludes staleNode)
	close(block)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		rec = httptest.NewRecorder()
		srv.handleBatchLatency(rec, reqWithBody(http.MethodPost, "/api/nodes/latency/batch", `{}`, adminScope))
		if rec.Code == http.StatusOK {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("second start (all non-stale) status = %d, body = %s", rec.Code, rec.Body.String())
	}
	resp = nil
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if total := int(resp["total"].(float64)); total != 2 {
		t.Errorf("all-scope total = %d, want 2 (stale node excluded)", total)
	}
	waitJobTerminal(t, st, "batch_latency", "batch_latency")
	rec = httptest.NewRecorder()
	srv.handleBatchLatency(rec, reqWithBody(http.MethodPost, "/api/nodes/latency/batch", `{}`, bobScope))
	if rec.Code != http.StatusForbidden {
		t.Errorf("ordinary full-pool request status=%d, want 403", rec.Code)
	}
	if called.Load() < 2 {
		t.Errorf("shared selected probes were not executed: %d", called.Load())
	}
}
