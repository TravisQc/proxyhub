package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/taliove/proxyhub/internal/jobs"
	"github.com/taliove/proxyhub/internal/subscription"
	"strings"
	"time"
)

func decodeClashOpts(raw string) map[string]any {
	if raw == "" {
		return nil
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil || len(m) == 0 {
		return nil
	}
	normalizeJSONNumbers(m)
	return m
}

// clashOptsHasSkipCertVerify 报告 ClashOpts 顶层是否显式开启 skip-cert-verify(含下划线/大小写变体)。
func clashOptsHasSkipCertVerify(opts map[string]any) bool {
	for k, v := range opts {
		if strings.ToLower(strings.ReplaceAll(k, "_", "-")) != "skip-cert-verify" {
			continue
		}
		switch tv := v.(type) {
		case bool:
			if tv {
				return true
			}
		case int:
			if tv != 0 {
				return true
			}
		case int64:
			if tv != 0 {
				return true
			}
		case string:
			if strings.EqualFold(tv, "true") || tv == "1" {
				return true
			}
		}
	}
	return false
}

// normalizeJSONNumbers 把 json.Number 还原为整数(int/int64)或浮点数,
// 避免整数参数(如 hysteria 的 up: 20 / version: 5)在 float64 弱类型转字符串时
// 变成科学计数法 "2E+01" 导致 mihomo 解析失败。
func normalizeJSONNumbers(v any) any {
	switch tv := v.(type) {
	case map[string]any:
		for k, val := range tv {
			tv[k] = normalizeJSONNumbers(val)
		}
		return tv
	case []any:
		for i, elem := range tv {
			tv[i] = normalizeJSONNumbers(elem)
		}
		return tv
	case json.Number:
		if i, err := tv.Int64(); err == nil {
			return int(i)
		}
		if f, err := tv.Float64(); err == nil {
			return f
		}
		return tv.String()
	default:
		return v
	}
}

// UpdateNodeDetectionResult persists a shared identity's observation.
func (s *Store) UpdateNodeDetectionResult(_ int64, n *subscription.Node, mode string) error {
	if n == nil || n.ID == "" {
		return ErrInvalidInput
	}
	return s.SaveSharedNodeDetectionResult(n, mode, sharedAdapterVersion, time.Time{})
}

// ListRetagNodes visits each retained shared identity once.
func (s *Store) ListRetagNodes() ([]jobs.RetagNode, error) {
	nodes, err := s.LoadSharedNodePool()
	if err != nil {
		return nil, err
	}
	result := make([]jobs.RetagNode, 0, len(nodes))
	for _, n := range nodes {
		result = append(result, jobs.RetagNode{NodeKey: n.ID})
	}
	return result, nil
}

const nodePoolSelect = `SELECT node_key, name, type, server, port, uuid, password, alter_id, cipher, network, tls,
	       sni, grpc_service_name, region, source, available, latency_ms, stale, last_seen,
	       detection_last_check, bandwidth_down, bandwidth_up, bandwidth_check, plugin, plugin_opts,
	       detection_kind, detection_fail_reason, detection_fail_detail, user_id,
	       flow, reality_public_key, reality_short_id, client_fingerprint, grpc_authority, clash_opts, insecure
		FROM nodes`

func scanLegacyNodePool(rows *sql.Rows) ([]*subscription.Node, error) {
	var nodes []*subscription.Node
	for rows.Next() {
		var n subscription.Node
		var nodeKey string
		var clashOptsJSON string
		var tls, available, stale, insecure int
		var lastSeen, detectionLastCheck, bandwidthCheck *string
		if err := rows.Scan(
			&nodeKey, &n.Name, &n.Type, &n.Server, &n.Port, &n.UUID, &n.Password, &n.AlterID,
			&n.Cipher, &n.Network, &tls, &n.SNI, &n.GrpcServiceName,
			&n.Region, &n.Source, &available, &n.Latency, &stale, &lastSeen,
			&detectionLastCheck, &n.BandwidthDownMbps, &n.BandwidthUpMbps, &bandwidthCheck,
			&n.Plugin, &n.PluginOpts, &n.DetectionKind, &n.DetectionFailReason, &n.DetectionFailDetail,
			&n.UserID,
			&n.Flow, &n.RealityPublicKey, &n.RealityShortID, &n.ClientFingerprint, &n.GrpcAuthority,
			&clashOptsJSON, &insecure,
		); err != nil {
			return nil, fmt.Errorf("scan node: %w", err)
		}
		n.ClashOpts = decodeClashOpts(clashOptsJSON)
		n.TLS = tls == 1
		n.Insecure = insecure == 1
		n.Available = available == 1
		n.Stale = stale == 1
		n.LastSeen = parseTimeOrZero(lastSeen)
		n.DetectionLastCheck = parseTimeOrZero(detectionLastCheck)
		n.BandwidthCheck = parseTimeOrZero(bandwidthCheck)
		nodes = append(nodes, &n)
	}
	return nodes, rows.Err()
}
