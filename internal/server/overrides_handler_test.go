package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestNodeOverride_SetAndClear 验证覆盖层设置与清除(ADR 0047:仅 region;
// display_name 已移交名称槽位,拒收)
func TestNodeOverride_SetAndClear(t *testing.T) {
	srv, st := newTestServer(t, nil)

	// display_name 非空 → 400(命名走 /api/slots)
	badBody, _ := json.Marshal(map[string]any{
		"node_key":     "1.1.1.1:8388",
		"display_name": "自定义名",
	})
	badReq := httptest.NewRequest(http.MethodPut, "/api/nodes/override", bytes.NewReader(badBody))
	badW := httptest.NewRecorder()
	srv.handleSetNodeOverride(badW, badReq)
	if badW.Code != http.StatusBadRequest {
		t.Fatalf("display_name should be rejected, status = %d", badW.Code)
	}

	// 设置覆盖(仅 region)
	body, _ := json.Marshal(map[string]any{
		"node_key": "1.1.1.1:8388",
		"region":   "HK",
	})
	req := httptest.NewRequest(http.MethodPut, "/api/nodes/override", bytes.NewReader(body))
	w := httptest.NewRecorder()
	srv.handleSetNodeOverride(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("set override status = %d, body = %s", w.Code, w.Body.String())
	}

	// 验证已写入
	overrides, err := st.ListNodeOverrides()
	if err != nil {
		t.Fatalf("ListNodeOverrides error = %v", err)
	}
	o, ok := overrides["1.1.1.1:8388"]
	if !ok {
		t.Fatal("override not found after set")
	}
	if o.Region != "HK" {
		t.Errorf("override = %+v, want region HK", o)
	}

	// 清除覆盖
	clearBody, _ := json.Marshal(map[string]any{"node_key": "1.1.1.1:8388"})
	clearReq := httptest.NewRequest(http.MethodDelete, "/api/nodes/override", bytes.NewReader(clearBody))
	clearW := httptest.NewRecorder()
	srv.handleClearNodeOverride(clearW, clearReq)
	if clearW.Code != http.StatusOK {
		t.Fatalf("clear override status = %d", clearW.Code)
	}

	// 验证已删除
	overrides, _ = st.ListNodeOverrides()
	if _, ok := overrides["1.1.1.1:8388"]; ok {
		t.Error("override should be removed after clear")
	}
}

// TestNodeOverride_RegionSetPreservesDisplayName region 覆盖不得清掉
// display_name 残留(迁移落选冲突行靠它露出,ADR 0047)
func TestNodeOverride_RegionSetPreservesDisplayName(t *testing.T) {
	srv, st := newTestServer(t, nil)

	// 构造一行带 display_name 残留的覆盖(模拟迁移落选冲突行)
	if err := st.SetNodeOverrideForUser(0, "2.2.2.2:443", "遗留名", ""); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{"node_key": "2.2.2.2:443", "region": "JP"})
	req := httptest.NewRequest(http.MethodPut, "/api/nodes/override", bytes.NewReader(body))
	w := httptest.NewRecorder()
	srv.handleSetNodeOverride(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	overrides, _ := st.ListNodeOverrides()
	o := overrides["2.2.2.2:443"]
	if o.DisplayName != "遗留名" || o.Region != "JP" {
		t.Errorf("override = %+v, want display_name preserved + region JP", o)
	}
}

// TestNodeOverride_MissingKey 验证缺失 node_key 返回 400
func TestNodeOverride_MissingKey(t *testing.T) {
	srv, _ := newTestServer(t, nil)
	body, _ := json.Marshal(map[string]any{"display_name": "x"})
	req := httptest.NewRequest(http.MethodPut, "/api/nodes/override", bytes.NewReader(body))
	w := httptest.NewRecorder()
	srv.handleSetNodeOverride(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", w.Code)
	}
}
