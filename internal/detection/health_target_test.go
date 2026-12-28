package detection

import (
	"context"
	"crypto/tls"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/taliove/proxyhub/internal/subscription"
)

func TestHealthTarget_PluginTLS(t *testing.T) {
	const transport = "mode=websocket;host=example.com;path=/ws;tls;mux=0"
	const opts = transport + ";skip-cert-verify;Skip-Cert-Verify=true"
	n := &subscription.Node{Type: "ss", Insecure: true, Plugin: "v2ray-plugin", PluginOpts: opts}
	probe := healthProbeNode(n)
	if probe.Insecure || probe.PluginOpts != transport || n.PluginOpts != opts || !n.Insecure {
		t.Fatal("probe must keep transport settings, enforce TLS and leave the source untouched")
	}
}

// 只执行第二阶段。即使订阅要求忽略证书,也不得与未受信的代理完成 TLS 握手。
func TestHealthTarget_VerifiesProxyTLS(t *testing.T) {
	var attempts, completed atomic.Int32
	srv := httptest.NewUnstartedServer(nil)
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.Config.ConnState = func(c net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			attempts.Add(1)
		case http.StateClosed:
			if c.(*tls.Conn).ConnectionState().HandshakeComplete {
				completed.Add(1)
			}
		}
	}
	srv.StartTLS()
	node := &subscription.Node{
		Name: "test", Type: "trojan", Server: "127.0.0.1", Port: srv.Listener.Addr().(*net.TCPAddr).Port,
		SNI: "example.com", Password: "fixture-password", Insecure: true,
	}
	d := NewDetector(1, time.Second, 2*time.Second)
	r := d.TestHealthTarget(context.Background(), node, "https://localhost/probe?test=fixture-query")
	srv.Close()
	if attempts.Load() != 1 || completed.Load() != 0 {
		t.Errorf("connections=%d, verified TLS handshakes=%d; want one rejected connection", attempts.Load(), completed.Load())
	}
	if !node.Insecure {
		t.Error("health check mutated the shared node")
	}
	if r.Available || r.FailReason == "" || r.Error == "" || strings.Contains(r.Error, "fixture") {
		t.Error("expected a failed request without URL or proxy credentials in the error")
	}
}
