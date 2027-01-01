package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/taliove/proxyhub/internal/detection"
	"github.com/taliove/proxyhub/internal/healthcheck"
	"github.com/taliove/proxyhub/internal/jobs"
	"github.com/taliove/proxyhub/internal/nodemon"
	"github.com/taliove/proxyhub/internal/subscription"
)

func TestSharedProbePersistence_DetachedWaitersStillPublish(t *testing.T) {
	srv, st, agg, admin, member, _, _, nodeID := sharedContractFixture(t)
	c := detection.NewCoordinator(1, 4, st.Jobs())
	t.Cleanup(c.Close)
	c.SetResultObserver(srv.PersistSharedProbeResult)
	started, finish := make(chan struct{}), make(chan struct{})
	run := func(ctx context.Context, _ func(any)) (any, error) {
		close(started)
		select {
		case <-finish:
			return detection.TestResult{Mode: "real", Available: true, Latency: 17}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	request := detection.ProbeRequest{NodeID: nodeID, Kind: "real", OptionsVersion: "detached-contract-v1", ActorUserID: admin}
	first, err := c.Submit(request, run)
	if err != nil {
		t.Fatal(err)
	}
	<-started
	request.ActorUserID = member
	second, err := c.Submit(request, run)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, handle := range []*detection.ProbeHandle{first, second} {
		if _, err := handle.Wait(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("private waiter cancellation=%v", err)
		}
	}
	close(finish)
	waitCtx, stop := context.WithTimeout(context.Background(), 3*time.Second)
	defer stop()
	if _, err := first.Wait(waitCtx); err != nil {
		t.Fatal(err)
	}
	facts, err := st.SharedNodeFacts(nodeID, "test:real", request.OptionsVersion)
	if err != nil || len(facts) != 1 {
		t.Fatalf("detached execution facts=%+v err=%v", facts, err)
	}
	info := detection.ProbeInfo{NodeID: nodeID, Kind: request.Kind, OptionsVersion: request.OptionsVersion, StartedAt: facts[0].EffectiveAt, CompletedAt: facts[0].FinishedAt}
	if err := srv.PersistSharedProbeResult(info, detection.TestResult{Mode: "real", Available: true, Latency: 17}); err != nil {
		t.Fatal(err)
	}
	facts, err = st.SharedNodeFacts(nodeID, "test:real", request.OptionsVersion)
	if err != nil || len(facts) != 1 {
		t.Fatalf("duplicate publication facts=%d err=%v", len(facts), err)
	}
	nodes := agg.Nodes()
	if len(nodes) != 1 || !nodes[0].Available || nodes[0].Latency != 17 {
		t.Fatalf("catalog did not observe independently published facts: %+v", nodes)
	}
}

func TestSharedProbePersistence_PublicResultsAndRejectedMeasurements(t *testing.T) {
	srv, st, _, _, _, _, _, nodeID := sharedContractFixture(t)
	now := time.Now()
	info := detection.ProbeInfo{NodeID: nodeID, Kind: "health", OptionsVersion: "public-health-v1", StartedAt: now, CompletedAt: now.Add(time.Second)}
	result := &healthcheck.Result{Node: &subscription.Node{Name: "private-source-name", RawLink: "https://example.com/private-subscription-token"}, Available: false, FailReason: detection.FailReasonRefused, Error: errors.New("https://example.com/private-subscription-token")}
	if err := srv.PersistSharedProbeResult(info, result); err != nil {
		t.Fatal(err)
	}
	facts, err := st.SharedNodeFacts(nodeID, "", info.OptionsVersion)
	if err != nil || len(facts) != 1 {
		t.Fatalf("health facts=%d err=%v", len(facts), err)
	}
	for _, fact := range facts {
		if strings.Contains(string(fact.Result), "private-") || !fact.EffectiveAt.Equal(now) {
			t.Fatalf("private data or incorrect execution time: %+v", fact)
		}
	}
	for _, value := range []any{detection.TestResult{Retryable: true}, detection.ExamReport{Cancelled: true}, []detection.Result{{Retryable: true}}, &healthcheck.Result{Retryable: true}} {
		if err := srv.PersistSharedProbeResult(info, value); err == nil {
			t.Fatalf("non-measurement %T accepted", value)
		}
	}
	info.Kind, info.OptionsVersion = "monitor_tcp", "public-monitor-v1"
	if err := srv.PersistSharedProbeResult(info, nodemon.Sample{OK: true, LatencyMs: 7}); err != nil {
		t.Fatal(err)
	}
	samples, err := st.ListMonitorSamples(nodeID, 10)
	if err != nil || len(samples) != 1 || !samples[0].CheckedAt.Equal(now) {
		t.Fatalf("monitor samples=%+v err=%v", samples, err)
	}
}

func TestSharedProbePersistence_DownOnlyKeepsMeasuredUpload(t *testing.T) {
	srv, st, agg, _, _, _, _, nodeID := sharedContractFixture(t)
	now := time.Now()
	if !agg.UpdateNodeTestResultVersioned(nodeID, "bandwidth", "previous-bandwidth-v1", now.Add(-time.Minute), true, 0, 50, 13, "", "") {
		t.Fatal("seed bandwidth failed")
	}
	info := detection.ProbeInfo{NodeID: nodeID, Kind: "baseline_down", OptionsVersion: "down-only-v1", StartedAt: now, CompletedAt: now.Add(time.Second)}
	if err := srv.PersistSharedProbeResult(info, detection.TestResult{Mode: "bandwidth", Available: true, DownMbps: 80, MinDownMbps: 5, MinUpMbps: 2}); err != nil {
		t.Fatal(err)
	}
	node, err := st.GetSharedNode(nodeID)
	if err != nil || node.BandwidthUpMbps != 13 || node.BandwidthDownMbps != 80 {
		t.Fatalf("down-only publication erased measured upload: %+v err=%v", node, err)
	}
}

func TestSharedContract_AttachmentFlagUsesActualActor(t *testing.T) {
	srv, st, _, admin, member, _, _, nodeID := sharedContractFixture(t)
	jobID, err := st.Jobs().InsertScoped(jobs.Request{Scope: jobs.ScopeShared, ActorUserID: admin}, 0, "shared_probe", nodeID+"/real/attachment-v1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Jobs().AttachRequest(jobID, jobs.Request{Scope: jobs.ScopeShared, ActorUserID: member}); err != nil {
		t.Fatal(err)
	}
	memberCookie, adminCookie := memberSession(t, srv, member), adminSession(t, srv, admin)
	for _, tc := range []struct {
		cookie *http.Cookie
		want   bool
	}{{memberCookie, true}, {adminCookie, false}} {
		w := serveAdminHTTP(t, srv, tc.cookie, "GET", fmt.Sprintf("/api/jobs/%d", jobID), nil)
		var info JobInfo
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &info) != nil || info.Attached != tc.want {
			t.Fatalf("actor attachment want=%v response=%d %s", tc.want, w.Code, w.Body.String())
		}
	}
	w := serveAdminHTTP(t, srv, adminCookie, "POST", "/api/admin/switch-user", map[string]any{"user_id": member})
	if w.Code != http.StatusOK {
		t.Fatalf("switch user=%d %s", w.Code, w.Body.String())
	}
	w = serveAdminHTTP(t, srv, adminCookie, "GET", fmt.Sprintf("/api/jobs/%d", jobID), nil)
	var info JobInfo
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &info) != nil || info.Attached {
		t.Fatalf("acting view borrowed target attachment: %d %s", w.Code, w.Body.String())
	}
}
