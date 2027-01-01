package server

import (
	"encoding/json"
	"net/http"

	"github.com/taliove/proxyhub/internal/subscription"
)

type refreshNamesRequest struct {
	NodeKeys []string `json:"node_keys"`
}

// handleRefreshNames evaluates the current private view without changing shared nodes.
func (s *Server) handleRefreshNames(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	var req refreshNamesRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	var targets map[string]bool
	if len(req.NodeKeys) > 0 {
		targets = make(map[string]bool, len(req.NodeKeys))
		for _, id := range req.NodeKeys {
			targets[id] = true
		}
	}
	nodes := s.refreshedNodeNames(EffectiveUserID(scope), targets)
	if targets != nil && len(nodes) != len(targets) {
		http.NotFound(w, r)
		return
	}
	writeJSON(w, map[string]any{
		"updated": len(nodes), "total": len(nodes),
		"nodes": toNodeViews(nodes, nil, nil, nil, nil),
	})
}

func (s *Server) refreshedNodeNames(userID int64, targets map[string]bool) []*subscription.Node {
	if s.nodes == nil {
		return nil
	}
	nodes := s.personalNodeView(s.nodes.Nodes(), userID)
	selected := make([]*subscription.Node, 0, len(nodes))
	for _, n := range nodes {
		if targets == nil || targets[n.NodeKey()] {
			selected = append(selected, n)
		}
	}
	selected = s.standardizeNodesForEndpoint(selected, nil, userID)
	return s.applyNameSlots(selected, userID)
}

// refreshAirportNodeNames returns the number of names evaluated for legacy internal callers.
func (s *Server) refreshAirportNodeNames(userID int64, targets map[string]bool) int {
	return len(s.refreshedNodeNames(userID, targets))
}
