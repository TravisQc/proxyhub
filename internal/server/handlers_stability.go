package server

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/taliove/proxyhub/internal/detection"
)

// 本文件是"出网+稳定性"检查(动作2)的 HTTP 入口:批量形态(任务化,作用于勾选集)
// 与单节点形态(行内 SSE)共用同一语义——exam 出网段画像 + 稳定性评分,不含解锁/测速。
// 结果带 source=stability_check 落 exam_history;"最近体检"消费方只认完整体检口径,不被抢占。

// handleBatchStability 启动批量"出网+稳定性"任务:node_keys 为空则对全部节点检查。
// 按请求者用户空间(多租户):"全部"= 本人池分片;任务按属主分片,互不干扰。
func (s *Server) handleBatchStability(w http.ResponseWriter, r *http.Request) {
	if s.detectionService == nil || s.batchStabilityJobs == nil {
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

	nodeKeys, nodes, scope, selected := s.selectedProbeNodes(w, r, req.NodeKeys)
	if !selected {
		return
	}

	key, err := s.batchStabilityJobs.StartRequestFor(r.Context(), effUID, nodeKeys, nodes, scope)
	if err != nil {
		s.logger.Error("start batch stability failed", "error", err)
		writeJSONStatus(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}

	writeJSON(w, map[string]string{"status": "started", "key": key})
}

// handleBatchStabilityStream 订阅批量"出网+稳定性"任务事件流(SSE):回放 + 直播。
func (s *Server) handleBatchStabilityStream(w http.ResponseWriter, r *http.Request) {
	if s.detectionService == nil || s.batchStabilityJobs == nil {
		http.Error(w, "detection service not initialized", http.StatusServiceUnavailable)
		return
	}

	userScope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	// 任务 key 固定为 "batch_stability"(按属主分片单例)
	key := "batch_stability"

	sub, err := s.batchStabilityJobs.SubscribeFor(EffectiveUserID(userScope), key)
	if err != nil {
		http.Error(w, "no active batch stability check", http.StatusNotFound)
		return
	}
	defer sub.Close()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming not supported", http.StatusInternalServerError)
		return
	}

	// 全局 WriteTimeout=0(issue #143):每写一帧刷新写 deadline(见 sseFrameWriteBudget),
	// 写阻塞(慢/死连接)在 deadline 处强制出错即退出;批量任务在后台不受影响。
	writeFrame := func(data []byte) bool {
		s.setWriteDeadline(w, sseFrameWriteBudget)
		if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	for _, ev := range sub.Replay {
		if !writeFrame(ev.Data) {
			return
		}
	}

	for {
		select {
		case <-r.Context().Done():
			return
		case ev, ok := <-sub.Live:
			if !ok {
				return
			}
			if !writeFrame(ev.Data) {
				return
			}
		}
	}
}

// handleBatchStabilityCancel 取消批量"出网+稳定性"任务。
func (s *Server) handleBatchStabilityCancel(w http.ResponseWriter, r *http.Request) {
	if s.detectionService == nil || s.batchStabilityJobs == nil {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]string{"error": "detection service not initialized"})
		return
	}

	userScope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	key := "batch_stability"
	if !s.batchStabilityJobs.CancelFor(EffectiveUserID(userScope), key) {
		writeJSONStatus(w, http.StatusConflict, map[string]string{"error": "no active batch stability check"})
		return
	}

	writeJSON(w, map[string]string{"status": "cancelled"})
}

// handleNodeStabilityStream 单节点"出网+稳定性"检查流式端点(SSE):任务化模型,
// 与单节点深度体检同构——无进行中任务则启动、有则附加;附加先回放再转直播;
// 连接断开任务仍在后台跑,可重连续传。落历史(带来源标记)由任务生命周期负责。
func (s *Server) handleNodeStabilityStream(w http.ResponseWriter, r *http.Request) {
	if s.detectionService == nil || s.stabilityExamJobs == nil {
		http.Error(w, "detection service not initialized", http.StatusServiceUnavailable)
		return
	}

	q := r.URL.Query()
	nodeKey := q.Get("node_key")

	userScope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	effUID := EffectiveUserID(userScope)
	node := s.resolveTestNode(effUID, nodeKey)
	if node == nil {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming not supported", http.StatusInternalServerError)
		return
	}

	// 全局 WriteTimeout=0(issue #143):每写一帧刷新写 deadline(见 sseFrameWriteBudget),
	// 写阻塞(慢/死连接)在 deadline 处强制出错即结束本次 SSE;任务在后台不受影响。
	writeFrame := func(f detection.ExamFrame) bool {
		b, err := json.Marshal(f)
		if err != nil {
			s.logger.Warn("marshal stability exam frame failed", "error", err)
			return true // 序列化失败不是连接故障,继续后续帧
		}
		s.setWriteDeadline(w, sseFrameWriteBudget)
		if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
			return false // 写失败(含 deadline 到点):客户端已走,结束本次 SSE
		}
		flusher.Flush()
		return true
	}

	// force=1:"重新检查"语义,已收口的旧任务丢弃重开(进行中的任务不受影响,仍附加)。
	// 任务按属主分片(多租户):同节点不同用户各自单实例。
	var sub *detection.ExamSubscription
	if q.Get("force") == "1" {
		if !s.requireSuperAdmin(w, r) {
			return
		}
		sub = s.stabilityExamJobs.OpenForceRequestFor(r.Context(), effUID, node.NodeKey(), node)
	} else {
		sub = s.stabilityExamJobs.OpenRequestFor(r.Context(), effUID, node.NodeKey(), node)
	}
	defer sub.Close()

	for _, f := range sub.Replay {
		if !writeFrame(f) {
			return
		}
	}

	for {
		select {
		case <-r.Context().Done():
			return
		case f, ok := <-sub.Live:
			if !ok {
				return
			}
			if !writeFrame(f) {
				return
			}
		}
	}
}

// handleNodeStabilityCancel 取消某节点的进行中"出网+稳定性"检查:不落历史。无进行中任务返回 409。
func (s *Server) handleNodeStabilityCancel(w http.ResponseWriter, r *http.Request) {
	if !s.requireSuperAdmin(w, r) {
		return
	}
	if s.detectionService == nil || s.stabilityExamJobs == nil {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]string{"error": "detection service not initialized"})
		return
	}

	userScope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	effUID := EffectiveUserID(userScope)
	nodeKey := s.resolveExamNodeKey(effUID, r)
	if nodeKey == "" {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "node_key is required"})
		return
	}

	if !s.stabilityExamJobs.CancelFor(effUID, nodeKey) {
		writeJSONStatus(w, http.StatusConflict, map[string]string{"error": "no active stability check"})
		return
	}

	writeJSON(w, map[string]string{"status": "cancelled"})
}
