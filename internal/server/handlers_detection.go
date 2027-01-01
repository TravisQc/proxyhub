package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/taliove/proxyhub/internal/detection"
	"github.com/taliove/proxyhub/internal/jobs"
	"github.com/taliove/proxyhub/internal/subscription"
)

// handleTriggerDetection 启动检测任务(jobs 运行时)
func (s *Server) handleTriggerDetection(w http.ResponseWriter, r *http.Request) {
	if s.detectionJobs == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		json.NewEncoder(w).Encode(map[string]string{
			"error": "detection service not initialized",
		})
		return
	}

	var req DetectionScope
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": "invalid request"})
		return
	}

	if req.Type != "selected" && !s.requireSuperAdmin(w, r) {
		return
	}
	if req.Type == "selected" {
		ids, _, _, ok := s.selectedProbeNodes(w, r, req.NodeKeys)
		if !ok {
			return
		}
		req.NodeKeys = ids
	}
	scope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	ctx := jobs.WithRequest(r.Context(), jobs.Request{Scope: jobs.ScopePrivate, ActorUserID: scope.UserID})
	if err := s.detectionJobs.TriggerDetectionFor(ctx, EffectiveUserID(scope), req); err != nil {
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "started"})
}

// handleCancelDetection 取消当前检测
func (s *Server) handleCancelDetection(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	if s.detectionJobs == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		json.NewEncoder(w).Encode(map[string]string{
			"error": "detection service not initialized",
		})
		return
	}

	if err := s.detectionJobs.CancelDetectionFor(EffectiveUserID(scope)); err != nil {
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "cancelled"})
}

// handleDetectionStatus 查询检测进度
func (s *Server) handleDetectionStatus(w http.ResponseWriter, r *http.Request) {
	if s.detectionJobs == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		json.NewEncoder(w).Encode(map[string]string{
			"error": "detection service not initialized",
		})
		return
	}

	scope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	status := s.detectionJobs.GetStatusFor(EffectiveUserID(scope))
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(status)
}

// handleGetDetectionTargets 获取检测目标配置(视角驱动):
// 超管未 impersonate = 全局配置;普通用户/impersonate = 本人覆盖(回退全局默认)。
func (s *Server) handleGetDetectionTargets(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	_ = scope
	targets, err := s.st.GetDetectionTargets()
	if err != nil {
		s.logger.Error("get detection targets failed", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(targets)
}

// handleSaveDetectionTargets 保存检测目标配置(视角驱动):
// 超管未 impersonate = 写全局;普通用户/impersonate = 写本人覆盖(user_settings)。
func (s *Server) handleSaveDetectionTargets(w http.ResponseWriter, r *http.Request) {
	if !s.requireSuperAdmin(w, r) {
		return
	}
	var targets []detection.Target

	if err := json.NewDecoder(r.Body).Decode(&targets); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": "invalid request"})
		return
	}

	err := s.st.SetDetectionTargets(targets)
	if err != nil {
		s.logger.Error("save detection targets failed", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}

// handleTestNode 按共享节点身份执行单节点测试。
func (s *Server) handleTestNode(w http.ResponseWriter, r *http.Request) {
	if s.detectionService == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		writeJSON(w, map[string]any{"error": "detection service not initialized"})
		return
	}
	var req struct {
		NodeKey string `json:"node_key"`
		Mode    string `json:"mode"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	// 支持四档：quick/real/bandwidth/speedtest(快速测速:基准下行 + 保留上行)
	if req.Mode != "quick" && req.Mode != "real" && req.Mode != "bandwidth" && req.Mode != "speedtest" {
		req.Mode = "quick"
	}

	// 未给目标是参数错误(400);给了但解析不到才是资源不存在(404)
	if req.NodeKey == "" {
		http.Error(w, "node_key is required", http.StatusBadRequest)
		return
	}
	scope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	effUID := EffectiveUserID(scope)
	node := s.resolveTestNode(effUID, req.NodeKey)
	if node == nil {
		http.NotFound(w, r)
		return
	}

	// bandwidth/speedtest 模式超时更长
	timeout := 20 * time.Second
	if req.Mode == "bandwidth" || req.Mode == "speedtest" {
		timeout = 90 * time.Second
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	// bandwidth 档走流式实现(固定时长采样,issue #143):legacy 的 io.Copy 全量下载
	// 路径已删除。不传采样回调,聚合结果口径与 SSE 流式端点一致。
	var result detection.TestResult
	if req.Mode == "bandwidth" {
		result = s.detectionService.TestBandwidthStream(ctx, node, nil)
	} else {
		result = s.detectionService.TestNode(ctx, node, req.Mode)
	}

	// 持久化到 node_health（统一测试路径）
	if err := s.st.SaveTestResultForUser(effUID, node.NodeKey(), node.Name, node.Source, result); err != nil {
		s.logger.Warn("save test result failed", "error", err)
		// 不阻断响应，测试结果仍返回
	}

	// 写回共享事实，所有用户在下次读取时看到相同观测。
	// 用 result.Mode 而非 req.Mode:speedtest 档结果 Mode=bandwidth,写回走带宽字段分支。
	s.writeTestObservation(effUID, node.NodeKey(), result)

	writeJSON(w, result)
}

// resolveTestNode returns a copy of a live, enabled shared configuration.
func (s *Server) resolveTestNode(_ int64, nodeKey string) *subscription.Node {
	if nodeKey == "" {
		return nil
	}
	for _, n := range s.nodes.Nodes() {
		if n.NodeKey() == nodeKey && !n.Stale && !n.GlobalDisabled {
			return subscription.CloneNode(n)
		}
	}
	return nil
}

// handleTestNodeStream 单节点带宽测试流式端点(SSE):实时推送采样点,完成后推 done。
// 只用于带宽类模式(EventSource 只能 GET+query)。
// mode=speedtest 时走快速测速档(基准端点 Cloudflare __down/__up,采样帧契约不变);
// 缺省保持 legacy bandwidth 口径(双档并存,现有 UX 零破坏)。
func (s *Server) handleTestNodeStream(w http.ResponseWriter, r *http.Request) {
	if s.detectionService == nil {
		http.Error(w, "detection service not initialized", http.StatusServiceUnavailable)
		return
	}

	// query 解析
	q := r.URL.Query()
	nodeKey := q.Get("node_key")

	scope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	effUID := EffectiveUserID(scope)
	node := s.resolveTestNode(effUID, nodeKey)
	if node == nil {
		http.NotFound(w, r)
		return
	}

	// SSE 响应头
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming not supported", http.StatusInternalServerError)
		return
	}

	// 全局 WriteTimeout=0(issue #143):SSE 自设写 deadline,与流式测速墙钟预算对齐
	// (默认 10s 下行 + 10s 上行 + 单方向硬超时与收尾余量,见 BandwidthStreamBudget),
	// 慢/死连接在 deadline 处被强制回收,handler goroutine 不残留。
	s.setWriteDeadline(w, s.detectionService.BandwidthStreamBudget())

	// emit SSE 帧(marshal + "data: ...\n\n" + Flush)
	emit := func(phase string, data any) {
		b, _ := json.Marshal(data)
		fmt.Fprintf(w, "data: %s\n\n", b)
		flusher.Flush()
	}

	// 流式测速,采样帧即时推送(双档:mode=speedtest 走基准端点,缺省 legacy)
	ctx := r.Context()
	var result detection.TestResult
	if q.Get("mode") == "speedtest" {
		result = s.detectionService.TestSpeedtestStream(ctx, node, func(sample detection.Sample) {
			emit("sample", sample)
		})
	} else {
		result = s.detectionService.TestBandwidthStream(ctx, node, func(sample detection.Sample) {
			emit("sample", sample)
		})
	}

	// 持久化(SaveTestResult + UpdateNodeTestResult,与现有 handleTestNode 一致)
	if err := s.st.SaveTestResultForUser(effUID, node.NodeKey(), node.Name, node.Source, result); err != nil {
		s.logger.Warn("save test result failed", "error", err)
	}
	s.writeTestObservation(effUID, node.NodeKey(), result)

	// done 帧(包含最终 TestResult 全字段)
	emit("done", map[string]any{
		"phase":         "done",
		"available":     result.Available,
		"down_mbps":     result.DownMbps,
		"up_mbps":       result.UpMbps,
		"elapsed_ms":    result.ElapsedMs,
		"min_down_mbps": result.MinDownMbps,
		"min_up_mbps":   result.MinUpMbps,
		"error":         result.Error,
	})
}

// handleNodeExamStream 单节点深度体检流式端点(SSE):任务化模型。
// 该节点无进行中任务则启动、有则附加;附加先回放缓冲事件(带序号)再转直播。
// 连接断开(r.Context() 取消)只结束本次 SSE,任务仍在后台跑,可重连续传。
// 落历史由任务生命周期负责(见 ExamJobManager),此处不再落盘。
func (s *Server) handleNodeExamStream(w http.ResponseWriter, r *http.Request) {
	if s.detectionService == nil || s.examJobs == nil {
		http.Error(w, "detection service not initialized", http.StatusServiceUnavailable)
		return
	}

	q := r.URL.Query()
	nodeKey := q.Get("node_key")

	scope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	effUID := EffectiveUserID(scope)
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
			s.logger.Warn("marshal exam frame failed", "error", err)
			return true // 序列化失败不是连接故障,继续后续帧
		}
		s.setWriteDeadline(w, sseFrameWriteBudget)
		if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
			return false // 写失败(含 deadline 到点):客户端已走,结束本次 SSE
		}
		flusher.Flush()
		return true
	}

	// force=1:"重新体检"语义,已收口的旧任务丢弃重开(进行中的任务不受影响,仍附加)。
	// 任务按属主分片(多租户):同节点不同用户各自单实例。
	var sub *detection.ExamSubscription
	if q.Get("force") == "1" {
		if !s.requireSuperAdmin(w, r) {
			return
		}
		sub = s.examJobs.OpenForceRequestFor(r.Context(), effUID, node.NodeKey(), node)
	} else {
		sub = s.examJobs.OpenRequestFor(r.Context(), effUID, node.NodeKey(), node)
	}
	defer sub.Close()

	// 先回放缓冲事件(附加语义),再转直播。
	for _, f := range sub.Replay {
		if !writeFrame(f) {
			return
		}
	}

	for {
		select {
		case <-r.Context().Done():
			// 连接断开:结束本次 SSE,任务继续在后台运行。
			return
		case f, ok := <-sub.Live:
			if !ok {
				// 任务收口,通道关闭。
				return
			}
			if !writeFrame(f) {
				return
			}
		}
	}
}

// handleNodeExamCancel 取消某节点的进行中体检任务:取消任务 ctx、推 cancelled 事件、不落历史。
// 无进行中任务返回 409。
func (s *Server) handleNodeExamCancel(w http.ResponseWriter, r *http.Request) {
	if !s.requireSuperAdmin(w, r) {
		return
	}
	if s.detectionService == nil || s.examJobs == nil {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]string{"error": "detection service not initialized"})
		return
	}

	scope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	effUID := EffectiveUserID(scope)
	nodeKey := s.resolveExamNodeKey(effUID, r)
	if nodeKey == "" {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "node_key is required"})
		return
	}

	if !s.examJobs.CancelFor(effUID, nodeKey) {
		writeJSONStatus(w, http.StatusConflict, map[string]string{"error": "no active exam"})
		return
	}

	writeJSON(w, map[string]string{"status": "cancelled"})
}

// resolveExamNodeKey resolves the stable shared identity supplied by the caller.
func (s *Server) resolveExamNodeKey(userID int64, r *http.Request) string {
	q := r.URL.Query()
	if nk := q.Get("node_key"); nk != "" {
		return nk
	}

	return ""
}

// handleGetExamLatest 查询某节点最近一次深度体检报告(完整体检口径:排除"出网+稳定性"
// 任务的缺段报告)。无历史返回 JSON null(200),不报错。
func (s *Server) handleGetExamLatest(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	nodeKey := s.resolveExamNodeKey(EffectiveUserID(scope), r)
	if nodeKey == "" {
		http.Error(w, "node_key is required", http.StatusBadRequest)
		return
	}
	entry, err := s.st.LatestCompleteExamHistoryForUser(EffectiveUserID(scope), nodeKey)
	if err != nil {
		s.logger.Error("get latest exam history failed", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, entry) // entry 可能为 nil -> null,前端据此判定"暂无体检"
}

// handleGetExamHistory 查询某节点深度体检历史(时间倒序,完整体检口径:排除"出网+稳定性"
// 任务的缺段报告)。无历史返回空数组(200),不报错。
func (s *Server) handleGetExamHistory(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	nodeKey := s.resolveExamNodeKey(EffectiveUserID(scope), r)
	if nodeKey == "" {
		http.Error(w, "node_key is required", http.StatusBadRequest)
		return
	}
	list, err := s.st.ListCompleteExamHistoryForUser(EffectiveUserID(scope), nodeKey)
	if err != nil {
		s.logger.Error("list exam history failed", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, list)
}

// handleBatchExam 启动批量体检:node_keys 为空则对全部节点体检。
// 普通用户必须明确选择节点;超管可执行全池。私人父任务按属主隔离,实际探针共享。
func (s *Server) handleBatchExam(w http.ResponseWriter, r *http.Request) {
	if s.detectionService == nil || s.batchExamJobs == nil {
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
		Mode     string   `json:"mode"` // simplified(默认)| full(完整四段)
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}

	// mode 校验:空按 simplified(老客户端不变);未知值 400,不静默降级。
	switch req.Mode {
	case "", detection.BatchExamModeSimplified, detection.BatchExamModeFull, detection.BatchExamModeBackfill:
	default:
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "invalid mode: want simplified, full or backfill"})
		return
	}

	nodeKeys, nodes, scope, selected := s.selectedProbeNodes(w, r, req.NodeKeys)
	if !selected {
		return
	}

	key, err := s.batchExamJobs.StartRequestFor(r.Context(), effUID, nodeKeys, nodes, scope, req.Mode)
	if err != nil {
		s.logger.Error("start batch exam failed", "error", err)
		writeJSONStatus(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}

	writeJSON(w, map[string]string{"status": "started", "key": key})
}

// TriggerScheduledExamAll submits a single global backfill orchestration.
func (s *Server) TriggerScheduledExamAll() {
	if s.batchExamJobs == nil {
		return
	}
	last, err := s.st.GetLatestJobByKindKeyForUser(0, "scheduled_batch_exam", "scheduled_batch_exam")
	if err != nil {
		s.logger.Error("scheduled exam: check previous execution failed", "error", err)
		return
	}
	if last != nil && sameDayLocal(last.CreatedAt, time.Now()) {
		return
	}
	pool := filterStaleNodes(s.nodes.Nodes())
	if len(pool) == 0 {
		return
	}
	keys := make([]string, 0, len(pool))
	for _, n := range pool {
		keys = append(keys, n.NodeKey())
	}
	if _, err := s.batchExamJobs.StartScheduled(keys, pool, detection.BatchExamModeBackfill); err != nil {
		s.logger.Warn("scheduled exam: start failed", "error", err)
	}
}

// handleBatchExamStream 订阅批量体检任务事件流(SSE):回放 + 直播。
func (s *Server) handleBatchExamStream(w http.ResponseWriter, r *http.Request) {
	if s.detectionService == nil || s.batchExamJobs == nil {
		http.Error(w, "detection service not initialized", http.StatusServiceUnavailable)
		return
	}

	userScope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	// 任务 key 固定为 "batch_exam"(按属主分片单例)
	key := "batch_exam"

	sub, err := s.batchExamJobs.SubscribeFor(EffectiveUserID(userScope), key)
	if err != nil {
		http.Error(w, "no active batch exam", http.StatusNotFound)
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

	// 回放缓冲事件
	for _, ev := range sub.Replay {
		if !writeFrame(ev.Data) {
			return
		}
	}

	// 转直播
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

// handleBatchExamCancel 取消批量体检任务。
func (s *Server) handleBatchExamCancel(w http.ResponseWriter, r *http.Request) {
	if s.detectionService == nil || s.batchExamJobs == nil {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]string{"error": "detection service not initialized"})
		return
	}

	userScope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	// 任务 key 固定为 "batch_exam"(按属主分片单例)
	key := "batch_exam"

	if !s.batchExamJobs.CancelFor(EffectiveUserID(userScope), key) {
		writeJSONStatus(w, http.StatusConflict, map[string]string{"error": "no active batch exam"})
		return
	}

	writeJSON(w, map[string]string{"status": "cancelled"})
}

// handleBatchSpeedtest 启动批量快速测速:对勾选节点逐个测基准下行(与体检基准行同口径)。
// node_keys 为空则对全部节点测速。
// 普通用户必须明确选择节点;超管可执行全池。私人父任务按属主隔离,实际探针共享。
func (s *Server) handleBatchSpeedtest(w http.ResponseWriter, r *http.Request) {
	if s.detectionService == nil || s.speedtestJobs == nil {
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

	key, err := s.speedtestJobs.StartRequestFor(r.Context(), effUID, nodeKeys, nodes, scope)
	if err != nil {
		s.logger.Error("start batch speedtest failed", "error", err)
		writeJSONStatus(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}

	writeJSON(w, map[string]string{"status": "started", "key": key})
}

// handleBatchSpeedtestStream 订阅批量快速测速任务事件流(SSE):回放 + 直播。
func (s *Server) handleBatchSpeedtestStream(w http.ResponseWriter, r *http.Request) {
	if s.detectionService == nil || s.speedtestJobs == nil {
		http.Error(w, "detection service not initialized", http.StatusServiceUnavailable)
		return
	}

	userScope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	// 任务 key 固定为 "batch_speedtest"(按属主分片单例)
	key := "batch_speedtest"

	sub, err := s.speedtestJobs.SubscribeFor(EffectiveUserID(userScope), key)
	if err != nil {
		http.Error(w, "no active batch speedtest", http.StatusNotFound)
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

	// 回放缓冲事件
	for _, ev := range sub.Replay {
		if !writeFrame(ev.Data) {
			return
		}
	}

	// 转直播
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

// handleBatchSpeedtestCancel 取消批量快速测速任务。
func (s *Server) handleBatchSpeedtestCancel(w http.ResponseWriter, r *http.Request) {
	if s.detectionService == nil || s.speedtestJobs == nil {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]string{"error": "detection service not initialized"})
		return
	}

	userScope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	// 任务 key 固定为 "batch_speedtest"(按属主分片单例)
	key := "batch_speedtest"

	if !s.speedtestJobs.CancelFor(EffectiveUserID(userScope), key) {
		writeJSONStatus(w, http.StatusConflict, map[string]string{"error": "no active batch speedtest"})
		return
	}

	writeJSON(w, map[string]string{"status": "cancelled"})
}

// sameDayLocal 两时间点是否同一本地日历日(夜间任务按用户去重用;与 jobs.sameDay 同口径)。
func sameDayLocal(t1, t2 time.Time) bool {
	y1, m1, d1 := t1.Local().Date()
	y2, m2, d2 := t2.Local().Date()
	return y1 == y2 && m1 == m2 && d1 == d2
}
