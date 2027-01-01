package detection

import (
	"context"
	"fmt"

	"github.com/taliove/proxyhub/internal/subscription"
)

// ExamStreamSimplified 单节点精简体检(批量体检专用):复用既有组件,跑精简版体检。
// 精简版 = 出网信息 + 稳定性采样 + 基准下行,跳过多地域 8 区与解锁(解锁由批量检测覆盖)。
func (d *Detector) ExamStreamSimplifiedRaw(ctx context.Context, node *subscription.Node, emit func(ExamEvent)) ExamReport {
	cfg := d.resolveExamConfig()

	probe, err := d.stabilityProbeFactory(node)
	if err != nil {
		emit(ExamEvent{Phase: "error", Error: fmt.Sprintf("create proxy session: %v", err)})
		return ExamReport{}
	}

	var stages []examStage

	// 第一段:出网信息(IPv4/IPv6/DNS),前置以便快速看到出口 IP/地区/DNS,死节点 fail-fast。
	if eprobe, eerr := d.egressProbeFactory(node); eerr == nil {
		stages = append(stages, egressStage(withEgressRetry(eprobe), egressSegmentTimeout))
	} else {
		stages = append(stages, egressErrorStage(eerr))
	}

	// 第二段:稳定性采样(1Hz 探测 generate_204),独占会话。
	stages = append(stages, stabilityStage(cfg, realClock(), probe))

	// 不再执行基准下载测速与解锁判定,只保留出网与延迟稳定性采样。

	orch := &ExamOrchestrator{stages: stages}
	return orch.Run(ctx, emit)
}
