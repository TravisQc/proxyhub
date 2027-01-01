package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/taliove/proxyhub/internal/detection"
)

// SeedDetectionTargets 首次启动播种默认解锁检测目标。
// 仅当 detection_targets 设置项不存在时写入,已存在(含用户显式清空为空列表)则原样保留,
// 绝不覆盖用户已改配置。幂等:每次进程启动调用,重复运行安全。
// 由应用启动流程(cmd/server)调用,而非 store 打开时——保持裸库"空即空",
// 播种是"首次启动"的应用层职责。
func (s *Store) SeedDetectionTargets() error {
	_, err := s.GetSetting("detection_targets")
	if err == nil {
		return nil // 已存在,尊重用户配置
	}
	if !errors.Is(err, ErrNotFound) {
		return fmt.Errorf("check detection_targets: %w", err)
	}
	return s.SetDetectionTargets(detection.DefaultUnlockTargets())
}

// GetDetectionTargets 读取检测目标配置列表
func (s *Store) GetDetectionTargets() ([]detection.Target, error) {
	val, err := s.GetSetting("detection_targets")
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			// 未配置则返回空列表(默认值由 SeedDetectionTargets 在首次启动写入,此处仅作降级)
			return []detection.Target{}, nil
		}
		return nil, fmt.Errorf("get detection_targets setting: %w", err)
	}

	var targets []detection.Target
	if err := json.Unmarshal([]byte(val), &targets); err != nil {
		return nil, fmt.Errorf("unmarshal detection_targets: %w", err)
	}
	return targets, nil
}

// SetDetectionTargets 保存检测目标配置列表
func (s *Store) SetDetectionTargets(targets []detection.Target) error {
	data, err := json.Marshal(targets)
	if err != nil {
		return fmt.Errorf("marshal detection_targets: %w", err)
	}
	return s.SetSetting("detection_targets", string(data))
}

// DetectionResultView 单个节点单个目标的最新检测结果
type DetectionResultView struct {
	TargetName string    `json:"target_name"`
	Available  bool      `json:"available"`
	Latency    int       `json:"latency"`
	Error      string    `json:"error"`
	CheckedAt  time.Time `json:"checked_at"`
	DownMbps   float64   `json:"down_mbps,omitempty"`
	UpMbps     float64   `json:"up_mbps,omitempty"`
	// Level/Region 仅专用解锁判定填充;generic/error 结果留空,序列化省略。
	Level  string `json:"level,omitempty"`  // 解锁级别:full/originals_only/blocked
	Region string `json:"region,omitempty"` // 命中区域国家码(如 US/HK)
}

// GetLatestDetectionResults 查询给定节点的最新多维检测结果。
// 返回 map[nodeKey][]DetectionResultView,每个节点一组(每个 target 最新一条)。
// 只返回真实检测目标(target_name != 'connectivity' 的 TCP 快检记录一并返回,由调用方决定是否展示)。
func (s *Store) GetLatestDetectionResults(nodeKeys []string) (map[string][]DetectionResultView, error) {
	return s.GetLatestDetectionResultsForUser(0, nodeKeys)
}

// GetLatestDetectionResultsForUser queries only one tenant's detection history.
func (s *Store) GetLatestDetectionResultsForUser(userID int64, nodeKeys []string) (map[string][]DetectionResultView, error) {
	if hasSharedNodeIDs(nodeKeys) {
		return s.latestMixedDetectionResults(userID, nodeKeys)
	}
	result := make(map[string][]DetectionResultView)
	if len(nodeKeys) == 0 {
		return result, nil
	}

	// 构造 IN 占位符
	placeholders := make([]string, len(nodeKeys))
	args := make([]any, len(nodeKeys))
	for i, k := range nodeKeys {
		placeholders[i] = "?"
		args[i] = k
	}

	// 取每个 (node_key, target_name) 组合最新的一条记录
	query := fmt.Sprintf(`
		SELECT nh.node_key, nh.target_name, nh.available, nh.latency_ms, nh.error, nh.checked_at, nh.down_mbps, nh.up_mbps, nh.level, nh.region
		FROM node_health nh
		INNER JOIN (
			SELECT node_key, target_name, MAX(checked_at) AS max_checked
			FROM node_health
			WHERE user_id = ? AND node_key IN (%s)
			GROUP BY node_key, target_name
		) latest
		ON nh.node_key = latest.node_key
		AND nh.target_name = latest.target_name
		AND nh.checked_at = latest.max_checked
		AND nh.user_id = ?
		ORDER BY nh.node_key, nh.target_name
	`, joinPlaceholders(placeholders))
	queryArgs := make([]any, 0, len(args)+2)
	queryArgs = append(queryArgs, userID)
	queryArgs = append(queryArgs, args...)
	queryArgs = append(queryArgs, userID)
	rows, err := s.db.Query(query, queryArgs...)
	if err != nil {
		return nil, fmt.Errorf("query latest detection results: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			nodeKey    string
			view       DetectionResultView
			availInt   int
			checkedStr string
		)
		if err := rows.Scan(&nodeKey, &view.TargetName, &availInt, &view.Latency, &view.Error, &checkedStr, &view.DownMbps, &view.UpMbps, &view.Level, &view.Region); err != nil {
			return nil, fmt.Errorf("scan detection result: %w", err)
		}
		view.Available = availInt == 1
		// 时间解析(SQLite 存储格式兼容)
		if t, perr := time.Parse("2006-01-02 15:04:05.999999999-07:00", checkedStr); perr == nil {
			view.CheckedAt = t
		} else if t, perr := time.Parse(time.RFC3339, checkedStr); perr == nil {
			view.CheckedAt = t
		}
		result[nodeKey] = append(result[nodeKey], view)
	}
	return result, rows.Err()
}

// joinPlaceholders 用逗号连接占位符
func joinPlaceholders(placeholders []string) string {
	out := ""
	for i, p := range placeholders {
		if i > 0 {
			out += ","
		}
		out += p
	}
	return out
}

// SaveDetectionResults 批量保存检测结果到 node_health 表
func (s *Store) SaveDetectionResults(results []detection.Result, nodeName, nodeSource string) error {
	return s.SaveDetectionResultsForUser(0, results, nodeName, nodeSource)
}

// SaveDetectionResultsForUser stores detection results in the node owner's tenant.
func (s *Store) SaveDetectionResultsForUser(userID int64, results []detection.Result, nodeName, nodeSource string) error {
	if len(results) > 0 {
		var legacy []detection.Result
		for _, r := range results {
			if !isSharedNodeID(r.NodeKey) {
				legacy = append(legacy, r)
				continue
			}
			started, finished, version, valid := sharedMeasurementMetadata(r.StartedAt, r.CheckedAt, r.OptionsVersion)
			if !valid {
				continue
			}
			view := DetectionResultView{TargetName: r.TargetName, Available: r.Available, Latency: r.Latency, Error: r.Error, CheckedAt: started, Level: r.Level, Region: r.Region}
			if err := s.SaveSharedNodeFact(r.NodeKey, "target:"+r.TargetName, version, started, finished, view); err != nil {
				return err
			}
		}
		if len(legacy) != len(results) {
			return s.SaveDetectionResultsForUser(userID, legacy, nodeName, nodeSource)
		}
	}
	if len(results) == 0 {
		return nil
	}

	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback()

	stmt, err := tx.Prepare(`
		INSERT INTO node_health (node_key, name, source, target_name, available, latency_ms, checked_at, error, down_mbps, up_mbps, level, region, user_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return fmt.Errorf("prepare statement: %w", err)
	}
	defer stmt.Close()

	now := time.Now()
	for _, r := range results {
		available := 0
		if r.Available {
			available = 1
		}
		_, err := stmt.Exec(
			r.NodeKey,
			nodeName,
			nodeSource,
			r.TargetName,
			available,
			r.Latency,
			now,
			r.Error,
			0.0,      // down_mbps (批量检测暂不含带宽)
			0.0,      // up_mbps
			r.Level,  // 专用解锁级别(generic/error 为空)
			r.Region, // 命中区域国家码(generic/error 为空)
			userID,
		)
		if err != nil {
			return fmt.Errorf("insert detection result: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}

	return nil
}

// SaveTestResult 保存单节点测试结果（quick/real/bandwidth）到 node_health 表
func (s *Store) SaveTestResult(nodeKey, nodeName, nodeSource string, result detection.TestResult) error {
	return s.SaveTestResultForUser(0, nodeKey, nodeName, nodeSource, result)
}

// SaveTestResultForUser stores a single-node result in the node owner's tenant.
func (s *Store) SaveTestResultForUser(userID int64, nodeKey, nodeName, nodeSource string, result detection.TestResult) error {
	if isSharedNodeID(nodeKey) {
		if result.Retryable {
			return nil
		}
		started, finished, version, valid := sharedMeasurementMetadata(result.StartedAt, result.CheckedAt, result.OptionsVersion)
		if !valid {
			return nil
		}
		target := "connectivity"
		if result.Mode == "bandwidth" {
			target = "bandwidth"
		}
		view := DetectionResultView{TargetName: target, Available: result.Available, Latency: result.Latency, Error: result.Error, CheckedAt: started, DownMbps: result.DownMbps, UpMbps: result.UpMbps}
		return s.SaveSharedNodeFact(nodeKey, "test:"+result.Mode, version, started, finished, view)
	}
	available := 0
	if result.Available {
		available = 1
	}

	// target_name: quick/real→"connectivity", bandwidth→"bandwidth"
	targetName := "connectivity"
	if result.Mode == "bandwidth" {
		targetName = "bandwidth"
	}

	_, err := s.db.Exec(`
		INSERT INTO node_health (node_key, name, source, target_name, available, latency_ms, checked_at, error, down_mbps, up_mbps, user_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, nodeKey, nodeName, nodeSource, targetName, available, result.Latency, time.Now(), result.Error, result.DownMbps, result.UpMbps, userID)

	return err
}

// GetDetectionTargetsForUser 按回退链读取检测目标(租户级设置,多租户):
// 用户覆盖 ?? 全局默认 ?? 空列表(播种由 SeedDetectionTargets 负责)。
// userID<=0 = 全局视角(等价 GetDetectionTargets)。
func (s *Store) GetDetectionTargetsForUser(userID int64) ([]detection.Target, error) {
	if userID > 0 {
		val, err := s.GetUserSetting(userID, "detection_targets")
		if err == nil {
			var targets []detection.Target
			if err := json.Unmarshal([]byte(val), &targets); err != nil {
				return nil, fmt.Errorf("unmarshal user detection_targets: %w", err)
			}
			return targets, nil
		}
		if !errors.Is(err, ErrNotFound) {
			return nil, err
		}
	}
	return s.GetDetectionTargets()
}

// SetDetectionTargetsForUser 保存指定用户的检测目标覆盖(user_settings upsert)。
func (s *Store) SetDetectionTargetsForUser(userID int64, targets []detection.Target) error {
	data, err := json.Marshal(targets)
	if err != nil {
		return fmt.Errorf("marshal detection_targets: %w", err)
	}
	return s.SetUserSetting(userID, "detection_targets", string(data))
}
