package store

import (
	"database/sql"
	"errors"
	"fmt"
)

// This file drives the ticket 06 migration (data model multi-tenancy,
// expand phase). It is intentionally self-contained: the expand phase must
// not change any existing behavior, so all additions live here and in
// settings_split.go, and existing query paths keep hitting the same columns
// they always did.
//
// What migrateMultiTenant does, in order:
//  1. Create the dedicated per-user template table (the "template" entry in
//     the ticket's table list — the legacy clash_template settings key stays
//     as the global default; per-user template overrides land here).
//  2. Add user_id (INTEGER NOT NULL DEFAULT 0) to every business table via
//     addColumnIfMissing (idempotent; SQLite has no IF NOT EXISTS for
//     ADD COLUMN). Default 0 is the "unowned" bucket — legacy rows stay
//     visible to legacy queries, which do not filter by user_id.
//  3. Create one index per table on user_id and scope the node_tags primary key.
//  4. Create system_settings / user_settings and copy legacy settings rows
//     into system_settings (the legacy table itself is kept for rollback).
//  5. Backfill unowned rows once the first super admin exists. Unowned
//     detection results and tags in multi-user databases are quarantined.
//
// Reference SQL for the whole migration lives in
// migrations/019_user_id_backfill.sql; the Go side applies the same schema
// incrementally so existing databases converge without a rebuild.

// multiTenantTables lists every business table that gains a user_id column
// in the expand phase. Keep in sync with migrations/019_user_id_backfill.sql
// and with userIDTables in multi_tenant_expand_test.go.
var multiTenantTables = []string{
	"endpoints",
	"airports",
	"nodes",
	"node_blocks",
	"node_overrides",
	"node_health",
	"node_tags",
	"refresh_runs",
	"pull_logs",
	"jobs",
	"exam_history",
	"airport_test_runs",
	"speedtest_results",
	"audit_logs",
	"template",
}

// unknownOwnerID preserves legacy records whose tenant cannot be established.
const unknownOwnerID int64 = -1

// migrateMultiTenant applies the ticket 06 schema changes idempotently.
// Called from migrate() BEFORE MigrateAdminToSuperUser so the settings split
// (system_settings / user_settings) and the users table both exist before any
// code reads settings; MigrateAdminToSuperUser then runs on top and seeds the
// first super_admin, after which BackfillUserID assigns legacy rows to it.
func (s *Store) migrateMultiTenant() error {
	// 1. Dedicated per-user template table. Created first so the table loop
	//    below can add its user_id column through the same code path as the
	//    other tables (it is created with user_id already present, making
	//    the per-table ALTER a no-op for it).
	if _, err := s.db.Exec(`
		CREATE TABLE IF NOT EXISTS template (
			id         INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id    INTEGER NOT NULL DEFAULT 0,
			name       TEXT NOT NULL DEFAULT '',
			content    TEXT NOT NULL DEFAULT '',
			created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`); err != nil {
		return fmt.Errorf("create template table: %w", err)
	}

	// 2+3. user_id column + index on every business table.
	for _, table := range multiTenantTables {
		if err := s.addColumnIfMissing(table, "user_id", "INTEGER NOT NULL DEFAULT 0"); err != nil {
			return err
		}
		idx := fmt.Sprintf(
			`CREATE INDEX IF NOT EXISTS idx_%s_user_id ON %s(user_id)`, table, table)
		if _, err := s.db.Exec(idx); err != nil {
			return fmt.Errorf("create index idx_%s_user_id: %w", table, err)
		}
	}
	if err := s.migrateTenantNodeTags(); err != nil {
		return err
	}

	// 4. Settings split. system_settings takes over the global scope;
	//    user_settings holds per-user overrides. Legacy rows are copied
	//    (INSERT OR IGNORE keeps it idempotent); the legacy settings table
	//    is intentionally NOT dropped during the expand phase.
	if _, err := s.db.Exec(`
		CREATE TABLE IF NOT EXISTS system_settings (
			key   TEXT PRIMARY KEY,
			value TEXT NOT NULL
		)`); err != nil {
		return fmt.Errorf("create system_settings: %w", err)
	}
	if _, err := s.db.Exec(`
		CREATE TABLE IF NOT EXISTS user_settings (
			user_id INTEGER NOT NULL,
			key     TEXT NOT NULL,
			value   TEXT NOT NULL,
			PRIMARY KEY (user_id, key)
		)`); err != nil {
		return fmt.Errorf("create user_settings: %w", err)
	}
	if _, err := s.db.Exec(`
		CREATE INDEX IF NOT EXISTS idx_user_settings_user_id ON user_settings(user_id)`); err != nil {
		return fmt.Errorf("create user_settings index: %w", err)
	}
	if _, err := s.db.Exec(`
		INSERT OR IGNORE INTO system_settings (key, value) SELECT key, value FROM settings`); err != nil {
		return fmt.Errorf("migrate legacy settings: %w", err)
	}

	// 5. Backfill pre-existing rows to the super admin (no-op when no super
	//    admin exists yet — see BackfillUserID).
	return s.BackfillUserID()
}

// migrateTenantNodeTags makes the node key part of a tenant-scoped primary
// key. The original (node_key, tag) key prevented two tenants from keeping
// independent tags for the same upstream node.
func (s *Store) migrateTenantNodeTags() error {
	userIDIsPrimaryKey, err := s.hasUserIDInPK("node_tags")
	if err != nil {
		return fmt.Errorf("inspect node tags schema: %w", err)
	}
	if userIDIsPrimaryKey {
		return nil
	}

	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin tenant node tags migration: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`
		CREATE TABLE node_tags_tenant (
			user_id INTEGER NOT NULL DEFAULT 0,
			node_key TEXT NOT NULL,
			tag TEXT NOT NULL,
			PRIMARY KEY (user_id, node_key, tag)
		)`); err != nil {
		return fmt.Errorf("create tenant node tags table: %w", err)
	}
	if _, err := tx.Exec(`
		INSERT OR IGNORE INTO node_tags_tenant (user_id, node_key, tag)
		SELECT user_id, node_key, tag FROM node_tags`); err != nil {
		return fmt.Errorf("copy tenant node tags: %w", err)
	}
	if _, err := tx.Exec(`DROP TABLE node_tags`); err != nil {
		return fmt.Errorf("drop legacy node tags table: %w", err)
	}
	if _, err := tx.Exec(`ALTER TABLE node_tags_tenant RENAME TO node_tags`); err != nil {
		return fmt.Errorf("publish tenant node tags table: %w", err)
	}
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_node_tags_tag ON node_tags(tag)`); err != nil {
		return fmt.Errorf("recreate node tags index: %w", err)
	}
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_node_tags_user_id ON node_tags(user_id)`); err != nil {
		return fmt.Errorf("recreate node tags user index: %w", err)
	}
	if err := quarantineLegacyNodeHistory(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit tenant node tags migration: %w", err)
	}
	return nil
}

// Older releases assigned ownerless history to the first super admin on startup.
// The admin role can move between users, so a legacy owner ID is inconclusive.
// The node_tags primary key change marks this one-time cleanup in the same transaction.
func quarantineLegacyNodeHistory(tx *sql.Tx) error {
	const multipleUsers = `WHERE (SELECT COUNT(*) FROM users) > 1`
	if _, err := tx.Exec(`UPDATE node_health SET user_id = ? `+multipleUsers, unknownOwnerID); err != nil {
		return fmt.Errorf("quarantine legacy detection history: %w", err)
	}
	if _, err := tx.Exec(`UPDATE node_tags SET user_id = ? `+multipleUsers, unknownOwnerID); err != nil {
		return fmt.Errorf("quarantine legacy node tags: %w", err)
	}
	return nil
}

// BackfillUserID assigns unowned business rows to the first super admin.
// Unowned detection results and tags in multi-user databases are quarantined.
// The call is a no-op until the first super admin exists.
func (s *Store) BackfillUserID() error {
	superID, err := s.firstSuperAdminID()
	if err != nil {
		return err
	}
	if superID == 0 {
		// No super admin yet — nothing to backfill. Ticket 01's seeding
		// path calls BackfillUserID again once the admin exists.
		return nil
	}

	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin backfill tx: %w", err)
	}
	defer tx.Rollback()

	// Older releases wrote some detection results and labels without an owner.
	// Preserve them outside tenant queries when the database has multiple users.
	var hasOtherUsers bool
	if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM users WHERE id != ?)`, superID).Scan(&hasOtherUsers); err != nil {
		return fmt.Errorf("check legacy detection ownership: %w", err)
	}
	// Keep the owned snapshot when its legacy unowned counterpart still exists.
	if _, err := tx.Exec(`DELETE FROM nodes WHERE user_id = 0 AND node_key IN (
		SELECT node_key FROM nodes WHERE user_id = ?
	)`, superID); err != nil {
		return fmt.Errorf("deduplicate unowned node pool: %w", err)
	}
	for _, table := range multiTenantTables {
		ownerID := superID
		if hasOtherUsers && (table == "node_health" || table == "node_tags") {
			ownerID = unknownOwnerID
		}
		update := "UPDATE"
		if table == "node_tags" {
			// A matching destination row contains the same tag and owner.
			update = "UPDATE OR REPLACE"
		}
		stmt := fmt.Sprintf(`%s %s SET user_id = ? WHERE user_id = 0`, update, table)
		if table == "jobs" {
			stmt += ` AND scope = 'private'`
		}
		if _, err := tx.Exec(stmt, ownerID); err != nil {
			return fmt.Errorf("backfill %s: %w", table, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit backfill: %w", err)
	}
	return nil
}

// ResolveOwnerUserID 归一属主(Invariant B):rowUserID>=1 原样返回;0(未归属)
// 归一到首个 super_admin;无超管(初始化前)回退 0。与 aggregator.ownerUserID
// 同一归一规则,供不走 aggregator 的调用方(airporttest 池空补救的分片 upsert,
// issue #143)复用。查询失败保守回退 0(未归属桶),不报错。
func (s *Store) ResolveOwnerUserID(rowUserID int64) int64 {
	if rowUserID > 0 {
		return rowUserID
	}
	id, err := s.firstSuperAdminID()
	if err != nil {
		return 0
	}
	return id
}

// firstSuperAdminID returns the id of the first super_admin user, or 0 when
// the users table does not exist yet (ticket 01 not applied) or contains no
// super_admin. Both absences are normal during the expand phase and are not
// errors.
func (s *Store) firstSuperAdminID() (int64, error) {
	// The users table is owned by ticket 01; during the expand phase it may
	// legitimately not exist yet. Treat that as "no super admin".
	var tbl string
	err := s.db.QueryRow(
		`SELECT name FROM sqlite_master WHERE type='table' AND name='users'`).Scan(&tbl)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("check users table: %w", err)
	}

	var id int64
	err = s.db.QueryRow(
		`SELECT id FROM users WHERE role = 'super_admin' ORDER BY id ASC LIMIT 1`).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("query super admin: %w", err)
	}
	return id, nil
}
