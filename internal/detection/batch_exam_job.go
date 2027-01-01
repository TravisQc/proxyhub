package detection

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"sync"

	"github.com/taliove/proxyhub/internal/jobs"
	"github.com/taliove/proxyhub/internal/subscription"
)

// batchExamConcurrency 批量体检并发度(串行或低并发):避免总量大时墙钟失控。
// 设为 2 供未来调优(现串行实现,带注释常量)。
const batchExamConcurrency = 2

// 批量体检模式:simplified(默认,出网+稳定性+基准下行)| full(完整四段,与单节点深度体检同口径)|
// backfill(补齐信息:出网画像+解锁+短采样稳定性,跳多地域与基准,见 exam_backfill.go)。
const (
	BatchExamModeSimplified = "simplified"
	BatchExamModeFull       = "full"
	BatchExamModeBackfill   = "backfill"
)

// normalizeBatchExamMode 归一化批量体检模式:空(老任务 params 无此字段,或调用方未指定)
// 一律落 simplified;未知值报错而非静默降级。
func normalizeBatchExamMode(mode string) (string, error) {
	switch mode {
	case "", BatchExamModeSimplified:
		return BatchExamModeSimplified, nil
	case BatchExamModeFull:
		return BatchExamModeFull, nil
	case BatchExamModeBackfill:
		return BatchExamModeBackfill, nil
	default:
		return "", fmt.Errorf("batch_exam: unknown mode %q", mode)
	}
}

// newBatchExamParams 构造批量体检参数:mode 归一化后显式落 params,供任务中心展示。
func newBatchExamParams(nodeKeys []string, scope, mode string) (batchExamParams, error) {
	normalized, err := normalizeBatchExamMode(mode)
	if err != nil {
		return batchExamParams{}, err
	}
	return batchExamParams{NodeKeys: nodeKeys, Scope: scope, Mode: normalized}, nil
}

// BatchExamEvent 批量体检事件:进度更新(每节点一行)。
type BatchExamEvent struct {
	Phase    string      `json:"phase"` // "node_start" | "node_done" | "node_error" | "done" | "cancelled"
	NodeKey  string      `json:"node_key,omitempty"`
	NodeName string      `json:"node_name,omitempty"`
	Current  int         `json:"current,omitempty"` // 已完成节点数
	Total    int         `json:"total,omitempty"`   // 总节点数
	Error    string      `json:"error,omitempty"`   // node_error 时的错误信息
	Report   *ExamReport `json:"report,omitempty"`  // node_done 时的简化报告
}

// batchExamParams 批量体检参数:节点 key 列表。凭证不入库,活节点经内存旁路传递。
type batchExamParams struct {
	NodeKeys []string `json:"node_keys"`
	// Scope 触发范围标记("all"/"selected"),仅用于任务中心展示,不影响执行语义
	Scope string `json:"scope,omitempty"`
	// Mode 体检模式:simplified(默认)| full(完整四段)| backfill(补齐信息)。
	Mode string `json:"mode,omitempty"`
	// UserID 任务属主(多租户):旁路与回调按属主索引,0 = 未归属(旧调用路径)。
	UserID int64 `json:"user_id,omitempty"`
}

// SimplifiedExamRunner 运行精简体检:出网 + 稳定性 + 基准下行,跳过多地域 8 区与解锁。
// 与 ExamRunner 签名一致,可直接注入。
type SimplifiedExamRunner func(ctx context.Context, node *subscription.Node, emit func(ExamEvent)) ExamReport

// batchExamKind 批量体检 kind:逐节点体检(模式由 params 选 runner),每节点落历史并记录进度。
// 含凭证的活节点仅在内存中,重启后不能仅凭节点 key 和游标续跑。
type batchExamKind struct {
	runSimplified SimplifiedExamRunner
	runFull       ExamRunner                                            // full 模式:完整四段,与单节点深度体检同口径
	runBackfill   SimplifiedExamRunner                                  // backfill 模式:补齐信息(轻量,见 exam_backfill.go)
	onComplete    func(userID int64, nodeKey string, report ExamReport) // 落历史 + 触发标签重算
	onErr         func(error)
	nodes         sync.Map // examNodeRef -> *subscription.Node(活节点,仅内存)
}

func (k *batchExamKind) Name() string    { return "batch_exam" }
func (k *batchExamKind) Resumable() bool { return false }

// CancelEvent 取消时补发的终止事件。
func (k *batchExamKind) CancelEvent() (json.RawMessage, bool) {
	b, err := json.Marshal(BatchExamEvent{Phase: "cancelled"})
	if err != nil {
		if k.onErr != nil {
			k.onErr(fmt.Errorf("batch_exam: marshal cancel event: %w", err))
		}
		return nil, false
	}
	return b, true
}

// resolveRunner 按 params mode 选 runner:空/simplified 用精简 runner,full 用完整 runner,
// backfill 用补齐 runner。SimplifiedExamRunner 与 ExamRunner 签名一致,选中后统一为同一调用形态。
func (k *batchExamKind) resolveRunner(mode string) (SimplifiedExamRunner, error) {
	normalized, err := normalizeBatchExamMode(mode)
	if err != nil {
		return nil, err
	}
	if normalized == BatchExamModeFull {
		if k.runFull == nil {
			return nil, fmt.Errorf("batch_exam: full mode requested but full runner not configured")
		}
		return SimplifiedExamRunner(k.runFull), nil
	}
	if normalized == BatchExamModeBackfill {
		if k.runBackfill == nil {
			return nil, fmt.Errorf("batch_exam: backfill mode requested but backfill runner not configured")
		}
		return k.runBackfill, nil
	}
	if k.runSimplified == nil {
		return nil, fmt.Errorf("batch_exam: simplified runner not configured")
	}
	return k.runSimplified, nil
}

// Run 批量体检主循环:解析参数 -> 按 mode 选 runner -> 逐节点串行体检 -> 每节点落历史 + 推进度。
func (k *batchExamKind) Run(ctx context.Context, params json.RawMessage, cursor string, emit func(json.RawMessage), progress func(string)) error {
	var p batchExamParams
	if err := json.Unmarshal(params, &p); err != nil {
		return fmt.Errorf("batch_exam: unmarshal params: %w", err)
	}

	// mode 决定每节点跑精简还是完整四段;老任务 params 无 mode 字段,归一化为 simplified。
	runExam, err := k.resolveRunner(p.Mode)
	if err != nil {
		return err
	}

	total := len(p.NodeKeys)
	startIdx := 0

	// cursor 表示已完成节点数,仅在活节点仍在内存中时可用作起点。
	if cursor != "" {
		completed, err := strconv.Atoi(cursor)
		if err == nil && completed >= 0 && completed < total {
			startIdx = completed
		}
	}

	// 逐节点串行体检(未来可改为 semaphore 控制的低并发)
	for i := startIdx; i < total; i++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		nodeKey := p.NodeKeys[i]
		current := i + 1

		// 发射 node_start 事件
		k.emitEvent(emit, BatchExamEvent{
			Phase:   "node_start",
			NodeKey: nodeKey,
			Current: current,
			Total:   total,
		})

		// 从内存旁路取活节点(按属主索引)
		v, ok := k.nodes.Load(examNodeRef{userID: p.UserID, nodeKey: nodeKey})
		if !ok {
			// 节点不在内存池:发射 node_error 事件,继续下一个
			k.emitEvent(emit, BatchExamEvent{
				Phase:   "node_error",
				NodeKey: nodeKey,
				Current: current,
				Total:   total,
				Error:   "node not found in memory pool",
			})
			progress(strconv.Itoa(current))
			continue
		}

		node := v.(*subscription.Node)

		// 运行体检(精简或完整四段,由 params mode 决定)
		report := runExam(ctx, node, func(e ExamEvent) {
			// 体检内部事件不转发(批量体检只推进度,不推详细采样)
		})

		// 体检中途被取消:不落地半截报告、不发 node_done(取消语义=本节点无产出)。
		if ctx.Err() != nil {
			return ctx.Err()
		}

		if report.Cancelled {
			return context.Canceled
		}
		if report.Retryable {
			k.emitEvent(emit, BatchExamEvent{Phase: "node_error", NodeKey: nodeKey, NodeName: node.Name, Current: current, Total: total, Error: report.Error})
			return fmt.Errorf("batch_exam: probe deferred: %s", report.Error)
		}

		// 有稳定性段才走完成回调(与单节点体检语义一致);backfill 例外——
		// 死节点/出网全失败/建会话失败时报告无稳定性段,但"补齐信息"恰恰要把
		// connectivity=不可用 写回 node_health(Check H1:否则死节点永远是空杠)。
		if (report.Stability != nil || report.Source == ExamSourceBackfill) && k.onComplete != nil {
			k.onComplete(p.UserID, nodeKey, report)
		}

		// 发射 node_done 事件
		k.emitEvent(emit, BatchExamEvent{
			Phase:    "node_done",
			NodeKey:  nodeKey,
			NodeName: node.Name,
			Current:  current,
			Total:    total,
			Report:   &report,
		})

		// 记录进度游标
		progress(strconv.Itoa(current))
	}

	// 发射 done 事件
	k.emitEvent(emit, BatchExamEvent{Phase: "done", Current: total, Total: total})
	return nil
}

// OnComplete jobs 运行时自然完成 hook:批量体检自己管理每节点落历史,此处无需额外动作。
func (k *batchExamKind) OnComplete(key string, runErr error) {
	// 批量任务已在 Run 中逐节点调用 k.onComplete,此处空实现
}

// emitEvent 辅助函数:marshal + emit,失败时记日志。
func (k *batchExamKind) emitEvent(emit func(json.RawMessage), ev BatchExamEvent) {
	b, err := json.Marshal(ev)
	if err != nil {
		if k.onErr != nil {
			k.onErr(fmt.Errorf("batch_exam: marshal event: %w", err))
		}
		return
	}
	emit(b)
}

// BatchExamJobManager 批量体检任务管理器:封装 jobs.Manager,提供启动/取消/订阅接口。
type BatchExamJobManager struct {
	mgr           *jobs.Manager
	kind          *batchExamKind
	scheduledKind *batchExamKind
}

// BatchExamJobOption 配置批量体检任务管理器。
type BatchExamJobOption func(*batchExamJobConfig)

type batchExamJobConfig struct {
	store       *jobs.Store
	onErr       func(error)
	runBackfill SimplifiedExamRunner
}

// WithBatchExamJobStore 注入 jobs 表存储:任务生命周期持久化。
func WithBatchExamJobStore(st *jobs.Store) BatchExamJobOption {
	return func(c *batchExamJobConfig) { c.store = st }
}

// WithBatchExamErrorHandler 注入错误回调。
func WithBatchExamErrorHandler(h func(error)) BatchExamJobOption {
	return func(c *batchExamJobConfig) { c.onErr = h }
}

// WithBatchExamBackfillRunner 注入「补齐信息」运行器(mode=backfill);未注入时 backfill 请求报错。
func WithBatchExamBackfillRunner(r SimplifiedExamRunner) BatchExamJobOption {
	return func(c *batchExamJobConfig) { c.runBackfill = r }
}

// NewBatchExamJobManager 构造批量体检任务管理器。
// runSimplified: 精简体检运行器(出网 + 稳定性 + 基准下行),mode=simplified 或未指定时使用。
// runFull: 完整体检运行器(完整四段,与单节点深度体检同口径),mode=full 时使用。
// onComplete: 每节点完成回调(落历史 + 触发标签重算)。
func NewBatchExamJobManager(runSimplified SimplifiedExamRunner, runFull ExamRunner, onComplete func(userID int64, nodeKey string, report ExamReport), opts ...BatchExamJobOption) *BatchExamJobManager {
	cfg := batchExamJobConfig{}
	for _, o := range opts {
		o(&cfg)
	}

	k := &batchExamKind{
		runSimplified: runSimplified,
		runFull:       runFull,
		runBackfill:   cfg.runBackfill,
		onComplete:    onComplete,
		onErr:         cfg.onErr,
	}

	mopts := []jobs.Option{jobs.WithBufferCap(512)}
	if cfg.onErr != nil {
		mopts = append(mopts, jobs.WithErrorHandler(cfg.onErr))
	}
	mgr := jobs.NewManager(cfg.store, mopts...)
	mgr.Register(k)
	scheduled := &batchExamKind{runSimplified: runSimplified, runFull: runFull, runBackfill: cfg.runBackfill, onComplete: onComplete, onErr: cfg.onErr}
	mgr.Register(scheduledBatchExamKind{scheduled})
	return &BatchExamJobManager{mgr: mgr, kind: k, scheduledKind: scheduled}
}

// Start 启动批量体检任务:nodeKeys 为空则对全部节点体检。返回任务 key(供订阅/取消)。
// 等价于 StartFor(0, ...)(未归属分片,旧语义)。
func (m *BatchExamJobManager) Start(nodeKeys []string, nodes []*subscription.Node, scope string, mode string) (string, error) {
	return m.StartFor(0, nodeKeys, nodes, scope, mode)
}

// StartFor 与 Start 同语义,但按属主分片(多租户):每用户各自一个进行中批量体检,
// 互不附加、互不取消;nodes 是活节点列表(含凭证),存入按属主索引的内存旁路。
// scope 为触发范围标记("all"/"selected"),仅记录进 params 供任务中心展示。
// mode 为体检模式(simplified/full),空按 simplified。
func (m *BatchExamJobManager) StartFor(userID int64, nodeKeys []string, nodes []*subscription.Node, scope string, mode string) (string, error) {
	ctx := jobs.WithRequest(context.Background(), jobs.Request{Scope: jobs.ScopePrivate, ActorUserID: userID})
	return m.StartRequestFor(ctx, userID, nodeKeys, nodes, scope, mode)
}

// StartRequestFor retains the actor independently of the effective owner.
func (m *BatchExamJobManager) StartRequestFor(ctx context.Context, userID int64, nodeKeys []string, nodes []*subscription.Node, scope string, mode string) (string, error) {
	// 活节点存内存旁路(按属主索引)
	for _, n := range nodes {
		m.kind.nodes.Store(examNodeRef{userID: userID, nodeKey: n.NodeKey()}, n)
	}

	p, err := newBatchExamParams(nodeKeys, scope, mode)
	if err != nil {
		return "", err
	}
	p.UserID = userID
	params, err := json.Marshal(p)
	if err != nil {
		return "", fmt.Errorf("batch_exam: marshal params: %w", err)
	}

	// 任务 key 固定为 "batch_exam"(按属主分片单例:同一用户同一时刻只能跑一个批量体检)
	key := "batch_exam"
	request := jobs.RequestFromContext(ctx)
	request.Scope = jobs.ScopePrivate
	sub, err := m.mgr.OpenScoped(request, userID, m.kind.Name(), key, params)
	if err != nil {
		return "", err
	}
	sub.Close() // 立即关闭订阅(任务已启动,此处不消费事件)

	return key, nil
}

// Subscribe 订阅批量体检任务事件流:回放 + 直播。任务不存在时返回错误。
// 用 Attach 而非 Open:订阅不得幻影启动一个 params 为空的假任务。
// 调用方需在订阅结束时 Close。
func (m *BatchExamJobManager) Subscribe(key string) (*jobs.Subscription, error) {
	return m.mgr.Attach(m.kind.Name(), key)
}

// SubscribeFor 订阅指定属主的批量体检任务事件流(多租户)。
func (m *BatchExamJobManager) SubscribeFor(userID int64, key string) (*jobs.Subscription, error) {
	return m.mgr.AttachFor(userID, m.kind.Name(), key)
}

// Cancel 取消批量体检任务。
func (m *BatchExamJobManager) Cancel(key string) bool {
	return m.mgr.Cancel(m.kind.Name(), key)
}

// CancelFor 取消指定属主的批量体检任务(多租户)。
func (m *BatchExamJobManager) CancelFor(userID int64, key string) bool {
	return m.mgr.CancelFor(userID, m.kind.Name(), key)
}

// RecoverInterrupted 将重启前仍在运行的批量体检标记为 interrupted,保留已有进度和历史。
func (m *BatchExamJobManager) RecoverInterrupted() error {
	return m.mgr.RecoverOwn()
}

// scheduledBatchExamKind separates the system orchestration from private batches.
type scheduledBatchExamKind struct{ *batchExamKind }

func (scheduledBatchExamKind) Name() string { return "scheduled_batch_exam" }

// StartScheduled runs one explicitly shared system batch without a user owner.
func (m *BatchExamJobManager) StartScheduled(nodeKeys []string, nodes []*subscription.Node, mode string) (string, error) {
	p, err := newBatchExamParams(nodeKeys, "all", mode)
	if err != nil {
		return "", err
	}
	params, err := json.Marshal(p)
	if err != nil {
		return "", fmt.Errorf("scheduled_batch_exam: marshal params: %w", err)
	}
	for _, node := range nodes {
		m.scheduledKind.nodes.Store(examNodeRef{nodeKey: node.NodeKey()}, subscription.CloneNode(node))
	}
	const key = "scheduled_batch_exam"
	sub, err := m.mgr.OpenForceScoped(jobs.Request{Scope: jobs.ScopeShared}, 0, key, key, params)
	if err != nil {
		return "", err
	}
	sub.Close()
	return key, nil
}

// CancelScheduled stops the system parent; shared probe executions retain their own contexts.
func (m *BatchExamJobManager) CancelScheduled(key string) bool {
	return m.mgr.CancelShared("scheduled_batch_exam", key)
}
