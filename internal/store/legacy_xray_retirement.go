package store

import (
	"database/sql"
	_ "embed"
	"fmt"
	"time"

	"github.com/taliove/proxyhub/internal/subscription"
)

//go:embed migrations/038_retire_dedicated_xray.sql
var legacyXrayRetirementSchema string

// LegacyXrayRetirement is immutable evidence for the upgrade cleanup worker.
// It is independent of the removed dedicated process lifecycle model.
type LegacyXrayRetirement struct {
	UserID     int64
	Port       int
	ConfigPath string
	PID        int
	Status     string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

func (s *Store) ListLegacyXrayRetirements() ([]LegacyXrayRetirement, error) {
	rows, err := s.db.Query("SELECT user_id, port, config_path, pid, status, created_at, updated_at FROM legacy_xray_retirements ORDER BY user_id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]LegacyXrayRetirement, 0)
	for rows.Next() {
		var r LegacyXrayRetirement
		if err := rows.Scan(&r.UserID, &r.Port, &r.ConfigPath, &r.PID, &r.Status, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		result = append(result, r)
	}
	return result, rows.Err()
}

// DeleteLegacyXrayRetirement acknowledges verified cleanup, idempotently.
func (s *Store) DeleteLegacyXrayRetirement(userID int64) error {
	_, err := s.db.Exec("DELETE FROM legacy_xray_retirements WHERE user_id = ?", userID)
	return err
}

func retireDedicatedXraySchema(tx *sql.Tx) error {
	if _, err := tx.Exec(legacyXrayRetirementSchema); err != nil {
		return err
	}
	columns, err := legacyTableColumns(tx, "user_xray_instances")
	if err != nil {
		return err
	}
	if len(columns) > 0 {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO legacy_xray_retirements(user_id,port,config_path,pid,status,created_at,updated_at)
   SELECT user_id,port,config_path,pid,status,created_at,updated_at FROM user_xray_instances`); err != nil {
			return fmt.Errorf("preserve legacy process retirement: %w", err)
		}
	}
	if _, err := tx.Exec("DROP TABLE IF EXISTS user_xray_instances; DROP TABLE IF EXISTS self_hosted_nodes"); err != nil {
		return err
	}
	columns, err = legacyTableColumns(tx, "user_quotas")
	if err != nil {
		return err
	}
	if !columns["xray_port_start"] && !columns["xray_port_end"] {
		return nil
	}
	_, err = tx.Exec(`CREATE TABLE user_quotas_shared (
  user_id INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
  max_airports INTEGER NOT NULL DEFAULT 0,
  max_endpoints INTEGER NOT NULL DEFAULT 0,
  max_templates INTEGER NOT NULL DEFAULT 10);
 INSERT INTO user_quotas_shared SELECT user_id,max_airports,max_endpoints,max_templates FROM user_quotas;
 DROP TABLE user_quotas;
 ALTER TABLE user_quotas_shared RENAME TO user_quotas`)
	return err
}

func migrateRetiredSelfHostedReferences(tx *sql.Tx) error {
	columns, err := legacyTableColumns(tx, "self_hosted_nodes")
	if err != nil || len(columns) == 0 {
		return err
	}
	owner, sni := "0", "''"
	if columns["user_id"] {
		owner = "user_id"
	}
	if columns["sni"] {
		sni = "sni"
	}
	rows, err := tx.Query("SELECT " + owner + ", server, port, " + sni + " FROM self_hosted_nodes")
	if err != nil {
		return err
	}
	type legacyRef struct {
		owner int64
		key   string
	}
	var refs []legacyRef
	for rows.Next() {
		var owner int64
		var n subscription.Node
		if err := rows.Scan(&owner, &n.Server, &n.Port, &n.SNI); err != nil {
			rows.Close()
			return err
		}
		refs = append(refs, legacyRef{owner, n.LegacyNodeKey()})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	var adminID int64
	if err := tx.QueryRow("SELECT COALESCE(MIN(id),0) FROM users WHERE role = 'super_admin'").Scan(&adminID); err != nil {
		return err
	}
	for _, ref := range refs {
		if ref.owner == 0 {
			ref.owner = adminID
		}
		if err := saveLegacyNodeRef(tx, ref.owner, 0, ref.key, "", "self_hosted_retired"); err != nil {
			return err
		}
	}
	return nil
}

func legacyTableColumns(tx *sql.Tx, table string) (map[string]bool, error) {
	rows, err := tx.Query("SELECT name FROM pragma_table_info(?)", table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns := make(map[string]bool)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		columns[name] = true
	}
	return columns, rows.Err()
}
