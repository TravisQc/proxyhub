package healthcheck

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/taliove/proxyhub/internal/detection"
	"github.com/taliove/proxyhub/internal/subscription"
)

// Result 健康检查结果
type Result struct {
	Retryable      bool
	StartedAt      time.Time
	OptionsVersion string
	ProbeKind      string
	Node           *subscription.Node
	Available      bool
	Latency        int // 第一阶段 TCP 延迟(毫秒)
	Error          error
	RealChecked    bool // 已进入真实请求阶段(包括代理适配器构造失败)
	RealLatency    int  // 第二阶段 HTTP 延迟(毫秒),未收到响应时为 0
	FailReason     string
	CheckedAt      time.Time // 单节点完成时间,不能用整批返回时刻代替
}

// Checker 健康检查器。两个阶段共享同一个检测器及其直连出口拨号缓存。
type Checker struct {
	detector   *detection.Detector
	testURL    string
	concurrent int
}

// NewChecker 创建健康检查器
func NewChecker(latencyTimeout, requestTimeout time.Duration, testURL string, concurrent int) *Checker {
	concurrent = max(1, concurrent)
	return &Checker{
		detector:   detection.NewDetector(concurrent, latencyTimeout, requestTimeout),
		testURL:    testURL,
		concurrent: concurrent,
	}
}

// SetDirectEgressConfigProvider 注入直连出口配置提供函数(每次检查调用,返回实时配置)。
// 未注入或开关关 = 健康检查保持系统拨号(现状行为)。
func (c *Checker) SetDirectEgressConfigProvider(provider func() detection.DirectEgressConfig) {
	c.detector.SetDirectEgressConfigProvider(provider)
}

// CheckAll 并发检查所有节点
func (c *Checker) CheckAll(ctx context.Context, nodes []*subscription.Node) []*Result {
	sem := make(chan struct{}, c.concurrent)
	results := make([]*Result, len(nodes))
	var wg sync.WaitGroup

	for i, node := range nodes {
		wg.Add(1)
		go func(idx int, n *subscription.Node) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			results[idx] = c.Check(ctx, n)
		}(i, node)
	}

	wg.Wait()
	return results
}

// Check 检查单个节点（延迟测试 + 真实请求测试）
func (c *Checker) checkRaw(ctx context.Context, node *subscription.Node) *Result {
	result := &Result{Node: node}
	defer func() {
		if !result.Retryable {
			result.CheckedAt = time.Now()
		}
	}()

	if !detection.IsUDPProtocol(node.Type) {
		quick := c.detector.TestNode(ctx, node, "quick")
		if quick.Retryable {
			result.Retryable = true
			result.Error = errors.New(quick.Error)
			if ctx.Err() != nil {
				result.Error = ctx.Err()
			}
			return result
		}
		result.Latency = quick.Latency
		if !quick.Available {
			// TCP 原始错误可能含 DoH URL 等配置,仅保留阶段、直连标记和分类。
			detail := quick.FailReason
			if strings.Contains(quick.Error, "direct egress") {
				detail = "direct egress: " + detail
			}
			return result.failed(ctx, "latency check", quick.FailReason, detail)
		}
	}

	result.RealChecked = true
	real := c.detector.TestHealthTarget(ctx, node, c.testURL)
	if real.Retryable {
		result.Retryable = true
		result.Error = errors.New(real.Error)
		if ctx.Err() != nil {
			result.Error = ctx.Err()
		}
		return result
	}
	result.RealLatency = real.Latency
	if detection.IsUDPProtocol(node.Type) {
		result.Latency = real.Latency
	}
	if !real.Available {
		return result.failed(ctx, "real request", real.FailReason, real.Error)
	}
	result.Available = true
	return result
}

// 即时测试结果使用文本错误。恢复 context 哨兵,让抽样检活能识别取消而不判死节点。
func (r *Result) failed(ctx context.Context, stage, reason, detail string) *Result {
	err := errors.New(detail)
	if ctx.Err() != nil {
		err = ctx.Err()
		reason = detection.ClassifyFailure(err)
	} else if reason == detection.FailReasonTimeout {
		err = context.DeadlineExceeded
	}
	r.FailReason = reason
	r.Error = fmt.Errorf("%s: %w", stage, err)
	return r
}
