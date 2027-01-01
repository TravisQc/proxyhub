package aggregator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/taliove/proxyhub/internal/config"
	"github.com/taliove/proxyhub/internal/detection"
	"github.com/taliove/proxyhub/internal/filter"
	"github.com/taliove/proxyhub/internal/healthcheck"
	"github.com/taliove/proxyhub/internal/jobs"
	"github.com/taliove/proxyhub/internal/poolops"
	"github.com/taliove/proxyhub/internal/region"
	"github.com/taliove/proxyhub/internal/store"
	"github.com/taliove/proxyhub/internal/subscription"
)

// 刷新事件级别
const (
	levelInfo  = "info"
	levelWarn  = "warn"
	levelError = "error"
)

// 刷新流水线阶段
const (
	stageFetch  = "fetch"
	stageCheck  = "check"
	stageFilter = "filter"
	stageDone   = "done"
)

// Notifier 告警接口（便于测试注入）
type Notifier interface {
	AlertAirportDown(airportName string, totalNodes int) error
	AlertLowAvailability(available, threshold int) error
	// Alert 通用告警(名称槽位空槽/恢复等,issue #100)
	Alert(title, content string) error
}

// Aggregator 订阅聚合调度器：拉取 → 检查 → 过滤 → 更新节点池 → 告警
type Aggregator struct {
	cfg       *config.Config
	fetcher   *subscription.Fetcher
	checker   *healthcheck.Checker
	filt      *filter.Filter
	alerter   Notifier
	st        *store.Store
	logger    *slog.Logger
	regionRec *region.Recognizer // 统一三层地区识别器(issue #37)

	mu sync.RWMutex
	// pool 是最近一次已提交的共享目录快照,所有用户读取同一组稳定身份。
	pool           []*subscription.Node
	catalogMu      sync.Mutex
	catalogVersion uint64
	// lastUpdate 是本进程最近一次发布共享目录的时刻。
	lastUpdate time.Time

	// refreshJobs 刷新任务运行时(jobs kind=refresh;单实例/取消/中断标记)。
	// 取代旧的 refreshing atomic 锁,互斥细化到机场级(见 refresh_job.go)。
	refreshJobs *jobs.Manager
	// poolOps 统一按机场 ID 和捕获版本提交来源快照。
	poolOps *poolops.StoreAdapter

	// refreshStartMu 串行化"冲突检查+发起任务"临界区(机场级互斥的 TOCTOU 防护;
	// 跨 kind 互斥同用:机场测试发起走 StartAirportTestExclusive,见 refresh_job.go)
	refreshStartMu sync.Mutex

	// airportTestConflict 跨 kind 互斥的测试侧查询回调(server 装配期注入,issue 0025);
	// nil 表示无测试运行时,冲突恒无。
	airportTestConflict func(airportID int64) (string, bool)

	// 告警冷却：同一问题只告警一次，恢复后清除
	alerted map[string]bool
}

// New 创建聚合器。会从库里回填上一次成功聚合的节点池快照，
// 使进程重启后立即有节点可用，无需等待一轮刷新（见 ADR 0008）。
func New(cfg *config.Config, alerter Notifier, st *store.Store, logger *slog.Logger) *Aggregator {
	// 统一三层地区识别器(issue #37):名称规则 -> 国旗 emoji 反解 -> GeoIP。
	// 各层构造失败只降级不报错;全量刷新与单机场 upsert 共用同一实例同一口径。
	regionRec := region.NewFromStore(st, logger)

	// 健康检查器:直连出口配置热读(settings 改后下一轮检查即生效,与检测主链路同一开关)。
	checker := healthcheck.NewChecker(
		cfg.HealthCheck.Timeout.Latency,
		cfg.HealthCheck.Timeout.Request,
		cfg.HealthCheck.TestURL,
		cfg.HealthCheck.Concurrent,
	)
	checker.SetDirectEgressConfigProvider(st.GetDirectEgressConfig)

	a := &Aggregator{
		cfg:       cfg,
		fetcher:   subscription.NewFetcher(cfg.Fetch.ConnectTimeout, cfg.Fetch.ReadTimeout),
		checker:   checker,
		filt:      filter.NewFilter(cfg.Filter.NodesPerRegion, cfg.Filter.Deduplicate),
		alerter:   alerter,
		st:        st,
		logger:    logger,
		regionRec: regionRec,

		alerted: make(map[string]bool),
	}
	// 刷新任务运行时:注册 refresh kind,恢复遗留 running 为 interrupted。
	// 用 RecoverOwn 而非 Recover:多 Manager 共存,不误标其他运行时续跑的任务。
	a.poolOps = poolops.NewStoreAdapter(st, regionRec)
	a.refreshJobs = jobs.NewManager(
		st.Jobs(),
		jobs.WithErrorHandler(func(err error) {
			logger.Warn("refresh job runtime error", "error", err)
		}),
	)
	a.refreshJobs.Register(&refreshKind{agg: a})
	a.refreshJobs.Register(&automaticHealthKind{agg: a})
	if err := a.refreshJobs.RecoverOwn(); err != nil {
		logger.Error("refresh jobs recover failed", "error", err)
	}
	// 启动即收口上进程残留的 running 刷新记录(本进程还没开始跑,running 必是死进程残留)
	if err := st.FailRunningRefreshRuns("process restarted"); err != nil {
		logger.Warn("fail stale running refresh runs failed", "error", err)
	}
	a.restoreNodePool()
	return a
}

// restoreNodePool 启动时整体替换快照。空快照清空池,读取失败则维持原状。
func (a *Aggregator) restoreNodePool() {
	if err := a.reloadSharedPool(); err != nil {
		a.logger.Error("restore shared catalog failed", "error", err)
	}
}

// Nodes 返回已提交的共享节点目录。
func (a *Aggregator) Nodes() []*subscription.Node {
	return a.NodesForUser(0)
}

// NodesForUser 保留兼容签名,所有用户读取相同的共享目录。
func (a *Aggregator) NodesForUser(_ int64) []*subscription.Node {
	return a.sharedSnapshot()
}

// SetNodesForUser 仅供旧测试注入进程快照,不写来源快照或共享存储。
// userID 不参与身份隔离,输入切片复制持有。
func (a *Aggregator) SetNodesForUser(_ int64, nodes []*subscription.Node) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pool = slices.Clone(nodes)
	a.lastUpdate = time.Now()
}

// LastUpdate 返回最近一次池写入时间(含成功刷新/全挂健康续命/取消部分合并;
// 拉取长期失败时请查刷新记录状态,此时间戳不区分写入来源)
func (a *Aggregator) LastUpdate() time.Time {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.lastUpdate
}

// LastUpdateForUser 保留兼容签名,返回共享目录的进程发布时间。
func (a *Aggregator) LastUpdateForUser(userID int64) time.Time {
	return a.LastUpdate()
}

// UpdateNodeTestResult 将单节点即时测试结果写回内存池（按 NodeKey 匹配）。
// quick/real 更新 Available/Latency/DetectionLastCheck 与失败原因(failReason/failDetail,
// 见 ticket 0017:失败填分类与截断详情,成功清空);bandwidth 更新带宽字段,不动失败原因。
// 找到并更新返回 true;池中无此节点返回 false。
func (a *Aggregator) UpdateNodeTestResult(nodeKey, mode string, available bool, latency int, downMbps, upMbps float64, failReason, failDetail string) bool {
	return a.UpdateNodeTestResultForUser(0, nodeKey, mode, available, latency, downMbps, upMbps, failReason, failDetail)
}

// UpdateNodeTestResultForUser 保留旧调用签名,稳定 ID 的检测写回共享事实。
//
// 命中即落库(issue #33):检测状态的持久化不再绑死在「全量刷新成功」上——
// 机场 URL 拉不通时,手动检测/批量检测/订阅实测写回的可用性不再随重启蒸发。
// 落库在锁外单行 UPDATE,失败只告警(内存池仍是事实源,下轮刷新兜底落库)。
func (a *Aggregator) UpdateNodeTestResultForUser(userID int64, nodeKey, mode string, available bool, latency int, downMbps, upMbps float64, failReason, failDetail string) bool {
	if strings.HasPrefix(nodeKey, "node_") {
		return a.UpdateNodeTestResultVersioned(nodeKey, mode, "adapter-v1", time.Now(), available, latency, downMbps, upMbps, failReason, failDetail)
	}
	updated := a.updateNodeTestResultInPool(userID, nodeKey, mode, available, latency, downMbps, upMbps, failReason, failDetail)
	if updated == nil {
		return false
	}
	if err := a.st.UpdateNodeDetectionResult(userID, updated, mode); err != nil {
		a.logger.Warn("persist node test result failed, memory pool updated only",
			"node", nodeKey, "mode", mode, "error", err)
	}
	return true
}

// updateNodeTestResultInPool 内存池写回(持锁):命中后浅拷贝替换并返回新对象
// (供锁外落库),未命中返回 nil。
func (a *Aggregator) updateNodeTestResultInPool(userID int64, nodeKey, mode string, available bool, latency int, downMbps, upMbps float64, failReason, failDetail string) *subscription.Node {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	for _, pool := range a.poolsFor(userID) {
		for i, n := range pool {
			if n.NodeKey() != nodeKey {
				continue
			}
			// 不可变语义:浅拷贝再改,与 UpdateNodeIdentity 一致,和 Nodes() 返回引用的并发读者隔离。
			updated := *n
			if mode == "bandwidth" {
				updated.BandwidthDownMbps = downMbps
				updated.BandwidthUpMbps = upMbps
				updated.BandwidthCheck = now
			} else {
				updated.Available = available
				updated.Latency = latency
				updated.DetectionLastCheck = now
				// 判定来源如实跟随本次测试类型:quick=TCP 快检,real=真实代理检测(ticket 0016)。
				// 不做单调升级——real 之后再 quick,Available 已被快检覆盖,来源须回落为 health。
				if mode == "real" {
					updated.DetectionKind = subscription.DetectionKindReal
				} else {
					updated.DetectionKind = subscription.DetectionKindHealth
				}
				// 失败原因:成功清空(不残留旧失败误导排障),失败记录分类+截断详情(ticket 0017)
				if available {
					updated.DetectionFailReason = ""
					updated.DetectionFailDetail = ""
				} else {
					updated.DetectionFailReason = failReason
					updated.DetectionFailDetail = detection.TruncateFailDetail(failDetail)
				}
			}
			pool[i] = &updated
			return &updated
		}
	}
	return nil
}

// poolsFor 为旧内存适配器返回唯一共享快照(调用方须持锁)。
func (a *Aggregator) poolsFor(_ int64) [][]*subscription.Node {
	return [][]*subscription.Node{a.pool}
}

// UpdateNodeIdentity 按 NodeKey 更新内存池中节点的身份字段(名称/地区),
// 使重命名与地区回写立即反映在 /nodes 列表,不必等下一轮聚合刷新。
// name/region 为空表示"本次不改该字段"(region 回写只带 region,rename 只带 name)。
// 不可变语义:命中后替换切片中的节点对象(浅拷贝再改),不原地改写旧指针,
// 与 Nodes() 返回引用的并发读者隔离。找到并更新返回 true;池中无此节点返回 false。
func (a *Aggregator) UpdateNodeIdentity(nodeKey, name, region string) bool {
	return a.UpdateNodeIdentityForUser(0, nodeKey, name, region)
}

// UpdateNodeIdentityForUser 为旧调用提供共享快照内的身份更新。
func (a *Aggregator) UpdateNodeIdentityForUser(userID int64, nodeKey, name, region string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, pool := range a.poolsFor(userID) {
		for i, n := range pool {
			if n.NodeKey() != nodeKey {
				continue
			}
			updated := *n // 浅拷贝,避免原地改写旧对象
			if name != "" {
				updated.Name = name
			}
			if region != "" {
				updated.Region = region
			}
			pool[i] = &updated
			return true
		}
	}
	return false
}

// Run 定时执行聚合流水线(经 jobs 运行时发起刷新任务)。
// 按用户分片(多租户):每个 tick 遍历全部启用用户,定时刷新开关(租户级设置,
// 回退全局默认)生效者各自发起一轮 StartRefreshJobForUser;开关每 tick 重读,
// 运行时切换下一个 tick 即生效。
func (a *Aggregator) Run(ctx context.Context) {
	// 启动时立即跑一轮（仅限“定时刷新”开启者;默认关,见 ADR 0004/0042）
	a.startScheduledRefreshes(store.RefreshTriggerStartup)

	ticker := time.NewTicker(a.cfg.HealthCheck.Interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.startScheduledRefreshes(store.RefreshTriggerScheduled)
		}
	}
}

// startScheduledRefreshes 遍历全部启用用户,为开关生效者发起一轮定时/启动刷新。
// 用户列表读取失败时回退为旧全局全量刷新(fail-open:不让刷新永久停摆)。
func (a *Aggregator) startScheduledRefreshes(trigger string) {
	users, err := a.st.ListUsers()
	if err != nil {
		a.logger.Warn("list users failed, falling back to global refresh", "error", err)
		if _, _, _, err := a.StartRefreshJob(trigger); err != nil {
			a.logger.Error("aggregation failed", "error", err)
		}
		return
	}
	for _, u := range users {
		if u.Disabled() {
			continue
		}
		if !a.autoRefreshEnabledForUser(u.ID) {
			continue
		}
		// 撞车跳过:该用户已有全量进行中(附加)或与单机场刷新冲突,本轮不再发起
		_, _, started, err := a.StartRefreshJobForUser(u.ID, trigger)
		switch {
		case errors.Is(err, ErrRefreshConflict):
			a.logger.Info("scheduled aggregation skipped: conflicting refresh in progress", "user_id", u.ID)
		case err != nil:
			a.logger.Error("aggregation failed", "user_id", u.ID, "error", err)
		case !started:
			a.logger.Info("scheduled aggregation skipped: refresh already running", "user_id", u.ID)
		}
	}
}

// autoRefreshEnabled 读取“定时刷新”全局开关（默认关,ADR 0042)。只有显式设为 "true" 才开启；
// 读取设置失败时按关处理（fail-closed:机场订阅被服务器出口封锁(403)是常态,
// 宁可不刷,也不默认定时外打机场 URL;节点更新由手动刷新/粘贴导入驱动）。
func (a *Aggregator) autoRefreshEnabled() bool {
	settings, err := a.st.GetSystemSettings()
	if err != nil {
		a.logger.Warn("get system settings failed, assuming scheduled refresh disabled", "error", err)
		return false
	}
	return settings["scheduled_refresh_enabled"] == "true"
}

// autoRefreshEnabledForUser 读取指定用户的定时刷新开关(租户级设置,回退全局默认):
// 用户未覆盖时跟随全局 autoRefreshEnabled;同样 fail-closed(ADR 0042)。
func (a *Aggregator) autoRefreshEnabledForUser(userID int64) bool {
	val, err := a.st.GetSettingForUser(userID, "scheduled_refresh_enabled")
	if err != nil {
		return false
	}
	return val == "true"
}

// RunOnce 同步执行一轮完整的聚合流水线，并写入刷新记录。
// 内部路径(测试/直接调用):自身无任何互斥,调用方自负并发安全
// (生产路径一律走 jobs 运行时的 kind+key 单实例,见 refresh_job.go)。
func (a *Aggregator) RunOnce(ctx context.Context, trigger string) error {
	rl, err := a.newRunLog(0, trigger, 0)
	if err != nil {
		// 刷新记录写不进去不阻断聚合，仅丢失本次日志
		a.logger.Warn("create refresh run failed, continuing without refresh log", "error", err)
	}
	a.execute(ctx, rl, nil)
	return nil
}

// runLog 一次刷新的结构化事件记录器；runID 为 0 时所有写入降级为 no-op
type runLog struct {
	st     *store.Store
	logger *slog.Logger
	runID  int64
}

// newRunLog 创建刷新记录；失败时返回可安全使用的 no-op 记录器和错误，由调用方决定是否降级。
// jobID 为关联的 jobs 任务 id(任务化刷新回填;直接 RunOnce 传 0)。
// userID 为属主(多租户):刷新历史按用户隔离;0 = 全局(定时/启动刷新)。
func (a *Aggregator) newRunLog(userID int64, trigger string, jobID int64) (*runLog, error) {
	rl := &runLog{st: a.st, logger: a.logger}
	run, err := a.st.CreateRefreshRunForUser(userID, trigger, jobID)
	if err != nil {
		return rl, err
	}
	rl.runID = run.ID
	return rl, nil
}

// event 写入一条事件；data 序列化为 JSON 附加信息
func (r *runLog) event(level, stage, message string, data map[string]any) {
	if r.runID == 0 {
		return
	}
	encoded := ""
	if len(data) > 0 {
		b, err := json.Marshal(data)
		if err != nil {
			r.logger.Warn("marshal refresh event data failed", "error", err, "stage", stage)
		} else {
			encoded = string(b)
		}
	}
	if err := r.st.AppendRefreshEvent(r.runID, level, stage, message, encoded); err != nil {
		r.logger.Warn("append refresh event failed", "error", err)
	}
}

// finish 写入刷新结果汇总
func (r *runLog) finish(status string, total, available, final int, errMsg string) {
	if r.runID == 0 {
		return
	}
	if err := r.st.FinishRefreshRun(r.runID, status, total, available, final, errMsg); err != nil {
		r.logger.Warn("finish refresh run failed", "error", err)
	}
}

// fetchErrorText 拉取错误的用户向文案(issue #143):订阅过大给出明确中文提示,
// 与读取超时区分;其余保留原始错误串。
func fetchErrorText(err error) string {
	if errors.Is(err, subscription.ErrSubscriptionTooLarge) {
		return fmt.Sprintf("订阅过大(响应体超过 %d MiB 上限)", subscription.DefaultMaxBodyBytes>>20)
	}
	return err.Error()
}

// fetchDiag 落一条机场拉取诊断(ticket 0018);失败不阻断,仅丢本条诊断。
// errMsg 为空表示拉取成功。
func (r *runLog) fetchDiag(airport *store.Airport, diag *subscription.FetchDiagnostics, errMsg string) {
	if r.runID == 0 || diag == nil {
		return
	}
	d := &store.RefreshFetchDiag{
		RunID:         r.runID,
		Airport:       airport.Name,
		AirportID:     airport.ID,
		HTTPStatus:    diag.HTTPStatus,
		DurationMs:    diag.DurationMs,
		NodeCount:     diag.NodeCount,
		ParseFailures: diag.ParseFailures,
		BodyBytes:     diag.BodyBytes,
		TimedOut:      diag.TimedOut,
		Error:         errMsg,
	}
	if err := r.st.InsertRefreshFetchDiag(d); err != nil {
		r.logger.Warn("insert refresh fetch diag failed", "error", err, "airport", airport.Name)
	}
}

// persistAirportUsage 拉取成功后落库用量信息(仅当响应头存在;
// 落库失败不阻断拉取主路径,只丢本次捕获)。全量与单机场刷新共用。
func (a *Aggregator) persistAirportUsage(airport *store.Airport, diag *subscription.FetchDiagnostics) {
	if diag == nil || diag.Usage == nil {
		return
	}
	if err := a.st.UpdateAirportUsage(airport.ID, diag.Usage); err != nil {
		a.logger.Warn("update airport usage failed", "airport", airport.Name, "error", err)
	}
}

// persistAirportHosts 拉取成功后覆盖落库上游 hosts 映射(issue #116;含空映射
// 清空:上游不再声明 hosts 时不残留旧映射)。落库失败不阻断拉取主路径。
// 全量与单机场刷新共用;拉取失败/取消的旧映射原样保留(与 per-source 合并语义一致)。
func (a *Aggregator) persistAirportHosts(airport *store.Airport, sub *subscription.Subscription) {
	if sub == nil {
		return
	}
	if err := a.st.UpdateAirportHosts(airport.ID, sub.Hosts); err != nil {
		a.logger.Warn("update airport hosts failed", "airport", airport.Name, "error", err)
	}
}

// fetchResult 拉取阶段产出
type fetchResult struct {
	airportIDs   []int64
	airportNodes map[string][]*subscription.Node // 按机场分组（拉取失败的为 nil），供告警判断
	allNodes     []*subscription.Node
	enabled      int // 启用的机场数
	failed       int // 拉取失败的机场数

}

// execute 保留同步兼容入口,刷新全部来源并发布共享目录。
// progress 为任务游标回调(已完成机场数;RunOnce 直接调用传 nil)。
func (a *Aggregator) execute(ctx context.Context, rl *runLog, progress func(string)) {
	a.executeForUser(ctx, rl, progress, 0)
}

// executeForUser 聚合流水线:拉取(airportOwnerID>0 限定该用户机场,=0 全量)
// 来源快照分别提交,探测事实随后写回;机场属主只限定本轮来源范围。
func (a *Aggregator) executeForUser(ctx context.Context, rl *runLog, progress func(string), airportOwnerID int64) error {
	fetched, err := a.fetchAirports(ctx, rl, progress, airportOwnerID)
	if err != nil {
		rl.finish(store.RefreshStatusFailed, 0, 0, 0, "读取机场失败")
		return errors.New("读取机场失败")
	}
	if err := a.reloadSharedPool(); err != nil {
		a.logger.Error("publish shared catalog failed", "error", err)
		rl.finish(store.RefreshStatusFailed, len(fetched.allNodes), 0, 0, "无法发布共享目录")
		return errors.New("无法发布共享目录")
	}
	if ctx.Err() != nil {
		rl.finish(store.RefreshStatusCancelled, len(fetched.allNodes), 0, len(a.Nodes()), "cancelled")
		return ctx.Err()
	}
	candidates := a.nodesForFetchedAirports(fetched)
	available, probeErr := a.checkHealthMeasurements(ctx, rl, candidates)
	if err := a.reloadSharedPool(); err != nil {
		a.logger.Error("reload probe facts failed", "error", err)
	}
	status, message := store.RefreshStatusSuccess, ""
	if fetched.failed > 0 {
		status = store.RefreshStatusPartial
		message = fmt.Sprintf("%d/%d 机场拉取失败", fetched.failed, fetched.enabled)
		if fetched.failed == fetched.enabled {
			status = store.RefreshStatusFailed
		}
	}
	if probeErr != nil {
		status, message = store.RefreshStatusFailed, "健康检查未完成,请重试"
	}
	if ctx.Err() != nil {
		status, message = store.RefreshStatusCancelled, "cancelled"
	}
	rl.event(levelInfo, stageDone, "刷新完成", map[string]any{"total": len(fetched.allNodes), "available": len(available), "status": status})
	rl.finish(status, len(fetched.allNodes), len(available), len(a.Nodes()), message)
	a.checkAlerts(fetched.airportNodes, len(available))
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if status == store.RefreshStatusFailed {
		return errors.New(message)
	}
	return nil
}

// fetchAirports 拉取全部启用机场的订阅；单个机场失败不阻断，仅计入失败数。
// 拉取按 fetchConcurrency() 的度并行(semaphore),结果按机场列表顺序归并,
// 不随完成序漂移(事件按完成序写,带时间戳,顺序乱属正常)。
func (a *Aggregator) fetchAirports(ctx context.Context, rl *runLog, progress func(string), airportOwnerID int64) (*fetchResult, error) {
	var airports []*store.Airport
	var err error
	if airportOwnerID > 0 {
		airports, err = a.st.ListAirportsByUser(airportOwnerID)
	} else {
		airports, err = a.st.ListAirports()
	}
	if err != nil {
		return nil, err
	}

	var enabled []*store.Airport
	manualSkipped := 0
	for _, airport := range airports {
		if !airport.Enabled {
			continue
		}
		// 手动机场无订阅 URL 可拉,定时/全量刷新跳过(CONTEXT.md「手动机场」);
		// 跳过拉取不提交空快照,既有贡献保持原状。
		if airport.SourceType == store.AirportSourceManual {
			manualSkipped++
			continue
		}
		enabled = append(enabled, airport)
	}

	if manualSkipped > 0 {
		rl.event(levelInfo, stageFetch, fmt.Sprintf("跳过 %d 个手动机场(无订阅 URL,不参与拉取)", manualSkipped), nil)
	}
	if len(enabled) == 0 {
		rl.event(levelWarn, stageFetch, "没有启用的机场，跳过拉取", nil)
	} else {
		rl.event(levelInfo, stageFetch, fmt.Sprintf("开始拉取 %d 个机场", len(enabled)), nil)
	}

	concurrency := a.fetchConcurrency()
	type outcome struct {
		nodes   []*subscription.Node
		err     error
		skipped bool // 取消导致未启动(不是机场故障,不计入失败)
	}
	outcomes := make([]outcome, len(enabled))
	sem := make(chan struct{}, concurrency)
	var completed atomic.Int64
	var wg sync.WaitGroup
	reportProgress := func() {
		if progress != nil {
			progress(strconv.FormatInt(completed.Add(1), 10))
		}
	}
	for i, airport := range enabled {
		wg.Add(1)
		go func(i int, airport *store.Airport) {
			defer wg.Done()
			defer reportProgress()
			// 取消=中断当前拉取:不再启动新拉取,进行中的拉取也经 ctx 立即退出
			// (fetcher 对 ctx 取消判不可重试,直接收口)。
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				outcomes[i] = outcome{skipped: true}
				return
			}

			rl.event(levelInfo, stageFetch, fmt.Sprintf("拉取「%s」…", airport.Name), nil)
			sub, diag, err := a.fetcher.FetchContext(ctx, airport.Name, airport.URL)
			if err != nil {
				a.logger.Warn("fetch airport failed", "airport", airport.Name, "error", err)
				rl.fetchDiag(airport, diag, fetchErrorText(err))
				rl.event(levelWarn, stageFetch, fmt.Sprintf("「%s」拉取失败：%s", airport.Name, fetchErrorText(err)),
					map[string]any{"airport": airport.Name, "http_status": diag.HTTPStatus, "duration_ms": diag.DurationMs})
				outcomes[i] = outcome{err: err}
				return
			}
			if err := a.submitAirportSnapshot(ctx, airport, sub.Nodes); err != nil {
				outcomes[i] = outcome{err: err}
				rl.fetchDiag(airport, diag, "来源快照未接受")
				return
			}
			a.logger.Info("fetched airport", "airport", airport.Name, "nodes", len(sub.Nodes))

			rl.fetchDiag(airport, diag, "")
			a.persistAirportUsage(airport, diag)
			a.persistAirportHosts(airport, sub)
			rl.event(levelInfo, stageFetch, fmt.Sprintf("「%s」拉取成功，%d 个节点", airport.Name, len(sub.Nodes)),
				map[string]any{
					"airport": airport.Name, "nodes": len(sub.Nodes),
					"http_status": diag.HTTPStatus, "duration_ms": diag.DurationMs,
					"parse_failures": diag.ParseFailures,
				})
			outcomes[i] = outcome{nodes: sub.Nodes}
		}(i, airport)
	}
	wg.Wait()

	result := &fetchResult{
		airportNodes: make(map[string][]*subscription.Node),
		enabled:      len(enabled),
		airportIDs:   make([]int64, 0, len(enabled)),
	}
	for i, airport := range enabled {
		result.airportIDs = append(result.airportIDs, airport.ID)
		o := outcomes[i]
		if o.skipped {
			result.airportNodes[airport.Name] = nil
			continue
		}
		if o.err != nil {
			result.airportNodes[airport.Name] = nil
			result.failed++
			continue
		}
		result.airportNodes[airport.Name] = o.nodes
		result.allNodes = append(result.allNodes, o.nodes...)
	}
	return result, nil
}

// 机场拉取并行度的取值边界(系统设置 fetch_concurrency,见 ticket 02)。
const (
	defaultFetchConcurrency = 4
	minFetchConcurrency     = 1
	maxFetchConcurrency     = 10
)

// fetchConcurrency 读取系统设置里的机场拉取并行度。
// 缺失/非法值回退默认 4;越界 clamp 到 [1,10](1 = 退化为串行,与旧版行为一致)。
func (a *Aggregator) fetchConcurrency() int {
	settings, err := a.st.GetSystemSettings()
	if err != nil {
		a.logger.Warn("get system settings failed, using default fetch concurrency", "error", err)
		return defaultFetchConcurrency
	}
	n, err := strconv.Atoi(settings["fetch_concurrency"])
	if err != nil {
		return defaultFetchConcurrency
	}
	if n < minFetchConcurrency {
		return minFetchConcurrency
	}
	if n > maxFetchConcurrency {
		return maxFetchConcurrency
	}
	return n
}

// checkHealth 健康检查所有节点,记录延迟到每个节点对象及 DB,返回可用节点列表(仅供告警统计)。
// **不过滤节点** — 节点池保留全量数据,过滤延迟到订阅生成时。
// TCP 失败标 health,实际进入代理请求阶段标 real。延迟沿用 TCP 毫秒口径。
func (a *Aggregator) checkHealth(ctx context.Context, rl *runLog, allNodes []*subscription.Node) []*subscription.Node {
	available, _ := a.checkHealthMeasurements(ctx, rl, allNodes)
	return available
}

func (a *Aggregator) checkHealthMeasurements(ctx context.Context, rl *runLog, allNodes []*subscription.Node) (available []*subscription.Node, deferred error) {
	rl.event(levelInfo, stageCheck, fmt.Sprintf("开始健康检查，共 %d 个节点", len(allNodes)), nil)
	checkStart := time.Now()
	results := a.checker.CheckAll(ctx, allNodes)
	healthRecords := make([]store.HealthRecord, 0, len(results))
	for _, r := range results {
		if r == nil || r.Node == nil {
			continue
		}
		if r.Retryable || detection.ProbeDeferred(r.Error) {
			if r.Error != nil {
				deferred = errors.Join(deferred, r.Error)
			} else {
				deferred = errors.Join(deferred, errors.New("health probe deferred; retry later"))
			}
			a.logger.Info("shared probe did not produce a measurement", "node_id", r.Node.ID, "error", r.Error)
			continue
		}
		if ctx.Err() != nil && errors.Is(r.Error, ctx.Err()) {
			continue // 主动取消不是节点故障,不写历史也不覆盖旧判定。
		}
		n := r.Node
		previous := *n
		n.LastCheck = r.CheckedAt
		n.Latency, n.Available = r.Latency, r.Available
		n.DetectionKind, n.DetectionLastCheck = subscription.DetectionKindHealth, time.Time{}
		if r.RealChecked {
			n.DetectionKind, n.DetectionLastCheck = subscription.DetectionKindReal, n.LastCheck
		}
		n.DetectionFailReason, n.DetectionFailDetail = r.FailReason, ""
		if r.Error != nil {
			n.DetectionFailDetail = detection.TruncateFailDetail(r.Error.Error())
		}
		observed := subscription.CloneNode(n)
		// 展示保留较强的近期真实判定,原始观测单独持久化供历史查询。
		subscription.MergeDetectionState(&previous, n)

		mode := "quick"
		if r.RealChecked {
			mode = "real"
		}
		if n.ID != "" {
			if err := a.st.SaveSharedNodeDetectionResult(observed, mode, r.OptionsVersion, r.StartedAt); err != nil {
				deferred = errors.Join(deferred, err)
				a.logger.Error("persist shared observation failed", "error", err)
			}
		}
		healthRecords = append(healthRecords, store.HealthRecord{
			StartedAt: r.StartedAt, CheckedAt: r.CheckedAt, OptionsVersion: r.OptionsVersion,
			UserID:    r.Node.UserID,
			NodeKey:   r.Node.NodeKey(),
			Name:      r.Node.Name,
			Source:    r.Node.Source,
			Available: r.Available, // 历史记录本次实际观测,不回填旧值。
			LatencyMS: r.Latency,
		})
		if n.Available {
			available = append(available, n)
		}
	}
	if err := a.st.RecordHealth(healthRecords); err != nil {
		a.logger.Warn("record health failed", "error", err)
	}

	rl.event(levelInfo, stageCheck, fmt.Sprintf("健康检查完成：可用 %d/%d，耗时 %.1fs",
		len(available), len(allNodes), time.Since(checkStart).Seconds()),
		map[string]any{"available": len(available), "total": len(allNodes)})
	return available, deferred
}

// checkAlerts 检查告警条件（带冷却：同一问题只告警一次，恢复后重置）
func (a *Aggregator) checkAlerts(airportNodes map[string][]*subscription.Node, availableCount int) {
	// 从数据库读取告警配置
	settings, err := a.st.GetSystemSettings()
	if err != nil {
		a.logger.Warn("get system settings failed", "error", err)
		return
	}

	feishuWebhook := settings["feishu_webhook"]
	minAvailableNodes := 10 // 默认值
	if val := settings["min_available_nodes"]; val != "" {
		if n, err := fmt.Sscanf(val, "%d", &minAvailableNodes); err == nil && n == 1 {
			// 解析成功
		}
	}

	// 跳过告警如果未配置 Webhook
	if a.alerter == nil || feishuWebhook == "" {
		return
	}

	// 机场级：某机场全部节点不可用（或拉取失败）
	for name, nodes := range airportNodes {
		key := "airport_down:" + name
		down := true
		for _, n := range nodes {
			if n.Available {
				down = false
				break
			}
		}

		if down {
			if !a.alerted[key] {
				if err := a.alerter.AlertAirportDown(name, len(nodes)); err != nil {
					a.logger.Warn("send alert failed", "error", err)
				} else {
					a.alerted[key] = true
				}
			}
		} else {
			delete(a.alerted, key)
		}
	}

	// 阈值级：可用节点总数不足
	key := "low_availability"
	if availableCount < minAvailableNodes {
		if !a.alerted[key] {
			if err := a.alerter.AlertLowAvailability(availableCount, minAvailableNodes); err != nil {
				a.logger.Warn("send alert failed", "error", err)
			} else {
				a.alerted[key] = true
			}
		}
	} else {
		delete(a.alerted, key)
	}
}

// alertEmptySlots 空槽告警(ADR 0047 / issue #100):刷新后槽位指向的节点
// 从池中消失或被标 stale → 飞书告警一次(冷却:同槽位恢复前不重复);
// 节点以同 node_key 回归 → 自动恢复通知。预建空槽(node_key 空)不告警——
// 那是用户故意的"先起名后挑节点"。绝不自动改绑,补位是用户的显式动作。
func (a *Aggregator) alertEmptySlots(userID int64, pool []*subscription.Node) {
	slots, err := a.st.ListNameSlotsForUser(userID)
	if err != nil {
		a.logger.Warn("list name slots for empty-slot alert failed", "error", err)
		return
	}
	staleByKey := make(map[string]bool, len(pool))
	for _, n := range pool {
		staleByKey[n.NodeKey()] = n.Stale
	}
	prefix := fmt.Sprintf("slot_empty:%d:", userID)
	seen := make(map[string]bool, len(slots))
	for _, sl := range slots {
		if sl.NodeKey == "" {
			continue
		}
		stale, exists := staleByKey[sl.NodeKey]
		gone := !exists || stale
		key := prefix + sl.Name
		seen[key] = true
		if gone {
			if !a.alerted[key] {
				if a.alerter != nil {
					if err := a.alerter.Alert("名称槽位待指派",
						fmt.Sprintf("名称「%s」挂载的节点已从机场消失或下架，订阅已停发该名称。\n请把名称指派给新节点（节点管理 → 名称槽位）。\nnode_key: %s",
							sl.Name, sl.NodeKey)); err != nil {
						a.logger.Warn("send empty-slot alert failed", "error", err)
					} else {
						a.alerted[key] = true
					}
				}
			}
		} else {
			if a.alerted[key] && a.alerter != nil {
				if err := a.alerter.Alert("名称槽位已恢复",
					fmt.Sprintf("名称「%s」挂载的节点已回归，订阅自动恢复下发。", sl.Name)); err != nil {
					a.logger.Warn("send slot recovery alert failed", "error", err)
				}
			}
			delete(a.alerted, key)
		}
	}
	// 清理已删除槽位的冷却残留(alerted 只增不减会泄漏;改名等同删旧建新)
	for k := range a.alerted {
		if strings.HasPrefix(k, prefix) && !seen[k] {
			delete(a.alerted, k)
		}
	}
}

// recognizeRegions 识别全部节点的地区代码，填充 Region 字段。
// 统一三层识别(issue #37):名称规则 -> 国旗 emoji 反解 -> GeoIP 兜底,
// 与 poolops 单机场 upsert 同一识别器同一口径;ctx 从刷新任务透传,
// L3 内部有界并发 + 短超时 + 持久缓存,失败静默降级 Unknown。
func (a *Aggregator) recognizeRegions(ctx context.Context, rl *runLog, nodes []*subscription.Node) {
	if a.regionRec == nil {
		return // 识别器缺失(不应发生),跳过
	}

	reqs := make([]region.Request, len(nodes))
	for i, node := range nodes {
		reqs[i] = region.Request{Name: node.Name, Server: node.Server}
	}
	codes := a.regionRec.RecognizeBatch(ctx, reqs)

	regionStats := make(map[string]int)
	for i, node := range nodes {
		node.Region = codes[i]
		regionStats[node.Region]++
	}

	// 记录识别统计
	rl.event(levelInfo, stageFetch, fmt.Sprintf("地区识别完成：%d 个节点分布于 %d 个地区",
		len(nodes), len(regionStats)), map[string]any{"regions": regionStats})
	a.logger.Info("region recognition completed", "nodes", len(nodes), "regions", len(regionStats), "stats", regionStats)
}
