package detection

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/taliove/proxyhub/internal/jobs"
	"github.com/taliove/proxyhub/internal/subscription"
)

type probeOptionsContextKey struct{}

// Do submits shared work and detaches only this waiter on cancellation.
func (c *Coordinator) Do(ctx context.Context, request ProbeRequest, run ProbeRunner, receive func(json.RawMessage)) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	handle, err := c.Submit(request, run)
	if err != nil {
		return nil, err
	}
	replay, live, closeSubscription := handle.Subscribe()
	defer closeSubscription()
	if receive != nil {
		for _, event := range replay {
			receive(event)
		}
	}
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case event, ok := <-live:
			if !ok {
				return handle.Wait(ctx)
			}
			if receive != nil {
				receive(event)
			}
		}
	}
}

// ProbeOptionsVersion includes settings that can alter a measurement.
func (d *Detector) ProbeOptionsVersion(extra any) (string, error) {
	_, version, err := d.ProbeSnapshot(extra)
	return version, err
}

func sharedDetectorValue[T any](ctx context.Context, d *Detector, node *subscription.Node, kind string, extra any, run func(context.Context, *Detector, *subscription.Node, func(any)) T, receive func(json.RawMessage)) (T, string, error) {
	var zero T
	if node == nil {
		return zero, "", fmt.Errorf("detection: missing node")
	}
	snapshot, version, err := d.ProbeSnapshot(extra)
	if err != nil {
		return zero, "", err
	}
	runTracked := func(ctx context.Context, node *subscription.Node, emit func(any)) (T, error) {
		ctx = context.WithValue(ctx, probeOptionsContextKey{}, version)
		state, _ := ctx.Value(probeDeferralContextKey{}).(*probeDeferral)
		if state == nil {
			trackedCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			state = &probeDeferral{cancel: cancel}
			ctx = trackedCtx
			ctx = context.WithValue(ctx, probeDeferralContextKey{}, state)
		}
		result := run(ctx, snapshot, node, func(value any) {
			if state.failure() == nil && ctx.Err() == nil {
				emit(value)
			}
		})
		if err := state.failure(); err != nil {
			return zero, err
		}
		if err := probeValueFailure(result); err != nil {
			return zero, err
		}
		return result, nil
	}
	if node.ID == "" || ctx.Value(executionContextKey{}) != nil {
		result, err := runTracked(ctx, subscription.CloneNode(node), func(value any) {
			if receive != nil {
				data, err := json.Marshal(value)
				if err == nil {
					receive(data)
				}
			}
		})
		return result, version, err
	}
	actor := jobs.RequestFromContext(ctx)
	nodeSnapshot := subscription.CloneNode(node)
	request := ProbeRequest{NodeID: node.ID, Kind: kind, OptionsVersion: version, ActorUserID: actor.ActorUserID, ParentJobID: actor.ParentJobID}
	value, err := d.probeCoordinator().Do(ctx, request, func(executionCtx context.Context, emit func(any)) (any, error) {
		result, err := runTracked(executionCtx, nodeSnapshot, func(value any) { emit(publicProbeValue(value)) })
		if err != nil {
			return nil, err
		}
		return publicProbeValue(result), executionCtx.Err()
	}, receive)
	if err != nil {
		return zero, version, err
	}
	result, ok := value.(T)
	if !ok {
		return zero, version, fmt.Errorf("detection: incompatible shared result")
	}
	return publicProbeValue(result), version, nil
}

func (d *Detector) sharedTest(ctx context.Context, node *subscription.Node, kind string, extra any, run func(context.Context, *Detector, *subscription.Node, func(any)) TestResult, onSample func(Sample)) TestResult {
	result, version, err := sharedDetectorValue(ctx, d, node, kind, extra, func(ctx context.Context, snapshot *Detector, node *subscription.Node, emit func(any)) TestResult {
		startedAt := ProbeStartedAt(ctx)
		if startedAt.IsZero() {
			startedAt = time.Now()
		}
		result := run(ctx, snapshot, node, emit)
		result.StartedAt = startedAt
		result.CheckedAt = time.Now()
		if result.Retryable || probeDeferredText(result.Error) || ctx.Err() != nil {
			result.Retryable = true
			result.CheckedAt = time.Time{}
		}
		return result
	}, func(raw json.RawMessage) {
		var sample Sample
		if onSample != nil && json.Unmarshal(raw, &sample) == nil {
			onSample(sample)
		}
	})
	result.OptionsVersion = version
	result.ProbeKind = kind
	if err != nil {
		result.Error = err.Error()
		result.FailReason = ClassifyFailure(err)
		result.Retryable = true
		result.Cancelled = errors.Is(err, context.Canceled)
	}
	return result
}

func (d *Detector) TestNode(ctx context.Context, node *subscription.Node, mode string) TestResult {
	return d.sharedTest(ctx, node, mode, nil, func(ctx context.Context, snapshot *Detector, node *subscription.Node, _ func(any)) TestResult {
		return snapshot.TestNodeRaw(ctx, node, mode)
	}, nil)
}

func (d *Detector) TestHealthTarget(ctx context.Context, node *subscription.Node, url string) TestResult {
	return d.sharedTest(ctx, node, "health_target", url, func(ctx context.Context, snapshot *Detector, node *subscription.Node, _ func(any)) TestResult {
		return snapshot.TestHealthTargetRaw(ctx, node, url)
	}, nil)
}

func (d *Detector) TestBaselineDown(ctx context.Context, node *subscription.Node) TestResult {
	return d.sharedTest(ctx, node, "baseline_down", nil, func(ctx context.Context, snapshot *Detector, node *subscription.Node, _ func(any)) TestResult {
		return snapshot.TestBaselineDownRaw(ctx, node)
	}, nil)
}

func (d *Detector) TestSpeedtest(ctx context.Context, node *subscription.Node) TestResult {
	return d.sharedTest(ctx, node, "speedtest", nil, func(ctx context.Context, snapshot *Detector, node *subscription.Node, _ func(any)) TestResult {
		return snapshot.TestSpeedtestRaw(ctx, node)
	}, nil)
}

func (d *Detector) TestSpeedtestStream(ctx context.Context, node *subscription.Node, onSample func(Sample)) TestResult {
	return d.sharedTest(ctx, node, "speedtest_stream", nil, func(ctx context.Context, snapshot *Detector, node *subscription.Node, emit func(any)) TestResult {
		return snapshot.TestSpeedtestStreamRaw(ctx, node, func(sample Sample) { emit(sample) })
	}, onSample)
}

func (d *Detector) TestBandwidthStream(ctx context.Context, node *subscription.Node, onSample func(Sample)) TestResult {
	return d.sharedTest(ctx, node, "bandwidth", nil, func(ctx context.Context, snapshot *Detector, node *subscription.Node, emit func(any)) TestResult {
		return snapshot.TestBandwidthStreamRaw(ctx, node, func(sample Sample) { emit(sample) })
	}, onSample)
}

func (d *Detector) detectNode(ctx context.Context, node *subscription.Node, targets []Target) []Result {
	targets = cloneTargets(targets)
	results, version, err := sharedDetectorValue(ctx, d, node, "unlock", targets, func(ctx context.Context, snapshot *Detector, node *subscription.Node, _ func(any)) []Result {
		startedAt := ProbeStartedAt(ctx)
		if startedAt.IsZero() {
			startedAt = time.Now()
		}
		results := snapshot.detectNodeRaw(ctx, node, targets)
		now := time.Now()
		for i := range results {
			results[i].CheckedAt = now
			results[i].StartedAt = startedAt
			if results[i].Retryable || probeDeferredText(results[i].Error) || ctx.Err() != nil {
				results[i].Retryable = true
				results[i].CheckedAt = time.Time{}
			}
		}
		return results
	}, nil)
	if err != nil {
		results = make([]Result, len(targets))
		for i, target := range targets {
			results[i] = Result{NodeKey: node.NodeKey(), TargetName: target.Name, Error: err.Error(), Retryable: true, Cancelled: errors.Is(err, context.Canceled)}
		}
	}
	for i := range results {
		results[i].OptionsVersion = version
		results[i].ProbeKind = "unlock"
	}
	return results
}

func (d *Detector) sharedExam(ctx context.Context, node *subscription.Node, kind string, run func(context.Context, *Detector, *subscription.Node, func(ExamEvent)) ExamReport, emit func(ExamEvent)) ExamReport {
	report, version, err := sharedDetectorValue(ctx, d, node, kind, nil, func(ctx context.Context, snapshot *Detector, node *subscription.Node, publish func(any)) ExamReport {
		startedAt := ProbeStartedAt(ctx)
		if startedAt.IsZero() {
			startedAt = time.Now()
		}
		var deferredError atomic.Pointer[string]
		var completed atomic.Bool
		report := run(ctx, snapshot, node, func(event ExamEvent) {
			if event.Phase == "done" {
				completed.Store(true)
				return
			}
			if probeDeferredText(event.Error) {
				text := event.Error
				deferredError.CompareAndSwap(nil, &text)
			}
			publish(event)
		})
		report.CheckedAt = time.Now()
		report.StartedAt = startedAt
		report.OptionsVersion, _ = ctx.Value(probeOptionsContextKey{}).(string)
		report.ProbeKind = kind
		if report.Retryable || deferredError.Load() != nil || ctx.Err() != nil {
			report.Retryable = true
			if text := deferredError.Load(); text != nil {
				report.Error = *text
			}
			report.CheckedAt = time.Time{}
		}
		if completed.Load() && !report.Retryable && ctx.Err() == nil {
			publish(ExamEvent{Phase: "done", Report: &report})
		}
		return report
	}, func(raw json.RawMessage) {
		var event ExamEvent
		if emit != nil && json.Unmarshal(raw, &event) == nil {
			emit(event)
		}
	})
	report.OptionsVersion = version
	report.ProbeKind = kind
	if err != nil {
		report.Retryable = true
		report.Error = err.Error()
		report.Cancelled = errors.Is(err, context.Canceled)
		if emit != nil {
			if report.Cancelled {
				emit(ExamEvent{Phase: "cancelled"})
			} else {
				emit(ExamEvent{Phase: "error", Error: err.Error()})
			}
		}
	}
	return report
}

func (d *Detector) ExamStream(ctx context.Context, node *subscription.Node, emit func(ExamEvent)) ExamReport {
	return d.sharedExam(ctx, node, "exam", func(ctx context.Context, snapshot *Detector, node *subscription.Node, emit func(ExamEvent)) ExamReport {
		return snapshot.ExamStreamRaw(ctx, node, emit)
	}, emit)
}
func (d *Detector) ExamStreamBackfill(ctx context.Context, node *subscription.Node, emit func(ExamEvent)) ExamReport {
	return d.sharedExam(ctx, node, "exam_backfill", func(ctx context.Context, snapshot *Detector, node *subscription.Node, emit func(ExamEvent)) ExamReport {
		return snapshot.ExamStreamBackfillRaw(ctx, node, emit)
	}, emit)
}
func (d *Detector) ExamStreamSimplified(ctx context.Context, node *subscription.Node, emit func(ExamEvent)) ExamReport {
	return d.sharedExam(ctx, node, "exam_simplified", func(ctx context.Context, snapshot *Detector, node *subscription.Node, emit func(ExamEvent)) ExamReport {
		return snapshot.ExamStreamSimplifiedRaw(ctx, node, emit)
	}, emit)
}
func (d *Detector) ExamStreamEgressStability(ctx context.Context, node *subscription.Node, emit func(ExamEvent)) ExamReport {
	return d.sharedExam(ctx, node, "exam_stability", func(ctx context.Context, snapshot *Detector, node *subscription.Node, emit func(ExamEvent)) ExamReport {
		return snapshot.ExamStreamEgressStabilityRaw(ctx, node, emit)
	}, emit)
}

func cloneTargets(targets []Target) []Target {
	cloned := make([]Target, len(targets))
	for i, target := range targets {
		cloned[i] = target
		cloned[i].Headers = make(map[string]string, len(target.Headers))
		for key, value := range target.Headers {
			cloned[i].Headers[key] = value
		}
		cloned[i].ExpectStatus = append([]int(nil), target.ExpectStatus...)
		cloned[i].ResponseContains = append([]string(nil), target.ResponseContains...)
		cloned[i].ResponseExcludes = append([]string(nil), target.ResponseExcludes...)
	}
	return cloned
}
