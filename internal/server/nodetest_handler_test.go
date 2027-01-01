package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHandleTestNode_MissingTarget(t *testing.T) {
	srv, _ := newTestServer(t, nil)
	body, _ := json.Marshal(map[string]any{"mode": "quick"}) // 既无 id 也无 key
	req := httptest.NewRequest(http.MethodPost, "/api/nodes/test", bytes.NewReader(body))
	w := httptest.NewRecorder()
	srv.handleTestNode(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", w.Code)
	}
}

// 给了目标但解析不到:语义是"资源不存在",返回 404(与未给目标的 400 区分)。
func TestHandleTestNode_UnresolvableTarget(t *testing.T) {
	srv, _ := newTestServer(t, nil)
	cases := map[string]struct {
		payload map[string]any
		status  int
	}{
		"node_key 不存在":                        {map[string]any{"node_key": "example.com:443", "mode": "quick"}, http.StatusNotFound},
		"retired target has no node identity": {map[string]any{"self_node_id": 99999, "mode": "quick"}, http.StatusBadRequest},
	}
	for name, tc := range cases {
		body, _ := json.Marshal(tc.payload)
		req := httptest.NewRequest(http.MethodPost, "/api/nodes/test", bytes.NewReader(body))
		w := httptest.NewRecorder()
		srv.handleTestNode(w, req)
		if w.Code != tc.status {
			t.Errorf("%s: status = %d, want %d", name, w.Code, tc.status)
		}
	}
}

// TestHandleTestNode_BandwidthRoutesToStream 即时测试 bandwidth 档走流式实现(issue #143):
// 死节点 TCP 快筛 fail-fast,错误文本为流式实现的固定串(legacy 路径带 dial 详情,已删除)。
