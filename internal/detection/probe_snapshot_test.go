package detection

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/taliove/proxyhub/internal/subscription"
)

func waitExecutionCount(t *testing.T, c *Coordinator, count int) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for len(c.Running()) != count {
		select {
		case <-deadline:
			t.Fatalf("execution count=%d want=%d", len(c.Running()), count)
		case <-time.After(time.Millisecond):
		}
	}
}

func TestSharedDetectorFreezesOptionsAndNodeBeforeQueueing(t *testing.T) {
	c := NewCoordinator(1, 3, nil)
	defer c.Close()
	blockerStarted, release := make(chan struct{}), make(chan struct{})
	blocker, err := c.Submit(probeRequest("block"), func(context.Context, func(any)) (any, error) { close(blockerStarted); <-release; return true, nil })
	if err != nil {
		t.Fatal(err)
	}
	<-blockerStarted
	d := NewDetector(1, time.Second, time.Second)
	d.SetCoordinator(c)
	var threshold atomic.Int32
	threshold.Store(1)
	d.SetBandwidthConfigProvider(func() BandwidthConfig {
		cfg := DefaultBandwidthConfig()
		cfg.MinDownMbps = float64(threshold.Load())
		return cfg
	})
	node := &subscription.Node{ID: "node-a", Name: "original", Server: "example.com", Type: "vless", Port: 443}
	result := make(chan TestResult, 1)
	go func() {
		result <- d.sharedTest(context.Background(), node, "snapshot", nil, func(ctx context.Context, snapshot *Detector, node *subscription.Node, _ func(any)) TestResult {
			if node.Name != "original" {
				return TestResult{Error: "node snapshot changed"}
			}
			return TestResult{Available: true, DownMbps: snapshot.resolveBandwidthConfig().MinDownMbps}
		}, nil)
	}()
	waitExecutionCount(t, c, 2)
	threshold.Store(9)
	node.Name = "edited"
	close(release)
	if _, err := waitProbe(t, blocker); err != nil {
		t.Fatal(err)
	}
	got := <-result
	if !got.Available || got.DownMbps != 1 || got.StartedAt.IsZero() || got.CheckedAt.Before(got.StartedAt) {
		t.Fatalf("snapshot result=%+v", got)
	}
	version, err := d.ProbeOptionsVersion(nil)
	if err != nil || version == got.OptionsVersion {
		t.Fatalf("new options version=%q old=%q err=%v", version, got.OptionsVersion, err)
	}
}

func TestPublicProbeValueCopiesAndSanitizesNestedErrors(t *testing.T) {
	original := ExamReport{Egress: &EgressMetrics{IPv4: &EgressIPv4{Error: "private https://example.com/sub?token=00000000 password=00000000 TLS handshake"}}}
	first := publicProbeValue(original)
	second := publicProbeValue(original)
	encoded := publicProbeValue(first)
	if strings.Contains(first.Egress.IPv4.Error, "example.com") || !strings.Contains(encoded.Egress.IPv4.Error, FailReasonHandshake) {
		t.Fatalf("unsafe/nonstable error: %+v", first)
	}
	first.Egress.IPv4.Error = "mutated"
	if second.Egress.IPv4.Error == "mutated" || original.Egress.IPv4.Error == "mutated" {
		t.Fatal("shared report pointers alias")
	}
}

func TestSharedExamTerminalReportCarriesExecutionMetadata(t *testing.T) {
	c := NewCoordinator(1, 1, nil)
	defer c.Close()
	d := NewDetector(1, time.Second, time.Second)
	d.SetCoordinator(c)
	node := &subscription.Node{ID: "node-terminal", Type: "vless", Server: "example.com", Port: 443, UUID: "00000000-0000-0000-0000-000000000000"}
	var terminal *ExamReport
	report := d.sharedExam(context.Background(), node, "exam_metadata", func(_ context.Context, _ *Detector, _ *subscription.Node, emit func(ExamEvent)) ExamReport {
		result := ExamReport{Stability: &StabilityMetrics{Total: 1, Succeeded: 1}}
		emit(ExamEvent{Phase: "done", Report: &result})
		return result
	}, func(event ExamEvent) {
		if event.Phase == "done" {
			terminal = event.Report
		}
	})
	if terminal == nil || terminal.StartedAt.IsZero() || terminal.CheckedAt.Before(terminal.StartedAt) || terminal.OptionsVersion == "" || terminal.ProbeKind != "exam_metadata" || !terminal.StartedAt.Equal(report.StartedAt) || !terminal.CheckedAt.Equal(report.CheckedAt) || terminal.OptionsVersion != report.OptionsVersion {
		t.Fatalf("terminal report metadata differs: terminal=%+v returned=%+v", terminal, report)
	}
}

func TestCoordinatorPanicReleasesWorkerAndBudgetCloseWakesWaiters(t *testing.T) {
	c := NewCoordinator(1, 2, nil)
	h, err := c.Submit(probeRequest("panic"), func(context.Context, func(any)) (any, error) { panic("private credentials") })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := waitProbe(t, h); err == nil || strings.Contains(err.Error(), "private") {
		t.Fatalf("panic=%v", err)
	}
	h, err = c.Submit(probeRequest("after"), func(context.Context, func(any)) (any, error) { return true, nil })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := waitProbe(t, h); err != nil {
		t.Fatal(err)
	}
	release, err := c.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	waiting := make(chan error, 1)
	go func() { _, err := c.Acquire(context.Background()); waiting <- err }()
	deadline := time.Now().Add(time.Second)
	for {
		c.mu.Lock()
		n := c.waiting
		c.mu.Unlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("budget waiter missing")
		}
		time.Sleep(time.Millisecond)
	}
	c.Close()
	select {
	case err := <-waiting:
		if !errors.Is(err, ErrCoordinatorClosed) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("close did not wake budget waiter")
	}
}
