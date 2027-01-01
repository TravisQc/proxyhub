package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/taliove/proxyhub/internal/aggregator"
	"github.com/taliove/proxyhub/internal/detection"
	"github.com/taliove/proxyhub/internal/jobs"
	"github.com/taliove/proxyhub/internal/store"
	"github.com/taliove/proxyhub/internal/subscription"
)

// A real catalog plus real HTTP handlers guards the shared/private boundary.
func sharedContractFixture(t *testing.T) (*Server, *store.Store, *aggregator.Aggregator, int64, int64, *store.Airport, *store.Airport, string) {
	t.Helper()
	initial, st := newTestServer(t, nil)
	admin := seedSuperAdmin(t, st)
	member := seedQuotaUser(t, st, "shared-member", 10, 10)
	first, err := st.CreateAirportForUser(admin, "first-private-source", "https://example.com/admin-private-url")
	if err != nil {
		t.Fatal(err)
	}
	second, err := st.CreateManualAirportForUser(member, "second-private-source")
	if err != nil {
		t.Fatal(err)
	}
	n := &subscription.Node{Name: "HK shared", Type: "ss", Server: "node.example.com", Port: 443, Cipher: "aes-256-gcm", Password: "00000000-0000-0000-0000-000000000000", Region: "HK"}
	accepted, err := st.CommitAirportSnapshot(first.ID, first.Revision, []*subscription.Node{n})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CommitAirportSnapshot(second.ID, second.Revision, []*subscription.Node{n}); err != nil {
		t.Fatal(err)
	}
	initial.cfg.HealthCheck.LatencyThreshold = 5000
	agg := aggregator.New(initial.cfg, nil, st, initial.logger)
	srv := New(initial.cfg, st, agg, initial.webFS, initial.logger, initial.detectionService, initial.geo)
	return srv, st, agg, admin, member, first, second, accepted[0].ID
}

func TestSharedContract_SourceLifecycleAndDisablePrecedePersonalSelection(t *testing.T) {
	srv, st, agg, admin, member, first, second, id := sharedContractFixture(t)
	ep, err := st.CreateEndpointForUser(member, "private-endpoint")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateEndpointNodePicksForUser(member, ep.ID, string(mustSharedPicksJSON(t, id))); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSetting("subscription_monitor_enabled", "true"); err != nil {
		t.Fatal(err)
	}
	assertDelivered := func(want bool) {
		t.Helper()
		nodes := srv.filteredNodesWithPicks(agg.Nodes(), member, []store.NodePick{{Key: id, Alias: "private-alias"}})
		if (len(nodes) == 1) != want {
			t.Fatalf("deliverable=%d want present=%v, pool=%+v", len(nodes), want, agg.Nodes())
		}
	}
	if len(agg.Nodes()) != 1 {
		t.Fatal("identical configurations were not merged")
	}
	assertDelivered(true)
	if err := st.SetAirportEnabledForUser(admin, first.ID, false); err != nil {
		t.Fatal(err)
	}
	assertDelivered(true)
	if _, err := st.CommitAirportSnapshot(first.ID, first.Revision, []*subscription.Node{{Type: "ss", Server: "late.example.com", Port: 443, Cipher: "aes-256-gcm", Password: "00000000-0000-0000-0000-000000000000"}}); err == nil {
		t.Fatal("late disabled source was accepted")
	}
	if err := st.SetSharedNodeDisabled(id, true); err != nil {
		t.Fatal(err)
	}
	assertDelivered(false)
	if err := st.SetSharedNodeDisabled(id, false); err != nil {
		t.Fatal(err)
	}
	assertDelivered(true)
	if _, err := st.CommitAirportSnapshot(second.ID, second.Revision, nil); err != nil {
		t.Fatal(err)
	}
	assertDelivered(false)
	// A successful late observation cannot restore withdrawn supply.
	if !agg.UpdateNodeTestResultVersioned(id, "real", "contract-v1", time.Now(), true, 5, 0, 0, "", "") {
		t.Fatal("shared observation was not saved")
	}
	assertDelivered(false)
	restored, err := st.CommitAirportSnapshot(second.ID, second.Revision, []*subscription.Node{{Name: "renamed", Type: "ss", Server: "node.example.com", Port: 443, Cipher: "aes-256-gcm", Password: "00000000-0000-0000-0000-000000000000", Region: "HK"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(restored) != 1 || restored[0].ID != id {
		t.Fatal("returning configuration did not retain identity")
	}
	assertDelivered(true)
}

func TestSharedContract_AirportAssociationAndAdminPermissions(t *testing.T) {
	srv, st, _, admin, member, first, second, id := sharedContractFixture(t)
	cookie := memberSession(t, srv, member)
	w := serveAdminHTTP(t, srv, cookie, "GET", fmt.Sprintf("/api/nodes?airport_id=%d", second.ID), nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), id) {
		t.Fatalf("own second origin missing: %d %s", w.Code, w.Body.String())
	}
	for _, secret := range []string{first.URL, first.Name} {
		if strings.Contains(w.Body.String(), secret) {
			t.Fatalf("private source leaked: %q", secret)
		}
	}
	w = serveAdminHTTP(t, srv, cookie, "GET", fmt.Sprintf("/api/nodes?airport_id=%d", first.ID), nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("foreign origin query=%d", w.Code)
	}
	w = serveAdminHTTP(t, srv, cookie, "POST", "/api/endpoints/preview-conditions", map[string]any{"airport_ids": []int64{first.ID}})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("foreign origin condition preview=%d %s", w.Code, w.Body.String())
	}
	w = serveAdminHTTP(t, srv, cookie, "POST", "/api/endpoints/preview-conditions", map[string]any{"airport_ids": []int64{second.ID}})
	if w.Code != http.StatusOK {
		t.Fatalf("own origin condition preview=%d %s", w.Code, w.Body.String())
	}
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{"PUT", "/api/shared-nodes/" + id + "/disabled", map[string]any{"disabled": true}},
		{"POST", "/api/nodes/purge-airport", nil},
		{"PUT", "/api/settings/detection-targets", []any{}},
		{"POST", "/api/settings", map[string]any{"settings": map[string]string{"detection_concurrent": "99", "name_template": "private-change"}}},
	} {
		w = serveAdminHTTP(t, srv, cookie, tc.method, tc.path, tc.body)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s %s=%d body=%s", tc.method, tc.path, w.Code, w.Body.String())
		}
	}
	if _, err := st.GetUserSetting(member, "name_template"); err == nil {
		t.Fatal("partially authorized settings request mutated private settings")
	}
	w = serveAdminHTTP(t, srv, adminSession(t, srv, admin), "PUT", "/api/shared-nodes/"+id+"/disabled", map[string]any{"disabled": true})
	if w.Code != http.StatusOK {
		t.Fatalf("admin disable=%d %s", w.Code, w.Body.String())
	}
}

func TestSharedContract_ExplicitSelectionAndSharedCancellation(t *testing.T) {
	srv, _, _, _, member, _, _, id := sharedContractFixture(t)
	cookie := memberSession(t, srv, member)
	for _, path := range []string{"/api/nodes/exam/batch", "/api/nodes/stability/batch", "/api/nodes/speedtest/batch", "/api/nodes/latency/batch"} {
		w := serveAdminHTTP(t, srv, cookie, "POST", path, map[string]any{"node_keys": []string{}})
		if w.Code != http.StatusForbidden {
			t.Errorf("empty selection %s=%d %s", path, w.Code, w.Body.String())
		}
	}
	c := detection.NewCoordinator(1, 4, nil)
	defer c.Close()
	previous := detection.DefaultCoordinator()
	detection.SetDefaultCoordinator(c)
	t.Cleanup(func() { detection.SetDefaultCoordinator(previous) })
	handle, err := c.Submit(detection.ProbeRequest{NodeID: id, Kind: "real", OptionsVersion: "contract"}, func(ctx context.Context, _ func(any)) (any, error) { <-ctx.Done(); return nil, ctx.Err() })
	if err != nil {
		t.Fatal(err)
	}
	w := serveAdminHTTP(t, srv, cookie, "POST", "/api/jobs/shared_probe/"+id+"%2Freal%2Fcontract/cancel", nil)
	if w.Code != http.StatusForbidden {
		t.Fatalf("member shared cancel=%d %s", w.Code, w.Body.String())
	}
	if !c.Cancel(id, "real", "contract") {
		t.Fatal("probe was terminated by unauthorized cancellation")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := handle.Wait(ctx); err == nil {
		t.Fatal("admin cancellation was not observed")
	}
}

func TestSharedContract_ConcurrentPrivateViewsDoNotMutateCatalog(t *testing.T) {
	srv, st, agg, admin, member, _, _, id := sharedContractFixture(t)
	if err := st.SetNodeOverrideForUser(admin, id, "", "JP"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetNodeOverrideForUser(member, id, "", "SG"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for _, tc := range []struct {
		uid    int64
		region string
	}{{admin, "JP"}, {member, "SG"}} {
		wg.Add(1)
		go func(uid int64, region string) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				view := srv.personalNodeView(agg.Nodes(), uid)
				if len(view) != 1 || view[0].Region != region {
					t.Errorf("private region corrupted: %+v", view)
					return
				}
				view[0].Name = "private-name"
			}
		}(tc.uid, tc.region)
	}
	wg.Wait()
	if n := agg.Nodes()[0]; n.Region != "HK" || n.Name == "private-name" {
		t.Fatalf("private view mutated shared catalog: %+v", n)
	}
}

func TestSharedContract_ScheduledCancellationRequiresSuperAdmin(t *testing.T) {
	srv, st, agg, admin, member, _, _, id := sharedContractFixture(t)
	started, stopped := make(chan struct{}), make(chan struct{})
	runner := func(ctx context.Context, _ *subscription.Node, _ func(detection.ExamEvent)) detection.ExamReport {
		close(started)
		<-ctx.Done()
		close(stopped)
		return detection.ExamReport{}
	}
	srv.batchExamJobs = detection.NewBatchExamJobManager(runner, nil, nil, detection.WithBatchExamJobStore(st.Jobs()))
	key, err := srv.batchExamJobs.StartScheduled([]string{id}, agg.Nodes(), detection.BatchExamModeSimplified)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.batchExamJobs.CancelScheduled(key) })
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("scheduled parent did not start")
	}
	path := "/api/jobs/scheduled_batch_exam/" + key + "/cancel"
	w := serveAdminHTTP(t, srv, memberSession(t, srv, member), "POST", path, nil)
	if w.Code != http.StatusForbidden {
		t.Fatalf("member scheduled cancel=%d %s", w.Code, w.Body.String())
	}
	select {
	case <-stopped:
		t.Fatal("unauthorized request stopped the scheduled parent")
	default:
	}
	w = serveAdminHTTP(t, srv, adminSession(t, srv, admin), "POST", path, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("admin scheduled cancel=%d %s", w.Code, w.Body.String())
	}
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("authorized cancellation did not stop the scheduled parent")
	}
}

func TestSharedContract_LateAttachedParentCanReadSharedExamResult(t *testing.T) {
	srv, st, _, admin, member, _, _, nodeID := sharedContractFixture(t)
	parentA, err := st.Jobs().InsertForUser(admin, "exam", nodeID, nil)
	if err != nil {
		t.Fatal(err)
	}
	const version = "shared-results-contract-v1"
	params, err := json.Marshal(detection.ProbeRequest{NodeID: nodeID, Kind: "exam", OptionsVersion: version})
	if err != nil {
		t.Fatal(err)
	}
	child, err := st.Jobs().InsertScoped(jobs.Request{Scope: jobs.ScopeShared, ActorUserID: admin, ParentJobID: parentA}, 0, "shared_probe", nodeID+"/exam/"+version, params)
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	parentB, err := st.Jobs().InsertForUser(member, "exam", nodeID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Jobs().AttachRequest(child, jobs.Request{Scope: jobs.ScopeShared, ActorUserID: member, ParentJobID: parentB}); err != nil {
		t.Fatal(err)
	}
	report := detection.ExamReport{StartedAt: started, CheckedAt: time.Now(), OptionsVersion: version, ProbeKind: "exam", Stability: &detection.StabilityMetrics{}}
	if err := st.SaveExamHistoryWithJobForUser(admin, nodeID, report, parentA); err != nil {
		t.Fatal(err)
	}
	for _, jobID := range []int64{child, parentA, parentB} {
		if err := st.Jobs().Finish(jobID, jobs.StatusDone); err != nil {
			t.Fatal(err)
		}
	}
	cookie := memberSession(t, srv, member)
	w := serveAdminHTTP(t, srv, cookie, "GET", fmt.Sprintf("/api/jobs/%d/result", parentB), nil)
	if w.Code != http.StatusOK {
		t.Fatalf("attached result=%d %s", w.Code, w.Body.String())
	}
	var result JobResultResponse
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Reports) != 1 || result.Reports[0].Fallback || result.Reports[0].Entry.JobID != 0 || !result.Reports[0].Entry.Report.StartedAt.Equal(started) {
		t.Fatalf("shared execution result missing or exposes a private parent: %+v", result)
	}
	w = serveAdminHTTP(t, srv, cookie, "GET", fmt.Sprintf("/api/jobs/%d/result", parentA), nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("foreign parent result=%d", w.Code)
	}
}

func TestSharedContract_SharedJobsOmitPrivateAttribution(t *testing.T) {
	srv, st, _, admin, member, _, _, id := sharedContractFixture(t)
	params, _ := json.Marshal(map[string]string{"node_id": id, "kind": "real", "options_version": "contract"})
	jobID, err := st.Jobs().InsertScoped(jobs.Request{Scope: jobs.ScopeShared, ActorUserID: admin, ParentJobID: 8181}, 0, "shared_probe", id+"/real/contract", params)
	if err != nil {
		t.Fatal(err)
	}
	w := serveAdminHTTP(t, srv, memberSession(t, srv, member), "GET", fmt.Sprintf("/api/jobs/%d", jobID), nil)
	if w.Code != http.StatusOK {
		t.Fatalf("shared job inaccessible: %d %s", w.Code, w.Body.String())
	}
	for _, secret := range []string{"actor_user_id", "parent_job_id", "requester_user_id", "admin-private-url", "first-private-source"} {
		if strings.Contains(w.Body.String(), secret) {
			t.Fatalf("shared job leaked %q", secret)
		}
	}
}

func mustSharedPicksJSON(t *testing.T, id string) []byte {
	t.Helper()
	data, err := json.Marshal([]store.NodePick{{Key: id, Alias: "private-alias"}})
	if err != nil {
		t.Fatal(err)
	}
	return data
}
