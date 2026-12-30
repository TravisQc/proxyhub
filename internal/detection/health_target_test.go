package detection

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/taliove/proxyhub/internal/subscription"
)

// newDomainOnlyTLSCert 生成仅含域名 SAN、不含任何 IP SAN 的自签证书,
// 精确复现纯 IP 代理节点触发 "doesn't contain any IP SANs" 的场景。
func newDomainOnlyTLSCert(t *testing.T, dnsName string) tls.Certificate {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: dnsName},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{dnsName},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv}
}

// startTLSHTTPConnectProxy 启动仅响应 CONNECT 并返回固定 204 的本地 HTTPS 代理桩(无 IP SAN 证书)。
func startTLSHTTPConnectProxy(t *testing.T) (port int, requests *atomic.Int32) {
	t.Helper()
	cert := newDomainOnlyTLSCert(t, "proxy.example.com")
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatal(err)
	}
	var reqCount atomic.Int32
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
			wg.Go(func() {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(3 * time.Second))
				br := bufio.NewReader(conn)
				req, err := http.ReadRequest(br)
				if err != nil {
					return
				}
				if req.Method != http.MethodConnect {
					return
				}
				if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
					return
				}
				innerReq, err := http.ReadRequest(br)
				if err != nil {
					return
				}
				innerReq.Body.Close()
				reqCount.Add(1)
				fmt.Fprint(conn, "HTTP/1.1 204 No Content\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
			})
		}
	})
	return ln.Addr().(*net.TCPAddr).Port, &reqCount
}

// 未开启 Insecure 时,即使 ClashOpts 残留 skip-cert-verify,也必须拒绝未受信代理证书,且错误不得泄露敏感信息。
func TestHealthTarget_VerifiesProxyTLSWhenNotInsecure(t *testing.T) {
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
		SNI: "example.com", Password: "fixture-password", Insecure: false,
		ClashOpts: map[string]any{
			"type":             "trojan",
			"server":           "127.0.0.1",
			"skip-cert-verify": true,
		},
	}
	d := NewDetector(1, time.Second, 2*time.Second)
	r := d.TestHealthTarget(context.Background(), node, "https://localhost/probe?test=fixture-query")
	srv.Close()
	if attempts.Load() != 1 || completed.Load() != 0 {
		t.Errorf("connections=%d, verified TLS handshakes=%d; want one rejected connection", attempts.Load(), completed.Load())
	}
	if r.Available || r.FailReason != FailReasonHandshake || r.Error == "" || strings.Contains(r.Error, "fixture") {
		t.Errorf("expected sanitized handshake failure, got %+v", r)
	}
}

// 节点显式声明 Insecure(skip-cert-verify: true)时,纯 IP + 无 IP SAN 证书的 HTTPS 代理可通过健康检查;
// 未声明 Insecure 时仍应因证书校验失败而报 handshake。
func TestHealthTarget_RespectsNodeSkipCertVerify(t *testing.T) {
	port, reqCount := startTLSHTTPConnectProxy(t)
	d := NewDetector(1, time.Second, 2*time.Second)

	strictNode := &subscription.Node{
		Name: "HTTP-TLS-STRICT", Type: "http", Server: "127.0.0.1", Port: port,
		TLS: true, SNI: "127.0.0.1", Insecure: false,
	}
	strictRes := d.TestHealthTarget(context.Background(), strictNode, "http://probe.example.com/generate_204")
	if strictRes.Available || strictRes.FailReason != FailReasonHandshake {
		t.Fatalf("strict node should fail handshake without IP SAN, got %+v", strictRes)
	}
	if reqCount.Load() != 0 {
		t.Fatalf("strict node should not complete proxied HTTP request, got %d", reqCount.Load())
	}

	insecureNode := &subscription.Node{
		Name: "HTTP-TLS-INSECURE", Type: "http", Server: "127.0.0.1", Port: port,
		TLS: true, SNI: "127.0.0.1", Insecure: true,
	}
	okRes := d.TestHealthTarget(context.Background(), insecureNode, "http://probe.example.com/generate_204")
	if !okRes.Available || okRes.Latency <= 0 || okRes.Error != "" {
		t.Fatalf("insecure node should pass health check, got %+v", okRes)
	}
	if reqCount.Load() != 1 {
		t.Fatalf("insecure node proxied requests = %d, want 1", reqCount.Load())
	}
}
