package jobs

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

// TestIntegration_RetagAllWithManager tests the full flow:
// Manager + retag_all kind executing successfully.
func TestIntegration_RetagAllWithManager(t *testing.T) {
	// Setup in-memory manager (no persistence)
	mgr := NewManager(nil)

	// Track recompute calls
	var recomputedNodes []RetagNode
	mockStore := &mockRetagStore{
		nodes: []RetagNode{{UserID: 1, NodeKey: "example.com:443"}, {UserID: 2, NodeKey: "example.com:443"}},
		recompute: func(userID int64, key string) error {
			recomputedNodes = append(recomputedNodes, RetagNode{UserID: userID, NodeKey: key})
			return nil
		},
	}

	// Register retag_all kind
	mgr.Register(NewRetagAllKind(mockStore))

	// Open job (simulates scheduler trigger)
	sub, err := mgr.Open("retag_all", "nightly", nil)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer sub.Close()

	// Consume events until done
	eventCount := 0
	for event := range sub.Live {
		eventCount++
		var data map[string]interface{}
		if err := json.Unmarshal(event.Data, &data); err != nil {
			t.Fatalf("unmarshal event: %v", err)
		}
		phase := data["phase"]
		if phase == "done" {
			break
		}
	}

	// Verify all nodes were recomputed
	if !slices.Equal(recomputedNodes, mockStore.nodes) {
		t.Errorf("recomputed nodes = %v, want %v", recomputedNodes, mockStore.nodes)
	}

	// Verify events were emitted (start + 2 progress + done).
	if eventCount < 4 {
		t.Errorf("got %d events, want at least 4", eventCount)
	}
}

// TestIntegration_SchedulerTriggersRetag tests scheduler triggering retag job.
func TestIntegration_SchedulerTriggersRetag(t *testing.T) {
	mgr := NewManager(nil)

	triggerCh := make(chan struct{}, 1)
	mockStore := &mockRetagStore{
		nodes: []RetagNode{{UserID: 1, NodeKey: "example.com:443"}},
		recompute: func(int64, string) error {
			select {
			case triggerCh <- struct{}{}:
			default:
			}
			return nil
		},
	}

	mgr.Register(NewRetagAllKind(mockStore))

	// Create scheduler with test clock
	clock := &mockClock{now: time.Date(2026, 7, 20, 3, 30, 0, 0, time.Local)}
	schedStore := &mockSchedulerStore{
		schedule: "03:30",
		enabled:  true,
	}

	sched := &scheduler{
		manager: mgr,
		store:   schedStore,
		trigger: func() {
			mgr.Open("retag_all", "nightly", nil)
		},
		clock: clock.Now,
	}

	// Tick should trigger the job
	sched.tick()

	// Wait for job to execute
	select {
	case <-triggerCh:
		// Success - job ran
	case <-time.After(200 * time.Millisecond):
		t.Error("scheduler did not trigger retag job within timeout")
	}
}

// mockRetagStore provides test doubles for retag_all kind.
type mockRetagStore struct {
	nodes     []RetagNode
	recompute func(int64, string) error
}

func (m *mockRetagStore) ListRetagNodes() ([]RetagNode, error) {
	return m.nodes, nil
}

func (m *mockRetagStore) RecomputeNodeTagsForUser(userID int64, key string) error {
	return m.recompute(userID, key)
}
