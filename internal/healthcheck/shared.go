package healthcheck

import (
	"context"
	"errors"
	"time"

	"github.com/taliove/proxyhub/internal/detection"
	"github.com/taliove/proxyhub/internal/jobs"
	"github.com/taliove/proxyhub/internal/subscription"
)

func (c *Checker) SetCoordinator(coordinator *detection.Coordinator) {
	c.detector.SetCoordinator(coordinator)
}

// Check merges a complete two-stage health check across refresh and test entry points.
func (c *Checker) Check(ctx context.Context, node *subscription.Node) *Result {
	if node == nil {
		return &Result{Error: errors.New("healthcheck: missing node")}
	}
	detector, version, err := c.detector.ProbeSnapshot(c.testURL)
	if err != nil {
		return &Result{Node: node, Error: err}
	}
	if node.ID == "" {
		copy := &Checker{detector: detector, testURL: c.testURL, concurrent: c.concurrent}
		startedAt := time.Now()
		result := copy.checkRaw(ctx, node)
		result.StartedAt = startedAt
		result.OptionsVersion = version
		result.ProbeKind = "health"
		return result
	}
	actor := jobs.RequestFromContext(ctx)
	nodeSnapshot := subscription.CloneNode(node)
	request := detection.ProbeRequest{NodeID: node.ID, Kind: "health", OptionsVersion: version, ActorUserID: actor.ActorUserID, ParentJobID: actor.ParentJobID}
	value, err := c.detector.Coordinator().Do(ctx, request, func(executionCtx context.Context, _ func(any)) (any, error) {
		copy := &Checker{detector: detector, testURL: c.testURL, concurrent: c.concurrent}
		result := copy.checkRaw(executionCtx, nodeSnapshot)
		result.StartedAt = detection.ProbeStartedAt(executionCtx)
		if result.Retryable {
			if result.Error != nil {
				return nil, result.Error
			}
			return nil, errors.New("healthcheck: probe deferred; retry later")
		}
		return result, executionCtx.Err()
	}, nil)
	if err != nil {
		return &Result{Node: node, Error: err, OptionsVersion: version, ProbeKind: "health", Retryable: true}
	}
	result := *value.(*Result)
	result.Node = node
	result.OptionsVersion = version
	result.ProbeKind = "health"
	return &result
}
