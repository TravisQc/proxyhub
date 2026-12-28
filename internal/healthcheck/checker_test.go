package healthcheck

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/taliove/proxyhub/internal/detection"
	"github.com/taliove/proxyhub/internal/subscription"
)

func TestMeasureLatency_Success(t *testing.T) {
	// 即使代理协议不支持,快筛成功也保留 TCP 延迟,但不能判可用。
	node := &subscription.Node{Server: "127.0.0.1", Port: tcpListener(t), Type: "unsupported-fixture"}
	r := NewChecker(time.Second, time.Second, probeURL, 1).Check(context.Background(), node)
	if r.Latency <= 0 || !r.RealChecked || r.RealLatency != 0 || r.Available || r.FailReason != detection.FailReasonProtocol {
		t.Errorf("unexpected result: %+v", r)
	}
	if r.Error == nil || strings.Contains(r.Error.Error(), "fixture") {
		t.Error("expected sanitized adapter error")
	}
}

func TestMeasureLatency_Timeout(t *testing.T) {
	// 用已到期的快筛时限替代环境依赖的外网黑洞地址。
	node, conns := probeProxy(t, http.StatusOK, nil)
	r := NewChecker(0, time.Second, probeURL, 1).Check(context.Background(), node)
	if r.RealChecked || r.Available || r.FailReason != detection.FailReasonTimeout || !errors.Is(r.Error, context.DeadlineExceeded) || conns.Load() != 0 {
		t.Errorf("want TCP timeout without proxy request, got %+v", r)
	}
}

func TestCheck_Available(t *testing.T) {
	node, _ := probeProxy(t, http.StatusNoContent, nil)
	r := NewChecker(time.Second, time.Second, probeURL, 1).Check(context.Background(), node)
	if !r.Available || !r.RealChecked || r.Error != nil || r.FailReason != "" || r.Latency <= 0 || r.RealLatency <= 0 {
		t.Errorf("expected both checks to pass, got %+v", r)
	}
}

func TestCheck_Unavailable(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	node := &subscription.Node{Server: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port}
	ln.Close()
	r := NewChecker(time.Second, time.Second, probeURL, 1).Check(context.Background(), node)
	if r.Available || r.RealChecked || r.Latency != 0 || r.Error == nil || r.FailReason == "" {
		t.Errorf("want TCP failure without real check, got %+v", r)
	}
}

func TestCheckAll_Concurrent(t *testing.T) {
	nodes := make([]*subscription.Node, 3)
	for i := range nodes {
		nodes[i], _ = probeProxy(t, http.StatusOK, nil)
	}
	results := NewChecker(time.Second, time.Second, probeURL, 2).CheckAll(context.Background(), nodes)
	if len(results) != len(nodes) {
		t.Fatalf("len(results) = %d, want %d", len(results), len(nodes))
	}
	for i, result := range results {
		if result.Node != nodes[i] || !result.Available || !result.RealChecked || result.CheckedAt.IsZero() {
			t.Errorf("result[%d] = %+v, want matching healthy node", i, result)
		}
	}
}
