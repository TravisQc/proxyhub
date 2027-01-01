package store

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/taliove/proxyhub/internal/subscription"
)

func seedLegacyRetirement(t *testing.T, s *Store) {
	t.Helper()
	_, err := s.db.Exec(`CREATE TABLE self_hosted_nodes(user_id INTEGER,server TEXT,port INTEGER,sni TEXT);
 INSERT INTO self_hosted_nodes VALUES(7,'example.com',443,'');
 CREATE TABLE user_xray_instances(user_id INTEGER PRIMARY KEY,port INTEGER,config_path TEXT,pid INTEGER,status TEXT,created_at TIMESTAMP,updated_at TIMESTAMP);
 INSERT INTO user_xray_instances VALUES(7,31000,'var/xray/7/xray_config.json',12345,'running',CURRENT_TIMESTAMP,CURRENT_TIMESTAMP);
 ALTER TABLE user_quotas ADD COLUMN xray_port_start INTEGER NOT NULL DEFAULT 0;
 ALTER TABLE user_quotas ADD COLUMN xray_port_end INTEGER NOT NULL DEFAULT 0;
 INSERT INTO user_quotas VALUES(7,3,4,5,31000,31099);`)
	if err != nil {
		t.Fatal(err)
	}
}

func TestSharedNodeRetirementPreservesEvidenceAndInvalidatesConflict(t *testing.T) {
	path := filepath.Join(t.TempDir(), "retire.db")
	s, err := OpenForTesting(path)
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.CreateAirportForUser(7, "airport", "https://example.com/sub")
	if err != nil {
		t.Fatal(err)
	}
	n := sharedFixtureNode("airport node", 443)
	n.UserID, n.Source = 7, a.Name
	if err := seedLegacyNodes(s, []*subscription.Node{n}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("INSERT INTO node_blocks(user_id,node_key) VALUES(7,?)", n.LegacyNodeKey()); err != nil {
		t.Fatal(err)
	}
	seedLegacyRetirement(t, s)
	if _, err := s.db.Exec("DELETE FROM shared_node_migrations"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 2; attempt++ {
		s, err = OpenForTesting(path)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := s.ListLegacyXrayRetirements()
		if err != nil || len(rows) != 1 || rows[0].PID != 12345 || rows[0].UserID != 7 {
			t.Fatalf("retirement=%+v err=%v", rows, err)
		}
		for _, table := range []string{"self_hosted_nodes", "user_xray_instances"} {
			var exists bool
			if err := s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name=?)", table).Scan(&exists); err != nil || exists {
				t.Fatalf("retired table %s recreated: %v", table, err)
			}
		}
		if s.columnExistsUnlocked("user_quotas", "xray_port_start") {
			t.Fatal("retired quota column retained")
		}
		q, err := s.GetUserQuota(7)
		if err != nil || q.MaxAirports != 3 || q.MaxEndpoints != 4 || q.MaxTemplates != 5 {
			t.Fatalf("quota=%+v %v", q, err)
		}
		ref, err := s.ResolveLegacyNodeReference(7, 0, n.LegacyNodeKey())
		if err != nil || ref.NodeID != "" || ref.InvalidReason != "ambiguous_legacy_reference" {
			t.Fatalf("conflicting self reference resolved: %+v %v", ref, err)
		}
		issues, err := s.ListNodeReferenceIssuesForUser(7)
		if err != nil || len(issues) == 0 {
			t.Fatalf("missing private conflict: %+v %v", issues, err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
	s, err = OpenForTesting(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.DeleteLegacyXrayRetirement(7); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteLegacyXrayRetirement(7); err != nil {
		t.Fatal(err)
	}
}

func TestSharedNodeRetirementFailureRollsBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollback-retirement.db")
	s, err := OpenForTesting(path)
	if err != nil {
		t.Fatal(err)
	}
	seedLegacyRetirement(t, s)
	if _, err := s.db.Exec("CREATE TRIGGER fail_retirement BEFORE INSERT ON legacy_xray_retirements BEGIN SELECT RAISE(ABORT,'injected retirement failure'); END"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if reopened, err := OpenForTesting(path); err == nil {
		reopened.Close()
		t.Fatal("retirement failure ignored")
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM self_hosted_nodes").Scan(&count); err != nil || count != 1 {
		t.Fatalf("legacy data removed: %d %v", count, err)
	}
	if err := db.QueryRow("SELECT xray_port_start FROM user_quotas WHERE user_id=7").Scan(&count); err != nil || count != 31000 {
		t.Fatalf("quota partially migrated: %d %v", count, err)
	}
	if _, err := db.Exec("DROP TRIGGER fail_retirement"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	s, err = OpenForTesting(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rows, err := s.ListLegacyXrayRetirements()
	if err != nil || len(rows) != 1 {
		t.Fatalf("retry: %+v %v", rows, err)
	}
}
