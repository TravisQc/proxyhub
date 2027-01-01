package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/taliove/proxyhub/internal/store"
)

func delegatedResourceEvents(t *testing.T, st *store.Store) []*store.AuditEvent {
	t.Helper()
	events, _, err := st.ListAuditEvents(store.AuditFilter{EventTypes: []string{delegatedResourceAccessEvent}}, 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func TestDelegatedResourceAudit_RecordsReadWriteAttemptsWithoutPrivateData(t *testing.T) {
	srv, st := newTestServer(t, nil)
	admin := seedSuperAdmin(t, st)
	member := seedQuotaUser(t, st, "audit-member", 5, 5)
	airport, err := st.CreateManualAirportForUser(member, "private-source")
	if err != nil {
		t.Fatal(err)
	}
	endpoint, err := st.CreateEndpointForUser(member, "private-endpoint")
	if err != nil {
		t.Fatal(err)
	}
	cookie := adminSession(t, srv, admin)
	if w := serveAdminHTTP(t, srv, cookie, http.MethodPost, "/api/admin/switch-user", map[string]any{"user_id": member}); w.Code != http.StatusOK {
		t.Fatalf("switch: status=%d body=%s", w.Code, w.Body.String())
	}

	cases := []struct {
		method   string
		path     string
		pattern  string
		body     string
		resource int64
		status   int
	}{
		{http.MethodGet, "/api/airports", "GET /api/airports", "", 0, http.StatusOK},
		{http.MethodGet, fmt.Sprintf("/api/airports/%d/test/runs", airport.ID), "GET /api/airports/{id}/test/runs", "", airport.ID, http.StatusOK},
		{http.MethodPost, fmt.Sprintf("/api/airports/%d/toggle", airport.ID), "POST /api/airports/{id}/toggle", "", airport.ID, http.StatusOK},
		{http.MethodGet, "/api/endpoints", "GET /api/endpoints", "", 0, http.StatusOK},
		{http.MethodGet, fmt.Sprintf("/api/endpoints/%d/stats", endpoint.ID), "GET /api/endpoints/{id}/stats", "", endpoint.ID, http.StatusOK},
		{http.MethodPut, fmt.Sprintf("/api/endpoints/%d/public-name", endpoint.ID), "PUT /api/endpoints/{id}/public-name", `{"public_name":"private-alias","token":"private-body-token","url":"https://example.com/private-body"}`, endpoint.ID, http.StatusOK},
		{http.MethodPut, "/api/endpoints/private-id/public-name", "PUT /api/endpoints/{id}/public-name", `{"public_name":"private-alias"}`, 0, http.StatusBadRequest},
	}
	for i, tc := range cases {
		req := httptest.NewRequest(tc.method, tc.path+"?token=private-query-token&url=https%3A%2F%2Fexample.com%2Fprivate-query", strings.NewReader(tc.body))
		req.AddCookie(cookie)
		req.Header.Set("User-Agent", "private-user-agent")
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		if w.Code != tc.status {
			t.Fatalf("%s %s: status=%d body=%s", tc.method, tc.path, w.Code, w.Body.String())
		}
		events := delegatedResourceEvents(t, st)
		if len(events) != i+1 {
			t.Fatalf("%s %s: events=%d want=%d", tc.method, tc.path, len(events), i+1)
		}
		event := events[0]
		var detail map[string]any
		if err := json.Unmarshal([]byte(event.Detail), &detail); err != nil {
			t.Fatalf("decode detail: %v", err)
		}
		wantFields := 4
		if tc.resource > 0 {
			wantFields++
		}
		if len(detail) != wantFields || detail["actor_user_id"] != float64(admin) || detail["effective_user_id"] != float64(member) || detail["method"] != tc.method || detail["attempted_route_pattern"] != tc.pattern {
			t.Fatalf("unexpected detail: %s", event.Detail)
		}
		resource, present := detail["resource_id"]
		if present != (tc.resource > 0) || (present && resource != float64(tc.resource)) {
			t.Fatalf("resource attribution: %s", event.Detail)
		}
		if event.Username != strconv.FormatInt(admin, 10) || event.UserAgent != "" {
			t.Fatalf("event contains nonnumeric actor or user agent: %+v", event)
		}
		for _, private := range []string{"private-", "example.com", "?", "token", "public_name"} {
			if strings.Contains(event.Detail, private) {
				t.Fatalf("private request data entered detail: %s", event.Detail)
			}
		}
	}
}

func TestDelegatedResourceAudit_ExcludesNormalAndSelfAccess(t *testing.T) {
	srv, st := newTestServer(t, nil)
	admin := seedSuperAdmin(t, st)
	member := seedQuotaUser(t, st, "audit-member", 5, 5)
	for _, cookie := range []*http.Cookie{adminSession(t, srv, admin), memberSession(t, srv, member)} {
		for _, path := range []string{"/api/airports", "/api/endpoints"} {
			if w := serveAdminHTTP(t, srv, cookie, http.MethodGet, path, nil); w.Code != http.StatusOK {
				t.Fatalf("GET %s: status=%d body=%s", path, w.Code, w.Body.String())
			}
		}
	}
	if events := delegatedResourceEvents(t, st); len(events) != 0 {
		t.Fatalf("normal/self access generated delegated audit: %+v", events)
	}
}

func TestDelegatedResourceAudit_RunsAfterAuthenticationGates(t *testing.T) {
	srv, st := newTestServer(t, nil)
	member := seedQuotaUser(t, st, "audit-member", 5, 5)
	for _, mustChangePassword := range []bool{false, true} {
		admin, err := st.CreateUser(fmt.Sprintf("audit-gated-%t", mustChangePassword), "x", store.RoleSuperAdmin, mustChangePassword)
		if err != nil {
			t.Fatal(err)
		}
		token, err := srv.sessions.CreateWithPayload(SessionPayload{UserID: admin.ID, Role: store.RoleSuperAdmin, ActingUserID: member, MustChangePassword: mustChangePassword})
		if err != nil {
			t.Fatal(err)
		}
		cookie := &http.Cookie{Name: "session", Value: token}
		if w := serveAdminHTTP(t, srv, cookie, http.MethodGet, "/api/airports", nil); w.Code != http.StatusForbidden {
			t.Fatalf("gated delegated request: status=%d body=%s", w.Code, w.Body.String())
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/api/endpoints", nil)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous request: status=%d body=%s", w.Code, w.Body.String())
	}
	if events := delegatedResourceEvents(t, st); len(events) != 0 {
		t.Fatalf("authentication gate rejection became delegated resource attempt: %+v", events)
	}
}

func TestDelegatedResourceAudit_PreservesWriterAndAuditsBeforeHandler(t *testing.T) {
	srv, st := newTestServer(t, nil)
	req := httptest.NewRequest(http.MethodGet, "/api/airports/42/test/runs", nil)
	req.Pattern = "GET /api/airports/{id}/test/runs"
	req.SetPathValue("id", "42")
	req = req.WithContext(ContextWithUserScope(req.Context(), UserScope{UserID: 7, Role: store.RoleSuperAdmin, ActingUserID: 8}))
	writer := httptest.NewRecorder()
	called := false
	srv.auditDelegatedResourceAccess(func(w http.ResponseWriter, r *http.Request) {
		called = true
		if w != writer {
			t.Fatal("audit wrapped the original response writer")
		}
		if events := delegatedResourceEvents(t, st); len(events) != 1 {
			t.Fatalf("attempt must be recorded before handler execution: events=%d", len(events))
		}
		w.WriteHeader(http.StatusForbidden)
	})(writer, req)
	if !called || writer.Code != http.StatusForbidden {
		t.Fatalf("handler response changed: called=%v status=%d", called, writer.Code)
	}
}

func TestDelegatedResourceAudit_RequiresAuthenticatedDelegationAndRegisteredResource(t *testing.T) {
	srv, st := newTestServer(t, nil)
	delegated := UserScope{UserID: 7, Role: store.RoleSuperAdmin, ActingUserID: 8}
	cases := []struct {
		name    string
		scope   *UserScope
		pattern string
	}{
		{"no scope", nil, "GET /api/airports"},
		{"synthetic actor", &UserScope{Role: store.RoleSuperAdmin, ActingUserID: 8}, "GET /api/airports"},
		{"ordinary user", &UserScope{UserID: 7, Role: store.RoleUser, ActingUserID: 8}, "GET /api/endpoints"},
		{"self view", &UserScope{UserID: 7, Role: store.RoleSuperAdmin, ActingUserID: 7}, "GET /api/endpoints"},
		{"unregistered route", &delegated, ""},
		{"unrelated route", &delegated, "GET /api/nodes"},
		{"similar prefix", &delegated, "GET /api/airports-extra"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/airports?token=private-query-token", nil)
			req.Pattern = tc.pattern
			if tc.scope != nil {
				req = req.WithContext(ContextWithUserScope(req.Context(), *tc.scope))
			}
			srv.auditDelegatedResourceAccess(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })(httptest.NewRecorder(), req)
			if events := delegatedResourceEvents(t, st); len(events) != 0 {
				t.Fatalf("unexpected delegated resource event: %+v", events)
			}
		})
	}
}

func TestDelegatedResourceAudit_ViewAttributionContainsOnlyNumericIDs(t *testing.T) {
	var detail map[string]any
	if err := json.Unmarshal([]byte(delegatedViewAuditDetail(7, 8)), &detail); err != nil {
		t.Fatal(err)
	}
	if len(detail) != 2 || detail["actor_user_id"] != float64(7) || detail["effective_user_id"] != float64(8) {
		t.Fatalf("unexpected view attribution: %+v", detail)
	}
}
