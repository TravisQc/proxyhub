package detection_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/taliove/proxyhub/internal/detection"
	"github.com/taliove/proxyhub/internal/jobs"
	"github.com/taliove/proxyhub/internal/store"
	"github.com/taliove/proxyhub/internal/subscription"
)

func TestPrivateProbeParentsRetainRealActorAndEffectiveOwner(t *testing.T) {
	st, err := store.OpenForTesting(filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := jobs.WithRequest(context.Background(), jobs.Request{Scope: jobs.ScopeShared, ActorUserID: 91})
	node := &subscription.Node{ID: "node-attribution", Name: "public", Type: "vless", Server: "example.com", Port: 443, UUID: "00000000-0000-0000-0000-000000000000"}
	nodes, keys := []*subscription.Node{node}, []string{node.ID}
	received := make(chan jobs.Request, 6)
	testRun := func(ctx context.Context, _ *subscription.Node) detection.TestResult {
		received <- jobs.RequestFromContext(ctx)
		return detection.TestResult{}
	}
	examRun := func(ctx context.Context, _ *subscription.Node, _ func(detection.ExamEvent)) detection.ExamReport {
		received <- jobs.RequestFromContext(ctx)
		return detection.ExamReport{}
	}
	latency := detection.NewBatchLatencyJobManager(testRun, nil, detection.WithBatchLatencyJobStore(st.Jobs()))
	if _, err := latency.StartRequestFor(ctx, 7, keys, nodes, "selected"); err != nil {
		t.Fatal(err)
	}
	speed := detection.NewBatchSpeedtestJobManager(testRun, nil, detection.WithBatchSpeedtestJobStore(st.Jobs()))
	if _, err := speed.StartRequestFor(ctx, 7, keys, nodes, "selected"); err != nil {
		t.Fatal(err)
	}
	stability := detection.NewBatchStabilityJobManager(examRun, nil, detection.WithBatchStabilityJobStore(st.Jobs()))
	if _, err := stability.StartRequestFor(ctx, 7, keys, nodes, "selected"); err != nil {
		t.Fatal(err)
	}
	exam := detection.NewBatchExamJobManager(examRun, examRun, nil, detection.WithBatchExamJobStore(st.Jobs()))
	if _, err := exam.StartRequestFor(ctx, 7, keys, nodes, "selected", "full"); err != nil {
		t.Fatal(err)
	}
	single := detection.NewExamJobManager(examRun, nil, detection.WithExamJobStore(st.Jobs()))
	sub := single.OpenRequestFor(ctx, 7, node.ID, node)
	defer sub.Close()
	batch := detection.NewBatchDetectionManager(st.Jobs(), func() []*subscription.Node { return nodes }, func() ([]detection.Target, error) { return []detection.Target{{Name: "test"}}, nil }, func(ctx context.Context, _ *subscription.Node, _ []detection.Target) []detection.Result {
		received <- jobs.RequestFromContext(ctx)
		return nil
	}, func(*subscription.Node, []detection.Result) {})
	if err := batch.TriggerRequestFor(ctx, 7, keys, "selected"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 6; i++ {
		select {
		case request := <-received:
			if request.Scope != jobs.ScopePrivate || request.ActorUserID != 91 || request.ParentJobID == 0 {
				t.Fatalf("execution request=%+v", request)
			}
			record, err := st.Jobs().Get(request.ParentJobID)
			if err != nil || record.UserID != 7 || record.ActorUserID != 91 || record.Scope != jobs.ScopePrivate {
				t.Fatalf("owner/actor not separated: %+v err=%v", record, err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("parent runner did not execute")
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		records, _ := st.Jobs().LoadRunning()
		if len(records) == 0 {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("private parents did not finish")
}

func TestCoordinatorPersistsQueuedAttributionAndRestartInterruption(t *testing.T) {
	st, err := store.OpenForTesting(filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	c := detection.NewCoordinator(1, 2, st.Jobs())
	defer c.Close()
	started := make(chan struct{})
	first, err := c.Submit(detection.ProbeRequest{NodeID: "node-first", Kind: "quick", OptionsVersion: "v1", ActorUserID: 7, ParentJobID: 11}, func(ctx context.Context, _ func(any)) (any, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	request := detection.ProbeRequest{NodeID: "node-queued", Kind: "quick", OptionsVersion: "v1", ActorUserID: 7, ParentJobID: 12}
	queued, err := c.Submit(request, func(context.Context, func(any)) (any, error) {
		t.Error("cancelled queued probe executed")
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	request.ActorUserID, request.ParentJobID = 8, 13
	attached, err := c.Submit(request, func(context.Context, func(any)) (any, error) {
		t.Error("merged requester executed separately")
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	record, err := st.Jobs().Get(queued.Info().JobID)
	if err != nil || record.Status != jobs.StatusQueued || record.Scope != jobs.ScopeShared || record.UserID != 0 || attached.Info().JobID != record.ID {
		t.Fatalf("queued record=%+v err=%v", record, err)
	}
	requests, err := st.Jobs().Requests(record.ID)
	if err != nil || len(requests) != 2 || requests[0].ParentJobID != 12 || requests[1].ParentJobID != 13 {
		t.Fatalf("requesters=%+v err=%v", requests, err)
	}
	if !c.Cancel("node-queued", "quick", "v1") {
		t.Fatal("queued probe missing")
	}
	waitCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, _ = queued.Wait(waitCtx)
	c.Close()
	_, _ = first.Wait(waitCtx)
	id, err := st.Jobs().InsertQueued(jobs.Request{Scope: jobs.ScopeShared, ActorUserID: 8}, 0, "shared_probe", "node-restart", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := detection.NewCoordinator(1, 1, st.Jobs()).RecoverInterrupted(); err != nil {
		t.Fatal(err)
	}
	recovered, err := st.Jobs().Get(id)
	if err != nil || recovered.Status != jobs.StatusInterrupted {
		t.Fatalf("queued recovery=%+v err=%v", recovered, err)
	}
}

func TestScheduledExamUsesExplicitSharedSystemScope(t *testing.T) {
	st, err := store.OpenForTesting(filepath.Join(t.TempDir(), "scheduled.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	requests := make(chan jobs.Request, 1)
	runner := func(ctx context.Context, _ *subscription.Node, _ func(detection.ExamEvent)) detection.ExamReport {
		requests <- jobs.RequestFromContext(ctx)
		return detection.ExamReport{}
	}
	manager := detection.NewBatchExamJobManager(runner, runner, nil, detection.WithBatchExamJobStore(st.Jobs()))
	node := &subscription.Node{ID: "node-scheduled", Name: "public", Type: "vless", Server: "example.com", Port: 443, UUID: "00000000-0000-0000-0000-000000000000"}
	if _, err := manager.StartScheduled([]string{node.ID}, []*subscription.Node{node}, "full"); err != nil {
		t.Fatal(err)
	}
	select {
	case request := <-requests:
		record, err := st.Jobs().Get(request.ParentJobID)
		if err != nil || request.Scope != jobs.ScopeShared || request.ActorUserID != 0 || record.Scope != jobs.ScopeShared || record.UserID != 0 || record.Kind != "scheduled_batch_exam" {
			t.Fatalf("scheduled scope request=%+v record=%+v err=%v", request, record, err)
		}
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			record, _ = st.Jobs().Get(record.ID)
			if record.Status == jobs.StatusDone {
				return
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatal("scheduled batch did not finish")
	case <-time.After(3 * time.Second):
		t.Fatal("scheduled batch did not execute")
	}
}
