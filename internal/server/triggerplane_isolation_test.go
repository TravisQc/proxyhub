package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/taliove/proxyhub/internal/store"
	"github.com/taliove/proxyhub/internal/subscription"
)

func TestTriggerPlane_OrdinaryBatchRequiresSelection(t *testing.T) {
	srv, st, ownerID, memberID := isolationFixture(t)
	injectFastExam(t, srv)
	member := UserScope{UserID: memberID, Role: store.RoleUser}
	submit := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/nodes/exam/batch", strings.NewReader(body))
		req = req.WithContext(ContextWithUserScope(req.Context(), member))
		rec := httptest.NewRecorder()
		srv.handleBatchExam(rec, req)
		return rec
	}
	if rec := submit("{}"); rec.Code != http.StatusForbidden {
		t.Fatalf("empty ordinary selection status=%d, body=%s", rec.Code, rec.Body.String())
	}
	node := srv.nodes.Nodes()[0]
	if rec := submit("{\"node_keys\":[\"" + node.ID + "\"]}"); rec.Code != http.StatusOK {
		t.Fatalf("selected shared node status=%d, body=%s", rec.Code, rec.Body.String())
	}
	waitJobTerminal(t, st, "batch_exam", "batch_exam")
	for _, userID := range []int64{ownerID, memberID} {
		entry, err := st.LatestCompleteExamHistoryForUser(userID, node.ID)
		if err != nil || entry == nil {
			t.Errorf("shared history for user %d missing: %+v, %v", userID, entry, err)
		}
		rec := httptest.NewRecorder()
		srv.handleGetExamLatest(rec, scopedRequest(http.MethodGet,
			"/api/nodes/exam/latest?node_key="+node.ID, UserScope{UserID: userID, Role: store.RoleUser}))
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) == "null" {
			t.Errorf("shared latest user=%d status=%d body=%s", userID, rec.Code, rec.Body.String())
		}
	}
}

func TestTriggerPlane_SharedResolutionAndUnknown404(t *testing.T) {
	node := &subscription.Node{ID: "node-shared", Name: "shared", Type: "http", Server: "example.com", Port: 443, UserID: 1}
	srv, _ := newTestServer(t, []*subscription.Node{node})
	resolved := srv.resolveTestNode(2, node.ID)
	if resolved == nil || resolved.ID != node.ID || resolved == node {
		t.Fatalf("shared resolution must return a copy: %+v", resolved)
	}
	member := UserScope{UserID: 2, Role: store.RoleUser}
	paths := []string{
		"/api/nodes/exam/stream?node_key=node-missing",
		"/api/nodes/stability/stream?node_key=node-missing",
		"/api/nodes/test/stream?node_key=node-missing",
		"/api/speedtest/proxy-latency?node_key=node-missing",
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := scopedRequest(http.MethodGet, path, member)
			switch {
			case strings.Contains(path, "exam/stream"):
				srv.handleNodeExamStream(rec, req)
			case strings.Contains(path, "stability/stream"):
				srv.handleNodeStabilityStream(rec, req)
			case strings.Contains(path, "test/stream"):
				srv.handleTestNodeStream(rec, req)
			default:
				srv.handleSpeedtestProxyLatency(rec, req)
			}
			if rec.Code != http.StatusNotFound {
				t.Errorf("status=%d, want 404, body=%s", rec.Code, rec.Body.String())
			}
		})
	}
}
