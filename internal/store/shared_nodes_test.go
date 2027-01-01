package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/taliove/proxyhub/internal/subscription"
)

func sharedFixtureNode(name string, port int) *subscription.Node {
	return &subscription.Node{Name: name, Type: "vless", Server: "example.com", Port: port, UUID: "00000000-0000-0000-0000-000000000000", Network: "tcp"}
}

func TestSharedNodeSourcesAndRevision(t *testing.T) {
	s := newTestStore(t)
	a, err := s.CreateAirportForUser(7, "同名机场", "https://example.com/sub")
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.CreateManualAirportForUser(8, "同名机场")
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.CommitAirportSnapshot(a.ID, a.Revision, []*subscription.Node{sharedFixtureNode("甲", 443)})
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.CommitAirportSnapshot(b.ID, b.Revision, []*subscription.Node{sharedFixtureNode("乙", 443)})
	if err != nil {
		t.Fatal(err)
	}
	if first[0].ID == "" || first[0].ID != second[0].ID {
		t.Fatal("identical connections did not share opaque identity")
	}
	nodes, err := s.LoadSharedNodePool()
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 1 || len(nodes[0].OriginIDs) != 2 || nodes[0].Stale {
		t.Fatalf("unexpected shared sources: %#v", nodes)
	}
	if err := s.SetAirportEnabledForUser(7, a.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CommitAirportSnapshot(a.ID, a.Revision, first); !errors.Is(err, ErrAirportRevisionChanged) {
		t.Fatalf("late snapshot: %v", err)
	}
	nodes, err = s.LoadSharedNodePool()
	if err != nil {
		t.Fatal(err)
	}
	if nodes[0].Stale || len(nodes[0].OriginIDs) != 1 {
		t.Fatal("withdrawing one source withdrew the other")
	}
	if err := s.DeleteAirport(b.ID); err != nil {
		t.Fatal(err)
	}
	nodes, err = s.LoadSharedNodePool()
	if err != nil {
		t.Fatal(err)
	}
	if !nodes[0].Stale {
		t.Fatal("last source withdrawal did not unlist node")
	}
}

func TestSharedNodeConfigurationAndGlobalClear(t *testing.T) {
	s := newTestStore(t)
	a, _ := s.CreateAirportForUser(7, "URL", "https://example.com/sub")
	b, _ := s.CreateManualAirportForUser(8, "手动")
	one, two := sharedFixtureNode("甲", 443), sharedFixtureNode("乙", 443)
	one.Type, two.Type = "trojan", "trojan"
	one.Password, two.Password = "00000000", "0000000000000000"
	first, err := s.CommitAirportSnapshot(a.ID, a.Revision, []*subscription.Node{one, two})
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 2 || first[0].ID == first[1].ID {
		t.Fatal("different authentication merged")
	}
	if _, err := s.CommitAirportSnapshot(b.ID, b.Revision, []*subscription.Node{one}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSharedNodeDisabled(first[0].ID, true); err != nil {
		t.Fatal(err)
	}
	if err := s.ClearURLAirportSnapshots(); err != nil {
		t.Fatal(err)
	}
	nodes, err := s.LoadSharedNodePool()
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]*subscription.Node{}
	for _, n := range nodes {
		byID[n.ID] = n
	}
	if byID[first[0].ID].Stale || !byID[first[0].ID].GlobalDisabled || !byID[first[1].ID].Stale {
		t.Fatal("clear did not preserve manual source and global flag")
	}
}

func TestSharedNodeMigrationReentrantPrivateReferences(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	s, err := OpenForTesting(path)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := s.CreateManualAirportForUser(7, "同名")
	b, _ := s.CreateManualAirportForUser(8, "同名")
	one, two := sharedFixtureNode("甲", 443), sharedFixtureNode("乙", 443)
	one.Type, two.Type = "trojan", "trojan"
	one.UserID, one.Source = 7, a.Name
	two.UserID, two.Source = 8, b.Name
	one.Password, two.Password = "00000000", "0000000000000000"
	one.Available, one.DetectionKind = true, subscription.DetectionKindReal
	if err := seedLegacyNodes(s, []*subscription.Node{one, two}); err != nil {
		t.Fatal(err)
	}
	ep, err := s.CreateEndpointForUser(7, "个人")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateEndpointNodePicks(ep.ID, `["example.com:443","example.com:444"]`); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateEndpointConditions(ep.ID, `{"airports":["同名","失效"]}`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM shared_node_migrations`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenForTesting(path)
	if err != nil {
		t.Fatal(err)
	}
	nodes, err := s.LoadSharedNodePool()
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 2 {
		t.Fatalf("nodes=%d", len(nodes))
	}
	for _, n := range nodes {
		if n.DetectionKind != "" || n.Available {
			t.Fatal("unproven history promoted to shared latest")
		}
	}
	ref, err := s.ResolveLegacyNodeReference(7, 0, one.LegacyNodeKey())
	if err != nil || ref.NodeID == "" {
		t.Fatalf("legacy mapping: %+v %v", ref, err)
	}
	other, err := s.ResolveLegacyNodeReference(9, 0, one.LegacyNodeKey())
	if err != nil || other.NodeID != "" {
		t.Fatal("legacy mapping crossed user boundary")
	}
	got, err := s.GetEndpointByID(ep.ID)
	if err != nil {
		t.Fatal(err)
	}
	picks, err := ParseNodePicks(got.NodePicks)
	if err != nil || len(picks) != 2 || picks[0].Key != ref.NodeID || picks[1].InvalidReason == "" {
		t.Fatalf("picks=%#v %v", picks, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenForTesting(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	again, err := s.LoadSharedNodePool()
	if err != nil || len(again) != 2 {
		t.Fatal("migration duplicated identities")
	}
}

func TestSharedNodeUserDeletionPreservesOtherSource(t *testing.T) {
	s := newTestStore(t)
	a, _ := s.CreateManualAirportForUser(7, "甲")
	b, _ := s.CreateManualAirportForUser(8, "乙")
	if _, err := s.CommitAirportSnapshot(a.ID, a.Revision, []*subscription.Node{sharedFixtureNode("甲", 443)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CommitAirportSnapshot(b.ID, b.Revision, []*subscription.Node{sharedFixtureNode("乙", 443)}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteUserCascade(7); err != nil {
		t.Fatal(err)
	}
	nodes, err := s.LoadSharedNodePool()
	if err != nil || len(nodes) != 1 || nodes[0].Stale || len(nodes[0].OriginIDs) != 1 {
		t.Fatalf("remaining shared nodes: %#v %v", nodes, err)
	}
}

func TestSharedNodeMigrationFailureRollsBackAndRetries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollback.db")
	s, err := OpenForTesting(path)
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.CreateManualAirportForUser(7, "来源")
	if err != nil {
		t.Fatal(err)
	}
	n := sharedFixtureNode("保留", 443)
	n.UserID, n.Source = 7, a.Name
	if err := seedLegacyNodes(s, []*subscription.Node{n}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM shared_node_migrations; CREATE TRIGGER injected_shared_failure BEFORE INSERT ON shared_nodes BEGIN SELECT RAISE(ABORT,'injected migration failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if opened, err := OpenForTesting(path); err == nil {
		opened.Close()
		t.Fatal("migration failure was ignored")
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	var migrated, legacy int
	if err := db.QueryRow(`SELECT COUNT(*) FROM shared_node_migrations`).Scan(&migrated); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM nodes`).Scan(&legacy); err != nil {
		t.Fatal(err)
	}
	if migrated != 0 || legacy != 1 {
		t.Fatalf("half committed migration: marker=%d legacy=%d", migrated, legacy)
	}
	if _, err := db.Exec(`DROP TRIGGER injected_shared_failure`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenForTesting(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	nodes, err := s.LoadSharedNodePool()
	if err != nil || len(nodes) != 1 {
		t.Fatalf("retry nodes=%d err=%v", len(nodes), err)
	}
}
