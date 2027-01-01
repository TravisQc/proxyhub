package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/taliove/proxyhub/internal/subscription"
)

const sharedAdapterVersion = "adapter-v1"

func sharedMeasurementMetadata(started, finished time.Time, version string) (time.Time, time.Time, string, bool) {
	if version != "" && started.IsZero() {
		return time.Time{}, time.Time{}, version, false
	}
	if finished.IsZero() {
		finished = time.Now()
	}
	if started.IsZero() {
		started = finished
	}
	if version == "" {
		version = sharedAdapterVersion
	}
	return started, finished, version, true
}

// SharedNodeFact stores public measurement facts, never private request context.
type SharedNodeFact struct {
	ID             int64           `json:"id"`
	NodeID         string          `json:"node_id"`
	ProbeKind      string          `json:"probe_kind"`
	OptionsVersion string          `json:"options_version"`
	EffectiveAt    time.Time       `json:"effective_at"`
	FinishedAt     time.Time       `json:"finished_at"`
	Result         json.RawMessage `json:"result"`
}

func (s *Store) SaveSharedNodeFact(nodeID, kind, version string, effectiveAt, finishedAt time.Time, payload any) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := insertSharedFact(tx, nodeID, kind, version, effectiveAt, finishedAt, payload); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.sharedCatalogVersion.Add(1)
	return nil
}

func insertSharedFact(tx *sql.Tx, nodeID, kind, version string, effectiveAt, finishedAt time.Time, payload any) error {
	if nodeID == "" || kind == "" || version == "" {
		return fmt.Errorf("%w: shared fact identity, kind and options version required", ErrInvalidInput)
	}
	if err := sharedNodeExists(tx, nodeID); err != nil {
		return err
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return errors.New("encode shared measurement")
	}
	if effectiveAt.IsZero() {
		effectiveAt = time.Now()
	}
	if finishedAt.IsZero() {
		finishedAt = time.Now()
	}
	// A shared execution may publish through its observer and several attached
	// private requests. Store serializes transactions on one connection, and this
	// conditional insert makes those publications one immutable measurement.
	effectiveTime := sharedFactTime(effectiveAt)
	_, err = tx.Exec(`INSERT INTO shared_node_facts(node_id,probe_kind,options_version,effective_at,finished_at,result_json)
		SELECT ?,?,?,?,?,? WHERE NOT EXISTS (
			SELECT 1 FROM shared_node_facts WHERE node_id=? AND probe_kind=? AND options_version=? AND effective_at=?
		)`, nodeID, kind, version, effectiveTime, sharedFactTime(finishedAt), string(data), nodeID, kind, version, effectiveTime)
	return err
}

func sharedFactTime(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05.000000000Z") }

func (s *Store) SharedNodeFacts(nodeID, kind, version string) ([]SharedNodeFact, error) {
	query := `SELECT id,node_id,probe_kind,options_version,effective_at,finished_at,result_json FROM shared_node_facts WHERE node_id = ?`
	args := []any{nodeID}
	if kind != "" {
		query += ` AND probe_kind = ?`
		args = append(args, kind)
	}
	if version != "" {
		query += ` AND options_version = ?`
		args = append(args, version)
	}
	query += ` ORDER BY effective_at DESC,id DESC`
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]SharedNodeFact, 0)
	for rows.Next() {
		var f SharedNodeFact
		var at, finished, raw string
		if err := rows.Scan(&f.ID, &f.NodeID, &f.ProbeKind, &f.OptionsVersion, &at, &finished, &raw); err != nil {
			return nil, err
		}
		f.EffectiveAt = parseTimeOrZero(&at)
		f.FinishedAt = parseTimeOrZero(&finished)
		f.Result = json.RawMessage(raw)
		result = append(result, f)
	}
	return result, rows.Err()
}

// SaveSharedNodeDetectionResult compares the execution's effective time within
// its configuration version. Late completion cannot change source/admin state.
func (s *Store) SaveSharedNodeDetectionResult(n *subscription.Node, mode, version string, effectiveAt time.Time) error {
	if n == nil || n.ID == "" {
		return ErrInvalidInput
	}
	if version != "" && version != sharedAdapterVersion && effectiveAt.IsZero() {
		return nil
	}
	if effectiveAt.IsZero() {
		effectiveAt = n.DetectionLastCheck
	}
	if mode == "bandwidth" && effectiveAt.IsZero() {
		effectiveAt = n.BandwidthCheck
	}
	if effectiveAt.IsZero() {
		effectiveAt = time.Now()
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var raw string
	if err := tx.QueryRow(`SELECT node_json FROM shared_nodes WHERE node_id = ?`, n.ID).Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	stored, err := decodeSharedNode(raw)
	if err != nil {
		return err
	}
	kind := "availability:" + n.DetectionKind
	if mode == "bandwidth" {
		kind = "bandwidth"
	}
	var newer bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM shared_node_facts WHERE node_id=? AND probe_kind=? AND options_version=? AND effective_at>?)`, n.ID, kind, version, sharedFactTime(effectiveAt)).Scan(&newer); err != nil {
		return err
	}
	view := sharedNodeDetectionView(n, mode)
	if err := insertSharedFact(tx, n.ID, kind, version, effectiveAt, time.Now(), view); err != nil {
		return err
	}
	if !newer {
		if mode != "bandwidth" && n.LastCheck.After(stored.LastCheck) {
			stored.LastCheck = n.LastCheck
		}
		if mode == "bandwidth" {
			if !stored.BandwidthCheck.After(effectiveAt) {
				stored.BandwidthDownMbps, stored.BandwidthUpMbps, stored.BandwidthCheck = n.BandwidthDownMbps, n.BandwidthUpMbps, effectiveAt
			}
		} else if !stored.DetectionLastCheck.After(effectiveAt) {
			keepReal := stored.DetectionKind == subscription.DetectionKindReal && n.DetectionKind == subscription.DetectionKindHealth && time.Since(stored.DetectionLastCheck) < 24*time.Hour
			if !keepReal {
				stored.Available, stored.Latency, stored.DetectionKind = n.Available, n.Latency, n.DetectionKind
				stored.DetectionLastCheck = effectiveAt
				stored.DetectionFailReason, stored.DetectionFailDetail = n.DetectionFailReason, n.DetectionFailDetail
			}
		}
		updated, err := encodeSharedNode(stored)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE shared_nodes SET node_json=? WHERE node_id=?`, updated, n.ID); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.sharedCatalogVersion.Add(1)
	return nil
}

func sharedNodeDetectionView(n *subscription.Node, mode string) DetectionResultView {
	target := "connectivity"
	if mode == "bandwidth" {
		target = "bandwidth"
	}
	return DetectionResultView{TargetName: target, Available: n.Available, Latency: n.Latency, Error: n.DetectionFailReason, CheckedAt: n.DetectionLastCheck, DownMbps: n.BandwidthDownMbps, UpMbps: n.BandwidthUpMbps}
}
