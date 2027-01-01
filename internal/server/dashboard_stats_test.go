package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/taliove/proxyhub/internal/store"
	"github.com/taliove/proxyhub/internal/subscription"
)

func TestHandleDashboardStats_SharedUniqueNodesPrivateResourceCounts(t *testing.T) {
	nodes := []*subscription.Node{
		{ID: "node-shared", Server: "shared.example.com", Port: 443, OriginIDs: []int64{1, 2}, Available: true, Latency: 40},
		{ID: "node-stale", Server: "stale.example.com", Port: 443, Available: true, Stale: true},
		{ID: "node-disabled", Server: "disabled.example.com", Port: 443, Available: true, GlobalDisabled: true},
	}
	srv, st := newTestServer(t, nodes)
	for _, userID := range []int64{7, 8} {
		if _, err := st.CreateManualAirportForUser(userID, "own airport"); err != nil {
			t.Fatal(err)
		}
		if _, err := st.CreateEndpointForUser(userID, "own endpoint"); err != nil {
			t.Fatal(err)
		}
	}
	for _, userID := range []int64{7, 8} {
		rec := httptest.NewRecorder()
		srv.handleDashboardStats(rec, scopedRequest(http.MethodGet, "/api/dashboard/stats", UserScope{UserID: userID, Role: store.RoleUser}))
		var stats map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &stats); err != nil {
			t.Fatal(err)
		}
		for key, want := range map[string]float64{"totalNodes": 1, "availableNodes": 1, "avgLatency": 40, "airports": 1, "endpoints": 1} {
			if stats[key] != want {
				t.Errorf("user=%d %s=%v, want %v", userID, key, stats[key], want)
			}
		}
	}
}
