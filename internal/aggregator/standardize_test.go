package aggregator

import (
	"context"
	"testing"

	"github.com/taliove/proxyhub/internal/store"
	"github.com/taliove/proxyhub/internal/subscription"
)

func publicFixture(name string, port int) *subscription.Node {
	return &subscription.Node{Name: name, Type: "vless", Server: "example.com", Port: port, UUID: "00000000-0000-0000-0000-000000000000", Network: "tcp"}
}

func TestSharedCatalogNamesIgnorePersonalStandardization(t *testing.T) {
	agg, st := newTestAggregator(t)
	airport, err := st.CreateManualAirportForUser(7, "private airport")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CommitAirportSnapshot(airport.ID, airport.Revision, []*subscription.Node{publicFixture("original", 443)}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetUserSetting(7, "standardize_names", "true"); err != nil {
		t.Fatal(err)
	}
	if err := agg.RunOnce(context.Background(), store.RefreshTriggerManual); err != nil {
		t.Fatal(err)
	}
	for _, userID := range []int64{0, 7, 8} {
		nodes := agg.NodesForUser(userID)
		if len(nodes) != 1 || nodes[0].Name != "original" || nodes[0].DisplayName != "" || nodes[0].Source != "shared" || nodes[0].UserID != 0 {
			t.Fatalf("user %d public catalog=%#v", userID, nodes)
		}
	}
}
