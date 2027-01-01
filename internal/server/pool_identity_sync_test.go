package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/taliove/proxyhub/internal/detection"
	"github.com/taliove/proxyhub/internal/subscription"
)

type nodeViewFull struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	Region      string `json:"region"`
	Server      string `json:"server"`
	Port        int    `json:"port"`
}

// listNodeViews 拉取 /nodes 全量并按 server:port 建索引,便于断言单节点的 name/region。
func listNodeViews(t *testing.T, h http.Handler, cookie *http.Cookie) map[string]nodeViewFull {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/nodes?page_size=100", nil)
	req.AddCookie(cookie)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("list nodes status = %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Nodes []nodeViewFull `json:"nodes"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	out := make(map[string]nodeViewFull, len(resp.Nodes))
	for _, n := range resp.Nodes {
		out[n.Server+":"+strconv.Itoa(n.Port)] = n
	}
	return out
}

// Shared exam region changes are visible immediately in fresh node views.
// The test reads a new view after immutable catalog replacement,
// without waiting for the next airport refresh.
func TestExamWriteback_Airport_PoolRegionSyncsImmediately(t *testing.T) {
	poolNode := &subscription.Node{
		Name:   "HK-01",
		Server: "hk.example.com",
		Port:   443,
		Type:   "vmess",
		UUID:   "00000000-0000-0000-0000-000000000000",
		Region: "Unknown",
		Source: "TestAirport",
	}
	srv, _ := newTestServer(t, []*subscription.Node{poolNode})
	h := srv.Handler()
	cookie := authCookie(t, h)

	report := detection.ExamReport{
		Egress: &detection.EgressMetrics{
			IPv4: &detection.EgressIPv4{CountryCode: "US"},
		},
	}
	srv.onExamComplete(0, "hk.example.com:443", report, 0)

	got := listNodeViews(t, h, cookie)["hk.example.com:443"]
	if got.Region != "US" {
		t.Errorf("airport pool region = %q, want US", got.Region)
	}
}
