package server

import (
	"testing"

	"github.com/taliove/proxyhub/internal/detection"
	"github.com/taliove/proxyhub/internal/subscription"
)

// TestOnExamComplete_WritebackRegionAirportNode tests that exam completion
// always writes back egress country code to airport nodes (egress is ground truth).
func TestOnExamComplete_WritebackRegionAirportNode(t *testing.T) {
	t.Run("empty region gets egress country", func(t *testing.T) {
		testNode := &subscription.Node{
			Name:   "test-node",
			Server: "example.com",
			Port:   443,
			Region: "", // empty region
		}
		s, _ := newTestServer(t, []*subscription.Node{testNode})

		// Trigger exam complete with egress info
		report := detection.ExamReport{
			Egress: &detection.EgressMetrics{
				IPv4: &detection.EgressIPv4{
					CountryCode: "JP",
				},
			},
		}

		s.onExamComplete(0, "example.com:443", report, 0)

		// Verify region was updated in NodeSource
		nodes := s.nodes.Nodes()
		if len(nodes) == 0 {
			t.Fatal("expected node in NodeSource")
		}
		if nodes[0].Region != "JP" {
			t.Errorf("expected region JP, got %s", nodes[0].Region)
		}
	})

	t.Run("Unknown region gets replaced", func(t *testing.T) {
		testNode := &subscription.Node{
			Name:   "test-node",
			Server: "example.com",
			Port:   443,
			Region: "Unknown",
		}
		s, _ := newTestServer(t, []*subscription.Node{testNode})

		report := detection.ExamReport{
			Egress: &detection.EgressMetrics{
				IPv4: &detection.EgressIPv4{
					CountryCode: "US",
				},
			},
		}

		s.onExamComplete(0, "example.com:443", report, 0)

		nodes := s.nodes.Nodes()
		if nodes[0].Region != "US" {
			t.Errorf("expected region US, got %s", nodes[0].Region)
		}
	})

	t.Run("existing region gets overwritten with egress", func(t *testing.T) {
		testNode := &subscription.Node{
			Name:   "test-node",
			Server: "example.com",
			Port:   443,
			Region: "HK", // Old GeoIP guess or previous value
		}
		s, _ := newTestServer(t, []*subscription.Node{testNode})

		report := detection.ExamReport{
			Egress: &detection.EgressMetrics{
				IPv4: &detection.EgressIPv4{
					CountryCode: "JP", // Real egress country
				},
			},
		}

		s.onExamComplete(0, "example.com:443", report, 0)

		// Egress country (ground truth) should overwrite old region
		nodes := s.nodes.Nodes()
		if nodes[0].Region != "JP" {
			t.Errorf("expected region JP (from egress), got %s", nodes[0].Region)
		}
	})

	t.Run("no egress info does not update", func(t *testing.T) {
		testNode := &subscription.Node{
			Name:   "test-node",
			Server: "example.com",
			Port:   443,
			Region: "",
		}
		s, _ := newTestServer(t, []*subscription.Node{testNode})

		report := detection.ExamReport{} // No egress

		s.onExamComplete(0, "example.com:443", report, 0)

		// Region should remain empty
		nodes := s.nodes.Nodes()
		if nodes[0].Region != "" {
			t.Errorf("expected empty region, got %s", nodes[0].Region)
		}
	})
}
