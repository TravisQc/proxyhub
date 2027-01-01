package aggregator

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/taliove/proxyhub/internal/jobs"
	"github.com/taliove/proxyhub/internal/subscription"
)

// UpdateNodeTestResultVersioned publishes facts without changing source availability.
func (a *Aggregator) UpdateNodeTestResultVersioned(nodeID, mode, version string, effectiveAt time.Time, available bool, latency int, downMbps, upMbps float64, failReason, failDetail string) bool {
	if version != "" && version != "adapter-v1" && effectiveAt.IsZero() {
		return false
	}
	node, err := a.st.GetSharedNode(nodeID)
	if err != nil {
		return false
	}
	node = subscription.CloneNode(node)
	if version == "" {
		version = "adapter-v1"
	}
	if effectiveAt.IsZero() {
		effectiveAt = time.Now()
	}
	if mode == "bandwidth" {
		node.BandwidthDownMbps, node.BandwidthUpMbps, node.BandwidthCheck = downMbps, upMbps, effectiveAt
	} else {
		node.Available, node.Latency, node.DetectionLastCheck = available, latency, effectiveAt
		node.DetectionKind = subscription.DetectionKindHealth
		if mode == "real" {
			node.DetectionKind = subscription.DetectionKindReal
		}
		node.DetectionFailReason, node.DetectionFailDetail = failReason, failDetail
		if available {
			node.DetectionFailReason, node.DetectionFailDetail = "", ""
		}
	}
	if err := a.st.SaveSharedNodeDetectionResult(node, mode, version, effectiveAt); err != nil {
		a.logger.Error("save shared node result failed", "node_id", nodeID, "error", err)
		return false
	}
	if err := a.reloadSharedPool(); err != nil {
		a.logger.Error("reload shared observation failed", "error", err)
		return false
	}
	return true
}

type automaticHealthKind struct{ agg *Aggregator }

func (*automaticHealthKind) Name() string    { return "automatic_health" }
func (*automaticHealthKind) Resumable() bool { return false }
func (k *automaticHealthKind) Run(ctx context.Context, params json.RawMessage, _ string, _ func(json.RawMessage), _ func(string)) error {
	var airportID int64
	if err := json.Unmarshal(params, &airportID); err != nil {
		return err
	}
	nodes, err := k.agg.st.LoadSharedNodesForAirport(airportID)
	if err != nil {
		return err
	}
	_, probeErr := k.agg.checkHealthMeasurements(ctx, &runLog{}, nodes)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return probeErr
}

func (a *Aggregator) scheduleAirportDetection(ctx context.Context, airportID int64) {
	airport, err := a.st.GetAirportByID(airportID)
	if err != nil || !airport.Enabled {
		return
	}
	params, _ := json.Marshal(airportID)
	request := jobs.RequestFromContext(ctx)
	if request.Scope == "" {
		request.ActorUserID = airport.UserID
	}
	request.Scope = jobs.ScopePrivate
	if _, _, err := a.refreshJobs.OpenIDForceScoped(request, airport.UserID, "automatic_health", strconv.FormatInt(airportID, 10), params); err != nil {
		a.logger.Warn(fmt.Sprintf("schedule automatic health failed for airport %d", airportID), "error", err)
	}
}

// CancelAutomaticHealthForUser detaches the private parent from shared measurements.
func (a *Aggregator) CancelAutomaticHealthForUser(owner int64, key string) bool {
	return a.refreshJobs.CancelFor(owner, "automatic_health", key)
}
