package aggregator

import (
	"context"
	"testing"

	"github.com/taliove/proxyhub/internal/store"
)

func TestFullRefresh_WithdrawnAirportRetainsStaleIdentity(t *testing.T) {
	for _, operation := range []string{"disable", "delete"} {
		t.Run(operation, func(t *testing.T) {
			agg, st := newTestAggregator(t)
			srv := subscriptionServer(t)
			airport, err := st.CreateAirport("来源", srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			if err := agg.RunOnce(context.Background(), store.RefreshTriggerManual); err != nil {
				t.Fatal(err)
			}
			before := agg.Nodes()
			if len(before) != 1 || !hasOrigin(before[0], airport.ID) {
				t.Fatalf("source not committed: %+v", before)
			}
			if operation == "disable" {
				err = st.SetAirportEnabled(airport.ID, false)
			} else {
				err = st.DeleteAirport(airport.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := agg.RunOnce(context.Background(), store.RefreshTriggerManual); err != nil {
				t.Fatal(err)
			}
			after := agg.Nodes()
			if len(after) != 1 || after[0].ID != before[0].ID || !after[0].Stale || len(after[0].OriginIDs) != 0 || after[0].LastSeen.IsZero() {
				t.Fatalf("withdrawal lost identity/history: %+v", after)
			}
		})
	}
}

func TestFullRefresh_RenamedAirportPreservesIdentityAndOrigin(t *testing.T) {
	agg, st := newTestAggregator(t)
	srv := subscriptionServer(t)
	airport, err := st.CreateAirport("旧名机场", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if err := agg.RunOnce(context.Background(), store.RefreshTriggerManual); err != nil {
		t.Fatal(err)
	}
	before := agg.Nodes()
	if len(before) != 1 {
		t.Fatalf("before=%+v", before)
	}
	if err := st.UpdateAirport(airport.ID, "新名机场", srv.URL, ""); err != nil {
		t.Fatal(err)
	}
	if err := agg.RunOnce(context.Background(), store.RefreshTriggerManual); err != nil {
		t.Fatal(err)
	}
	after := agg.Nodes()
	if len(after) != 1 || after[0].ID != before[0].ID || after[0].Stale || !hasOrigin(after[0], airport.ID) || after[0].Source != "shared" {
		t.Fatalf("rename changed shared identity: %+v", after)
	}
}
