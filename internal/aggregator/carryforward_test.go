package aggregator

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/taliove/proxyhub/internal/subscription"
)

// TestAggregator_CarryForwardDetectionState 端到端验证检测状态 carry-forward（修复刷新抹掉真实检测的 bug）
func TestAggregator_CarryForwardDetectionState(t *testing.T) {
	a, st := newTestAggregator(t)

	// 创建测试机场服务器，返回固定节点
	port := closedPort(t)
	node1 := fmt.Sprintf("trojan://pw@127.0.0.1:%d#HK01", port)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(base64.StdEncoding.EncodeToString([]byte(node1))))
	}))
	t.Cleanup(srv.Close)

	airport, err := st.CreateAirport("机场A", srv.URL)
	if err != nil {
		t.Fatalf("CreateAirport() error = %v", err)
	}

	detectionTime := time.Now().Add(-1 * time.Hour)

	// 先提交共享身份,再写入明确的真实检测事实,避免伪造比已完成探测更早的结果。
	seed := &subscription.Node{Name: "HK01", Type: "trojan", Server: "127.0.0.1", Port: port, Password: "pw"}
	accepted, err := st.CommitAirportSnapshot(airport.ID, airport.Revision, []*subscription.Node{seed})
	if err != nil {
		t.Fatal(err)
	}
	previous := accepted[0]
	previous.Available, previous.Latency = false, 999
	previous.DetectionKind, previous.DetectionLastCheck = subscription.DetectionKindReal, detectionTime
	if err := st.SaveSharedNodeDetectionResult(previous, "real", "test-real", detectionTime); err != nil {
		t.Fatal(err)
	}

	// 第二轮刷新：同一节点（NodeKey 相同）
	if err := a.RunOnce(context.Background(), "test"); err != nil {
		t.Fatalf("RunOnce() second error = %v", err)
	}

	// 验证：检测状态应保留（Available=false, Latency=999, DetectionLastCheck 非零）
	nodes := a.NodesForUser(0)

	if len(nodes) != 1 {
		t.Fatalf("second round: nodes len = %d, want 1", len(nodes))
	}

	node := nodes[0]
	if node.Available != false || node.Latency != 999 {
		t.Errorf("检测状态未保留: Available=%v Latency=%d, want false/999", node.Available, node.Latency)
	}
	if !node.DetectionLastCheck.Equal(detectionTime) {
		t.Errorf("DetectionLastCheck 未保留: got %v, want %v", node.DetectionLastCheck, detectionTime)
	}
}

// TestAggregator_StaleMissingNodes 验证消失的机场节点标记为 stale
func TestAggregator_StaleMissingNodes(t *testing.T) {
	a, st := newTestAggregator(t)

	// 第一轮：返回两个节点
	portA, portB := closedPort(t), closedPort(t)
	nodes2 := fmt.Sprintf("trojan://pw1@127.0.0.1:%d#HK01\ntrojan://pw2@127.0.0.1:%d#JP01", portA, portB)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(base64.StdEncoding.EncodeToString([]byte(nodes2))))
	}))
	t.Cleanup(srv.Close)

	if _, err := st.CreateAirport("机场A", srv.URL); err != nil {
		t.Fatalf("CreateAirport() error = %v", err)
	}

	if err := a.RunOnce(context.Background(), "test"); err != nil {
		t.Fatalf("RunOnce() first error = %v", err)
	}

	// 第二轮：修改服务器只返回一个节点（HK01）
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		node1 := fmt.Sprintf("trojan://pw1@127.0.0.1:%d#HK01", portA)
		w.Write([]byte(base64.StdEncoding.EncodeToString([]byte(node1))))
	})

	if err := a.RunOnce(context.Background(), "test"); err != nil {
		t.Fatalf("RunOnce() second error = %v", err)
	}

	// 验证：应有2个节点（香港 active + 日本 stale）
	nodes := a.NodesForUser(0)

	if len(nodes) != 2 {
		t.Fatalf("nodes len = %d, want 2 (1 active + 1 stale)", len(nodes))
	}

	var hk, jp *subscription.Node
	for _, n := range nodes {
		if n.Port == portA {
			hk = n
		} else if n.Port == portB {
			jp = n
		}
	}

	if hk == nil || jp == nil {
		t.Fatalf("missing nodes: hk=%v jp=%v", hk, jp)
	}

	// 香港：active
	if hk.Stale {
		t.Errorf("香港节点 Stale = true, want false")
	}
	// 日本：stale
	if !jp.Stale {
		t.Errorf("日本节点 Stale = false, want true")
	}
	if jp.LastSeen.IsZero() {
		t.Errorf("日本节点 LastSeen 为零值，应非零")
	}
}
