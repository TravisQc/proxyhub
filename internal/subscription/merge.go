package subscription

import "time"

// MergeDetectionState 把同一节点的两次判定合并到 incoming。可用性、延迟、来源、
// 检测时间和失败信息必须出自同一次判定；LastCheck 单独记录最近一轮聚合检查。
func MergeDetectionState(old, incoming *Node) {
	if !preferOldDetection(old, incoming) {
		return
	}
	incoming.Available = old.Available
	incoming.Latency = old.Latency
	incoming.DetectionKind = old.DetectionKind
	incoming.DetectionLastCheck = old.DetectionLastCheck
	incoming.DetectionFailReason = old.DetectionFailReason
	incoming.DetectionFailDetail = old.DetectionFailDetail
	if incoming.LastCheck.IsZero() {
		incoming.LastCheck = old.LastCheck
	}
}

func preferOldDetection(old, incoming *Node) bool {
	if incoming.Unchecked() {
		// 单机场刷新不做检测，沿用旧判定（兼容只有时间戳、无类型的早期快照）。
		return !old.Unchecked() || !old.DetectionLastCheck.IsZero()
	}
	// quick 也写 DetectionLastCheck，不能仅凭时间戳把旧快检当作真实检测。
	if old.DetectionKind != DetectionKindReal || old.DetectionLastCheck.IsZero() {
		return false
	}
	if incoming.DetectionKind == DetectionKindReal {
		return old.DetectionLastCheck.After(incoming.DetectionLastCheck)
	}
	// 纯 TCP 只能在旧真实判定超过 24 小时后取代它，避免旧成功长期掩盖断连。
	return incoming.DetectionKind == DetectionKindHealth && incoming.LastCheck.Sub(old.DetectionLastCheck) <= 24*time.Hour
}

// MergePool 合并旧池与新 fetch 的节点池，实现 carry-forward 逻辑（修复刷新抹掉检测状态的 bug）。
//
// 对新池中的每个节点：
//   - 若旧池存在同 NodeKey，按 MergeDetectionState 选择检测状态，保留旧带宽结果
//   - 连接参数（server/port/协议/密码等）用新值（机场可能更新）
//   - LastSeen 更新为当前时间，Stale 清零
//
// 旧池中新池没有的机场节点：
//   - 标记 Stale=true，保留 LastSeen（已有值）
//   - 附加到结果尾部
//   - 自建节点（Source==SourceSelfHosted）不参与 stale 逻辑（由聚合注入保证在场）
//
// 返回合并后的完整池（active 在前，stale 在后），顺序稳定。
func MergePool(oldPool, newPool []*Node) []*Node {
	// 1. 旧池按 NodeKey 索引
	oldByKey := make(map[string]*Node, len(oldPool))
	for _, n := range oldPool {
		oldByKey[n.NodeKey()] = n
	}

	now := time.Now()

	// 2. 处理新池：carry forward 检测状态
	result := make([]*Node, 0, len(newPool)+len(oldPool)/4) // 预估容量
	newKeys := make(map[string]bool, len(newPool))

	for _, newNode := range newPool {
		key := newNode.NodeKey()
		newKeys[key] = true

		if oldNode, exists := oldByKey[key]; exists {
			MergeDetectionState(oldNode, newNode)
			// 带宽结果无条件 carry forward
			newNode.BandwidthDownMbps = oldNode.BandwidthDownMbps
			newNode.BandwidthUpMbps = oldNode.BandwidthUpMbps
			newNode.BandwidthCheck = oldNode.BandwidthCheck
		}

		// 更新 LastSeen，清零 Stale（active 节点）
		newNode.LastSeen = now
		newNode.Stale = false

		result = append(result, newNode)
	}

	// 3. 旧池中新池没有的机场节点：标记 stale 并附加到尾部
	for _, oldNode := range oldPool {
		key := oldNode.NodeKey()
		if newKeys[key] {
			continue // 已在新池，跳过
		}
		// 自建节点不参与 stale（由聚合注入保证在场，不会"消失"）
		if oldNode.Source == SourceSelfHosted {
			continue
		}

		// 旧池可能仍在线提供订阅，只在副本上标记消失。
		stale := *oldNode
		stale.Stale = true
		// LastSeen 保持旧值（最后一次见到的时间）
		if stale.LastSeen.IsZero() {
			stale.LastSeen = now // 兜底：旧行未记录时用当前
		}
		result = append(result, &stale)
	}

	return result
}
