package store

import (
	"errors"
	"fmt"
	"testing"

	"github.com/taliove/proxyhub/internal/subscription"
)

func TestAirportRenamePreservesStableReferences(t *testing.T) {
	s := newTestStore(t)
	a, err := s.CreateManualAirportForUser(7, "旧名")
	if err != nil {
		t.Fatal(err)
	}
	nodes, err := s.CommitAirportSnapshot(a.ID, a.Revision, []*subscription.Node{sharedFixtureNode("公共节点", 443)})
	if err != nil {
		t.Fatal(err)
	}
	ep, err := s.CreateEndpointForUser(7, "个人")
	if err != nil {
		t.Fatal(err)
	}
	conditions := fmt.Sprintf(`{"airport_ids":[%d],"keyword":"旧名","extra":{"key":"旧名"}}`, a.ID)
	if err := s.UpdateEndpointConditions(ep.ID, conditions); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateEndpointNodePicks(ep.ID, fmt.Sprintf(`["%s"]`, nodes[0].ID)); err != nil {
		t.Fatal(err)
	}
	before, err := s.GetEndpointByID(ep.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO node_health(node_key,name,source,available,latency_ms) VALUES(?,?,?,1,42)`, nodes[0].ID, "历史", a.Name); err != nil {
		t.Fatal(err)
	}
	// References use IDs: an endpoint write failure cannot prevent a label edit.
	if _, err := s.db.Exec(`CREATE TRIGGER reject_conditions BEFORE UPDATE OF conditions ON endpoints BEGIN SELECT RAISE(ABORT,'unexpected rewrite'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateAirportForUser(7, a.ID, `新"名`, "", "NEW"); err != nil {
		t.Fatal(err)
	}
	pool, err := s.LoadSharedNodesForAirport(a.ID)
	if err != nil || len(pool) != 1 || pool[0].ID != nodes[0].ID || pool[0].OriginIDs[0] != a.ID {
		t.Fatalf("identity changed: %#v %v", pool, err)
	}
	after, err := s.GetEndpointByID(ep.ID)
	if err != nil || after.Conditions != before.Conditions || after.NodePicks != before.NodePicks || after.Token != before.Token {
		t.Fatalf("private endpoint changed: %#v %v", after, err)
	}
	var history string
	if err := s.db.QueryRow(`SELECT source FROM node_health`).Scan(&history); err != nil || history != a.Name {
		t.Fatalf("history changed: %q %v", history, err)
	}
}

func TestAirportRenameConflictsAndURLRevision(t *testing.T) {
	s := newTestStore(t)
	a, err := s.CreateAirportForUser(7, "旧名", "https://example.com/old")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateManualAirportForUser(7, "目标"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateManualAirportForUser(8, "新名"); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateAirportForUser(8, a.ID, "新名", a.URL, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-user rename: %v", err)
	}
	if err := s.UpdateAirportForUser(7, a.ID, "目标", a.URL, ""); !errors.Is(err, ErrAirportNameConflict) {
		t.Fatalf("duplicate label: %v", err)
	}
	if err := s.UpdateAirportForUser(7, a.ID, "新名", "https://example.com/new", "NEW"); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetAirportByID(a.ID)
	if err != nil || got.Revision != a.Revision+1 {
		t.Fatalf("revision %#v %v", got, err)
	}
	if _, err := s.CommitAirportSnapshot(a.ID, a.Revision, []*subscription.Node{sharedFixtureNode("过期", 443)}); !errors.Is(err, ErrAirportRevisionChanged) {
		t.Fatalf("old URL snapshot accepted: %v", err)
	}
	if _, err := s.CreateManualAirportForUser(7, subscription.SourceSelfHosted); err != nil {
		t.Fatalf("retired source label: %v", err)
	}
}
