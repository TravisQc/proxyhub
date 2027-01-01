package store

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/taliove/proxyhub/internal/detection"
	"github.com/taliove/proxyhub/internal/subscription"
)

func TestSharedNodeUpgradeBackupRestoreRehearsal(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "legacy.db")
	s, err := OpenForTesting(path)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := s.CreateManualAirportForUser(7, "来源")
	b, _ := s.CreateManualAirportForUser(8, "来源")
	one, two := sharedFixtureNode("甲", 444), sharedFixtureNode("乙", 444)
	one.Type, two.Type = "trojan", "trojan"
	one.UserID, two.UserID, one.Source, two.Source = 7, 8, a.Name, b.Name
	one.Password, two.Password = "fixture-one", "fixture-two"
	if err := seedLegacyNodes(s, []*subscription.Node{one, two}); err != nil {
		t.Fatal(err)
	}
	key := one.LegacyNodeKey()
	ep, err := s.CreateEndpointForUser(7, "个人")
	if err != nil {
		t.Fatal(err)
	}
	const fixturePath, fixtureToken = "fixture-upgrade-restore", "00000000000000000000000000000000"
	if _, err := s.db.Exec(`UPDATE endpoints SET path=?,token=?,conditions=?,node_picks=? WHERE id=?`, fixturePath, fixtureToken, `{"airports":["来源"]}`, `[{"key":"example.com:444","alias":"私人别名"}]`, ep.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.BlockNodeForUser(7, key); err != nil {
		t.Fatal(err)
	}
	if err := s.SetNodeRegionOverrideForUser(7, key, "SG"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateNameSlotForUser(7, "私人槽位", key, false); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveExamHistoryWithJobForUser(7, key, detection.ExamReport{}, 123); err != nil {
		t.Fatal(err)
	}
	seedLegacyRetirement(t, s)
	if _, err := s.db.Exec(`DELETE FROM shared_node_migrations`); err != nil {
		t.Fatal(err)
	}
	// Closing the only connection establishes one complete pre-upgrade state.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	backupBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(dir, "pre-upgrade-consistent.db")
	if err := os.WriteFile(backup, backupBytes, 0600); err != nil {
		t.Fatal(err)
	}

	verify := func(target string, previousID string) string {
		t.Helper()
		opened, err := OpenForTesting(target)
		if err != nil {
			t.Fatal(err)
		}
		defer opened.Close()
		pool, err := opened.LoadSharedNodePool()
		if err != nil || len(pool) != 2 {
			t.Fatalf("shared pool len=%d %v", len(pool), err)
		}
		ref, err := opened.ResolveLegacyNodeReference(7, a.ID, key)
		if err != nil || ref.NodeID == "" || (previousID != "" && previousID != ref.NodeID) {
			t.Fatalf("stable reference %#v %v", ref, err)
		}
		other, err := opened.ResolveLegacyNodeReference(8, b.ID, key)
		if err != nil || other.NodeID == "" || other.NodeID == ref.NodeID {
			t.Fatalf("credential scope %#v %v", other, err)
		}
		got, err := opened.GetEndpointByID(ep.ID)
		if err != nil || got.Path != fixturePath || got.Token != fixtureToken {
			t.Fatalf("private link changed %#v %v", got, err)
		}
		picks, err := ParseNodePicks(got.NodePicks)
		if err != nil || len(picks) != 1 || picks[0].Key != ref.NodeID || picks[0].Alias != "私人别名" {
			t.Fatalf("private picks %#v %v", picks, err)
		}
		var conditions struct {
			AirportIDs []int64 `json:"airport_ids"`
		}
		if err := json.Unmarshal([]byte(got.Conditions), &conditions); err != nil || len(conditions.AirportIDs) != 1 || conditions.AirportIDs[0] != a.ID {
			t.Fatalf("private source condition %s %v", got.Conditions, err)
		}
		blocks, err := opened.ListBlockedNodesForUser(7)
		if err != nil || !blocks[ref.NodeID] || blocks[other.NodeID] {
			t.Fatalf("private blocks %#v %v", blocks, err)
		}
		overrides, err := opened.ListNodeOverridesForUser(7)
		if err != nil || overrides[ref.NodeID].Region != "SG" {
			t.Fatalf("private override %#v %v", overrides, err)
		}
		slots, err := opened.ListNameSlotsForUser(7)
		if err != nil || len(slots) != 1 || slots[0].NodeKey != ref.NodeID {
			t.Fatalf("private slots %#v %v", slots, err)
		}
		history, err := opened.LatestExamHistoryForUser(7, key)
		if err != nil || history == nil {
			t.Fatalf("legacy private history lost %v", err)
		}
		promoted, err := opened.LatestExamHistoryForUser(8, ref.NodeID)
		if err != nil || promoted != nil {
			t.Fatalf("unproven history promoted %#v %v", promoted, err)
		}
		var retiredTables int
		if err := opened.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name IN ('self_hosted_nodes','user_xray_instances')`).Scan(&retiredTables); err != nil || retiredTables != 0 {
			t.Fatalf("dedicated schema revived: %d %v", retiredTables, err)
		}
		evidence, err := opened.ListLegacyXrayRetirements()
		if err != nil || len(evidence) != 1 {
			t.Fatalf("retirement evidence %#v %v", evidence, err)
		}
		return ref.NodeID
	}
	id := verify(path, "")
	verify(path, id)
	// Restore the entire stopped database into an isolated path, never merge WALs.
	restored := filepath.Join(dir, "restored.db")
	bytes, err := os.ReadFile(backup)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(restored, bytes, 0600); err != nil {
		t.Fatal(err)
	}
	legacy, err := sql.Open("sqlite", restored)
	if err != nil {
		t.Fatal(err)
	}
	var oldPicks string
	if err := legacy.QueryRow(`SELECT node_picks FROM endpoints WHERE id=?`, ep.ID).Scan(&oldPicks); err != nil || oldPicks != `[{"key":"example.com:444","alias":"私人别名"}]` {
		t.Fatalf("backup was not pre-upgrade: %s %v", oldPicks, err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	restoredID := verify(restored, "")
	verify(restored, restoredID)
}
