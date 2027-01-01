package server

import (
	"context"
	"encoding/json"
	"github.com/taliove/proxyhub/internal/subfilter"
	"github.com/taliove/proxyhub/internal/subscription"
	"net/http"
)

type attributedRefreshSource interface {
	StartRefreshJobRequestFor(context.Context, int64, string) (int64, string, bool, error)
	StartAirportRefreshJobRequestFor(context.Context, int64, string, int64) (int64, string, bool, error)
}

func (s *Server) startRefreshRequest(ctx context.Context, owner int64, trigger string, airportID int64) (int64, string, bool, error) {
	if source, ok := s.nodes.(attributedRefreshSource); ok {
		if airportID > 0 {
			return source.StartAirportRefreshJobRequestFor(ctx, owner, trigger, airportID)
		}
		return source.StartRefreshJobRequestFor(ctx, owner, trigger)
	}
	if airportID > 0 {
		return s.nodes.StartAirportRefreshJobForUser(owner, trigger, airportID)
	}
	return s.nodes.StartRefreshJobForUser(owner, trigger)
}

// personalNodeView overlays private preferences on fresh catalog copies.
func (s *Server) personalNodeView(nodes []*subscription.Node, userID int64) []*subscription.Node {
	overrides, err := s.st.ListNodeOverridesForUser(userID)
	if err != nil {
		s.logger.Error("load private node preferences failed", "error", err)
		return nil
	}
	airports, err := s.st.ListAirportsByUser(userID)
	if err != nil {
		s.logger.Error("load private source names failed", "error", err)
		return nil
	}
	names := make(map[int64]string, len(airports))
	for _, airport := range airports {
		names[airport.ID] = airport.Name
	}
	result := make([]*subscription.Node, 0, len(nodes))
	for _, n := range nodes {
		cp := subscription.CloneNode(n)
		if n.ID != "" {
			cp.Source = "shared"
			for _, id := range n.OriginIDs {
				if name, ok := names[id]; ok {
					cp.Source = name
					break
				}
			}
		}
		if override, ok := overrides[n.NodeKey()]; ok && override.Region != "" {
			cp.Region = override.Region
		}
		result = append(result, cp)
	}
	return result
}

// selectedProbeNodes makes the ordinary-user boundary explicit even for empty input.
func (s *Server) selectedProbeNodes(w http.ResponseWriter, r *http.Request, keys []string) ([]string, []*subscription.Node, string, bool) {
	if len(keys) == 0 && !s.requireSuperAdmin(w, r) {
		return nil, nil, "", false
	}
	pool := filterStaleNodes(s.nodes.Nodes())
	scope := "selected"
	if len(keys) == 0 {
		scope = "all"
		for _, n := range pool {
			keys = append(keys, n.NodeKey())
		}
	}
	byID := make(map[string]*subscription.Node, len(pool))
	for _, n := range pool {
		byID[n.NodeKey()] = n
	}
	seen := make(map[string]bool, len(keys))
	ids := make([]string, 0, len(keys))
	nodes := make([]*subscription.Node, 0, len(keys))
	for _, id := range keys {
		n, ok := byID[id]
		if !ok {
			http.Error(w, "node not found", http.StatusNotFound)
			return nil, nil, "", false
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
		nodes = append(nodes, subscription.CloneNode(n))
	}
	if len(ids) == 0 {
		http.Error(w, "no nodes selected", http.StatusBadRequest)
		return nil, nil, "", false
	}
	return ids, nodes, scope, true
}

func (s *Server) handleNodeReferenceIssues(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	issues, err := s.st.ListNodeReferenceIssuesForUser(EffectiveUserID(scope))
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	items := make([]map[string]any, 0, len(issues))
	for _, issue := range issues {
		items = append(items, map[string]any{"kind": issue.ResourceType, "resource_id": issue.ResourceID, "legacy_key": issue.LegacyKey, "reason": issue.InvalidReason})
	}
	writeJSON(w, map[string]any{"items": items})
}

func (s *Server) handleSetSharedNodeDisabled(w http.ResponseWriter, r *http.Request) {
	if !s.requireSuperAdmin(w, r) {
		return
	}
	var req struct {
		Disabled bool `json:"disabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	if err := s.st.SetSharedNodeDisabled(r.PathValue("nodeID"), req.Disabled); err != nil {
		http.NotFound(w, r)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

// resolveAirportConditions only resolves legacy names inside their owner's scope.
func (s *Server) resolveAirportConditions(userID int64, cond subfilter.Conditions) subfilter.Conditions {
	if len(cond.Airports) == 0 {
		return cond
	}
	airports, err := s.st.ListAirportsByUser(userID)
	if err != nil {
		cond.AirportIDs = []int64{-1}
		cond.Airports = nil
		return cond
	}
	byName := make(map[string]int64, len(airports))
	for _, airport := range airports {
		byName[airport.Name] = airport.ID
	}
	for _, name := range cond.Airports {
		if id, ok := byName[name]; ok {
			cond.AirportIDs = append(cond.AirportIDs, id)
		} else {
			cond.AirportIDs = append(cond.AirportIDs, -1)
			cond.InvalidAirports = append(cond.InvalidAirports, name)
		}
	}
	cond.Airports = nil
	return cond
}
