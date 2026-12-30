package server

// /api/status 版本自报测试:SetVersion 注入后,status 响应携带 version 与
// build_time;未注入时 version 为空串(向后兼容:initialized 字段语义不变)。
import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHandleStatusReportsVersion(t *testing.T) {
	srv, _ := newTestServer(t, nil)
	srv.SetVersion("1.2.3", "2026-07-28_00:00:00")

	req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status code = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	var body struct {
		Initialized bool   `json:"initialized"`
		Version     string `json:"version"`
		BuildTime   string `json:"build_time"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("decode status body: %v", err)
	}
	if body.Version != "1.2.3" {
		t.Errorf("version = %q, want %q", body.Version, "1.2.3")
	}
	if body.BuildTime != "2026-07-28_00:00:00" {
		t.Errorf("build_time = %q, want %q", body.BuildTime, "2026-07-28_00:00:00")
	}
}

func TestHandleStatusWithoutVersionInjection(t *testing.T) {
	srv, _ := newTestServer(t, nil)

	req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status code = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	var body struct {
		Initialized *bool  `json:"initialized"`
		Version     string `json:"version"`
		BuildTime   string `json:"build_time"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("decode status body: %v", err)
	}
	if body.Initialized == nil {
		t.Error("missing initialized field (backward compatibility)")
	}
	if body.Version != "" {
		t.Errorf("version = %q, want empty when not injected", body.Version)
	}
	if body.BuildTime != "" {
		t.Errorf("build_time = %q, want empty when not injected", body.BuildTime)
	}
}

func TestStatusFirstRunAccess(t *testing.T) {
	srv, _ := newTestServer(t, nil)
	h := srv.Handler()
	for _, tc := range []struct {
		peer, forwarded string
	}{
		{"127.0.0.1:1234", ""},
		{"203.0.113.1:1234", ""},
		{"127.0.0.1:1234", "203.0.113.1"},
	} {
		r := httptest.NewRequest(http.MethodGet, "/api/status", nil)
		r.RemoteAddr = tc.peer
		if tc.forwarded != "" {
			r.Header.Set("X-Forwarded-For", tc.forwarded)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var body map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("peer=%s forwarded=%q: invalid status %s", tc.peer, tc.forwarded, w.Body.String())
		}
		if body["initialized"] != false {
			t.Fatalf("peer=%s forwarded=%q: initialized = %v, want false", tc.peer, tc.forwarded, body["initialized"])
		}
		if _, exists := body["setup_local"]; exists {
			t.Fatalf("peer=%s forwarded=%q: unexpected setup_local field in %s", tc.peer, tc.forwarded, w.Body.String())
		}
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Error("setup status must not be cached across clients or initialization")
		}
	}
}
