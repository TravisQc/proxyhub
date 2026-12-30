package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// Tests for /api/setup caller policy: direct loopback is no longer required by
// default so operators can create the initial admin account directly on the web
// page (including behind reverse proxies). An explicit server.setup_token still
// enforces X-Setup-Token verification when configured.

// TestSetup_RemoteCallerAllowedByDefault: without setup_token configured, a
// remote web caller can complete first-run setup directly.
func TestSetup_RemoteCallerAllowedByDefault(t *testing.T) {
	srv, st := newTestServer(t, nil)
	h := srv.Handler()

	body, _ := json.Marshal(map[string]any{"username": "owner", "password": "a-very-strong-pass"})
	req := httptest.NewRequest("POST", "/api/setup", bytes.NewReader(body))
	req.RemoteAddr = "203.0.113.9:5000"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("remote setup: status = %d, want 200 (body: %s)", w.Code, w.Body.String())
	}
	if init, err := st.IsSystemInitialized(); err != nil || !init {
		t.Fatalf("IsSystemInitialized = %v, %v; want true, nil", init, err)
	}
	if _, err := st.GetUserByUsername("owner"); err != nil {
		t.Fatalf("GetUserByUsername(owner): %v", err)
	}
}

// TestSetup_ForwardedProxyAllowedByDefault: reverse-proxied callers (with
// X-Forwarded-For / X-Real-IP headers) can complete first-run setup directly
// when setup_token is not configured.
func TestSetup_ForwardedProxyAllowedByDefault(t *testing.T) {
	for _, tc := range []struct {
		name string
		xff  string
	}{
		{"remote forwarded", "203.0.113.9"},
		{"loopback forwarded", "127.0.0.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := newTestServer(t, nil)
			h := srv.Handler()

			body, _ := json.Marshal(map[string]any{"username": "owner", "password": "a-very-strong-pass"})
			req := httptest.NewRequest("POST", "/api/setup", bytes.NewReader(body))
			req.RemoteAddr = "127.0.0.1:5000"
			req.Header.Set("X-Forwarded-For", tc.xff)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("proxied setup (%s): status = %d, want 200 (body: %s)", tc.name, w.Code, w.Body.String())
			}
		})
	}
}

// TestSetup_RemoteCallerWithToken: when server.setup_token is explicitly set,
// remote callers must present the matching X-Setup-Token header.
func TestSetup_RemoteCallerWithToken(t *testing.T) {
	srv, _ := newTestServer(t, nil)
	srv.cfg.Server.SetupToken = "bootstrap-token-123"
	h := srv.Handler()

	newReq := func(withToken bool) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{"username": "owner", "password": "a-very-strong-pass"})
		req := httptest.NewRequest("POST", "/api/setup", bytes.NewReader(body))
		req.RemoteAddr = "203.0.113.9:5000"
		if withToken {
			req.Header.Set("X-Setup-Token", "bootstrap-token-123")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	if w := newReq(false); w.Code != http.StatusForbidden {
		t.Fatalf("remote setup without token: status = %d, want 403", w.Code)
	}
	if w := newReq(true); w.Code != http.StatusOK {
		t.Fatalf("remote setup with token: status = %d, want 200 (body: %s)", w.Code, w.Body.String())
	}
}

// TestSetup_WrongTokenRejected: a near-miss token must not pass the
// constant-time compare when server.setup_token is configured.
func TestSetup_WrongTokenRejected(t *testing.T) {
	srv, _ := newTestServer(t, nil)
	srv.cfg.Server.SetupToken = "bootstrap-token-123"
	h := srv.Handler()

	body, _ := json.Marshal(map[string]any{"username": "owner", "password": "a-very-strong-pass"})
	req := httptest.NewRequest("POST", "/api/setup", bytes.NewReader(body))
	req.RemoteAddr = "203.0.113.9:5000"
	req.Header.Set("X-Setup-Token", "bootstrap-token-124")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("remote setup with wrong token: status = %d, want 403", w.Code)
	}
}

// TestSetup_ForwardedLoopbackRejectedWhenTokenSet: when server.setup_token is
// configured, proxy-forwarded loopback headers must not bypass it, while a
// genuine direct loopback connection still succeeds without the header.
func TestSetup_ForwardedLoopbackRejectedWhenTokenSet(t *testing.T) {
	for _, tc := range []struct {
		name     string
		header   string
		wantCode int
	}{
		{"X-Forwarded-For loopback rejected", "X-Forwarded-For", http.StatusForbidden},
		{"X-Real-IP loopback rejected", "X-Real-IP", http.StatusForbidden},
		{"direct loopback allowed", "", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := newTestServer(t, nil)
			srv.cfg.Server.SetupToken = "bootstrap-token-123"
			h := srv.Handler()

			body, _ := json.Marshal(map[string]any{"username": "owner", "password": "a-very-strong-pass"})
			req := httptest.NewRequest("POST", "/api/setup", bytes.NewReader(body))
			req.RemoteAddr = "127.0.0.1:5000"
			if tc.header != "" {
				req.Header.Set(tc.header, "127.0.0.1")
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != tc.wantCode {
				t.Fatalf("%s: status = %d, want %d (body: %s)", tc.name, w.Code, tc.wantCode, w.Body.String())
			}
		})
	}
}

// TestSetup_InputValidationHardening: rejects oversized passwords (>72 bytes),
// whitespace-only or oversized (>64 chars) usernames with 400 before touching
// the store, and trims surrounding whitespace from valid usernames.
func TestSetup_InputValidationHardening(t *testing.T) {
	for _, tc := range []struct {
		name     string
		username string
		password string
	}{
		{"password over 72 bytes", "owner", strings.Repeat("a", 73)},
		{"whitespace username", "   ", "a-very-strong-pass"},
		{"username over 64 chars", strings.Repeat("u", 65), "a-very-strong-pass"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, st := newTestServer(t, nil)
			h := srv.Handler()

			body, _ := json.Marshal(map[string]any{"username": tc.username, "password": tc.password})
			req := httptest.NewRequest("POST", "/api/setup", bytes.NewReader(body))
			req.RemoteAddr = "203.0.113.9:5000"
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("%s: status = %d, want 400 (body: %s)", tc.name, w.Code, w.Body.String())
			}
			if init, err := st.IsSystemInitialized(); err != nil || init {
				t.Fatalf("%s: IsSystemInitialized = %v, %v; want false, nil", tc.name, init, err)
			}
		})
	}

	t.Run("trimmed username persisted consistently", func(t *testing.T) {
		srv, st := newTestServer(t, nil)
		h := srv.Handler()

		body, _ := json.Marshal(map[string]any{"username": "  owner  ", "password": "a-very-strong-pass"})
		req := httptest.NewRequest("POST", "/api/setup", bytes.NewReader(body))
		req.RemoteAddr = "203.0.113.9:5000"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("trimmed setup: status = %d, want 200 (body: %s)", w.Code, w.Body.String())
		}
		if _, err := st.GetUserByUsername("owner"); err != nil {
			t.Fatalf("GetUserByUsername(owner): %v", err)
		}
		if got, err := st.GetSetting("admin_user"); err != nil || got != "owner" {
			t.Fatalf("admin_user setting = %q, %v; want %q, nil", got, err, "owner")
		}
	})
}

// TestSetup_TokenInQueryRejected: the setup token is only accepted via the
// X-Setup-Token header - query-string credentials land in proxy access logs
// and Referer headers.
func TestSetup_TokenInQueryRejected(t *testing.T) {
	srv, _ := newTestServer(t, nil)
	srv.cfg.Server.SetupToken = "bootstrap-token-123"
	h := srv.Handler()

	body, _ := json.Marshal(map[string]any{"username": "owner", "password": "a-very-strong-pass"})
	req := httptest.NewRequest("POST", "/api/setup?setup_token=bootstrap-token-123", bytes.NewReader(body))
	req.RemoteAddr = "203.0.113.9:5000"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("remote setup with query token: status = %d, want 403", w.Code)
	}
}

// TestSetup_ConcurrentCallsOnlyInitializeOnce: concurrent setup requests must
// race safely so only one super admin account is created.
func TestSetup_ConcurrentCallsOnlyInitializeOnce(t *testing.T) {
	srv, st := newTestServer(t, nil)
	h := srv.Handler()

	users := []string{"owner1", "owner2"}
	codes := make([]int, len(users))
	var wg sync.WaitGroup
	for i, u := range users {
		wg.Add(1)
		go func(idx int, username string) {
			defer wg.Done()
			body, _ := json.Marshal(map[string]any{"username": username, "password": "a-very-strong-pass"})
			req := httptest.NewRequest("POST", "/api/setup", bytes.NewReader(body))
			req.RemoteAddr = "203.0.113.9:5000"
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			codes[idx] = w.Code
		}(i, u)
	}
	wg.Wait()

	okCount, badCount := 0, 0
	for _, c := range codes {
		switch c {
		case http.StatusOK:
			okCount++
		case http.StatusBadRequest:
			badCount++
		default:
			t.Fatalf("unexpected status code %d in concurrent setup (codes=%v)", c, codes)
		}
	}
	if okCount != 1 || badCount != 1 {
		t.Fatalf("concurrent setup codes = %v, want one 200 and one 400", codes)
	}
	list, err := st.ListUsers()
	if err != nil {
		t.Fatalf("ListUsers: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("user count = %d, want 1", len(list))
	}
}
