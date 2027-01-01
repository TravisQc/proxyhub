package server

import (
	"encoding/json"
	"net/http"
)

func (s *Server) handleSetNodeFavorite(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	nodeKey := r.PathValue("nodeKey")
	if nodeKey == "" {
		http.Error(w, "node_key is required", http.StatusBadRequest)
		return
	}
	// favorite 用指针:缺字段与显式 false 必须可区分,缺字段按 400 拒绝
	// (否则零值 false 会把"忘传字段"静默吞成"取消收藏")。
	var req struct {
		Favorite *bool `json:"favorite"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	if req.Favorite == nil {
		http.Error(w, "favorite required", http.StatusBadRequest)
		return
	}

	if err := s.st.SetNodeFavoriteForUser(EffectiveUserID(scope), nodeKey, *req.Favorite); err != nil {
		s.logger.Error("set node favorite failed", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	writeJSON(w, map[string]any{"success": true})
}
