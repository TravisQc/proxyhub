package server

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/taliove/proxyhub/internal/detection"
	"github.com/taliove/proxyhub/internal/subscription"
)

// handleBatchLatency 启动批量延迟测试任务(并发测连通性与延迟,不做下载/上传测速)。
// node_keys 为空时对本人节点池中全部在架节点测延迟(含自建节点)。
func (s *Server) handleBatchLatency(w http.ResponseWriter, r *http.Request) {
	if s.detectionService == nil || s.batchLatencyJobs == nil || s.nodes == nil {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]string{"error": "detection service not initialized"})
		return
	}
	userScope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	effUID := EffectiveUserID(userScope)

	var req struct {
		NodeKeys []string `json:"node_keys"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}

	pool := s.mergeSelfHosted(s.nodes.NodesForUser(effUID), effUID)
	nodeKeys := req.NodeKeys
	scope := "selected"
	if len(nodeKeys) == 0 {
		scope = "all"
		for _, n := range pool {
			if n.Stale {
				continue
			}
			nodeKeys = append(nodeKeys, n.NodeKey())
		}
	}

	byKey := make(map[string]*subscription.Node, len(pool))
	for _, n := range pool {
		byKey[n.NodeKey()] = n
	}
	seen := make(map[string]bool, len(nodeKeys))
	nodes := make([]*subscription.Node, 0, len(nodeKeys))
	validKeys := make([]string, 0, len(nodeKeys))
	for _, nk := range nodeKeys {
		if seen[nk] {
			continue
		}
		if n, exists := byKey[nk]; exists {
			seen[nk] = true
			nodes = append(nodes, n)
			validKeys = append(validKeys, nk)
		}
	}

	key, err := s.batchLatencyJobs.StartFor(effUID, validKeys, nodes, scope)
	if err != nil {
		s.logger.Error("start batch latency failed", "error", err)
		writeJSONStatus(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}

	writeJSON(w, map[string]any{"status": "started", "key": key, "total": len(validKeys)})
}

// handleBatchLatencyCancel 取消批量延迟测试任务。
func (s *Server) handleBatchLatencyCancel(w http.ResponseWriter, r *http.Request) {
	if s.detectionService == nil || s.batchLatencyJobs == nil {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]string{"error": "detection service not initialized"})
		return
	}
	userScope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	if !s.batchLatencyJobs.CancelFor(EffectiveUserID(userScope), "batch_latency") {
		writeJSONStatus(w, http.StatusConflict, map[string]string{"error": "no active batch latency test"})
		return
	}
	writeJSON(w, map[string]string{"status": "cancelled"})
}

// runNodeLatencyTest 批量延迟测试的单节点执行器:单节点独立超时 15s,只测真实代理延迟。
func (s *Server) runNodeLatencyTest(ctx context.Context, node *subscription.Node) detection.TestResult {
	testCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return s.detectionService.TestNode(testCtx, node, "real")
}

// onBatchLatencyComplete 批量延迟测试单节点收口回调:持久化 node_health + 写回内存池与 nodes 表。
func (s *Server) onBatchLatencyComplete(userID int64, node *subscription.Node, result detection.TestResult) {
	if s.st != nil {
		if err := s.st.SaveTestResultForUser(userID, node.NodeKey(), node.Name, node.Source, result); err != nil {
			s.logger.Warn("save batch latency result failed", "node", node.NodeKey(), "error", err)
		}
	}
	if s.nodes != nil {
		s.nodes.UpdateNodeTestResultForUser(
			userID,
			node.NodeKey(),
			result.Mode,
			result.Available,
			result.Latency,
			0,
			0,
			result.FailReason,
			result.Error,
		)
	}
}
