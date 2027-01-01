package detection_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/taliove/proxyhub/internal/detection"
	"github.com/taliove/proxyhub/internal/jobs"
	"github.com/taliove/proxyhub/internal/store"
	"github.com/taliove/proxyhub/internal/subscription"
)

func TestDeferredProbeFailsParentsWithoutCompletingOrWritingFacts(t *testing.T) {
	st, err := store.OpenForTesting(filepath.Join(t.TempDir(), "deferred.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	airport, err := st.CreateManualAirportForUser(7, "shared")
	if err != nil {
		t.Fatal(err)
	}
	nodes, err := st.CommitAirportSnapshot(airport.ID, airport.Revision, []*subscription.Node{{Name: "shared", Type: "vless", Server: "example.com", Port: 443, UUID: "00000000-0000-0000-0000-000000000000"}})
	if err != nil {
		t.Fatal(err)
	}
	node := nodes[0]
	at := time.Now().Add(-time.Minute)
	node.Available, node.Latency, node.DetectionLastCheck = true, 42, at
	if err := st.SaveSharedNodeDetectionResult(node, "real", "prior", at); err != nil {
		t.Fatal(err)
	}
	keys := []string{node.ID}
	c := detection.NewCoordinator(1, 0, nil)
	defer c.Close()
	started := make(chan struct{})
	blocker, err := c.Submit(detection.ProbeRequest{NodeID: "blocker", Kind: "quick", OptionsVersion: "v1"}, func(ctx context.Context, _ func(any)) (any, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	d := detection.NewDetector(1, time.Second, time.Second)
	d.SetCoordinator(c)
	report := d.ExamStream(context.Background(), node, nil)
	if !report.Retryable || report.Error == "" || !report.CheckedAt.IsZero() {
		t.Fatalf("deferred report lacks explicit nonmeasurement state: %+v", report)
	}
	var writes atomic.Int32
	testComplete := func(int64, *subscription.Node, detection.TestResult) { writes.Add(1) }
	examComplete := func(int64, string, detection.ExamReport) { writes.Add(1) }
	latency := detection.NewBatchLatencyJobManager(func(ctx context.Context, node *subscription.Node) detection.TestResult {
		return d.TestNode(ctx, node, "real")
	}, testComplete, detection.WithBatchLatencyJobStore(st.Jobs()))
	speed := detection.NewBatchSpeedtestJobManager(d.TestBaselineDown, testComplete, detection.WithBatchSpeedtestJobStore(st.Jobs()))
	stability := detection.NewBatchStabilityJobManager(d.ExamStreamEgressStability, examComplete, detection.WithBatchStabilityJobStore(st.Jobs()))
	exam := detection.NewBatchExamJobManager(d.ExamStreamSimplified, d.ExamStream, examComplete, detection.WithBatchExamJobStore(st.Jobs()))
	single := detection.NewExamJobManager(d.ExamStream, examComplete, detection.WithExamJobStore(st.Jobs()))
	batch := detection.NewBatchDetectionManager(st.Jobs(), func() []*subscription.Node { return nodes }, func() ([]detection.Target, error) {
		return []detection.Target{{Name: "target", URL: "https://example.com/probe"}}, nil
	}, func(ctx context.Context, node *subscription.Node, targets []detection.Target) []detection.Result {
		return d.DetectAll(ctx, []*subscription.Node{node}, targets)[node.ID]
	}, func(*subscription.Node, []detection.Result) { writes.Add(1) })
	for _, tc := range []struct {
		kind  string
		start func() error
	}{
		{"batch_latency", func() error { _, err := latency.StartFor(7, keys, nodes, "selected"); return err }},
		{"batch_speedtest", func() error { _, err := speed.StartFor(7, keys, nodes, "selected"); return err }},
		{"batch_stability", func() error { _, err := stability.StartFor(7, keys, nodes, "selected"); return err }},
		{"batch_exam", func() error { _, err := exam.StartFor(7, keys, nodes, "selected", "full"); return err }},
		{"exam", func() error { sub := single.OpenFor(7, node.ID, node); sub.Close(); return nil }},
		{"batch_detection", func() error { return batch.TriggerFor(7, keys, "selected") }},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			if err := tc.start(); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				records, err := st.Jobs().LoadAll()
				if err != nil {
					t.Fatal(err)
				}
				for _, record := range records {
					if record.Kind != tc.kind || record.Status == jobs.StatusRunning {
						continue
					}
					if record.Status != jobs.StatusFailed || record.Cursor != "" {
						t.Fatalf("deferred parent completed or advanced cursor: %+v", record)
					}
					return
				}
				time.Sleep(time.Millisecond)
			}
			t.Fatal("deferred parent did not finish")
		})
	}
	if writes.Load() != 0 {
		t.Fatalf("deferred probes invoked %d completion callbacks", writes.Load())
	}
	current, err := st.GetSharedNode(node.ID)
	if err != nil || !current.Available || current.Latency != 42 || !current.DetectionLastCheck.Equal(at) {
		t.Fatalf("deferred probe changed prior observation: %+v err=%v", current, err)
	}
	facts, err := st.SharedNodeFacts(node.ID, "", "")
	if err != nil || len(facts) != 1 {
		t.Fatalf("deferred probe created facts: %+v err=%v", facts, err)
	}
	c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, _ = blocker.Wait(ctx)
}

func TestPhysicalBudgetDeferralFailsBackfillParentAndSharedExecution(t *testing.T) {
	st, err := store.OpenForTesting(filepath.Join(t.TempDir(), "physical.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	c := detection.NewCoordinator(1, 0, st.Jobs())
	defer c.Close()
	release, err := c.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	d := detection.NewDetector(1, time.Second, time.Second)
	d.SetCoordinator(c)
	node := &subscription.Node{ID: "node-physical", Name: "public", Type: "vless", Server: "example.com", Port: 443, UUID: "00000000-0000-0000-0000-000000000000"}
	var writes atomic.Int32
	var doneEvents atomic.Int32
	backfill := func(ctx context.Context, node *subscription.Node, _ func(detection.ExamEvent)) detection.ExamReport {
		return d.ExamStreamBackfill(ctx, node, func(event detection.ExamEvent) {
			if event.Phase == "done" {
				doneEvents.Add(1)
			}
		})
	}
	manager := detection.NewBatchExamJobManager(d.ExamStreamSimplified, d.ExamStream, func(int64, string, detection.ExamReport) { writes.Add(1) }, detection.WithBatchExamJobStore(st.Jobs()), detection.WithBatchExamBackfillRunner(backfill))
	if _, err := manager.StartFor(7, []string{node.ID}, []*subscription.Node{node}, "selected", "backfill"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		records, err := st.Jobs().LoadAll()
		if err != nil {
			t.Fatal(err)
		}
		failed := 0
		for _, record := range records {
			if record.Status == jobs.StatusFailed {
				failed++
			}
		}
		if failed == 2 {
			if writes.Load() != 0 {
				t.Fatalf("physical deferral wrote %d negative observations", writes.Load())
			}
			if doneEvents.Load() != 0 {
				t.Fatalf("deferred stream emitted %d successful terminal events", doneEvents.Load())
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
	records, _ := st.Jobs().LoadAll()
	t.Fatalf("physical deferral did not fail shared execution and private parent: %+v", records)
}

func TestSharedCancellationReachesEveryPrivateParent(t *testing.T) {
	st, err := store.OpenForTesting(filepath.Join(t.TempDir(), "cancelled.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	c := detection.NewCoordinator(1, 2, st.Jobs())
	defer c.Close()
	d := detection.NewDetector(1, time.Second, time.Second)
	d.SetCoordinator(c)
	started := make(chan struct{}, 1)
	d.SetStabilityProbeFactory(func(*subscription.Node) (detection.StabilityProbe, error) {
		return func(ctx context.Context) (int, bool) {
			select {
			case started <- struct{}{}:
			default:
			}
			<-ctx.Done()
			return 0, false
		}, nil
	})
	d.SetEgressProbeFactory(func(*subscription.Node) (detection.EgressProbe, error) {
		return detection.EgressProbe{
			IPv4: func(context.Context) detection.EgressIPv4 { return detection.EgressIPv4{CountryCode: "US"} },
			IPv6: func(context.Context) detection.EgressIPv6 { return detection.EgressIPv6{} },
			DNS:  func(context.Context) detection.EgressDNS { return detection.EgressDNS{} },
		}, nil
	})
	airport, err := st.CreateManualAirportForUser(7, "cancelled")
	if err != nil {
		t.Fatal(err)
	}
	nodes, err := st.CommitAirportSnapshot(airport.ID, airport.Revision, []*subscription.Node{{Name: "public", Type: "vless", Server: "example.com", Port: 443, UUID: "00000000-0000-0000-0000-000000000000"}})
	if err != nil {
		t.Fatal(err)
	}
	node := nodes[0]
	at := time.Now().Add(-time.Minute)
	node.Available, node.Latency, node.DetectionLastCheck = true, 42, at
	if err := st.SaveSharedNodeDetectionResult(node, "real", "prior", at); err != nil {
		t.Fatal(err)
	}
	var writes atomic.Int32
	manager := detection.NewExamJobManager(d.ExamStreamEgressStability, func(int64, string, detection.ExamReport) { writes.Add(1) }, detection.WithExamJobStore(st.Jobs()))
	a := manager.OpenFor(7, node.ID, node)
	defer a.Close()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("shared probe did not start")
	}
	b := manager.OpenFor(8, node.ID, node)
	defer b.Close()
	deadline := time.Now().Add(3 * time.Second)
	var shared detection.ProbeInfo
	for time.Now().Before(deadline) {
		running := c.Running()
		if len(running) != 1 {
			t.Fatalf("shared executions=%+v", running)
		}
		shared = running[0]
		requests, err := st.Jobs().Requests(shared.JobID)
		if err != nil {
			t.Fatal(err)
		}
		if len(requests) == 2 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	requests, err := st.Jobs().Requests(shared.JobID)
	if err != nil || len(requests) != 2 {
		t.Fatalf("two parents did not attach: %+v err=%v", requests, err)
	}
	if !c.Cancel(shared.NodeID, shared.Kind, shared.OptionsVersion) {
		t.Fatal("shared execution missing")
	}
	for _, stream := range []*detection.ExamSubscription{a, b} {
		cancelled := 0
		for _, frame := range stream.Replay {
			if frame.Phase == "cancelled" {
				cancelled++
			}
		}
		for frame := range stream.Live {
			if frame.Phase == "cancelled" {
				cancelled++
			}
			if frame.Phase == "done" || frame.Phase == "error" {
				t.Fatalf("cancelled stream emitted terminal %s", frame.Phase)
			}
		}
		if cancelled != 1 {
			t.Fatalf("cancellation frames=%d", cancelled)
		}
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		records, err := st.Jobs().LoadAll()
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, record := range records {
			if record.Status == jobs.StatusCancelled {
				count++
			}
		}
		if len(records) == 3 && count == 3 {
			if writes.Load() != 0 {
				t.Fatalf("cancelled probes wrote %d reports", writes.Load())
			}
			current, err := st.GetSharedNode(node.ID)
			if err != nil || !current.Available || current.Latency != 42 || !current.DetectionLastCheck.Equal(at) {
				t.Fatalf("cancellation changed prior fact: %+v err=%v", current, err)
			}
			facts, err := st.SharedNodeFacts(node.ID, "", "")
			if err != nil || len(facts) != 1 {
				t.Fatalf("cancellation produced facts: %+v err=%v", facts, err)
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
	records, _ := st.Jobs().LoadAll()
	encoded, _ := json.Marshal(records)
	t.Fatalf("cancellation did not propagate to all parents: %s", encoded)
}
