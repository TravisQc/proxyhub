package aggregator

import (
	"context"
	"testing"

	"github.com/taliove/proxyhub/internal/store"
	"github.com/taliove/proxyhub/internal/subscription"
)

func hasOrigin(node *subscription.Node, id int64) bool {
	for _, origin := range node.OriginIDs {
		if origin == id {
			return true
		}
	}
	return false
}

func TestRestoreNodePool_ReplacesSnapshot(t *testing.T) {
	a, st := newTestAggregator(t)
	a.SetNodesForUser(0, []*subscription.Node{manualNodeFixture("old")})
	a.restoreNodePool()
	if len(a.Nodes()) != 0 {
		t.Fatal("empty snapshot must clear the pool")
	}
	if err := saveSharedPoolFixture(st, []*subscription.Node{manualNodeFixture("new")}); err != nil {
		t.Fatal(err)
	}
	a.restoreNodePool()
	a.restoreNodePool()
	got := a.Nodes()
	if len(got) != 1 || got[0].Name != "手动 01" || got[0].Source != "shared" || got[0].ID == "" {
		t.Fatalf("restored catalog=%+v", got)
	}
	id := got[0].ID
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if err := a.reloadAirportNodes(0, "new", nil); err == nil {
		t.Fatal("failed catalog read must not report success")
	}
	a.restoreNodePool()
	a.mu.RLock()
	defer a.mu.RUnlock()
	if len(a.pool) != 1 || a.pool[0].ID != id {
		t.Fatal("failed restore discarded the last committed in-memory catalog")
	}
}

func TestRunOnce_AllFailed_SkipsManualAndStale(t *testing.T) {
	a, st := newTestAggregator(t)
	manual, err := st.CreateManualAirportForUser(0, "manual")
	if err != nil {
		t.Fatal(err)
	}
	srv := diagSubscriptionServer(t, 403, "unavailable")
	remote, err := st.CreateAirport("remote", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CommitAirportSnapshot(manual.ID, manual.Revision, []*subscription.Node{manualNodeFixture("manual")}); err != nil {
		t.Fatal(err)
	}
	stale := manualNodeFixture("remote")
	stale.Port = 8443
	if _, err := st.CommitAirportSnapshot(remote.ID, remote.Revision, []*subscription.Node{stale}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CommitAirportSnapshot(remote.ID, remote.Revision, nil); err != nil {
		t.Fatal(err)
	}
	if err := a.RunOnce(context.Background(), store.RefreshTriggerScheduled); err != nil {
		t.Fatal(err)
	}
	got := a.Nodes()
	if len(got) != 2 {
		t.Fatalf("retained identities=%d want=2", len(got))
	}
	for _, node := range got {
		if !node.LastCheck.IsZero() {
			t.Fatalf("manual or stale identity was probed: %+v", node)
		}
		if hasOrigin(node, manual.ID) == node.Stale {
			t.Fatalf("source activity lost: %+v", node)
		}
	}
}

func TestImportManualAirportNodes_ReplacesOnlyAffectedSource(t *testing.T) {
	a, st := newTestAggregator(t)
	ap, err := st.CreateManualAirportForUser(7, "手动机场")
	if err != nil {
		t.Fatal(err)
	}
	otherAirport, err := st.CreateManualAirportForUser(8, "其他机场")
	if err != nil {
		t.Fatal(err)
	}
	other := manualNodeFixture(otherAirport.Name)
	other.Server, other.DisplayName = "other.example.com", "个人名称不得进入共享池"
	accepted, err := st.CommitAirportSnapshot(otherAirport.ID, otherAirport.Revision, []*subscription.Node{other})
	if err != nil {
		t.Fatal(err)
	}
	otherID := accepted[0].ID
	for _, port := range []int{443, 443, 8443, 8443} {
		node := manualNodeFixture(ap.Name)
		node.Port = port
		if err := a.ImportManualAirportNodes(context.Background(), ap, []*subscription.Node{node}); err != nil {
			t.Fatal(err)
		}
		db, err := st.LoadSharedNodePool()
		if err != nil {
			t.Fatal(err)
		}
		pool := a.NodesForUser(7)
		if len(pool) != len(db) {
			t.Fatalf("memory=%d sqlite=%d", len(pool), len(db))
		}
		active, untouched := 0, 0
		for _, got := range pool {
			if hasOrigin(got, ap.ID) && !got.Stale {
				active++
				if got.Port != port {
					t.Errorf("active port=%d want=%d", got.Port, port)
				}
			}
			if got.ID == otherID {
				untouched++
				if got.Stale || !hasOrigin(got, otherAirport.ID) || got.Server != other.Server || got.DisplayName != "" || got.UserID != 0 {
					t.Errorf("unrelated source/public state changed: %+v", got)
				}
			}
		}
		if active != 1 || untouched != 1 {
			t.Fatalf("active=%d untouched=%d want 1 each", active, untouched)
		}
	}
}
