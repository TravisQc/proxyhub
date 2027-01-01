package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/taliove/proxyhub/internal/subscription"
)

// seedLegacyNodes constructs pre-shared snapshots only for migration tests.
func seedLegacyNodes(s *Store, nodes []*subscription.Node) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := insertLegacyFixtureNodes(tx, nodes); err != nil {
		return err
	}
	return tx.Commit()
}

func insertLegacyFixtureNodes(tx *sql.Tx, nodes []*subscription.Node) error {
	if len(nodes) == 0 {
		return nil
	}
	stmt, err := tx.Prepare(`
		INSERT INTO nodes (
			node_key, name, type, server, port, uuid, password, alter_id, cipher, network, tls,
			sni, grpc_service_name, region, source, available, latency_ms, position, stale, last_seen,
			detection_last_check, bandwidth_down, bandwidth_up, bandwidth_check, plugin, plugin_opts,
			detection_kind, detection_fail_reason, detection_fail_detail, user_id,
			flow, reality_public_key, reality_short_id, client_fingerprint, grpc_authority, clash_opts, insecure
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(user_id, node_key) DO UPDATE SET
			name = excluded.name,
			type = excluded.type,
			server = excluded.server,
			port = excluded.port,
			uuid = excluded.uuid,
			password = excluded.password,
			alter_id = excluded.alter_id,
			cipher = excluded.cipher,
			network = excluded.network,
			tls = excluded.tls,
			sni = excluded.sni,
			grpc_service_name = excluded.grpc_service_name,
			region = excluded.region,
			source = excluded.source,
			available = excluded.available,
			latency_ms = excluded.latency_ms,
			position = excluded.position,
			stale = excluded.stale,
			last_seen = excluded.last_seen,
			detection_last_check = excluded.detection_last_check,
			bandwidth_down = excluded.bandwidth_down,
			bandwidth_up = excluded.bandwidth_up,
			bandwidth_check = excluded.bandwidth_check,
			plugin = excluded.plugin,
			plugin_opts = excluded.plugin_opts,
			detection_kind = excluded.detection_kind,
			detection_fail_reason = excluded.detection_fail_reason,
			detection_fail_detail = excluded.detection_fail_detail,
			flow = excluded.flow,
			reality_public_key = excluded.reality_public_key,
			reality_short_id = excluded.reality_short_id,
			client_fingerprint = excluded.client_fingerprint,
			grpc_authority = excluded.grpc_authority,
			clash_opts = excluded.clash_opts,
			insecure = excluded.insecure
	`)
	if err != nil {
		return fmt.Errorf("prepare upsert: %w", err)
	}
	defer stmt.Close()

	for i, n := range nodes {
		key := n.LegacyNodeKey()
		clashOptsJSON, err := encodeClashOpts(n.ClashOpts)
		if err != nil {
			return fmt.Errorf("encode clash_opts for %s: %w", key, err)
		}
		if _, err := stmt.Exec(
			key, n.Name, n.Type, n.Server, n.Port, n.UUID, n.Password, n.AlterID,
			n.Cipher, n.Network, boolToInt(n.TLS), n.SNI, n.GrpcServiceName,
			n.Region, n.Source, boolToInt(n.Available), n.Latency, i,
			boolToInt(n.Stale), timeOrNull(n.LastSeen),
			timeOrNull(n.DetectionLastCheck),
			n.BandwidthDownMbps, n.BandwidthUpMbps, timeOrNull(n.BandwidthCheck),
			n.Plugin, n.PluginOpts, n.DetectionKind, n.DetectionFailReason, n.DetectionFailDetail,
			n.UserID,
			n.Flow, n.RealityPublicKey, n.RealityShortID, n.ClientFingerprint, n.GrpcAuthority,
			clashOptsJSON, boolToInt(n.Insecure),
		); err != nil {
			return fmt.Errorf("upsert node %s: %w", key, err)
		}
	}
	return nil
}

func encodeClashOpts(opts map[string]any) (string, error) {
	if len(opts) == 0 {
		return "", nil
	}
	b, err := json.Marshal(opts)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func loadLegacyNodesForTest(s *Store) ([]*subscription.Node, error) {
	rows, err := s.db.Query(nodePoolSelect + ` ORDER BY position`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanLegacyNodePool(rows)
}
