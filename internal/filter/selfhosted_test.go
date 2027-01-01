package filter

import (
	"github.com/taliove/proxyhub/internal/subscription"
	"testing"
)

func containsNode(nodes []*subscription.Node, name string) bool {
	for _, n := range nodes {
		if n.Name == name {
			return true
		}
	}
	return false
}

func TestHistoricalSelfHostedSourceHasNoFilterImmunity(t *testing.T) {
	node := &subscription.Node{ID: "node-old", Name: "old", Source: subscription.SourceSelfHosted, Region: "HK", Available: false, DetectionKind: subscription.DetectionKindReal, Latency: 5000}
	if len(FilterAvailable([]*subscription.Node{node})) != 0 {
		t.Fatal("retired source bypassed availability")
	}
	if len(FilterByLatencyThreshold([]*subscription.Node{node}, 500)) != 0 {
		t.Fatal("retired source bypassed latency")
	}
	fast := &subscription.Node{ID: "node-fast", Name: "fast", Region: "HK", Available: true, DetectionKind: subscription.DetectionKindReal, Latency: 10}
	if got := NewFilter(1, false).selectBestByRegion([]*subscription.Node{node, fast}); len(got) != 1 || got[0] != fast {
		t.Fatalf("retired source bypassed region limit: %#v", got)
	}
}

func TestDeduplicateUsesStableIdentityAcrossConnectionVariants(t *testing.T) {
	a := &subscription.Node{ID: "node-a", Name: "a", Server: "example.com", Port: 443, Latency: 10}
	b := &subscription.Node{ID: "node-b", Name: "b", Server: "example.com", Port: 443, Latency: 20}
	duplicate := *a
	duplicate.Name = "other-source"
	got := NewFilter(0, true).deduplicateNodes([]*subscription.Node{a, b, &duplicate})
	if len(got) != 2 || !containsNode(got, "a") || !containsNode(got, "b") {
		t.Fatalf("identity dedup=%#v", got)
	}
}
