package healthcheck

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/taliove/proxyhub/internal/detection"
	"github.com/taliove/proxyhub/internal/subscription"
)

func TestSharedHealthPhysicalBudgetDeferralDoesNotPublishObservation(t *testing.T) {
	c := detection.NewCoordinator(1, 0, nil)
	defer c.Close()
	release, err := c.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	var observed atomic.Int32
	c.SetResultObserver(func(detection.ProbeInfo, any) error { observed.Add(1); return nil })
	checker := NewChecker(time.Second, time.Second, "https://example.com/probe", 1)
	checker.SetCoordinator(c)
	node := &subscription.Node{ID: "node-health-deferred", Type: "vless", Server: "example.com", Port: 443, UUID: "00000000-0000-0000-0000-000000000000"}
	result := checker.Check(context.Background(), node)
	if !result.Retryable || result.Error == nil || !result.CheckedAt.IsZero() || observed.Load() != 0 {
		t.Fatalf("deferred health published observation: %+v observed=%d", result, observed.Load())
	}
}
