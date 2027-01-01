package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/taliove/proxyhub/internal/aggregator"
	"github.com/taliove/proxyhub/internal/store"
	"github.com/taliove/proxyhub/internal/subscription"
)

// 使用真实聚合器和非零管理员 ID,避免旧的 owner=0 桩掩盖刷新互斥问题。
func airportMutationServer(t *testing.T) (*Server, *aggregator.Aggregator, UserScope) {
	t.Helper()
	s, st := newTestServer(t, nil)
	u, err := st.CreateUser("owner", "x", store.RoleSuperAdmin, false)
	if err != nil {
		t.Fatal(err)
	}
	s.cfg.HealthCheck.Concurrent = 1
	a := aggregator.New(s.cfg, nil, st, s.logger)
	s.nodes = a
	a.SetAirportTestConflictChecker(s.airportTestConflict)
	return s, a, UserScope{UserID: u.ID, Role: u.Role}
}

func airportMutationRequest(scope UserScope, id int64, body string) *http.Request {
	r := httptest.NewRequest(http.MethodPut, "/api/airports/"+strconv.FormatInt(id, 10), strings.NewReader(body))
	r.SetPathValue("id", strconv.FormatInt(id, 10))
	return r.WithContext(ContextWithUserScope(r.Context(), scope))
}

func TestAirportMutation_RenameSurvivesRefreshAndPurge(t *testing.T) {
	s, a, scope := airportMutationServer(t)
	ap, err := s.st.CreateManualAirportForUser(scope.UserID, "旧名")
	if err != nil {
		t.Fatal(err)
	}
	n := &subscription.Node{Name: "香港 01", Type: "trojan", Server: "example.com", Port: 443, Source: ap.Name}
	if err := a.ImportManualAirportNodes(context.Background(), ap, []*subscription.Node{n}); err != nil {
		t.Fatal(err)
	}
	before := a.NodesForUser(scope.UserID)
	w := httptest.NewRecorder()
	s.handleUpdateAirport(w, airportMutationRequest(scope, ap.ID, `{"name":"新名","abbr":"NEW"}`))
	if w.Code != http.StatusOK {
		t.Fatalf("rename: %d %s", w.Code, w.Body.String())
	}
	if len(before) != 1 || before[0].Source != "shared" || len(before[0].OriginIDs) != 1 || before[0].OriginIDs[0] != ap.ID {
		t.Fatal("rename mutated a previously published snapshot")
	}
	assertActive := func() {
		t.Helper()
		pool := a.NodesForUser(scope.UserID)
		view := s.personalNodeView(pool, scope.UserID)
		if len(pool) != 1 || pool[0].ID != before[0].ID || view[0].Source != "新名" || pool[0].Stale {
			t.Fatal("expected exactly one active node from the renamed manual airport")
		}
	}
	assertActive()
	jobID, _, _, err := a.StartRefreshJobForUser(scope.UserID, store.RefreshTriggerManual)
	if err != nil {
		t.Fatal(err)
	}
	waitAirportMutationJob(t, s.st, jobID)
	assertActive()
	if _, err := a.PurgeAirportNodesForUser(scope.UserID); err != nil {
		t.Fatal(err)
	}
	assertActive()
	db, err := s.st.LoadSharedNodesForAirport(ap.ID)
	if err != nil || len(db) != 1 || db[0].ID != before[0].ID || db[0].Stale {
		t.Fatalf("renamed node missing in database: count=%d err=%v", len(db), err)
	}
}

func TestAirportMutation_ConflictKeepsSourceAndExplainsFailure(t *testing.T) {
	s, a, scope := airportMutationServer(t)
	ap, err := s.st.CreateManualAirportForUser(scope.UserID, "原名")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.st.CreateManualAirportForUser(scope.UserID, "已存在"); err != nil {
		t.Fatal(err)
	}
	n := &subscription.Node{Name: "香港 01", Type: "trojan", Server: "example.com", Port: 443, Source: ap.Name}
	if err := a.ImportManualAirportNodes(context.Background(), ap, []*subscription.Node{n}); err != nil {
		t.Fatal(err)
	}
	for _, handler := range []http.HandlerFunc{s.handleUpdateAirport, s.handleCreateAirport} {
		w := httptest.NewRecorder()
		handler(w, airportMutationRequest(scope, ap.ID, `{"name":"已存在","source_type":"manual"}`))
		var body struct {
			Error string `json:"error"`
		}
		if w.Code != http.StatusConflict || json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Error == "" {
			t.Fatalf("want conflict with JSON error, got %d %s", w.Code, w.Body.String())
		}
	}
	if pool := s.personalNodeView(a.NodesForUser(scope.UserID), scope.UserID); len(pool) != 1 || pool[0].Source != ap.Name {
		t.Fatal("conflict changed the live node source")
	}
}

func waitAirportMutationJob(t *testing.T, st *store.Store, id int64) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rec, err := st.Jobs().Get(id)
		if err == nil && rec != nil && rec.Status != "running" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("job %d still running", id)
}

func TestAirportMutation_SingleRefreshConflictsWithFullAndFencesRename(t *testing.T) {
	s, a, scope := airportMutationServer(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer upstream.Close()
	ap, err := s.st.CreateAirportForUser(scope.UserID, "原名", upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	req := airportMutationRequest(scope, ap.ID, "")
	req.Method = http.MethodPost
	s.handleAirportRefresh(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("single refresh: %d %s", w.Code, w.Body.String())
	}
	defer func() {
		rows, err := s.st.Jobs().LoadRunning()
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			a.CancelRefreshForUser(row.UserID, row.Key)
			waitAirportMutationJob(t, s.st, row.ID)
		}
	}()
	owned, err := s.st.Jobs().HasRunningForUser(scope.UserID, "refresh", "airport-"+strconv.FormatInt(ap.ID, 10))
	if err != nil || !owned {
		t.Errorf("single refresh not owned by admin: %v", err)
	}
	w = httptest.NewRecorder()
	s.handleManualRefresh(w, req)
	if w.Code != http.StatusConflict {
		t.Errorf("full during single: status=%d, want 409", w.Code)
	}
	w = httptest.NewRecorder()
	s.handleUpdateAirport(w, airportMutationRequest(scope, ap.ID, `{"name":"改名"}`))
	if w.Code != http.StatusOK {
		t.Errorf("rename during single: status=%d, want 200", w.Code)
	}
	updated, err := s.st.GetAirportByID(ap.ID)
	if err != nil || updated.Revision <= ap.Revision {
		t.Fatalf("rename did not fence old snapshot: %+v %v", updated, err)
	}
}
