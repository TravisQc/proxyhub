package server

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/taliove/proxyhub/internal/store"
	"github.com/taliove/proxyhub/internal/subscription"
)

// Shared candidates are global; airport URLs, endpoint credentials and personal
// presentation remain private to the original owner.
func isolationFixture(t *testing.T) (*Server, *store.Store, int64, int64) {
	t.Helper()
	srv, st := newTestServer(t, nil)
	srv.cfg.HealthCheck.LatencyThreshold = 5000
	ownerID := seedSuperAdmin(t, st)
	aliceID := seedQuotaUser(t, st, "alice", 5, 5)
	ownerAirport, err := st.CreateAirportForUser(ownerID, "same-name", "https://owner.example.com/private-subscription-token")
	if err != nil {
		t.Fatal(err)
	}
	aliceAirport, err := st.CreateAirportForUser(aliceID, "same-name", "https://alice.example.com/private-subscription-token")
	if err != nil {
		t.Fatal(err)
	}
	shared := &subscription.Node{Name: "shared HK", Type: "ss", Server: "shared.example.com", Port: 8388, Cipher: "aes-256-gcm", Password: "p", Region: "HK"}
	ownerExtra := &subscription.Node{Name: "shared JP", Type: "ss", Server: "extra.example.com", Port: 8388, Cipher: "aes-256-gcm", Password: "p", Region: "JP"}
	if _, err := st.CommitAirportSnapshot(ownerAirport.ID, ownerAirport.Revision, []*subscription.Node{shared, ownerExtra}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CommitAirportSnapshot(aliceAirport.ID, aliceAirport.Revision, []*subscription.Node{shared}); err != nil {
		t.Fatal(err)
	}
	nodes, err := st.LoadSharedNodePool()
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 2 {
		t.Fatalf("shared catalog has %d nodes, want 2 unique configurations", len(nodes))
	}
	for _, n := range nodes {
		n.Available, n.Latency = true, 50
		if n.Server == "shared.example.com" {
			if err := st.SetNodeOverrideForUser(ownerID, n.ID, "", "HK"); err != nil {
				t.Fatal(err)
			}
			if err := st.SetNodeOverrideForUser(aliceID, n.ID, "", "JP"); err != nil {
				t.Fatal(err)
			}
			if _, err := st.CreateNameSlotForUser(ownerID, "owner-private-alias", n.ID, false); err != nil {
				t.Fatal(err)
			}
			if _, err := st.CreateNameSlotForUser(aliceID, "alice-private-alias", n.ID, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	srv.nodes.(*fakeNodes).nodes = nodes
	return srv, st, ownerID, aliceID
}

func fetchSubStatus(t *testing.T, h http.Handler, ep *store.Endpoint) (int, string) {
	t.Helper()
	req := httptest.NewRequest("GET", "/sub/"+ep.Path+"?token="+ep.Token+"&format=clash", nil)
	req.RemoteAddr = "192.0.2.1:5678"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

func TestSubscription_SharedCandidatesPrivateViews(t *testing.T) {
	srv, st, ownerID, aliceID := isolationFixture(t)
	h := srv.Handler()
	ownerEp, err := st.CreateEndpointForUser(ownerID, "owner-private-endpoint")
	if err != nil {
		t.Fatal(err)
	}
	aliceEp, err := st.CreateEndpointForUser(aliceID, "alice-private-endpoint")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		ep, other         *store.Endpoint
		alias, otherAlias string
	}{
		{ownerEp, aliceEp, "owner-private-alias", "alice-private-alias"},
		{aliceEp, ownerEp, "alice-private-alias", "owner-private-alias"},
	} {
		code, body := fetchSubStatus(t, h, tc.ep)
		if code != http.StatusOK {
			t.Fatalf("sub status=%d, body=%s", code, body)
		}
		for _, want := range []string{"shared.example.com", "extra.example.com", tc.alias} {
			if !strings.Contains(body, want) {
				t.Errorf("shared subscription missing %q: %s", want, body)
			}
		}
		for _, secret := range []string{tc.otherAlias, tc.other.Path, tc.other.Token, tc.other.Alias, "private-subscription-token", "owner.example.com", "alice.example.com"} {
			if strings.Contains(body, secret) {
				t.Errorf("subscription leaked private resource %q", secret)
			}
		}
	}
	if err := st.SetEndpointEnabledForUser(aliceID, aliceEp.ID, false); err != nil {
		t.Fatal(err)
	}
	if code, _ := fetchSubStatus(t, h, aliceEp); code != http.StatusNotFound {
		t.Errorf("disabled endpoint status=%d, want 404", code)
	}
	if code, _ := fetchSubStatus(t, h, ownerEp); code != http.StatusOK {
		t.Errorf("other endpoint status=%d, want 200", code)
	}
}

func TestSubscription_SharedPoolDoesNotExposePrivateManagement(t *testing.T) {
	srv, st, ownerID, aliceID := isolationFixture(t)
	ownerEp, err := st.CreateEndpointForUser(ownerID, "owner-private-endpoint")
	if err != nil {
		t.Fatal(err)
	}
	cookie := memberSession(t, srv, aliceID)
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		w := serveAdminHTTP(t, srv, cookie, method, "/api/endpoints/"+strconv.FormatInt(ownerEp.ID, 10), nil)
		if w.Code != http.StatusNotFound {
			t.Errorf("foreign endpoint %s status=%d, body=%s", method, w.Code, w.Body.String())
		}
	}
	w := serveAdminHTTP(t, srv, cookie, http.MethodGet, "/api/airports", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("airports status=%d: %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "owner.example.com") {
		t.Fatal("airport list exposed another user's subscription URL")
	}
	if !strings.Contains(w.Body.String(), "alice.example.com") {
		t.Fatal("airport list lost caller's own source")
	}
	w = serveAdminHTTP(t, srv, cookie, http.MethodGet, "/api/endpoints", nil)
	for _, secret := range []string{ownerEp.Token, ownerEp.Path, ownerEp.Alias} {
		if strings.Contains(w.Body.String(), secret) {
			t.Errorf("endpoint list exposed private resource %q", secret)
		}
	}
}
