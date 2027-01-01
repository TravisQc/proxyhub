package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

// handleBlockNode 屏蔽机场节点（按 NodeKey）。写请求者本人名单(多租户)。
func (s *Server) handleBlockNode(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	key, err := decodeNodeKey(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.st.BlockNodeForUser(EffectiveUserID(scope), key); err != nil {
		s.logger.Error("block node failed", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]bool{"success": true})
}

// handleUnblockNode 取消屏蔽机场节点(只动请求者本人名单)。
func (s *Server) handleUnblockNode(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	key, err := decodeNodeKey(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.st.UnblockNodeForUser(EffectiveUserID(scope), key); err != nil {
		s.logger.Error("unblock node failed", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]bool{"success": true})
}

// batchBlockRequest 批量屏蔽/取消屏蔽请求体。
// 二选一：显式给出 node_keys，或给出 source（机场名，按当前节点池展开为该机场全部 NodeKey）。
type batchBlockRequest struct {
	NodeKeys []string `json:"node_keys"`
	Source   string   `json:"source"`
}

func (s *Server) resolveBatchKeys(req batchBlockRequest, userID int64) []string {
	if len(req.NodeKeys) > 0 {
		return req.NodeKeys
	}
	source := strings.TrimSpace(req.Source)
	if source == "" {
		return nil
	}
	seen := make(map[string]bool)
	var keys []string
	for _, n := range s.personalNodeView(s.nodes.NodesForUser(userID), userID) {
		if n.Source != source {
			continue
		}
		key := n.NodeKey()
		if !seen[key] {
			seen[key] = true
			keys = append(keys, key)
		}
	}
	return keys
}

// handleBatchBlockNodes 批量屏蔽：按机场（source）或显式 node_keys 一次性拉黑，跨刷新持久。
// 写请求者本人名单(多租户)。
func (s *Server) handleBatchBlockNodes(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	var req batchBlockRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	effUID := EffectiveUserID(scope)
	keys := s.resolveBatchKeys(req, effUID)
	if len(keys) == 0 {
		http.Error(w, "no matching nodes: provide node_keys or a valid source", http.StatusBadRequest)
		return
	}
	if err := s.st.BlockNodesForUser(effUID, keys); err != nil {
		s.logger.Error("batch block nodes failed", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"success": true, "count": len(keys)})
}

// handleBatchUnblockNodes 批量取消屏蔽：按机场（source）或显式 node_keys。
// 只动请求者本人名单(多租户)。
func (s *Server) handleBatchUnblockNodes(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	var req batchBlockRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	effUID := EffectiveUserID(scope)
	keys := s.resolveBatchKeys(req, effUID)
	if len(keys) == 0 {
		http.Error(w, "no matching nodes: provide node_keys or a valid source", http.StatusBadRequest)
		return
	}
	if err := s.st.UnblockNodesForUser(effUID, keys); err != nil {
		s.logger.Error("batch unblock nodes failed", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"success": true, "count": len(keys)})
}

// decodeNodeKey 从请求体解析 node_key（server:port）
func decodeNodeKey(r *http.Request) (string, error) {
	var req struct {
		NodeKey string `json:"node_key"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return "", errors.New("invalid request")
	}
	key := strings.TrimSpace(req.NodeKey)
	if key == "" {
		return "", errors.New("node_key is required")
	}
	return key, nil
}
