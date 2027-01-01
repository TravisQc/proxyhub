package server

import (
	"time"

	"github.com/taliove/proxyhub/internal/detection"
)

type versionedObservationWriter interface {
	UpdateNodeTestResultVersioned(nodeID, mode, version string, effectiveAt time.Time, available bool, latency int, downMbps, upMbps float64, failReason, failDetail string) bool
}

func (s *Server) writeTestObservation(userID int64, nodeID string, result detection.TestResult) {
	if result.Retryable {
		return
	}
	if writer, ok := s.nodes.(versionedObservationWriter); ok {
		writer.UpdateNodeTestResultVersioned(nodeID, result.Mode, result.OptionsVersion, result.StartedAt, result.Available, result.Latency, result.DownMbps, result.UpMbps, result.FailReason, result.Error)
		return
	}
	s.nodes.UpdateNodeTestResultForUser(userID, nodeID, result.Mode, result.Available, result.Latency, result.DownMbps, result.UpMbps, result.FailReason, result.Error)
}
