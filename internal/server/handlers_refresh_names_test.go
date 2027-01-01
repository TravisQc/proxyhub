package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/taliove/proxyhub/internal/subscription"
)

func TestHandleRefreshNames_AirportNodes(t *testing.T) {
	// Mock node pool with test nodes
	nodes := []*subscription.Node{
		{
			Name:   "HK-01",
			Server: "hk1.example.com",
			Port:   443,
			Type:   "vmess",
			UUID:   "00000000-0000-0000-0000-000000000000",
			Source: "TestAirport",
			Region: "HK",
		},
		{
			Name:   "SG-01",
			Server: "sg1.example.com",
			Port:   443,
			Type:   "vmess",
			UUID:   "00000000-0000-0000-0000-000000000000",
			Source: "TestAirport",
			Region: "SG",
		},
	}

	srv, st := newTestServer(t, nodes)
	if err := st.SaveSystemSettings(map[string]string{"standardize_names": "true"}); err != nil {
		t.Fatal(err)
	}

	// Request refresh for all nodes
	body := bytes.NewReader([]byte(`{}`))
	req := httptest.NewRequest(http.MethodPost, "/api/nodes/refresh-names", body)
	rec := httptest.NewRecorder()

	srv.handleRefreshNames(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Updated int        `json:"updated"`
		Total   int        `json:"total"`
		Nodes   []nodeView `json:"nodes"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	if resp.Total != 2 {
		t.Errorf("expected total=2, got %d", resp.Total)
	}
	if resp.Updated != 2 {
		t.Errorf("expected updated=2, got %d", resp.Updated)
	}

	// The returned private view contains names while catalog objects stay unchanged.
	for _, n := range resp.Nodes {
		if n.DisplayName == "" {
			t.Errorf("node %s should have DisplayName set", n.NodeKey)
		}
	}
	for _, n := range srv.nodes.Nodes() {
		if n.DisplayName != "" {
			t.Errorf("shared object changed: %+v", n)
		}
	}
}

func TestHandleRefreshNames_SelectedNodes(t *testing.T) {
	nodes := []*subscription.Node{
		{
			Name:   "HK-01",
			Server: "hk1.example.com",
			Port:   443,
			Type:   "vmess",
			UUID:   "00000000-0000-0000-0000-000000000000",
			Source: "TestAirport",
			Region: "HK",
		},
		{
			Name:   "SG-01",
			Server: "sg1.example.com",
			Port:   443,
			Type:   "vmess",
			UUID:   "00000000-0000-0000-0000-000000000000",
			Source: "TestAirport",
			Region: "SG",
		},
	}

	srv, st := newTestServer(t, nodes)
	if err := st.SaveSystemSettings(map[string]string{"standardize_names": "true"}); err != nil {
		t.Fatal(err)
	}

	// Request refresh for only one node
	body := bytes.NewReader([]byte(`{"node_keys":["hk1.example.com:443"]}`))
	req := httptest.NewRequest(http.MethodPost, "/api/nodes/refresh-names", body)
	rec := httptest.NewRecorder()

	srv.handleRefreshNames(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Updated int `json:"updated"`
		Total   int `json:"total"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	if resp.Total != 1 {
		t.Errorf("expected total=1, got %d", resp.Total)
	}
	if resp.Updated != 1 {
		t.Errorf("expected updated=1, got %d", resp.Updated)
	}
}

func TestHandleRefreshNames_AfterRegionWriteback(t *testing.T) {
	// Test that standardization uses updated region after write-back
	nodes := []*subscription.Node{
		{
			Name:   "Unknown-Node",
			Server: "test.example.com",
			Port:   443,
			Type:   "vmess",
			UUID:   "00000000-0000-0000-0000-000000000000",
			Source: "TestAirport",
			Region: "Unknown",
		},
	}

	srv, st := newTestServer(t, nodes)
	if err := st.SaveSystemSettings(map[string]string{"standardize_names": "true"}); err != nil {
		t.Fatal(err)
	}

	// Simulate region write-back (as if from health check)
	for _, n := range srv.nodes.Nodes() {
		if n.NodeKey() == "test.example.com:443" {
			n.Region = "HK" // Write-back sets real region
			break
		}
	}

	// Now refresh names - should use the updated HK region
	body := bytes.NewReader([]byte(`{}`))
	req := httptest.NewRequest(http.MethodPost, "/api/nodes/refresh-names", body)
	rec := httptest.NewRecorder()

	srv.handleRefreshNames(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Nodes []nodeView `json:"nodes"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Nodes) != 1 {
		t.Fatalf("returned view = %+v", resp.Nodes)
	}
	for _, n := range resp.Nodes {
		if n.NodeKey == "test.example.com:443" {
			if n.DisplayName == "" {
				t.Error("DisplayName should be set after refresh")
			}
			// DisplayName should contain HK-related info (depends on template)
			if !strings.Contains(n.DisplayName, "HK") && !strings.Contains(n.DisplayName, "香港") {
				t.Errorf("DisplayName should reflect HK region, got: %s", n.DisplayName)
			}
		}
	}
	if nodes[0].DisplayName != "" {
		t.Error("refresh mutated shared display name")
	}
}
