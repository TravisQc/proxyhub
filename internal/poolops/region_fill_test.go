package poolops

import (
	"context"
	"strings"
	"testing"

	"github.com/taliove/proxyhub/internal/region"
	"github.com/taliove/proxyhub/internal/subscription"
)

func TestCommitAirportNodesFillsRegionWithoutMutatingInput(t *testing.T) {
	_, st := newTestAdapter(t)
	airport := source(t, st, 7, "source")
	rec := region.New(region.Deps{
		RecognizeName: func(name string) string {
			if strings.Contains(name, "香港") {
				return "HK"
			}
			return "Unknown"
		},
		LookupCountry: func(string) (string, error) { return "", nil },
	})
	adapter := NewStoreAdapter(st, rec)
	nodes := []*subscription.Node{connection("香港 01", 443), connection("🇬🇺 关岛 02", 444), connection("节点 03", 445)}
	if err := adapter.CommitAirportNodes(context.Background(), airport, nodes); err != nil {
		t.Fatal(err)
	}
	want := map[int]string{443: "HK", 444: "GU", 445: "Unknown"}
	pool, err := adapter.LoadPoolByAirport(airport.ID)
	if err != nil || len(pool) != len(want) {
		t.Fatalf("pool = %#v, %v", pool, err)
	}
	for _, n := range pool {
		if n.Region != want[n.Port] {
			t.Errorf("port %d region=%s want=%s", n.Port, n.Region, want[n.Port])
		}
	}
	for _, n := range nodes {
		if n.Region != "" || n.ID != "" {
			t.Fatalf("caller input mutated: %#v", n)
		}
	}
}
