package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/taliove/proxyhub/internal/store"
	"github.com/taliove/proxyhub/internal/subfilter"
	"github.com/taliove/proxyhub/internal/subscription"
)

func (s *Server) applyConditions(nodes []*subscription.Node, ep *store.Endpoint) []*subscription.Node {
	cond, err := subfilter.Parse(ep.Conditions)
	if err != nil {
		s.logger.Warn("invalid endpoint conditions, refusing candidate expansion",
			"endpoint", ep.ID, "error", err)
		return nil
	}
	return s.applyConditionsResolved(ep.UserID, nodes, cond)
}

// applyConditionsResolved 用已解析的条件过滤节点池。tag 维度按需拉取 node_tags;
// 拉取失败时保持限制并拒绝候选扩张。
func (s *Server) applyConditionsResolved(userID int64, nodes []*subscription.Node, cond subfilter.Conditions) []*subscription.Node {
	cond = s.resolveAirportConditions(userID, cond)
	if cond.IsEmpty() {
		return nodes
	}
	if !cond.NeedsTags() {
		return subfilter.Filter(nodes, nil, cond)
	}
	tagsByKey, ok := s.collectNodeTags(userID, nodes)
	if !ok {
		// 标签数据读不出时不放开条件。
		return nil
	}
	return subfilter.Filter(nodes, tagsByKey, cond)
}

// collectNodeTags 批量拉取指定属主节点池的自动标签(NodeKey -> tags)。
// 规避 SQLite 变量数上限。任一分块失败返回 ok=false,交由调用方降级。
func (s *Server) collectNodeTags(userID int64, nodes []*subscription.Node) (map[string][]string, bool) {
	keys := make([]string, 0, len(nodes))
	for _, n := range nodes {
		keys = append(keys, n.NodeKey())
	}
	const chunk = 500
	result := make(map[string][]string, len(keys))
	for i := 0; i < len(keys); i += chunk {
		end := i + chunk
		if end > len(keys) {
			end = len(keys)
		}
		part, err := s.st.ListNodeTagsForUser(userID, keys[i:end])
		if err != nil {
			s.logger.Warn("list node tags for conditions failed, refusing expansion", "error", err)
			return nil, false
		}
		for k, v := range part {
			result[k] = v
		}
	}
	return result, true
}

// handleUpdateEndpointConditions 设置订阅地址的节点范围条件。请求体即 Conditions 对象。
// 空条件落库为空串(表示全量);非法请求体 -> 400;端点不存在 -> 404。
// ticket 07: 校验属主,行属他人 404。
func (s *Server) handleUpdateEndpointConditions(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return
	}

	var cond subfilter.Conditions
	if err := json.NewDecoder(r.Body).Decode(&cond); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	cond, ok = s.resolveManagedAirportConditions(w, EffectiveUserID(scope), cond)
	if !ok {
		return
	}

	raw := ""
	if !cond.IsEmpty() {
		raw, err = cond.Marshal()
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
	}

	if err := s.st.UpdateEndpointConditionsForUser(EffectiveUserID(scope), id, raw); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		// JSON 已在上方校验,走到这里只剩真实 DB 错误:服务端故障回 500,不外泄底层信息。
		s.logger.Error("update endpoint conditions failed", "endpoint", id, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

// handlePreviewConditions 预览一组(未保存的)条件在当前节点池上的命中数,用于编辑时实时反馈。
// total = 全局过滤链后的可下发节点数;count = 再套用条件后命中的节点数。
// 返回 count + 前 N(20)个命中节点明细(名称/地区/延迟/带宽/来源/标签),便于条件配置时预览具体节点。
// 走与 /sub 同一条链,保证所见即所得。ticket 07: 按当前用户视角的节点池。
func (s *Server) handlePreviewConditions(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	effUID := EffectiveUserID(scope)
	var cond subfilter.Conditions
	if err := json.NewDecoder(r.Body).Decode(&cond); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	cond, ok = s.resolveManagedAirportConditions(w, effUID, cond)
	if !ok {
		return
	}
	// 条件预览无端点上下文,精选维度不参与(spec #70:精选是按已保存端点的候选集替换)。
	// 宕机免疫(issue #101)与实发同口径:免疫死节点在预览中也可见/可命中。
	// 逐级计数(issue #35):池被过滤链清空时,调用方能定位是哪一道清零。
	filtered, stages := s.filteredNodesForDeliveryWithStats(s.nodes.NodesForUser(effUID), effUID, nil, s.monitorImmuneKeys(effUID))
	matched := s.applyConditionsResolved(effUID, filtered, cond)

	// 取前 20 个命中节点的明细(多于 20 时截断,避免返回体过大;count 保留真实命中数)
	const previewLimit = 20
	detailNodes := matched
	if len(detailNodes) > previewLimit {
		detailNodes = matched[:previewLimit]
	}

	// 拉取节点标签用于明细展示(拉取失败时标签字段留空,不影响其余字段)
	nodeTags, _ := s.collectNodeTags(effUID, detailNodes)

	// 组装明细(预览不需要 blocked/unlockResults/稳定性分,传 nil)
	nodeDetails := toNodeViews(detailNodes, nil, nil, nodeTags, nil)

	writeJSON(w, map[string]any{
		"total":  len(filtered),
		"count":  len(matched),
		"nodes":  nodeDetails,
		"stages": stages,
	})
}

// resolveManagedAirportConditions applies the same ownership gate to saved and draft conditions.
func (s *Server) resolveManagedAirportConditions(w http.ResponseWriter, userID int64, cond subfilter.Conditions) (subfilter.Conditions, bool) {
	cond = s.resolveAirportConditions(userID, cond)
	if len(cond.AirportIDs) == 0 {
		return cond, true
	}
	owned, err := s.st.ListAirportsByUser(userID)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return cond, false
	}
	allowed := make(map[int64]bool, len(owned))
	for _, airport := range owned {
		allowed[airport.ID] = true
	}
	for _, id := range cond.AirportIDs {
		if id != -1 && !allowed[id] {
			http.Error(w, "invalid airport condition", http.StatusBadRequest)
			return cond, false
		}
	}
	return cond, true
}
