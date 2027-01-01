package poolops

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"github.com/taliove/proxyhub/internal/store"
	"github.com/taliove/proxyhub/internal/subscription"
)

func newTestAdapter(t *testing.T) (*StoreAdapter, *store.Store) {
	t.Helper()
	st, err := store.OpenForTesting(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return NewStoreAdapter(st, nil), st
}

func source(t *testing.T, st *store.Store, userID int64, name string) *store.Airport {
	t.Helper()
	airport, err := st.CreateAirportForUser(userID, name, "https://example.com/sub")
	if err != nil {
		t.Fatal(err)
	}
	return airport
}

func connection(name string, port int) *subscription.Node {
	return &subscription.Node{Name: name, Type: "vless", Server: "example.com", Port: port, UUID: "00000000-0000-0000-0000-000000000000", Network: "tcp"}
}

func TestCommitAirportNodesConcurrentSourcesShareIdentities(t *testing.T) {
	adapter, st := newTestAdapter(t)
	const count = 8
	airports := make([]*store.Airport, count)
	for i := range airports {
		airports[i] = source(t, st, int64(i+1), "same-name")
	}
	var wg sync.WaitGroup
	for _, airport := range airports {
		wg.Add(1)
		go func(airport *store.Airport) {
			defer wg.Done()
			if err := adapter.CommitAirportNodes(context.Background(), airport, []*subscription.Node{connection(fmt.Sprint(airport.ID), 443)}); err != nil {
				t.Error(err)
			}
		}(airport)
	}
	wg.Wait()
	pool, err := st.LoadSharedNodePool()
	if err != nil {
		t.Fatal(err)
	}
	if len(pool) != 1 || len(pool[0].OriginIDs) != count {
		t.Fatalf("shared pool = %#v", pool)
	}
	for _, airport := range airports {
		nodes, err := adapter.LoadPoolByAirport(airport.ID)
		if err != nil || len(nodes) != 1 || nodes[0].ID != pool[0].ID {
			t.Fatalf("airport %d contributions = %#v, %v", airport.ID, nodes, err)
		}
	}
}

func TestCommitAirportNodesConcurrentSnapshotsRemainAtomic(t *testing.T) {
	adapter, st := newTestAdapter(t)
	airport := source(t, st, 7, "one")
	const count = 4
	var wg sync.WaitGroup
	for i := range count {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			nodes := []*subscription.Node{connection(fmt.Sprintf("%d-a", i), 4400+i*2), connection(fmt.Sprintf("%d-b", i), 4401+i*2)}
			if err := adapter.CommitAirportNodes(context.Background(), airport, nodes); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	pool, err := st.LoadSharedNodePool()
	if err != nil || len(pool) != count*2 {
		t.Fatalf("identities = %d, %v", len(pool), err)
	}
	active, err := adapter.LoadPoolByAirport(airport.ID)
	if err != nil || len(active) != 2 {
		t.Fatalf("active snapshot = %#v, %v", active, err)
	}
	if (active[0].Port-4400)/2 != (active[1].Port-4400)/2 {
		t.Fatalf("mixed snapshots: %#v", active)
	}
}

func TestCommitAirportNodesPreservesOtherSourceAndMeasurement(t *testing.T) {
	adapter, st := newTestAdapter(t)
	a, b := source(t, st, 7, "same"), source(t, st, 8, "same")
	if err := adapter.CommitAirportNodes(context.Background(), a, []*subscription.Node{connection("a", 443)}); err != nil {
		t.Fatal(err)
	}
	if err := adapter.CommitAirportNodes(context.Background(), b, []*subscription.Node{connection("b", 444)}); err != nil {
		t.Fatal(err)
	}
	before, err := adapter.LoadPoolByAirport(b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := adapter.CommitAirportNodes(context.Background(), a, []*subscription.Node{connection("a-new", 445)}); err != nil {
		t.Fatal(err)
	}
	after, err := adapter.LoadPoolByAirport(b.ID)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("other source changed: %#v -> %#v, %v", before, after, err)
	}
	if err := adapter.CommitAirportNodes(context.Background(), a, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := adapter.LoadPoolByAirport(a.ID); err != nil || len(got) != 0 {
		t.Fatalf("empty snapshot not withdrawn: %#v %v", got, err)
	}
	if got, err := adapter.LoadPoolByAirport(b.ID); err != nil || len(got) != 1 {
		t.Fatalf("other source withdrawn: %#v %v", got, err)
	}
}

func TestCommitAirportNodesRejectsOldRevisionAndCancelledWork(t *testing.T) {
	adapter, st := newTestAdapter(t)
	airport := source(t, st, 7, "old")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := adapter.CommitAirportNodes(ctx, airport, []*subscription.Node{connection("cancelled", 443)}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled = %v", err)
	}
	if err := st.SetAirportEnabledForUser(7, airport.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := adapter.CommitAirportNodes(context.Background(), airport, []*subscription.Node{connection("late", 443)}); !errors.Is(err, store.ErrAirportRevisionChanged) {
		t.Fatalf("old revision = %v", err)
	}
	if pool, err := st.LoadSharedNodePool(); err != nil || len(pool) != 0 {
		t.Fatalf("rejected work created identities: %#v %v", pool, err)
	}
}

func TestCommitAirportNodesDisabledIdentityRemainsDisabled(t *testing.T) {
	adapter, st := newTestAdapter(t)
	airport := source(t, st, 7, "source")
	nodes := []*subscription.Node{connection("one", 443)}
	if err := adapter.CommitAirportNodes(context.Background(), airport, nodes); err != nil {
		t.Fatal(err)
	}
	accepted, err := adapter.LoadPoolByAirport(airport.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetSharedNodeDisabled(accepted[0].ID, true); err != nil {
		t.Fatal(err)
	}
	if err := adapter.CommitAirportNodes(context.Background(), airport, nodes); err != nil {
		t.Fatal(err)
	}
	if accepted, err := adapter.LoadPoolByAirport(airport.ID); err != nil || len(accepted) != 0 {
		t.Fatalf("disabled identity listed: %#v %v", accepted, err)
	}
}
