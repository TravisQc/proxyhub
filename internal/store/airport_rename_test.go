package store

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/taliove/proxyhub/internal/subscription"
)

func TestAirportRenameMigratesOwnedSources(t *testing.T) {
	s := newTestStore(t)
	a, err := s.CreateManualAirportForUser(7, "旧名")
	if err != nil {
		t.Fatal(err)
	}
	const newName = `新"名`
	for _, name := range []string{a.Name, newName} {
		if _, err := s.CreateManualAirportForUser(8, name); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SaveNodePool([]*subscription.Node{
		{UserID: 7, Source: a.Name, Name: "在架", Server: "example.com", Port: 1, Available: true, Latency: 42, DetectionKind: "real"},
		{UserID: 7, Source: a.Name, Name: "下架", Server: "example.com", Port: 2, Stale: true, LastSeen: time.Now()},
		{UserID: 7, Source: "旧名2", Server: "example.com", Port: 3},
		{UserID: 8, Source: a.Name, Server: "example.com", Port: 4},
		{UserID: 0, Source: a.Name, Server: "example.com", Port: 5},
	}); err != nil {
		t.Fatal(err)
	}
	want, err := s.LoadNodePool()
	if err != nil || len(want) != 5 {
		t.Fatalf("seed pool: len=%d, err=%v", len(want), err)
	}
	want[0].Source, want[1].Source = newName, newName
	if _, err := s.db.Exec(`INSERT INTO node_health (node_key, name, source, available, latency_ms) VALUES (?, ?, ?, 1, 42)`, want[0].NodeKey(), want[0].Name, a.Name); err != nil {
		t.Fatal(err)
	}
	const raw = `{"airports":["旧名2","旧名","旧名"],"keyword":"旧名","extra":{"key":"旧名"}}`
	conditions := []struct {
		owner int64
		raw   string
	}{
		{7, raw}, {8, raw}, {0, raw}, {7, ""},
		{7, `{"airports":["旧名2"], "keyword":"旧名"}`},
		{7, `{"airports":["旧名",1]}`},
	}
	unchanged := make(map[int64]string)
	for _, tc := range conditions {
		ep, err := s.CreateEndpointForUser(tc.owner, "范围")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.UpdateEndpointConditions(ep.ID, tc.raw); err != nil {
			t.Fatal(err)
		}
		if tc.owner != 7 || tc.raw != raw {
			unchanged[ep.ID] = tc.raw
		}
	}

	// 旧调用只跳过请求人的属主校验,不能跨实际属主改来源。
	if err := s.UpdateAirport(a.ID, newName, "", "NEW"); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadNodePool()
	if err != nil || len(got) != len(want) {
		t.Fatalf("load pool: len=%d, err=%v", len(got), err)
	}
	for i, n := range got {
		if !reflect.DeepEqual(n, want[i]) {
			t.Errorf("node %d: got %+v, want %+v", i, n, want[i])
		}
	}
	var history string
	if err := s.db.QueryRow(`SELECT source FROM node_health`).Scan(&history); err != nil || history != a.Name {
		t.Errorf("history source = %q, err=%v", history, err)
	}
	eps, err := s.ListEndpoints()
	if err != nil || len(eps) != len(conditions) {
		t.Fatalf("list endpoints: len=%d, err=%v", len(eps), err)
	}
	for _, ep := range eps {
		if before, ok := unchanged[ep.ID]; ok {
			if ep.Conditions != before {
				t.Errorf("changed conditions for owner %d: %s", ep.UserID, ep.Conditions)
			}
			continue
		}
		var c map[string]any
		if err := json.Unmarshal([]byte(ep.Conditions), &c); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(c["airports"], []any{"旧名2", newName, newName}) || c["keyword"] != a.Name || !reflect.DeepEqual(c["extra"], map[string]any{"key": a.Name}) {
			t.Errorf("conditions = %s, want only exact airport names changed", ep.Conditions)
		}
	}
}

func TestAirportRenameConflicts(t *testing.T) {
	s := newTestStore(t)
	a, err := s.CreateManualAirportForUser(7, "旧名")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateAirportForUser(7, "目标", "https://example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateManualAirportForUser(7, "目标"); !errors.Is(err, ErrAirportNameConflict) {
		t.Errorf("duplicate create: %v", err)
	}
	if _, err := s.CreateAirportForUser(7, subscription.SourceSelfHosted, "https://example.com"); !errors.Is(err, ErrAirportNameConflict) {
		t.Errorf("reserved name: %v", err)
	}
	if err := s.SaveNodePool([]*subscription.Node{
		{UserID: 7, Source: a.Name, Server: "example.com", Port: 1},
		{UserID: 7, Source: "已删除", Server: "example.com", Port: 2},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateAirportForUser(8, a.ID, "目标", "", ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("wrong owner: %v", err)
	}
	for _, name := range []string{"目标", "已删除", subscription.SourceSelfHosted} {
		if err := s.UpdateAirportForUser(7, a.ID, name, "", "NEW"); !errors.Is(err, ErrAirportNameConflict) {
			t.Errorf("rename to %q: %v", name, err)
		}
	}
	// 旧库可能有同名行:无法判别节点属于哪一行,拒绝迁移,但不拦截单改简称。
	if _, err := s.db.Exec(`INSERT INTO airports (user_id, name, url) VALUES (7, ?, '')`, a.Name); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateAirportForUser(0, a.ID, "新名", "", "NEW"); !errors.Is(err, ErrAirportNameConflict) {
		t.Errorf("ambiguous old source: %v", err)
	}
	if err := s.UpdateAirportForUser(7, a.ID, a.Name, "", "OLD"); err != nil {
		t.Fatalf("edit without renaming: %v", err)
	}
	nodes, err := s.LoadNodePool()
	if err != nil || len(nodes) != 2 || nodes[0].Source != a.Name || nodes[1].Source != "已删除" {
		t.Fatalf("unexpected node changes after conflicts: %v, err=%v", nodes, err)
	}
}

func TestAirportRenameUnowned(t *testing.T) {
	s := newTestStore(t)
	a, err := s.CreateAirportForUser(0, "旧名", "https://example.com/old")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveNodePool([]*subscription.Node{
		{Source: a.Name, Server: "example.com", Port: 1},
		{UserID: 7, Source: a.Name, Server: "example.com", Port: 2},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateAirportForUser(0, a.ID, "新名", "https://example.com/new", "NEW"); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetAirportByID(a.ID)
	if err != nil || got.Name != "新名" || got.URL != "https://example.com/new" || got.Abbr != "NEW" {
		t.Fatalf("airport = %+v, err=%v", got, err)
	}
	nodes, err := s.LoadNodePool()
	if err != nil || len(nodes) != 2 || nodes[0].Source != "新名" || nodes[1].Source != a.Name {
		t.Fatalf("rename should only affect unowned nodes: %v, err=%v", nodes, err)
	}
}

func TestAirportRenameRollsBack(t *testing.T) {
	s := newTestStore(t)
	a, err := s.CreateAirportForUser(7, "旧名", "https://example.com/old")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveNodePool([]*subscription.Node{{UserID: 7, Source: a.Name, Server: "example.com", Port: 443}}); err != nil {
		t.Fatal(err)
	}
	ep, err := s.CreateEndpointForUser(7, "范围")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateEndpointConditions(ep.ID, `{"airports":["旧名"]}`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER reject_conditions BEFORE UPDATE OF conditions ON endpoints
		BEGIN SELECT RAISE(ABORT, 'reject conditions'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateAirportForUser(7, a.ID, "新名", "https://example.com/new", "NEW"); err == nil {
		t.Fatal("expected endpoint conditions update failure")
	}
	got, err := s.GetAirportByID(a.ID)
	if err != nil || got.Name != a.Name || got.URL != a.URL || got.Abbr != a.Abbr {
		t.Fatalf("airport not rolled back: %+v, err=%v", got, err)
	}
	nodes, err := s.LoadNodePool()
	if err != nil || len(nodes) != 1 || nodes[0].Source != a.Name {
		t.Fatalf("node source not rolled back: %v, err=%v", nodes, err)
	}
}
