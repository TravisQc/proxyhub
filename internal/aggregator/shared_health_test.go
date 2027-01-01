package aggregator

import (
	"context"
	"encoding/json"
	"net"
	"testing"
	"time"

	"github.com/taliove/proxyhub/internal/detection"
	"github.com/taliove/proxyhub/internal/healthcheck"
	"github.com/taliove/proxyhub/internal/jobs"
	"github.com/taliove/proxyhub/internal/store"
	"github.com/taliove/proxyhub/internal/subscription"
)

func TestSharedHealthDeferredProbePreservesFactsAndFailsAutomaticParent(t *testing.T) {
	agg, st := newTestAggregator(t)
	airport, err := st.CreateManualAirportForUser(7, "shared")
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := st.CommitAirportSnapshot(airport.ID, airport.Revision, []*subscription.Node{manualNodeFixture("shared")})
	if err != nil {
		t.Fatal(err)
	}
	node := accepted[0]
	at := time.Now().Add(-time.Minute)
	node.Available, node.Latency, node.DetectionKind, node.DetectionLastCheck = true, 42, subscription.DetectionKindReal, at
	if err := st.SaveSharedNodeDetectionResult(node, "real", "prior", at); err != nil {
		t.Fatal(err)
	}
	c := detection.NewCoordinator(1, 0, nil)
	agg.checker.SetCoordinator(c)
	defer c.Close()
	started := make(chan struct{})
	blocker, err := c.Submit(detection.ProbeRequest{NodeID: "node-blocker", Kind: "quick", OptionsVersion: "v1"}, func(ctx context.Context, _ func(any)) (any, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	candidates, err := st.LoadSharedNodesForAirport(airport.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agg.checkHealthMeasurements(context.Background(), &runLog{}, candidates); err == nil {
		t.Fatal("queue saturation was reported as completed health")
	}
	params, _ := json.Marshal(airport.ID)
	if err := (&automaticHealthKind{agg: agg}).Run(context.Background(), params, "", func(json.RawMessage) {}, func(string) {}); err == nil {
		t.Fatal("automatic health parent swallowed deferred execution")
	}
	current, err := st.GetSharedNode(node.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !current.Available || current.Latency != 42 || !current.DetectionLastCheck.Equal(at) {
		t.Fatalf("queue saturation overwrote old measurement: %+v", current)
	}
	facts, err := st.SharedNodeFacts(node.ID, "", "")
	if err != nil || len(facts) != 1 {
		t.Fatalf("nonmeasurement persisted: facts=%d err=%v", len(facts), err)
	}
	c.Close()
	waitCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, _ = blocker.Wait(waitCtx)
}

func TestSharedHealthRealTimeoutProducesUnavailableMeasurement(t *testing.T) {
	agg, st := newTestAggregator(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	defer close(release)
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() { <-release; _ = conn.Close() }()
		}
	}()
	node := manualNodeFixture("timeout")
	node.Server, node.Port = "127.0.0.1", listener.Addr().(*net.TCPAddr).Port
	airport, err := st.CreateManualAirportForUser(7, "timeout")
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := st.CommitAirportSnapshot(airport.ID, airport.Revision, []*subscription.Node{node})
	if err != nil {
		t.Fatal(err)
	}
	agg.checker = healthcheck.NewChecker(100*time.Millisecond, 40*time.Millisecond, "http://example.com/probe", 1)
	if _, err := agg.checkHealthMeasurements(context.Background(), &runLog{}, accepted); err != nil {
		t.Fatalf("real timeout treated as deferred: %v", err)
	}
	current, err := st.GetSharedNode(accepted[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.Available || current.DetectionKind != subscription.DetectionKindReal || current.DetectionFailReason != detection.FailReasonTimeout || current.LastCheck.IsZero() {
		t.Fatalf("real timeout missing: %+v", current)
	}
	facts, err := st.SharedNodeFacts(current.ID, "availability:real", "")
	if err != nil || len(facts) != 1 {
		t.Fatalf("timeout fact missing: %+v err=%v", facts, err)
	}
}

func TestRefreshAndAutomaticHealthRetainRealActor(t *testing.T) {
	agg, st := newTestAggregator(t)
	srv := subscriptionServer(t)
	airport, err := st.CreateAirportForUser(7, "source", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx := jobs.WithRequest(context.Background(), jobs.Request{Scope: jobs.ScopePrivate, ActorUserID: 91})
	id, _, _, err := agg.StartAirportRefreshJobRequestFor(ctx, 7, store.RefreshTriggerManual, airport.ID)
	if err != nil {
		t.Fatal(err)
	}
	waitJobTerminal(t, st, id, jobs.StatusDone)
	record, err := st.Jobs().Get(id)
	if err != nil || record.UserID != 7 || record.ActorUserID != 91 || record.Scope != jobs.ScopePrivate {
		t.Fatalf("refresh attribution=%+v err=%v", record, err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		records, err := st.Jobs().LoadAll()
		if err != nil {
			t.Fatal(err)
		}
		for _, record := range records {
			if record.Kind != "automatic_health" {
				continue
			}
			if record.UserID != 7 || record.ActorUserID != 91 || record.Scope != jobs.ScopePrivate {
				t.Fatalf("automatic attribution=%+v", record)
			}
			if record.Status == jobs.StatusDone {
				return
			}
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("automatic health did not complete with trigger attribution")
}

func TestVersionedTestResultRequiresMeasurementTime(t *testing.T) {
	agg, st := newTestAggregator(t)
	airport, err := st.CreateManualAirportForUser(7, "timed")
	if err != nil {
		t.Fatal(err)
	}
	nodes, err := st.CommitAirportSnapshot(airport.ID, airport.Revision, []*subscription.Node{manualNodeFixture("timed")})
	if err != nil {
		t.Fatal(err)
	}
	nodeID := nodes[0].ID
	for _, mode := range []string{"real", "bandwidth"} {
		if agg.UpdateNodeTestResultVersioned(nodeID, mode, "current-options", time.Time{}, false, 0, 0, 0, "", "") {
			t.Fatalf("untimed %s result was accepted", mode)
		}
	}
	facts, err := st.SharedNodeFacts(nodeID, "", "")
	if err != nil || len(facts) != 0 {
		t.Fatalf("untimed result created facts: %+v err=%v", facts, err)
	}
	for _, version := range []string{"", "adapter-v1"} {
		if !agg.UpdateNodeTestResultVersioned(nodeID, "real", version, time.Time{}, true, 42, 0, 0, "", "") {
			t.Fatalf("legacy adapter version %q was rejected", version)
		}
	}
}
