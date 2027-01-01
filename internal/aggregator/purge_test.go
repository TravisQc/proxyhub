package aggregator

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/taliove/proxyhub/internal/jobs"
	"github.com/taliove/proxyhub/internal/store"
	"github.com/taliove/proxyhub/internal/subscription"
)

func TestPurgeAirportNodes_WithdrawsAllURLSourcesGlobally(t *testing.T) {
	agg, st := newTestAggregator(t)
	var ids []string
	for i, name := range []string{"机场A", "机场B"} {
		airport, err := st.CreateAirportForUser(int64(i+7), name, "https://example.com/sub")
		if err != nil {
			t.Fatal(err)
		}
		node := manualNodeFixture(name)
		node.Port += i
		accepted, err := st.CommitAirportSnapshot(airport.ID, airport.Revision, []*subscription.Node{node})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, accepted[0].ID)
	}
	removed, err := agg.PurgeAirportNodesForUser(7)
	if err != nil || removed != 2 {
		t.Fatalf("purge removed=%d err=%v", removed, err)
	}
	for _, pool := range [][]*subscription.Node{agg.NodesForUser(7), agg.NodesForUser(8), mustLoadSharedPool(t, st)} {
		if len(pool) != 2 {
			t.Fatalf("identities=%d want=2", len(pool))
		}
		seen := map[string]bool{}
		for _, node := range pool {
			if !node.Stale || len(node.OriginIDs) != 0 {
				t.Fatalf("URL contribution survived clear: %+v", node)
			}
			seen[node.ID] = true
		}
		if !seen[ids[0]] || !seen[ids[1]] {
			t.Fatalf("stable IDs lost: %v", seen)
		}
	}
	if count, err := agg.PurgeAirportNodes(); err != nil || count != 0 {
		t.Fatalf("second clear count=%d err=%v", count, err)
	}
}

func TestPurgeAirportNodes_InvalidatesInFlightFetch(t *testing.T) {
	agg, st := newTestAggregator(t)
	started, release := make(chan struct{}), make(chan struct{})
	releaseNow := releaseOnce(release)
	defer releaseNow()
	content := base64.StdEncoding.EncodeToString([]byte("trojan://pw@127.0.0.1:1#HK 01"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		_, _ = w.Write([]byte(content))
	}))
	defer srv.Close()
	airport, err := st.CreateAirport("慢机场", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	jobID, _, startedJob, err := agg.StartRefreshJob(store.RefreshTriggerManual)
	if err != nil || !startedJob {
		t.Fatalf("start=%v err=%v", startedJob, err)
	}
	<-started
	if _, err := agg.PurgeAirportNodes(); err != nil {
		t.Fatal(err)
	}
	current, err := st.GetAirportByID(airport.ID)
	if err != nil || current.Revision <= airport.Revision {
		t.Fatalf("clear did not invalidate fetch revision: %+v err=%v", current, err)
	}
	releaseNow()
	waitJobTerminal(t, st, jobID, jobs.StatusFailed)
	if got := agg.Nodes(); len(got) != 0 {
		t.Fatalf("late fetch resurrected cleared contribution: %+v", got)
	}
}

func TestPurgeAirportNodes_EmptyPool(t *testing.T) {
	agg, _ := newTestAggregator(t)
	removed, err := agg.PurgeAirportNodes()
	if err != nil || removed != 0 || len(agg.Nodes()) != 0 {
		t.Fatalf("empty clear removed=%d err=%v", removed, err)
	}
}
