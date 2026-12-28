package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/taliove/proxyhub/internal/airporttest"
	"github.com/taliove/proxyhub/internal/poolops"
	"github.com/taliove/proxyhub/internal/store"
	"github.com/taliove/proxyhub/internal/subscription"
)

func TestHandleAirportTest_OwnerShard(t *testing.T) {
	srv, st := newTestServer(t, nil)
	a, err := st.CreateManualAirportForUser(7, "同名")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateManualAirportForUser(8, a.Name); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveNodePool([]*subscription.Node{
		{Name: "本用户", UserID: 7, Source: a.Name, Server: "example.com", Port: 1},
		{Name: "其他用户", UserID: 8, Source: a.Name, Server: "example.com", Port: 2},
		{Name: "下架", UserID: 7, Source: a.Name, Server: "example.com", Port: 3, Stale: true, LastSeen: time.Now()},
		{Name: "其他机场", UserID: 7, Source: "其他", Server: "example.com", Port: 4},
	}); err != nil {
		t.Fatal(err)
	}
	replaceAirportTestRuntime(t, srv, st, stubProbeChecker{}, poolops.NewStoreAdapter(st, nil))
	path := fmt.Sprintf("/api/airports/%d/test", a.ID)
	request := func(method, suffix string, scope UserScope, handler http.HandlerFunc) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path+suffix, nil)
		r.SetPathValue("id", fmt.Sprint(a.ID))
		w := httptest.NewRecorder()
		handler(w, r.WithContext(ContextWithUserScope(r.Context(), scope)))
		return w
	}
	w := request(http.MethodPost, "", UserScope{UserID: 1, Role: store.RoleSuperAdmin, ActingUserID: 7}, srv.handleAirportTest)
	var resp struct {
		JobID int64 `json:"jobId"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &resp) != nil || resp.JobID == 0 {
		t.Fatalf("POST: %d %s", w.Code, w.Body.String())
	}
	waitAirportTestJob(t, st, resp.JobID)
	job, err := st.Jobs().Get(resp.JobID)
	if err != nil || job == nil || job.UserID != 7 {
		t.Errorf("job = %+v, error = %v, want owner 7", job, err)
	}
	run := waitAirportTestRun(t, st, resp.JobID)
	var dims airporttest.ScoreDimensions
	if err := json.Unmarshal([]byte(run.DimensionsJSON), &dims); err != nil {
		t.Fatal(err)
	}
	if run.AirportID != a.ID || dims.TotalNodes != 1 || len(dims.SampledNodes) != 1 || dims.SampledNodes[0].Name != "本用户" {
		t.Errorf("unexpected probe scope: %+v", run)
	}
	other := UserScope{UserID: 8, Role: store.RoleUser}
	if w := request(http.MethodGet, "/runs", other, srv.handleListAirportTestRuns); w.Code != http.StatusNotFound {
		t.Errorf("foreign list: %d", w.Code)
	}
	if w := request(http.MethodGet, fmt.Sprintf("/runs/%d", run.ID), other, srv.handleGetAirportTestRun); w.Code != http.StatusNotFound {
		t.Errorf("foreign report: %d", w.Code)
	}
	if w := request(http.MethodPost, "", other, srv.handleAirportTest); w.Code != http.StatusNotFound {
		t.Errorf("foreign POST: %d", w.Code)
	}
}

type scopedProbeNodes struct {
	*fakeNodes
	owners []int64
}

func (n *scopedProbeNodes) UpdateNodeTestResultForUser(userID int64, _, _ string, _ bool, _ int, _, _ float64, _, _ string) bool {
	n.owners = append(n.owners, userID)
	return true // 不修改旧指针,同生产池的替换写回语义。
}

func TestHandleEndpointTestProbe_SnapshotOwner(t *testing.T) {
	pool := endpointTestPool()[:1]
	srv, st := newEndpointTestServer(t, pool)
	nodes := &scopedProbeNodes{fakeNodes: srv.nodes.(*fakeNodes)}
	srv.nodes, srv.probeChecker = nodes, stubProbeChecker{}
	h := srv.Handler()
	cookie := authCookie(t, h)
	ep, err := st.CreateEndpointForUser(1, "probe")
	if err != nil {
		t.Fatal(err)
	}
	w := doEndpointRequest(t, h, cookie, http.MethodPost, fmt.Sprintf("/api/endpoints/%d/test/probe", ep.ID), "")
	if w.Code != http.StatusOK {
		t.Fatalf("POST: %d %s", w.Code, w.Body.String())
	}
	pollProbeRun(t, h, cookie, ep.ID, decodeProbeRunView(t, w).RunID)
	if len(nodes.owners) != 1 || nodes.owners[0] != ep.UserID || pool[0].Latency != 100 || pool[0].UserID != 0 {
		t.Fatalf("writeback owners=%v, original latency=%d user=%d", nodes.owners, pool[0].Latency, pool[0].UserID)
	}
}
