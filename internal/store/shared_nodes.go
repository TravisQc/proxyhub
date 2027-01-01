package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/taliove/proxyhub/internal/subscription"
)

// ErrAirportRevisionChanged rejects an obsolete or withdrawn source snapshot.
var ErrAirportRevisionChanged = errors.New("airport revision changed")

// SharedCatalogVersion invalidates in-process snapshots after committed writes.
func (s *Store) SharedCatalogVersion() uint64 { return s.sharedCatalogVersion.Load() }

// storedSharedNode keeps connection extensions out of public Node JSON.
type storedSharedNode struct {
	Node         *subscription.Node `json:"node"`
	ClashOpts    map[string]any     `json:"clash_options,omitempty"`
	ShareOptions map[string]any     `json:"share_options,omitempty"`
}

func encodeSharedNode(n *subscription.Node) (string, error) {
	data, err := json.Marshal(storedSharedNode{n, n.ClashOpts, n.ShareOptions})
	if err != nil {
		return "", errors.New("encode shared connection")
	}
	return string(data), nil
}

func decodeSharedNode(raw string) (*subscription.Node, error) {
	var stored storedSharedNode
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&stored); err != nil || stored.Node == nil {
		return nil, errors.New("decode shared connection")
	}
	normalizeJSONNumbers(stored.ClashOpts)
	normalizeJSONNumbers(stored.ShareOptions)
	stored.Node.ClashOpts, stored.Node.ShareOptions = stored.ClashOpts, stored.ShareOptions
	return stored.Node, nil
}

func newSharedNodeID() (string, error) {
	var bytes [16]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return "", fmt.Errorf("generate node identity: %w", err)
	}
	return "node_" + hex.EncodeToString(bytes[:]), nil
}

// CommitAirportSnapshot replaces one accepted source snapshot atomically.
// A fetch failure must not call this method; an accepted empty slice withdraws
// the source. Returned nodes are fresh copies with persistent public identities.
func (s *Store) CommitAirportSnapshot(airportID, expectedRevision int64, nodes []*subscription.Node) ([]*subscription.Node, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("begin airport snapshot: %w", err)
	}
	defer tx.Rollback()
	a, err := airportForSnapshot(tx, airportID, expectedRevision)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`UPDATE airport_node_origins SET active = 0 WHERE airport_id = ?`, airportID); err != nil {
		return nil, err
	}
	accepted := make([]*subscription.Node, 0, len(nodes))
	seen := make(map[string]bool)
	for _, n := range nodes {
		if n == nil || n.Stale {
			continue
		}
		compiled, err := subscription.CompileConnectionContext(n, a.Hosts)
		if err != nil {
			return nil, errors.New("invalid airport connection context")
		}
		shared, err := upsertSharedConnection(tx, compiled)
		if err != nil {
			return nil, err
		}
		if err := upsertAirportOrigin(tx, a, shared.ID, n, true); err != nil {
			return nil, err
		}
		if !seen[shared.ID] {
			accepted = append(accepted, shared)
			seen[shared.ID] = true
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit airport snapshot: %w", err)
	}
	s.sharedCatalogVersion.Add(1)
	return accepted, nil
}

func airportForSnapshot(tx *sql.Tx, id, revision int64) (*Airport, error) {
	var a Airport
	var enabled int
	var hosts string
	err := tx.QueryRow(`SELECT id, user_id, name, revision, enabled, hosts FROM airports WHERE id = ?`, id).Scan(
		&a.ID, &a.UserID, &a.Name, &a.Revision, &enabled, &hosts)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (enabled == 0 || a.Revision != revision)) {
		return nil, ErrAirportRevisionChanged
	}
	if err != nil {
		return nil, fmt.Errorf("read airport revision: %w", err)
	}
	a.Enabled, a.Hosts = true, decodeAirportHosts(hosts)
	return &a, nil
}

func upsertSharedConnection(tx *sql.Tx, n *subscription.Node) (*subscription.Node, error) {
	canonical, err := subscription.CanonicalConnectionConfig(n)
	if err != nil {
		return nil, errors.New("invalid shared connection")
	}
	var id, raw string
	err = tx.QueryRow(`SELECT node_id, node_json FROM shared_nodes WHERE canonical_config = ?`, string(canonical)).Scan(&id, &raw)
	if err == nil {
		stored, err := decodeSharedNode(raw)
		if err != nil {
			return nil, err
		}
		stored.ID = id
		return stored, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("find shared identity: %w", err)
	}
	copyNode := *n
	copyNode.ID, err = newSharedNodeID()
	if err != nil {
		return nil, err
	}
	copyNode.UserID, copyNode.Source, copyNode.DisplayName, copyNode.RawLink = 0, "shared", "", ""
	copyNode.OriginIDs, copyNode.GlobalDisabled, copyNode.Stale = nil, false, false
	clearSharedDetection(&copyNode)
	raw, err = encodeSharedNode(&copyNode)
	if err != nil {
		return nil, err
	}
	fingerprint, err := subscription.ConnectionFingerprint(n)
	if err != nil {
		return nil, errors.New("invalid shared connection")
	}
	_, err = tx.Exec(`INSERT INTO shared_nodes (node_id, connection_fingerprint, canonical_config, node_json, created_at) VALUES (?, ?, ?, ?, ?)`,
		copyNode.ID, fingerprint, string(canonical), raw, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return nil, errors.New("persist shared identity")
	}
	return &copyNode, nil
}

func clearSharedDetection(n *subscription.Node) {
	n.Available, n.Latency, n.LastCheck = false, 0, time.Time{}
	n.DetectionKind, n.DetectionFailReason, n.DetectionFailDetail = "", "", ""
	n.DetectionLastCheck, n.BandwidthCheck = time.Time{}, time.Time{}
	n.BandwidthDownMbps, n.BandwidthUpMbps = 0, 0
}

func upsertAirportOrigin(tx *sql.Tx, a *Airport, nodeID string, n *subscription.Node, active bool) error {
	_, err := tx.Exec(`INSERT INTO airport_node_origins (airport_id, node_id, original_name, original_region, active, revision, last_seen)
		VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT(airport_id, node_id) DO UPDATE SET
		original_name = excluded.original_name, original_region = excluded.original_region, active = excluded.active, revision = excluded.revision, last_seen = excluded.last_seen`,
		a.ID, nodeID, n.Name, n.Region, boolToInt(active), a.Revision, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("save airport contribution: %w", err)
	}
	return nil
}

// LoadSharedNodePool includes withdrawn/disabled identities so private
// references and history remain inspectable. Consumers exclude them before
// applying any personal immunity or selection rule.
func (s *Store) LoadSharedNodePool() ([]*subscription.Node, error) {
	rows, err := s.db.Query(`SELECT node_id, node_json, global_disabled FROM shared_nodes ORDER BY node_id`)
	if err != nil {
		return nil, fmt.Errorf("read shared catalog: %w", err)
	}
	nodes := make([]*subscription.Node, 0)
	for rows.Next() {
		var id, raw string
		var disabled int
		if err := rows.Scan(&id, &raw, &disabled); err != nil {
			rows.Close()
			return nil, err
		}
		n, err := decodeSharedNode(raw)
		if err != nil {
			rows.Close()
			return nil, err
		}
		n.ID, n.GlobalDisabled, n.Stale, n.Source, n.UserID = id, disabled != 0, true, "shared", 0
		n.OriginIDs, n.LastSeen = nil, time.Time{}
		nodes = append(nodes, n)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if err := s.loadSharedOrigins(nodes); err != nil {
		return nil, err
	}
	if err := s.loadSharedExamRegions(nodes); err != nil {
		return nil, err
	}
	return nodes, nil
}

func (s *Store) loadSharedOrigins(nodes []*subscription.Node) error {
	byID := make(map[string]*subscription.Node, len(nodes))
	for _, n := range nodes {
		byID[n.ID] = n
	}
	rows, err := s.db.Query(`SELECT o.node_id, o.airport_id, o.original_name, o.original_region, o.last_seen,
		CASE WHEN o.active = 1 AND a.enabled = 1 THEN 1 ELSE 0 END AS supplying
		FROM airport_node_origins o LEFT JOIN airports a ON a.id = o.airport_id
		ORDER BY supplying DESC, o.airport_id, o.node_id`)
	if err != nil {
		return fmt.Errorf("read shared origins: %w", err)
	}
	defer rows.Close()
	named := make(map[string]bool, len(nodes))
	for rows.Next() {
		var id, name, region, seen string
		var airportID int64
		var supplying int
		if err := rows.Scan(&id, &airportID, &name, &region, &seen, &supplying); err != nil {
			return err
		}
		if n := byID[id]; n != nil {
			if !named[id] {
				n.Name, n.Region = name, region
				named[id] = true
			}
			if supplying != 0 {
				n.OriginIDs, n.Stale = append(n.OriginIDs, airportID), false
			}
			if at := parseTimeOrZero(&seen); at.After(n.LastSeen) {
				n.LastSeen = at
			}
		}
	}
	return rows.Err()
}

func (s *Store) LoadSharedNodesForAirport(airportID int64) ([]*subscription.Node, error) {
	nodes, err := s.LoadSharedNodePool()
	if err != nil {
		return nil, err
	}
	result := make([]*subscription.Node, 0)
	for _, n := range nodes {
		for _, id := range n.OriginIDs {
			if id == airportID {
				result = append(result, n)
				break
			}
		}
	}
	return result, nil
}

// SetSharedNodeDisabled changes only the global management flag.
func (s *Store) SetSharedNodeDisabled(nodeID string, disabled bool) error {
	res, err := s.db.Exec(`UPDATE shared_nodes SET global_disabled = ? WHERE node_id = ?`, boolToInt(disabled), nodeID)
	if err != nil {
		return err
	}
	if err := checkAffected(res); err != nil {
		return err
	}
	s.sharedCatalogVersion.Add(1)
	return nil
}

// ClearURLAirportSnapshots preserves irrecoverable manual contributions and
// all identities, facts, and private references. In-flight URL fetches expire.
func (s *Store) ClearURLAirportSnapshots() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE airports SET revision = revision + 1 WHERE source_type = ?`, AirportSourceURL); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE airport_node_origins SET active = 0 WHERE airport_id IN (SELECT id FROM airports WHERE source_type = ?)`, AirportSourceURL); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.sharedCatalogVersion.Add(1)
	return nil
}
