package server

import (
	"errors"
	"fmt"
	"strings"

	"github.com/taliove/proxyhub/internal/detection"
	"github.com/taliove/proxyhub/internal/healthcheck"
	"github.com/taliove/proxyhub/internal/nodemon"
	"github.com/taliove/proxyhub/internal/store"
	"github.com/taliove/proxyhub/internal/subscription"
)

// PersistSharedProbeResult publishes a completed execution independently of its
// private waiters. Execution metadata is authoritative; no requester identity,
// source name, subscription URL or private node presentation is stored here.
func (s *Server) PersistSharedProbeResult(info detection.ProbeInfo, value any) (err error) {
	defer func() {
		if err != nil {
			s.logger.Error("persist shared probe failed", "node_id", info.NodeID, "kind", info.Kind, "error", err)
		}
	}()
	if !strings.HasPrefix(info.NodeID, "node_") || info.OptionsVersion == "" || info.StartedAt.IsZero() || info.CompletedAt.IsZero() {
		return errors.New("shared probe metadata is incomplete")
	}
	switch result := value.(type) {
	case detection.TestResult:
		if result.Retryable || result.Cancelled {
			return errors.New("shared test did not produce a measurement")
		}
		result.StartedAt, result.CheckedAt = info.StartedAt, info.CompletedAt
		result.OptionsVersion, result.ProbeKind = info.OptionsVersion, info.Kind
		if result.Mode == "" {
			result.Mode = info.Kind
		}
		if info.Kind == "baseline_down" && result.Mode == "bandwidth" {
			previous, err := s.st.GetSharedNode(info.NodeID)
			if err != nil {
				return err
			}
			result.UpMbps = previous.BandwidthUpMbps
			if result.UpMbps > 0 || result.MinUpMbps == 0 {
				result.Available = result.Available && result.DownMbps >= result.MinDownMbps && result.UpMbps >= result.MinUpMbps
			}
		}
		if err := s.st.SaveTestResult(info.NodeID, "", "", result); err != nil {
			return err
		}
		return s.persistProbeAvailability(info, result)
	case []detection.Result:
		results := append([]detection.Result(nil), result...)
		for i := range results {
			if results[i].Retryable || results[i].Cancelled {
				return errors.New("shared target test did not produce a measurement")
			}
			results[i].NodeKey = info.NodeID
			results[i].StartedAt, results[i].CheckedAt = info.StartedAt, info.CompletedAt
			results[i].OptionsVersion, results[i].ProbeKind = info.OptionsVersion, info.Kind
		}
		if err := s.st.SaveDetectionResults(results, "", ""); err != nil {
			return err
		}
		return s.st.RecomputeNodeTags(info.NodeID)
	case detection.ExamReport:
		if result.Retryable || result.Cancelled {
			return errors.New("shared exam did not produce a measurement")
		}
		result.StartedAt, result.CheckedAt = info.StartedAt, info.CompletedAt
		result.OptionsVersion, result.ProbeKind = info.OptionsVersion, info.Kind
		if result.Stability != nil {
			if err := s.st.SaveExamHistory(info.NodeID, result); err != nil {
				return err
			}
		} else if err := s.st.SaveSharedNodeFact(info.NodeID, "probe:"+info.Kind, info.OptionsVersion, info.StartedAt, info.CompletedAt, result); err != nil {
			return err
		}
		if result.Source == detection.ExamSourceBackfill {
			var targets []detection.Result
			if result.Unlock != nil {
				for _, target := range result.Unlock.Results {
					target.NodeKey = info.NodeID
					target.StartedAt, target.CheckedAt = info.StartedAt, info.CompletedAt
					target.OptionsVersion = info.OptionsVersion
					targets = append(targets, target)
				}
			}
			available := result.Egress != nil && !detection.ExamEgressAllFailed(result.Egress)
			latency := 0
			if result.Stability != nil {
				latency = int(result.Stability.MedianMs)
			}
			targets = append(targets, detection.Result{NodeKey: info.NodeID, TargetName: "connectivity", Available: available, Latency: latency, StartedAt: info.StartedAt, CheckedAt: info.CompletedAt, OptionsVersion: info.OptionsVersion})
			if err := s.st.SaveDetectionResults(targets, "", ""); err != nil {
				return err
			}
			if err := s.persistProbeAvailability(info, detection.TestResult{Mode: "real", Available: available, Latency: latency}); err != nil {
				return err
			}
		}
		return s.st.RecomputeNodeTags(info.NodeID)
	case *healthcheck.Result:
		if result == nil || result.Retryable || detection.ProbeDeferred(result.Error) {
			return errors.New("shared health test did not produce a measurement")
		}
		mode := "quick"
		if result.RealChecked {
			mode = "real"
		}
		if err := s.persistProbeAvailability(info, detection.TestResult{Mode: mode, Available: result.Available, Latency: result.Latency, FailReason: result.FailReason}); err != nil {
			return err
		}
		return s.st.RecordHealth([]store.HealthRecord{{NodeKey: info.NodeID, Available: result.Available, LatencyMS: result.Latency, StartedAt: info.StartedAt, CheckedAt: info.CompletedAt, OptionsVersion: info.OptionsVersion}})
	case nodemon.Sample:
		return s.st.SaveMonitorSampleVersioned(info.NodeID, result.OK, result.LatencyMs, info.StartedAt, info.CompletedAt, info.OptionsVersion)
	default:
		return fmt.Errorf("unsupported shared probe result %T", value)
	}
}

func (s *Server) persistProbeAvailability(info detection.ProbeInfo, result detection.TestResult) error {
	node := &subscription.Node{ID: info.NodeID}
	if result.Mode == "bandwidth" {
		node.BandwidthDownMbps, node.BandwidthUpMbps, node.BandwidthCheck = result.DownMbps, result.UpMbps, info.StartedAt
	} else {
		node.Available, node.Latency = result.Available, result.Latency
		node.LastCheck, node.DetectionLastCheck = info.StartedAt, info.StartedAt
		node.DetectionKind = subscription.DetectionKindHealth
		if result.Mode == "real" {
			node.DetectionKind = subscription.DetectionKindReal
		}
		node.DetectionFailReason, node.DetectionFailDetail = result.FailReason, result.Error
	}
	return s.st.SaveSharedNodeDetectionResult(node, result.Mode, info.OptionsVersion, info.StartedAt)
}
