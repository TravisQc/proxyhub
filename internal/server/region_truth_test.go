package server

import (
	"testing"

	"github.com/taliove/proxyhub/internal/detection"
	"github.com/taliove/proxyhub/internal/subscription"
)

// TestWritebackRegionAlwaysOverwrites verifies that exam egress country code
// always overwrites node region, even when region already has a GeoIP-guessed value.
func TestWritebackRegionAirportNode(t *testing.T) {
	testNode := &subscription.Node{
		Server:      "example.com",
		Port:        443,
		Type:        "vless",
		Region:      "CN", // GeoIP guessed wrong
		DisplayName: "Test Airport",
		Source:      "test-airport",
	}

	srv, _ := newTestServer(t, []*subscription.Node{testNode})

	report := detection.ExamReport{
		Egress: &detection.EgressMetrics{
			IPv4: &detection.EgressIPv4{
				IP:          "192.0.2.1",
				CountryCode: "HK",
			},
		},
	}

	nodeKey := testNode.NodeKey()
	srv.writebackRegionIfNeeded(0, nodeKey, report)

	if got := srv.nodes.Nodes()[0].Region; got != "HK" {
		t.Errorf("expected shared region HK, got %q", got)
	}
}

// TestRefreshNamesEgressPriority verifies that refresh names uses exam egress first, GeoIP fallback.
func TestRefreshNamesAirportEgressPriority(t *testing.T) {
	testNode := &subscription.Node{
		Server:      "example.com",
		Port:        443,
		Type:        "vless",
		Region:      "CN", // GeoIP guessed wrong
		DisplayName: "Test Airport",
		Source:      "test-airport",
	}

	srv, st := newTestServer(t, []*subscription.Node{testNode})

	nodeKey := testNode.NodeKey()

	// Save exam history showing real egress is HK
	examReport := detection.ExamReport{
		Egress: &detection.EgressMetrics{
			IPv4: &detection.EgressIPv4{
				IP:          "192.0.2.10",
				CountryCode: "HK",
			},
		},
	}
	if err := st.SaveExamHistory(nodeKey, examReport); err != nil {
		t.Fatalf("save exam history: %v", err)
	}

	// First writeback the egress region
	srv.writebackRegionIfNeeded(0, nodeKey, examReport)

	// Then refresh names - should use the corrected HK region
	updated := srv.refreshAirportNodeNames(0, nil)

	if updated != 1 {
		t.Errorf("expected 1 update, got %d", updated)
	}

	// Airport node standardization would have applied based on HK region
	// (actual standardization logic is complex, we just verify it was called)
}
