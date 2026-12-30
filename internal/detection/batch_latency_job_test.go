package detection

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/taliove/proxyhub/internal/subscription"
)

func TestBatchLatencyJobManager_RunsConcurrentlyReRunsAndCleansUp(t *testing.T) {
	nodes := []*subscription.Node{
		{Name: "N1", Type: "http", Server: "n1.example.com", Port: 443},
		{Name: "N2", Type: "hysteria2", Server: "n2.example.com", Port: 443},
		{Name: "N3", Type: "vless", Server: "n3.example.com", Port: 443},
	}
	keys := make([]string, len(nodes))
	for i, n := range nodes {
		keys[i] = n.NodeKey()
	}

	var runCount atomic.Int32
	doneCh := make(chan struct{}, 2)
	var perRunDone atomic.Int32

	mgr := NewBatchLatencyJobManager(
		func(_ context.Context, _ *subscription.Node) TestResult {
			runCount.Add(1)
			return TestResult{Available: true, Latency: 42, Mode: "real"}
		},
		func(_ int64, _ *subscription.Node, res TestResult) {
			if res.Available && res.Latency == 42 {
				if perRunDone.Add(1)%int32(len(nodes)) == 0 {
					doneCh <- struct{}{}
				}
			}
		},
		WithBatchLatencyConcurrency(3),
	)

	// First run
	key, err := mgr.StartFor(1, keys, nodes, "selected")
	if err != nil {
		t.Fatalf("first StartFor() error = %v", err)
	}
	if key != "batch_latency" {
		t.Fatalf("key = %q, want batch_latency", key)
	}
	select {
	case <-doneCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("first run timed out, count=%d", runCount.Load())
	}

	// Wait briefly for job defer cleanup & terminal state
	deadline := time.Now().Add(2 * time.Second)
	for len(mgr.mgr.RunningKeysFor(1, "batch_latency")) > 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	// Verify k.nodes cleaned up after completion
	for _, nk := range keys {
		if _, leaked := mgr.kind.nodes.Load(examNodeRef{userID: 1, nodeKey: nk}); leaked {
			t.Errorf("node %q was not cleaned from bypass map after run finished", nk)
		}
	}

	// Back-to-back second run within 5-minute TTL must execute again (OpenForceFor)
	if _, err := mgr.StartFor(1, keys, nodes, "selected"); err != nil {
		t.Fatalf("second StartFor() error = %v", err)
	}
	select {
	case <-doneCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("second run timed out (stale TTL cache?), total runCount=%d", runCount.Load())
	}
	if got := runCount.Load(); got != int32(len(nodes)*2) {
		t.Errorf("total runCount = %d, want %d", got, len(nodes)*2)
	}
}

func TestBatchLatencyJobManager_RejectsConcurrentRun(t *testing.T) {
	node := &subscription.Node{Name: "N1", Type: "http", Server: "n1.example.com", Port: 443}
	started := make(chan struct{})
	release := make(chan struct{})

	mgr := NewBatchLatencyJobManager(
		func(ctx context.Context, _ *subscription.Node) TestResult {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
			}
			return TestResult{Available: true, Latency: 10, Mode: "real"}
		},
		nil,
	)

	if _, err := mgr.StartFor(1, []string{node.NodeKey()}, []*subscription.Node{node}, "selected"); err != nil {
		t.Fatalf("first StartFor() error = %v", err)
	}
	<-started

	_, err := mgr.StartFor(1, []string{node.NodeKey()}, []*subscription.Node{node}, "selected")
	if !errors.Is(err, ErrBatchLatencyRunning) {
		t.Errorf("concurrent StartFor() err = %v, want ErrBatchLatencyRunning", err)
	}
	close(release)
}
