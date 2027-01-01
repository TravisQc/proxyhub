package server

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/taliove/proxyhub/internal/aggregator"
)

// decodeNodeKeyRequest 解析并验证包含 node_key 的 JSON 请求体
func decodeNodeKeyRequest(r *http.Request) (string, error) {
	var req struct {
		NodeKey string `json:"node_key"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return "", err
	}
	if req.NodeKey == "" {
		return "", http.ErrMissingBoundary // 重用标准错误表示缺失字段
	}
	return req.NodeKey, nil
}

// handleSetNodeOverride 设置机场节点覆盖层(region)。
// 按请求者属主写(多租户):同一节点可被不同用户独立覆盖,互不串扰。
// display_name 自 ADR 0047(issue #96)起拒收:命名统一走名称槽位(/api/slots),
// 避免"两套命名来源"并存。注意:旧客户端发空串是静默 no-op(不再清空任何值);
// 迁移落选行的 display_name 残留只能经槽位认领或 DELETE 整行清理。
func (s *Server) handleSetNodeOverride(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	var req struct {
		NodeKey     string `json:"node_key"`
		DisplayName string `json:"display_name"`
		Region      string `json:"region"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	if req.NodeKey == "" {
		http.Error(w, "node_key required", http.StatusBadRequest)
		return
	}
	if req.DisplayName != "" {
		http.Error(w, "display_name moved to name slots, use /api/slots", http.StatusBadRequest)
		return
	}

	if err := s.st.SetNodeRegionOverrideForUser(EffectiveUserID(scope), req.NodeKey, req.Region); err != nil {
		s.logger.Error("set node override failed", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	writeJSON(w, map[string]any{"success": true})
}

// handleClearNodeOverride 清除机场节点覆盖层(只清请求者自己名下的覆盖行)。
func (s *Server) handleClearNodeOverride(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	nodeKey, err := decodeNodeKeyRequest(r)
	if err != nil {
		http.Error(w, "invalid request or missing node_key", http.StatusBadRequest)
		return
	}

	if err := s.st.ClearNodeOverrideForUser(EffectiveUserID(scope), nodeKey); err != nil {
		s.logger.Error("clear node override failed", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	writeJSON(w, map[string]any{"success": true})
}

func (s *Server) handleCleanupNodes(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	effUID := EffectiveUserID(scope)

	var req struct {
		NodeKeys []string `json:"node_keys"`
		Action   string   `json:"action"` // "block" | "disable" | "delete"
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	if len(req.NodeKeys) == 0 {
		http.Error(w, "node_keys required", http.StatusBadRequest)
		return
	}
	if req.Action != "" && req.Action != "block" {
		http.Error(w, "only private blocking is supported", http.StatusBadRequest)
		return
	}
	available := make(map[string]bool)
	for _, n := range s.nodes.Nodes() {
		available[n.NodeKey()] = true
	}
	blocked := 0
	for _, key := range req.NodeKeys {
		if !available[key] {
			continue
		}
		if err := s.st.BlockNodeForUser(effUID, key); err != nil {
			s.logger.Error("block node failed", "error", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		blocked++
	}
	writeJSON(w, map[string]any{"success": true, "blocked": blocked})
}

func (s *Server) handlePurgeAirportNodes(w http.ResponseWriter, r *http.Request) {
	if !s.requireSuperAdmin(w, r) {
		return
	}
	scope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	removed, err := s.nodes.PurgeAirportNodesForUser(EffectiveUserID(scope))
	if errors.Is(err, aggregator.ErrPurgeConflict) {
		http.Error(w, "有刷新任务进行中,请稍后重试", http.StatusConflict)
		return
	}
	if err != nil {
		s.logger.Error("purge airport nodes failed", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	writeJSON(w, map[string]any{"success": true, "removed": removed})
}
