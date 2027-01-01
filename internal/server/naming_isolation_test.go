package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/taliove/proxyhub/internal/store"
	"github.com/taliove/proxyhub/internal/subscription"
)

func TestSharedNaming_PrivateAbbreviationsAndSlotsStayWithEffectiveUser(t *testing.T) {
	srv, st := newTestServer(t, nil)
	admin := seedSuperAdmin(t, st)
	member := seedQuotaUser(t, st, "naming-member", 10, 10)
	first, err := st.CreateManualAirportForUser(admin, "同名机场")
	if err != nil {
		t.Fatal(err)
	}
	second, err := st.CreateManualAirportForUser(member, "同名机场")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		owner, airport int64
		abbr           string
	}{{admin, first.ID, "AA"}, {member, second.ID, "BB"}} {
		if err := st.UpdateAirportForUser(tc.owner, tc.airport, "同名机场", "", tc.abbr); err != nil {
			t.Fatal(err)
		}
	}
	for _, airportID := range []int64{first.ID, second.ID} {
		if _, err := st.CommitAirportSnapshot(airportID, 1, []*subscription.Node{{Name: "shared connection", Type: "vless", Server: "example.com", Port: 443, UUID: "00000000-0000-0000-0000-000000000000", Region: "HK"}}); err != nil {
			t.Fatal(err)
		}
	}
	pool, err := st.LoadSharedNodePool()
	if err != nil || len(pool) != 1 {
		t.Fatalf("shared pool=%+v err=%v", pool, err)
	}
	srv.nodes.(*fakeNodes).nodes = pool
	for _, userID := range []int64{admin, member} {
		for key, value := range map[string]string{"standardize_names": "true", "name_template": "{source_abbr}-{index}"} {
			if err := st.SetUserSetting(userID, key, value); err != nil {
				t.Fatal(err)
			}
		}
	}
	assertStandardization := func(userID int64, want string) {
		t.Helper()
		view := srv.personalNodeView(pool, userID)
		got := srv.standardizeNodesForEndpoint(view, nil, userID)
		if len(got) != 1 || got[0].DisplayName != want+"-01" {
			t.Fatalf("user %d standardized=%+v want=%s-01", userID, got, want)
		}
	}
	assertStandardization(admin, "AA")
	assertStandardization(member, "BB")
	if err := st.UpdateAirportForUser(member, second.ID, "同名机场", "", "CC"); err != nil {
		t.Fatal(err)
	}
	assertStandardization(admin, "AA")
	assertStandardization(member, "CC")
	for _, userID := range []int64{admin, member} {
		if _, err := st.CreateNameSlotForUser(userID, "slot-{source_abbr}-{index}", pool[0].ID, false); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		scope UserScope
		abbr  string
	}{{UserScope{UserID: admin, Role: store.RoleSuperAdmin}, "AA"}, {UserScope{UserID: member, Role: store.RoleUser}, "CC"}, {UserScope{UserID: admin, Role: store.RoleSuperAdmin, ActingUserID: member}, "CC"}} {
		uid := EffectiveUserID(tc.scope)
		view := srv.applyNameSlots(srv.personalNodeView(pool, uid), uid)
		if view[0].DisplayName != "slot-"+tc.abbr+"-01" {
			t.Fatalf("slot overlay=%q want abbreviation=%s", view[0].DisplayName, tc.abbr)
		}
		w := httptest.NewRecorder()
		srv.handleListSlots(w, scopedRequest(http.MethodGet, "/api/slots", tc.scope))
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "slot-"+tc.abbr+"-01") {
			t.Fatalf("slot list=%d %s", w.Code, w.Body.String())
		}
		w = httptest.NewRecorder()
		body, err := json.Marshal(map[string]string{"name": "preview-{source_abbr}", "node_key": pool[0].ID})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/slots/preview", strings.NewReader(string(body)))
		req = req.WithContext(ContextWithUserScope(req.Context(), tc.scope))
		srv.handlePreviewSlotName(w, req)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "preview-"+tc.abbr) {
			t.Fatalf("slot preview=%d %s", w.Code, w.Body.String())
		}
	}
	if pool[0].DisplayName != "" || pool[0].Source != "shared" {
		t.Fatalf("private naming mutated shared catalog: %+v", pool[0])
	}
}

func TestSharedNaming_AutomaticAbbreviationsUseOnlyOwnAirports(t *testing.T) {
	srv, st := newTestServer(t, nil)
	owner := seedSuperAdmin(t, st)
	other := seedQuotaUser(t, st, "automatic-abbr-member", 10, 10)
	a, err := st.CreateManualAirportForUser(other, "foreign")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateAirportForUser(other, a.ID, a.Name, "", "E"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Example", "Excellent", "shared"} {
		if _, err := st.CreateManualAirportForUser(owner, name); err != nil {
			t.Fatal(err)
		}
	}
	abbrs, err := srv.airportAbbreviationsForUser(owner)
	if err != nil {
		t.Fatal(err)
	}
	if abbrs["Example"] != "E" || abbrs["Excellent"] != "E2" || abbrs["shared"] != "SHARED" {
		t.Fatalf("unexpected private abbreviations: %+v", abbrs)
	}
	if _, exists := abbrs[a.Name]; exists {
		t.Fatal("another user's airport entered private rendering dependencies")
	}
}
