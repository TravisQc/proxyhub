package healthcheck

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/taliove/proxyhub/internal/detection"
	"github.com/taliove/proxyhub/internal/subscription"
)

const probeURL = "http://localhost:18080/probe?test=fixture"

// probeProxy 只接受到固定目标的裸 VLESS TCP 请求,不转发、不解析外网地址。
// 仅建立 TCP 后立即关闭的是第一阶段快筛,只有代理隧道里的 GET 才收到 HTTP 响应。
func probeProxy(t *testing.T, status int, onRequest func()) (*subscription.Node, *atomic.Int32) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var conns atomic.Int32
	var wg sync.WaitGroup
	t.Cleanup(func() {
		ln.Close()
		wg.Wait()
	})
	wg.Go(func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			conns.Add(1)
			wg.Go(func() {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(3 * time.Second))
				// version + 全零 UUID + 空附加段,随后是 TCP、端口 18080、域名 localhost。
				want := append(make([]byte, 18), 1, 0x46, 0xa0, 2, 9)
				want = append(want, "localhost"...)
				header := make([]byte, len(want))
				if _, err := io.ReadFull(conn, header); err == io.EOF {
					return
				} else if err != nil || !bytes.Equal(header, want) {
					t.Errorf("unexpected VLESS request header: %v", err)
					return
				}
				r, err := http.ReadRequest(bufio.NewReader(conn))
				if err != nil {
					t.Errorf("read proxied request: %v", err)
					return
				}
				defer r.Body.Close()
				if r.Method != http.MethodGet || "http://"+r.Host+r.RequestURI != probeURL {
					t.Error("proxy did not receive GET for configured test URL")
					return
				}
				if onRequest != nil {
					onRequest()
				}
				if status == 0 { // 不回包,等客户端超时或取消
					io.Copy(io.Discard, conn)
					return
				}
				fmt.Fprintf(conn, "\x00\x00HTTP/1.1 %d %s\r\nContent-Length: 0\r\n\r\n", status, http.StatusText(status))
			})
		}
	})
	return &subscription.Node{
		Name: "test", Server: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port,
		Type: "vless", UUID: "00000000-0000-0000-0000-000000000000",
	}, &conns
}

func TestCheck_ProxiedRequest(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusNoContent, http.StatusFound, http.StatusForbidden, http.StatusBadGateway} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var requests atomic.Int32
			node, conns := probeProxy(t, status, func() { requests.Add(1) })
			r := NewChecker(time.Second, time.Second, probeURL, 1).Check(context.Background(), node)
			if requests.Load() != 1 || conns.Load() != 2 {
				t.Errorf("got %d proxied requests and %d connections; want 1 request and exactly 2 connections", requests.Load(), conns.Load())
			}
			if want := status < 400; r.Available != want || (r.Error == nil) != want || r.Latency <= 0 || !r.RealChecked || r.RealLatency <= 0 {
				t.Errorf("status %d: available=%v latency=%d err=%v", status, r.Available, r.Latency, r.Error)
			}
			if status >= 400 && r.FailReason != detection.FailReasonProtocol {
				t.Errorf("status %d: failure reason=%q, want protocol", status, r.FailReason)
			}
		})
	}
}

func TestCheck_TCPOnlyIsNotAvailable(t *testing.T) {
	node := &subscription.Node{Name: "test", Server: "127.0.0.1", Port: tcpListener(t), Type: "vless", UUID: "00000000-0000-0000-0000-000000000000"}
	r := NewChecker(time.Second, time.Second, probeURL, 1).Check(context.Background(), node)
	if r.Available || r.Latency <= 0 || r.Error == nil || !strings.Contains(r.Error.Error(), "real request") {
		t.Fatalf("bare TCP listener should fail stage two: available=%v latency=%d err=%v", r.Available, r.Latency, r.Error)
	}
	if strings.Contains(r.Error.Error(), "fixture") {
		t.Error("request error exposed URL query")
	}
}

func TestCheck_RealRequestCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	node, _ := probeProxy(t, 0, cancel)
	r := NewChecker(time.Second, time.Second, probeURL, 1).Check(ctx, node)
	if r.Available || !r.RealChecked || !errors.Is(r.Error, context.Canceled) {
		t.Errorf("want context.Canceled during proxied request, got %v", r.Error)
	}
}

func TestCheck_RealRequestTimeout(t *testing.T) {
	node, _ := probeProxy(t, 0, nil)
	r := NewChecker(time.Second, 150*time.Millisecond, probeURL, 1).Check(context.Background(), node)
	if r.Available || !r.RealChecked || r.FailReason != detection.FailReasonTimeout || !errors.Is(r.Error, context.DeadlineExceeded) {
		t.Errorf("want request timeout, got %v", r.Error)
	}
}
