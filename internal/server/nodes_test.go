package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/taliove/proxyhub/internal/store"
	"github.com/taliove/proxyhub/internal/subscription"
)

// nodeMgmtNodes includes URL and manual contributions under the same filters.
func nodeMgmtNodes() []*subscription.Node {
	return []*subscription.Node{
		{Name: "香港优选", Type: "ss", Server: "1.1.1.1", Port: 8388,
			Cipher: "aes-256-gcm", Password: "p", Available: true, Source: "机场A"},
		{Name: "德国冷门", Type: "ss", Server: "2.2.2.2", Port: 8388,
			Cipher: "aes-256-gcm", Password: "p", Available: true, Source: "机场A"},
		{Name: "手动美国", Type: "trojan", Server: "3.3.3.3", Port: 443,
			Password: "p", TLS: true, Available: true, Source: "手动机场"},
	}
}

func TestNodeBlockAPI_HidesNodeFromSubscription(t *testing.T) {
	srv, st := newTestServer(t, nodeMgmtNodes())
	h := srv.Handler()
	cookie := authCookie(t, h)
	ep, _ := st.CreateEndpoint("dev")

	// 屏蔽香港节点（NodeKey = 1.1.1.1:8388）
	body, _ := json.Marshal(map[string]string{"node_key": "1.1.1.1:8388"})
	req := httptest.NewRequest("POST", "/api/nodes/block", bytes.NewReader(body))
	req.AddCookie(cookie)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("block status = %d, want 200 (body: %s)", w.Code, w.Body.String())
	}

	// 订阅不应含香港优选，但德国冷门与手动机场节点仍在
	out := fetchSub(t, h, ep)
	if strings.Contains(out, "香港优选") {
		t.Error("blocked node 香港优选 leaked into /sub")
	}
	if !strings.Contains(out, "德国冷门") || !strings.Contains(out, "手动美国") {
		t.Error("non-blocked nodes missing from /sub")
	}

	// 取消屏蔽后恢复
	req = httptest.NewRequest("POST", "/api/nodes/unblock", bytes.NewReader(body))
	req.AddCookie(cookie)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("unblock status = %d, want 200", w.Code)
	}
	out = fetchSub(t, h, ep)
	if !strings.Contains(out, "香港优选") {
		t.Error("unblocked node 香港优选 not restored in /sub")
	}
}

func TestSubscription_WhitelistKeepsOnlyMatching(t *testing.T) {
	srv, st := newTestServer(t, nodeMgmtNodes())
	h := srv.Handler()
	st.SaveSystemSettings(map[string]string{"filter_whitelist": "香港"})
	ep, _ := st.CreateEndpoint("dev")

	out := fetchSub(t, h, ep)
	if !strings.Contains(out, "香港优选") {
		t.Error("whitelisted 香港优选 missing")
	}
	if strings.Contains(out, "德国冷门") {
		t.Error("non-whitelisted 德国冷门 should be filtered out")
	}
	// Manual contributions obey the same whitelist as URL contributions.
	if strings.Contains(out, "手动美国") {
		t.Error("manual airport node bypassed whitelist")
	}
}

func TestSubscription_WhitelistThenBlacklistThenBlock(t *testing.T) {
	// 组合：白名单留"优选/冷门"两地区节点，黑名单排"冷门"，屏蔽排香港 → 只剩匹配白名单的手动机场节点
	nodes := []*subscription.Node{
		{Name: "香港优选", Type: "ss", Server: "1.1.1.1", Port: 8388, Cipher: "aes-256-gcm", Password: "p", Available: true, Source: "机场A"},
		{Name: "日本冷门", Type: "ss", Server: "2.2.2.2", Port: 8388, Cipher: "aes-256-gcm", Password: "p", Available: true, Source: "机场A"},
		{Name: "手动优选", Type: "trojan", Server: "3.3.3.3", Port: 443, Password: "p", TLS: true, Available: true, Source: "手动机场"},
	}
	srv, st := newTestServer(t, nodes)
	h := srv.Handler()
	st.SaveSystemSettings(map[string]string{
		"filter_whitelist": "优选,冷门", // 两个机场节点都命中白名单
		"filter_keywords":  "冷门",    // 黑名单排掉日本冷门
	})
	st.BlockNode("1.1.1.1:8388") // 屏蔽香港优选
	ep, _ := st.CreateEndpoint("dev")

	out := fetchSub(t, h, ep)
	if strings.Contains(out, "香港优选") {
		t.Error("香港优选 should be removed by block")
	}
	if strings.Contains(out, "日本冷门") {
		t.Error("日本冷门 should be removed by blacklist")
	}
	if !strings.Contains(out, "手动优选") {
		t.Error("matching manual airport node missing")
	}
}

func fetchSub(t *testing.T, h http.Handler, ep *store.Endpoint) string {
	t.Helper()
	req := httptest.NewRequest("GET", "/sub/"+ep.Path+"?token="+ep.Token+"&format=clash", nil)
	req.RemoteAddr = "1.2.3.4:5678"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("/sub status = %d, want 200 (body: %s)", w.Code, w.Body.String())
	}
	return w.Body.String()
}

// TestPreviewMatchesSubscription 验证后台预览与 /sub 走同一条过滤链（所见即所得，ADR 0005）：
// 屏蔽+白名单同时生效下，预览的节点清单应与 /sub 实际渲染的节点一致。
func TestPreviewMatchesSubscription(t *testing.T) {
	srv, st := newTestServer(t, nodeMgmtNodes())
	h := srv.Handler()
	cookie := authCookie(t, h)
	st.SaveSystemSettings(map[string]string{"filter_whitelist": "香港"}) // 只留香港优选
	st.BlockNode("9.9.9.9:1")                                          // 无关屏蔽，不影响
	ep, _ := st.CreateEndpoint("dev")

	// /sub 输出
	sub := fetchSub(t, h, ep)

	// 预览输出
	req := httptest.NewRequest("GET", "/api/endpoints/"+strconv.FormatInt(ep.ID, 10)+"/preview?format=clash", nil)
	req.AddCookie(cookie)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("preview status = %d, want 200 (body: %s)", w.Code, w.Body.String())
	}
	var resp struct {
		Nodes []struct {
			Name string `json:"name"`
		} `json:"nodes"`
	}
	json.Unmarshal(w.Body.Bytes(), &resp)

	// 预览列出的每个节点名都应出现在 /sub 渲染结果里；被白名单剔除的德国冷门两边都不该有
	for _, n := range resp.Nodes {
		if !strings.Contains(sub, n.Name) {
			t.Errorf("preview lists %q but /sub does not contain it (chains diverged)", n.Name)
		}
	}
	if strings.Contains(sub, "德国冷门") {
		t.Error("德国冷门 filtered by whitelist should be absent from /sub")
	}
	// 预览里也不该有德国冷门
	for _, n := range resp.Nodes {
		if n.Name == "德国冷门" {
			t.Error("德国冷门 filtered by whitelist should be absent from preview")
		}
	}
}
