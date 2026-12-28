package aggregator

import (
	"context"
	"testing"

	"github.com/taliove/proxyhub/internal/store"
	"github.com/taliove/proxyhub/internal/subscription"
)

func TestRestoreNodePool_ReplacesSnapshot(t *testing.T) {
	a, st := newTestAggregator(t)
	a.SetNodesForUser(0, []*subscription.Node{manualNodeFixture("old")})
	a.restoreNodePool()
	if len(a.Nodes()) != 0 {
		t.Fatal("empty snapshot must clear the pool")
	}
	if err := st.SaveNodePool([]*subscription.Node{manualNodeFixture("new")}); err != nil {
		t.Fatal(err)
	}
	a.restoreNodePool()
	a.restoreNodePool()
	if got := a.Nodes(); len(got) != 1 || got[0].Source != "new" {
		t.Fatalf("restored pool size = %d, want one current node", len(got))
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if err := a.reloadAirportNodes(0, "new", nil); err == nil {
		t.Fatal("failed shard read must not report success")
	}
	a.restoreNodePool()
	if len(a.Nodes()) != 1 {
		t.Fatal("failed read must preserve the live pool")
	}
}

func TestRunOnce_AllFailed_SkipsManualAndStale(t *testing.T) {
	a, st := newTestAggregator(t)
	if _, err := st.CreateManualAirportForUser(0, "manual"); err != nil {
		t.Fatal(err)
	}
	srv := diagSubscriptionServer(t, 403, "unavailable")
	if _, err := st.CreateAirport("remote", srv.URL); err != nil {
		t.Fatal(err)
	}
	manual := manualNodeFixture("manual")
	stale := manualNodeFixture("remote")
	stale.Port, stale.Stale = 8443, true
	a.SetNodesForUser(0, []*subscription.Node{manual, stale})
	if err := a.RunOnce(context.Background(), store.RefreshTriggerScheduled); err != nil {
		t.Fatal(err)
	}
	if got := a.Nodes(); len(got) != 2 || !got[0].LastCheck.IsZero() || !got[1].LastCheck.IsZero() {
		t.Fatal("retention must not probe manual or stale nodes")
	}
}

func TestImportManualAirportNodes_ReplacesOnlyAffectedSource(t *testing.T) {
	a, st := newTestAggregator(t)
	u, err := st.CreateUser("owner", "x", store.RoleSuperAdmin, false)
	if err != nil {
		t.Fatal(err)
	}
	ap, err := st.CreateManualAirportForUser(u.ID, "手动机场")
	if err != nil {
		t.Fatal(err)
	}
	other := manualNodeFixture("其他机场")
	other.Server, other.UserID = "other.example.com", u.ID
	other.DisplayName = "只在内存的名字"
	a.SetNodesForUser(u.ID, []*subscription.Node{other})
	if err := st.SaveNodePoolForUser(u.ID, a.NodesForUser(u.ID)); err != nil {
		t.Fatal(err)
	}
	for _, port := range []int{443, 443, 8443, 8443} {
		n := manualNodeFixture(ap.Name)
		n.Port = port
		if err := a.ImportManualAirportNodes(context.Background(), ap, []*subscription.Node{n}); err != nil {
			t.Fatal(err)
		}
		db, err := st.LoadNodePoolByUser(u.ID)
		if err != nil {
			t.Fatal(err)
		}
		pool := a.NodesForUser(u.ID)
		if len(pool) != len(db) {
			t.Fatalf("memory=%d sqlite=%d", len(pool), len(db))
		}
		var active, untouched int
		for _, got := range pool {
			if got.Source == ap.Name && !got.Stale {
				active++
				if got.Port != port {
					t.Errorf("active port = %d, want %d", got.Port, port)
				}
			}
			if got.Source == other.Source && got.DisplayName == other.DisplayName {
				untouched++
			}
		}
		if active != 1 || untouched != 1 {
			t.Fatalf("active=%d untouched=%d, want 1 each", active, untouched)
		}
	}
}
