package store

import (
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"time"

	"github.com/taliove/proxyhub/internal/subscription"
)

//go:embed migrations/037_shared_node_pool.sql
var sharedNodeSchema string

func (s *Store) migrateSharedJobColumns() error {
	if err := s.addColumnIfMissing("jobs", "scope", "TEXT NOT NULL DEFAULT 'private'"); err != nil {
		return err
	}
	return s.addColumnIfMissing("jobs", "actor_user_id", "INTEGER NOT NULL DEFAULT 0")
}

func (s *Store) migrateSharedNodePool() error {
	if err := s.addColumnIfMissing("airports", "revision", "INTEGER NOT NULL DEFAULT 1"); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(sharedNodeSchema); err != nil {
		return fmt.Errorf("create shared node schema: %w", err)
	}
	var done bool
	if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM shared_node_migrations WHERE version = 1)`).Scan(&done); err != nil {
		return err
	}
	if err := migrateRetiredSelfHostedReferences(tx); err != nil {
		return err
	}
	if !done {
		if err := migrateLegacySharedNodes(tx); err != nil {
			return err
		}
		if err := migratePrivateNodeReferences(tx); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO shared_node_migrations(version, completed_at) VALUES (1, ?)`, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
	}
	if err := retireDedicatedXraySchema(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit shared node migration: %w", err)
	}
	s.sharedCatalogVersion.Add(1)
	return nil
}

func migrateLegacySharedNodes(tx *sql.Tx) error {
	rows, err := tx.Query(nodePoolSelect + ` ORDER BY user_id, node_key`)
	if err != nil {
		return err
	}
	nodes, err := scanLegacyNodePool(rows)
	rows.Close()
	if err != nil {
		return err
	}
	for _, n := range nodes {
		if n.Source == subscription.SourceSelfHosted {
			if err := saveLegacyNodeRef(tx, n.UserID, 0, n.LegacyNodeKey(), "", "self_hosted_retired"); err != nil {
				return err
			}
			continue
		}
		a, reason, err := legacyNodeAirport(tx, n.UserID, n.Source)
		if err != nil {
			return err
		}
		compiled, err := subscription.CompileConnectionContext(n, a.Hosts)
		if err != nil {
			if err := saveLegacyNodeRef(tx, n.UserID, a.ID, n.LegacyNodeKey(), "", "invalid_connection_context"); err != nil {
				return err
			}
			continue
		}
		shared, err := upsertSharedConnection(tx, compiled)
		if err != nil {
			return err
		}
		if a.ID != 0 {
			if err := upsertAirportOrigin(tx, a, shared.ID, n, !n.Stale && a.Enabled); err != nil {
				return err
			}
		}
		if err := saveLegacyNodeRef(tx, n.UserID, a.ID, n.LegacyNodeKey(), shared.ID, reason); err != nil {
			return err
		}
	}
	return nil
}

func legacyNodeAirport(tx *sql.Tx, userID int64, source string) (*Airport, string, error) {
	rows, err := tx.Query(`SELECT id, enabled, revision, hosts FROM airports WHERE user_id = ? AND name = ? ORDER BY id`, userID, source)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	a := &Airport{UserID: userID, Name: source}
	count := 0
	for rows.Next() {
		var enabled int
		var hosts string
		if err := rows.Scan(&a.ID, &enabled, &a.Revision, &hosts); err != nil {
			return nil, "", err
		}
		a.Enabled, a.Hosts = enabled != 0, decodeAirportHosts(hosts)
		count++
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	if count != 1 {
		return &Airport{UserID: userID}, "unproven_airport_origin", nil
	}
	return a, "", nil
}

func saveLegacyNodeRef(tx *sql.Tx, userID, airportID int64, key, nodeID, reason string) error {
	_, err := tx.Exec(`INSERT OR IGNORE INTO shared_legacy_node_refs(user_id, airport_id, legacy_key, node_id, invalid_reason) VALUES (?, ?, ?, ?, ?)`,
		userID, airportID, key, nodeID, reason)
	return err
}

// LegacyNodeReference is a requester-scoped migration result.
type LegacyNodeReference struct {
	NodeID        string `json:"node_id,omitempty"`
	InvalidReason string `json:"invalid_reason,omitempty"`
}

// ResolveLegacyNodeReference never searches another user's mappings or
// chooses one arbitrary credential when a legacy address is ambiguous.
func (s *Store) ResolveLegacyNodeReference(userID, airportID int64, key string) (LegacyNodeReference, error) {
	return resolveLegacyNodeRef(s.db, userID, airportID, key)
}

type sharedRefQuerier interface {
	Query(string, ...any) (*sql.Rows, error)
}

func resolveLegacyNodeRef(q sharedRefQuerier, userID, airportID int64, key string) (LegacyNodeReference, error) {
	rows, err := q.Query(`SELECT DISTINCT node_id, invalid_reason FROM shared_legacy_node_refs WHERE user_id = ? AND legacy_key = ? AND (? = 0 OR airport_id = ?)`, userID, key, airportID, airportID)
	if err != nil {
		return LegacyNodeReference{}, err
	}
	defer rows.Close()
	ids, reason := make(map[string]bool), "unmapped_legacy_reference"
	invalidFound := false
	for rows.Next() {
		var id, invalid string
		if err := rows.Scan(&id, &invalid); err != nil {
			return LegacyNodeReference{}, err
		}
		if invalid != "" {
			reason = invalid
			invalidFound = true
			continue
		}
		if id != "" {
			ids[id] = true
		}
	}
	if err := rows.Err(); err != nil {
		return LegacyNodeReference{}, err
	}
	if len(ids) > 1 || (len(ids) > 0 && invalidFound) {
		return LegacyNodeReference{InvalidReason: "ambiguous_legacy_reference"}, nil
	}
	for id := range ids {
		return LegacyNodeReference{NodeID: id}, nil
	}
	return LegacyNodeReference{InvalidReason: reason}, nil
}

func (s *Store) GetSharedNode(nodeID string) (*subscription.Node, error) {
	nodes, err := s.LoadSharedNodePool()
	if err != nil {
		return nil, err
	}
	for _, n := range nodes {
		if n.ID == nodeID {
			return n, nil
		}
	}
	return nil, ErrNotFound
}

func isSharedNodeID(id string) bool {
	return len(id) == 37 && id[:5] == "node_"
}

func sharedNodeExists(tx *sql.Tx, nodeID string) error {
	var id string
	err := tx.QueryRow(`SELECT node_id FROM shared_nodes WHERE node_id = ?`, nodeID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}
