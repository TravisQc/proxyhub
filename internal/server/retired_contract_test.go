package server

import (
	"net/http"
	"testing"
)

func TestRetiredContract_APIsStayAbsent(t *testing.T) {
	srv, st := newTestServer(t, nil)
	admin := seedSuperAdmin(t, st)
	cookie := adminSession(t, srv, admin)
	for _, path := range []string{"/api/self-nodes", "/api/self-nodes/import", "/api/self-nodes/suggest", "/api/self-nodes/1", "/api/user/xray", "/api/user/xray/start", "/api/admin/users/1/xray", "/api/admin/users/1/xray/restart"} {
		for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete} {
			w := serveAdminHTTP(t, srv, cookie, method, path, map[string]any{})
			if w.Code != http.StatusNotFound {
				t.Errorf("retired %s %s=%d %s", method, path, w.Code, w.Body.String())
			}
		}
	}
}

func TestRetiredContract_ActiveLegacyXrayInputRejected(t *testing.T) {
	srv, st := newTestServer(t, nil)
	admin := seedSuperAdmin(t, st)
	cookie := adminSession(t, srv, admin)
	for _, field := range []string{"xray_port_start", "xray_port_end", "start_xray"} {
		body := map[string]any{"username": "legacy-user", "password": "validPass123", "max_airports": 2, "max_endpoints": 2}
		if field == "start_xray" {
			body[field] = true
		} else {
			body[field] = 12000
		}
		w := serveAdminHTTP(t, srv, cookie, "POST", "/api/admin/users", body)
		if w.Code != http.StatusBadRequest {
			t.Errorf("legacy field %s=%d %s", field, w.Code, w.Body.String())
		}
	}
}
