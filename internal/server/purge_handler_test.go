package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/taliove/proxyhub/internal/aggregator"
	"github.com/taliove/proxyhub/internal/store"
	"github.com/taliove/proxyhub/internal/subscription"
)

func purgeFixture(t *testing.T) (*Server, UserScope, string) {
	t.Helper()
	srv, st := newTestServer(t, nil)
	superID := seedSuperAdmin(t, st)
	url, err := st.CreateAirportForUser(7, "URL", "https://example.com/sub")
	if err != nil {
		t.Fatal(err)
	}
	manual, err := st.CreateManualAirportForUser(8, "manual")
	if err != nil {
		t.Fatal(err)
	}
	urlOnly := &subscription.Node{Name: "URL only", Type: "ss", Server: "url.example.com", Port: 8388, Cipher: "aes-256-gcm", Password: "p"}
	shared := &subscription.Node{Name: "both", Type: "ss", Server: "both.example.com", Port: 8388, Cipher: "aes-256-gcm", Password: "p"}
	if _, err := st.CommitAirportSnapshot(url.ID, url.Revision, []*subscription.Node{urlOnly, shared}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CommitAirportSnapshot(manual.ID, manual.Revision, []*subscription.Node{shared}); err != nil {
		t.Fatal(err)
	}
	nodes, err := st.LoadSharedNodePool()
	if err != nil {
		t.Fatal(err)
	}
	srv.nodes.(*fakeNodes).nodes = nodes
	var sharedID string
	for _, n := range nodes {
		if n.Server == shared.Server {
			sharedID = n.ID
		}
	}
	if err := st.SetNodeOverrideForUser(8, sharedID, "private alias", "JP"); err != nil {
		t.Fatal(err)
	}
	return srv, UserScope{UserID: superID, Role: store.RoleSuperAdmin}, sharedID
}

func TestPurgeAirportNodes_WithdrawsURLSnapshots(t *testing.T) {
	srv, scope, sharedID := purgeFixture(t)
	req := scopedRequest(http.MethodPost, "/api/nodes/purge-airport", scope)
	w := httptest.NewRecorder()
	srv.handlePurgeAirportNodes(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	var resp struct {
		Success bool `json:"success"`
		Removed int  `json:"removed"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Success || resp.Removed != 1 {
		t.Errorf("response = %+v, want one withdrawn unique node", resp)
	}
	pool := srv.nodes.Nodes()
	active := filterStaleNodes(pool)
	if len(pool) != 2 || len(active) != 1 || active[0].ID != sharedID || len(active[0].OriginIDs) != 1 {
		t.Errorf("catalog/active after purge = %+v / %+v", pool, active)
	}
	overrides, err := srv.st.ListNodeOverridesForUser(8)
	if err != nil || overrides[sharedID].DisplayName != "private alias" {
		t.Errorf("personal reference lost: %+v, %v", overrides, err)
	}
}

func TestPurgeAirportNodes_Conflict(t *testing.T) {
	srv, scope, _ := purgeFixture(t)
	srv.nodes.(*fakeNodes).purgeErr = aggregator.ErrPurgeConflict
	w := httptest.NewRecorder()
	srv.handlePurgeAirportNodes(w, scopedRequest(http.MethodPost, "/api/nodes/purge-airport", scope))
	if w.Code != http.StatusConflict {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	if len(filterStaleNodes(srv.nodes.Nodes())) != 2 {
		t.Fatal("conflict changed active sources")
	}
}
