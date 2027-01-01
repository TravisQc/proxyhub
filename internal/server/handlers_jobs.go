package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/taliove/proxyhub/internal/detection"
	"github.com/taliove/proxyhub/internal/jobs"
)

// JobInfo 通用任务信息(供任务中心展示)。
type JobInfo struct {
	Scope     jobs.Scope      `json:"scope"`
	Attached  bool            `json:"attached"`
	ID        int64           `json:"id"`
	Kind      string          `json:"kind"`
	Key       string          `json:"key"`
	Status    jobs.Status     `json:"status"`
	Cursor    string          `json:"cursor,omitempty"` // 游标进度
	Params    json.RawMessage `json:"params,omitempty"` // 启动参数(前端据此生成可读范围标识)
	CreatedAt string          `json:"created_at"`
	UpdatedAt string          `json:"updated_at"`
}

// handleListJobs GET /api/jobs 列出任务(从 jobs 表读取)。
// 按请求者用户口径(多租户):普通用户只见自己发起的任务;超管未 impersonate 看全量。
func (s *Server) handleListJobs(w http.ResponseWriter, r *http.Request) {
	if s.st == nil {
		http.Error(w, "storage not initialized", http.StatusServiceUnavailable)
		return
	}
	scope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}

	// 查询参数:kind 单值筛选(可选);status 支持逗号分隔多值(ANY 匹配),
	// 空段忽略,参数非空但无任何有效段时结果为空(不回退为不过滤)。
	kindFilter := r.URL.Query().Get("kind")
	statusFilter := r.URL.Query().Get("status")

	// statusSet 为 nil 表示未传 status 参数(不过滤);非 nil 即使为空集也参与过滤。
	var statusSet map[string]struct{}
	if statusFilter != "" {
		statusSet = make(map[string]struct{})
		for _, seg := range strings.Split(statusFilter, ",") {
			if seg == "" {
				continue
			}
			statusSet[seg] = struct{}{}
		}
	}

	// 从 jobs 表加载记录(当前无分页,任务表行数可控);按属主过滤(ticket 07)。
	records, err := s.st.Jobs().LoadAllByUser(viewScopeUserID(scope))
	if err != nil {
		s.logger.Error("list jobs failed", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	attachments, err := s.st.Jobs().AttachmentFlags(scope.UserID)
	if err != nil {
		s.logger.Error("load job attachments failed", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	// 筛选与转换
	var jobs []JobInfo
	for _, rec := range records {
		if kindFilter != "" && rec.Kind != kindFilter {
			continue
		}
		if statusSet != nil {
			if _, ok := statusSet[string(rec.Status)]; !ok {
				continue
			}
		}
		jobs = append(jobs, JobInfo{
			Scope:     rec.Scope,
			Attached:  attachments[rec.ID],
			ID:        rec.ID,
			Kind:      rec.Kind,
			Key:       rec.Key,
			Status:    rec.Status,
			Cursor:    rec.Cursor,
			Params:    rec.Params,
			CreatedAt: rec.CreatedAt.Format("2006-01-02 15:04:05"),
			UpdatedAt: rec.UpdatedAt.Format("2006-01-02 15:04:05"),
		})
	}

	if jobs == nil {
		jobs = []JobInfo{} // 返回空数组而非 null
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(jobs)
}

// handleCancelJob POST /api/jobs/{kind}/{key}/cancel 取消指定任务。
// 属主闸门(多租户):普通用户只能取消自己名下的 running 任务(超管未 impersonate 不受限);
// 他人/全局(user_id=0)任务对普通用户等同不存在,409 与"无进行中任务"同口径,不暴露存在性。
func (s *Server) handleCancelJob(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	key := r.PathValue("key")

	if kind == "" || key == "" {
		http.Error(w, "missing kind or key", http.StatusBadRequest)
		return
	}

	scope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	if kind == "shared_probe" {
		if !s.requireSuperAdmin(w, r) {
			return
		}
		parts := strings.Split(key, "/")
		if len(parts) != 3 || !detection.DefaultCoordinator().Cancel(parts[0], parts[1], parts[2]) {
			writeJSONStatus(w, http.StatusConflict, map[string]string{"error": "no active shared probe"})
			return
		}
		writeJSON(w, map[string]string{"status": "cancelled"})
		return
	}
	if kind == "scheduled_batch_exam" {
		if !s.requireSuperAdmin(w, r) {
			return
		}
		if s.batchExamJobs == nil || !s.batchExamJobs.CancelScheduled(key) {
			writeJSONStatus(w, http.StatusConflict, map[string]string{"error": "no active job"})
			return
		}
		writeJSON(w, map[string]string{"status": "cancelled"})
		return
	}
	// 目标分片:普通用户只能取消自己名下的 running 任务(闸门校验);
	// 超管未 impersonate 时按 running 行的实际属主定位;请求不带任务 ID,跨分片重名时拒绝猜测。
	uid := viewScopeUserID(scope)
	owner := uid
	if uid > 0 {
		owned, err := s.st.Jobs().HasRunningForUser(uid, kind, key)
		if err != nil {
			s.logger.Error("check job ownership failed", "error", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !owned {
			writeJSONStatus(w, http.StatusConflict, map[string]string{"error": "no active job"})
			return
		}
	} else {
		var err error
		owner, err = s.st.Jobs().FindRunningOwner(kind, key)
		if errors.Is(err, jobs.ErrAmbiguousOwner) {
			writeJSONStatus(w, http.StatusConflict, map[string]string{"error": "ambiguous job owner"})
			return
		}
		if err != nil {
			s.logger.Error("find running job owner failed", "error", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
	}

	// 根据 kind 分发到对应管理器
	var cancelled bool
	switch kind {
	case "batch_detection":
		if s.detectionJobs != nil {
			if err := s.detectionJobs.CancelDetectionFor(owner); err == nil {
				cancelled = true
			}
		}
	case "batch_exam":
		if s.batchExamJobs != nil {
			cancelled = s.batchExamJobs.CancelFor(owner, key)
		}
	case "batch_stability":
		if s.batchStabilityJobs != nil {
			cancelled = s.batchStabilityJobs.CancelFor(owner, key)
		}
	case "batch_latency":
		if s.batchLatencyJobs != nil {
			cancelled = s.batchLatencyJobs.CancelFor(owner, key)
		}
	case "batch_speedtest":
		if s.speedtestJobs != nil {
			cancelled = s.speedtestJobs.CancelFor(owner, key)
		}
	case "exam":
		if s.examJobs != nil {
			cancelled = s.examJobs.CancelFor(owner, key)
		}
	case "exam_stability":
		if s.stabilityExamJobs != nil {
			cancelled = s.stabilityExamJobs.CancelFor(owner, key)
		}
	case "refresh":
		// 按属主分片取消(ticket 07):owner 已由闸门/属主查询定位
		cancelled = s.nodes.CancelRefreshForUser(owner, key)
	case "automatic_health":
		if source, ok := s.nodes.(interface {
			CancelAutomaticHealthForUser(int64, string) bool
		}); ok {
			cancelled = source.CancelAutomaticHealthForUser(owner, key)
		}
	case "airport_test":
		if s.airportTestJobs != nil {
			cancelled = s.airportTestJobs.CancelFor(owner, "airport_test", key)
		}
	default:
		http.Error(w, "unknown kind", http.StatusBadRequest)
		return
	}

	if !cancelled {
		writeJSONStatus(w, http.StatusConflict, map[string]string{"error": "no active job"})
		return
	}

	writeJSON(w, map[string]string{"status": "cancelled"})
}

// handleGetJobDetail GET /api/jobs/{id} 查询单个任务详情(从 jobs 表读取)。
// 行属他人返回 404,不暴露存在性(多租户)。
func (s *Server) handleGetJobDetail(w http.ResponseWriter, r *http.Request) {
	if s.st == nil {
		http.Error(w, "storage not initialized", http.StatusServiceUnavailable)
		return
	}
	scope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}

	idStr := r.PathValue("id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return
	}

	rec, err := s.st.Jobs().GetByUser(viewScopeUserID(scope), id)
	if err != nil {
		s.logger.Error("get job failed", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	if rec == nil {
		http.NotFound(w, r)
		return
	}

	attachments, err := s.st.Jobs().AttachmentFlags(scope.UserID)
	if err != nil {
		s.logger.Error("load job attachments failed", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	jobInfo := JobInfo{
		Scope:     rec.Scope,
		Attached:  attachments[rec.ID],
		ID:        rec.ID,
		Kind:      rec.Kind,
		Key:       rec.Key,
		Status:    rec.Status,
		Cursor:    rec.Cursor,
		Params:    rec.Params,
		CreatedAt: rec.CreatedAt.Format("2006-01-02 15:04:05"),
		UpdatedAt: rec.UpdatedAt.Format("2006-01-02 15:04:05"),
	}

	writeJSON(w, jobInfo)
}
