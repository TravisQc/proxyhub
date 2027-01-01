package detection

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func probeRequest(node string) ProbeRequest {
	return ProbeRequest{NodeID: node, Kind: "health", OptionsVersion: "v1", ActorUserID: 1}
}

func waitProbe(t *testing.T, h *ProbeHandle) (any, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return h.Wait(ctx)
}

func TestCoordinatorSharedWaiterCancellationAndRetest(t *testing.T) {
	c := NewCoordinator(1, 8, nil)
	defer c.Close()
	started := make(chan struct{})
	finish := make(chan struct{})
	var calls atomic.Int32
	run := func(ctx context.Context, emit func(any)) (any, error) {
		calls.Add(1)
		emit(map[string]string{"phase": "running"})
		close(started)
		select {
		case <-finish:
			return 42, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	a, err := c.Submit(probeRequest("node-a"), run)
	if err != nil {
		t.Fatal(err)
	}
	<-started
	r := probeRequest("node-a")
	r.ActorUserID = 2
	b, err := c.Submit(r, run)
	if err != nil {
		t.Fatal(err)
	}
	if a.execution != b.execution {
		t.Fatal("actors did not share the same execution")
	}
	waitCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := a.Wait(waitCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel waiter: %v", err)
	}
	replay, _, unsubscribe := b.Subscribe()
	unsubscribe()
	if len(replay) != 1 {
		t.Fatalf("replay=%d", len(replay))
	}
	close(finish)
	value, err := waitProbe(t, b)
	if err != nil || value != 42 || calls.Load() != 1 {
		t.Fatalf("value=%v calls=%d err=%v", value, calls.Load(), err)
	}
	next, err := c.Submit(r, func(context.Context, func(any)) (any, error) { calls.Add(1); return 43, nil })
	if err != nil {
		t.Fatal(err)
	}
	value, err = waitProbe(t, next)
	if err != nil || value != 43 || calls.Load() != 2 {
		t.Fatalf("explicit retest reused completed result: %v %v", value, err)
	}
}

func TestCoordinatorVersionsKindsAndOverlappingBatches(t *testing.T) {
	c := NewCoordinator(3, 10, nil)
	defer c.Close()
	finish := make(chan struct{})
	var calls atomic.Int32
	run := func(ctx context.Context, _ func(any)) (any, error) {
		calls.Add(1)
		select {
		case <-finish:
			return true, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	requests := []ProbeRequest{probeRequest("a"), probeRequest("b"), probeRequest("b"), probeRequest("c"), probeRequest("a"), probeRequest("a")}
	requests[4].Kind = "real"
	requests[5].OptionsVersion = "v2"
	var handles []*ProbeHandle
	for _, request := range requests {
		h, err := c.Submit(request, run)
		if err != nil {
			t.Fatal(err)
		}
		handles = append(handles, h)
	}
	if len(c.Running()) != 5 {
		t.Fatalf("want five distinct in-flight contexts, got %d", len(c.Running()))
	}
	close(finish)
	for _, h := range handles {
		if _, err := waitProbe(t, h); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 5 {
		t.Fatalf("calls=%d", calls.Load())
	}
}

func TestCoordinatorQueueFullAndSharedCancel(t *testing.T) {
	c := NewCoordinator(1, 1, nil)
	defer c.Close()
	started := make(chan struct{})
	first, err := c.Submit(probeRequest("a"), func(ctx context.Context, _ func(any)) (any, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	queued, err := c.Submit(probeRequest("b"), func(context.Context, func(any)) (any, error) { return true, nil })
	if err != nil {
		t.Fatal(err)
	}
	if queued.Info().Status != "queued" {
		t.Fatalf("queue state=%q", queued.Info().Status)
	}
	if _, err := c.Submit(probeRequest("c"), func(context.Context, func(any)) (any, error) { return nil, nil }); !errors.Is(err, ErrProbeQueueFull) {
		t.Fatalf("overflow=%v", err)
	}
	attached, err := c.Submit(probeRequest("a"), nilRunner)
	if err != nil {
		t.Fatal(err)
	}
	if !c.Cancel("a", "health", "v1") {
		t.Fatal("cancel not found")
	}
	for _, h := range []*ProbeHandle{first, attached} {
		if _, err := waitProbe(t, h); !errors.Is(err, context.Canceled) {
			t.Fatalf("shared cancel=%v", err)
		}
	}
	if _, err := waitProbe(t, queued); err != nil {
		t.Fatalf("accepted queued work lost: %v", err)
	}
}

func nilRunner(context.Context, func(any)) (any, error) { return nil, nil }

func TestCoordinatorNestedProbeBudgetNeverDeadlocks(t *testing.T) {
	c := NewCoordinator(2, 64, nil)
	defer c.Close()
	var active, peak atomic.Int32
	parent := func(ctx context.Context, _ func(any)) (any, error) {
		var wg sync.WaitGroup
		errs := make(chan error, 8)
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				release, err := c.Acquire(ctx)
				if err != nil {
					errs <- err
					return
				}
				n := active.Add(1)
				for old := peak.Load(); n > old && !peak.CompareAndSwap(old, n); old = peak.Load() {
				}
				time.Sleep(time.Millisecond)
				active.Add(-1)
				release()
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				return nil, err
			}
		}
		return true, nil
	}
	var handles []*ProbeHandle
	for i := 0; i < 8; i++ {
		h, err := c.Submit(probeRequest(fmt.Sprintf("node-%d", i)), parent)
		if err != nil {
			t.Fatal(err)
		}
		handles = append(handles, h)
	}
	for _, h := range handles {
		if _, err := waitProbe(t, h); err != nil {
			t.Fatal(err)
		}
	}
	if peak.Load() > 2 || peak.Load() == 0 {
		t.Fatalf("physical peak=%d, expected 1..2", peak.Load())
	}
}

type fakeProbeTransport struct{}

func (fakeProbeTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("example")), Header: make(http.Header), Request: r}, nil
}

func TestCoordinatorHTTPBudgetIncludesResponseBody(t *testing.T) {
	c := NewCoordinator(1, 0, nil)
	defer c.Close()
	transport := c.BudgetTransport(fakeProbeTransport{})
	req, err := http.NewRequest(http.MethodGet, "https://example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := transport.RoundTrip(req); !errors.Is(err, ErrProbeQueueFull) {
		t.Fatalf("body did not hold permit: %v", err)
	}
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	response, err = transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(response.Body); err != nil {
		t.Fatal(err)
	}
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	release, err := c.Acquire(context.Background())
	if err != nil {
		t.Fatalf("EOF/Close leaked permit: %v", err)
	}
	release()
}

func TestCoordinatorObservesSuccessfulResultAfterAllWaitersLeave(t *testing.T) {
	c := NewCoordinator(1, 2, nil)
	defer c.Close()
	var calls atomic.Int32
	var observedInfo ProbeInfo
	c.SetResultObserver(func(info ProbeInfo, value any) error {
		calls.Add(1)
		observedInfo = info
		if value != 42 {
			return fmt.Errorf("unexpected result %v", value)
		}
		return nil
	})
	started, release := make(chan struct{}), make(chan struct{})
	run := func(ctx context.Context, _ func(any)) (any, error) {
		close(started)
		select {
		case <-release:
			return 42, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	request := probeRequest("node-observed")
	a, err := c.Submit(request, run)
	if err != nil {
		t.Fatal(err)
	}
	<-started
	request.ActorUserID = 2
	b, err := c.Submit(request, run)
	if err != nil {
		t.Fatal(err)
	}
	for _, handle := range []*ProbeHandle{a, b} {
		_, _, unsubscribe := handle.Subscribe()
		unsubscribe()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := handle.Wait(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("waiter cancellation=%v", err)
		}
	}
	close(release)
	if value, err := waitProbe(t, a); err != nil || value != 42 {
		t.Fatalf("shared completion value=%v err=%v", value, err)
	}
	if calls.Load() != 1 || observedInfo.NodeID != request.NodeID || observedInfo.Kind != request.Kind || observedInfo.OptionsVersion != request.OptionsVersion || observedInfo.StartedAt.IsZero() || observedInfo.CompletedAt.Before(observedInfo.StartedAt) {
		t.Fatalf("observer calls=%d info=%+v", calls.Load(), observedInfo)
	}
}

func TestCoordinatorObserverSkipsUnfinishedResultsAndPropagatesFailure(t *testing.T) {
	for _, tc := range []struct {
		name       string
		runErr     error
		cancel     bool
		observeErr error
		wantCalls  int32
	}{
		{name: "runner failure", runErr: errors.New("failed")},
		{name: "deferred", runErr: ErrProbeQueueFull},
		{name: "administrative cancellation", cancel: true},
		{name: "observer failure", observeErr: errors.New("private persistence detail"), wantCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := NewCoordinator(1, 2, nil)
			defer c.Close()
			var calls atomic.Int32
			c.SetResultObserver(func(ProbeInfo, any) error { calls.Add(1); return tc.observeErr })
			started := make(chan struct{})
			request := probeRequest("node-observer-failure")
			handle, err := c.Submit(request, func(ctx context.Context, _ func(any)) (any, error) {
				close(started)
				if tc.cancel {
					<-ctx.Done()
					return nil, ctx.Err()
				}
				return 42, tc.runErr
			})
			if err != nil {
				t.Fatal(err)
			}
			<-started
			if tc.cancel && !c.Cancel(request.NodeID, request.Kind, request.OptionsVersion) {
				t.Fatal("execution missing")
			}
			if _, err := waitProbe(t, handle); err == nil || strings.Contains(err.Error(), "private") {
				t.Fatalf("execution error=%v", err)
			}
			if calls.Load() != tc.wantCalls {
				t.Fatalf("observer calls=%d want=%d", calls.Load(), tc.wantCalls)
			}
		})
	}
}

func TestCoordinatorPublishesDoneOnlyAfterObservationCommits(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			c := NewCoordinator(1, 1, nil)
			defer c.Close()
			observing, release := make(chan struct{}), make(chan struct{})
			c.SetResultObserver(func(ProbeInfo, any) error {
				close(observing)
				<-release
				if fail {
					return errors.New("persistence failed")
				}
				return nil
			})
			h, err := c.Submit(probeRequest("terminal"), func(_ context.Context, emit func(any)) (any, error) {
				emit(map[string]string{"phase": "done"})
				return 42, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			<-observing
			replay, live, unsubscribe := h.Subscribe()
			defer unsubscribe()
			if len(replay) != 0 {
				t.Fatalf("uncommitted done replayed: %s", replay)
			}
			select {
			case event := <-live:
				t.Fatalf("uncommitted event published: %s", event)
			default:
			}
			close(release)
			_, err = waitProbe(t, h)
			if (err != nil) != fail {
				t.Fatalf("completion error=%v fail=%v", err, fail)
			}
			count := 0
			for range live {
				count++
			}
			want := 1
			if fail {
				want = 0
			}
			if count != want {
				t.Fatalf("done events=%d want=%d", count, want)
			}
		})
	}
}
