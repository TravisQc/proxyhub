package detection

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/taliove/proxyhub/internal/generator"
	"github.com/taliove/proxyhub/internal/subscription"
)

func TestMihomoAdapter_ExtendedClashProtocols(t *testing.T) {
	clashYAML := `proxies:
  - {"name":"HTTP-TLS","type":"http","server":"http.example.com","port":443,"tls":true,"sni":"http.example.com","skip-cert-verify":true,"username":null,"password":null}
  - {"name":"SOCKS-01","type":"socks5","server":"socks.example.com","port":1080,"username":"u","password":"p"}
  - {"name":"HY1-01","type":"hysteria","server":"hy1.example.com","port":35678,"auth-str":"auth","sni":"hy1.example.com","up":"100","down":"100","alpn":["h3"],"skip-cert-verify":true}
  - {"name":"HY2-01","type":"hysteria2","server":"hy2.example.com","port":443,"password":"pw","sni":"hy2.example.com","obfs":"salamander","obfs-password":"obfs"}
  - {"name":"TUIC-01","type":"tuic","server":"tuic.example.com","port":8446,"uuid":"00000000-0000-0000-0000-000000000000","password":"pw","version":5,"alpn":["h3"],"sni":"tuic.example.com","congestion-controller":"bbr","udp-relay-mode":"native","skip-cert-verify":true}
  - {"name":"VLESS-WS","type":"vless","server":"cf.example.com","port":443,"uuid":"00000000-0000-0000-0000-000000000000","tls":true,"servername":"cf.example.com","network":"ws","ws-opts":{"path":"/","headers":{"Host":"cf.example.com"}}}
  - {"name":"TROJAN-WS","type":"trojan","server":"tr.example.com","port":443,"password":"pw","sni":"tr.example.com","network":"ws","ws-opts":{"path":"/ws","headers":{"Host":"tr.example.com"}}}
`
	parsed := subscription.ParseWithStats(clashYAML, "test")
	if parsed.ParseFailures != 0 || len(parsed.Nodes) != 7 {
		t.Fatalf("parsed nodes=%d failures=%d (%+v), want 7/0", len(parsed.Nodes), parsed.ParseFailures, parsed.Failures)
	}

	for _, n := range parsed.Nodes {
		t.Run(n.Name, func(t *testing.T) {
			pa, err := NewProxyAdapter(n)
			if err != nil {
				t.Fatalf("NewProxyAdapter(%s/%s) failed: %v", n.Name, n.Type, err)
			}
			defer pa.proxy.Close()
		})
	}
}

func TestClashProxy_StripsTLSBypassWhenNotInsecure(t *testing.T) {
	cases := []struct {
		name string
		node *subscription.Node
	}{
		{
			name: "top-level underscore and case variants",
			node: &subscription.Node{
				Name: "HTTP-TLS", Type: "http", Server: "http.example.com", Port: 443, TLS: true, Insecure: false,
				ClashOpts: map[string]any{
					"type":             "http",
					"server":           "http.example.com",
					"port":             443,
					"tls":              true,
					"skip-cert-verify": true,
					"skip_cert_verify": true,
					"Skip-Cert-Verify": true,
				},
			},
		},
		{
			name: "nested plugin-opts skip-cert-verify",
			node: &subscription.Node{
				Name: "SS-PLUGIN", Type: "ss", Server: "ss.example.com", Port: 443,
				Cipher: "aes-128-gcm", Password: "fixture-password",
				Plugin: "v2ray-plugin", PluginOpts: "mode=websocket;tls", Insecure: false,
				ClashOpts: map[string]any{
					"type":   "ss",
					"server": "ss.example.com",
					"port":   443,
					"plugin": "v2ray-plugin",
					"plugin-opts": map[string]any{
						"skip-cert-verify": true,
						"skip_cert_verify": true,
					},
				},
			},
		},
		{
			name: "tuic nested realm-opts skip-cert-verify",
			node: &subscription.Node{
				Name: "TUIC-01", Type: "tuic", Server: "tuic.example.com", Port: 8446,
				UUID: "00000000-0000-0000-0000-000000000000", Password: "fixture-password", Insecure: false,
				ClashOpts: map[string]any{
					"type":   "tuic",
					"server": "tuic.example.com",
					"port":   8446,
					"realm-opts": map[string]any{
						"skip-cert-verify": true,
					},
				},
			},
		},
	}

	var assertNoSkipCertVerify func(t *testing.T, v any)
	assertNoSkipCertVerify = func(t *testing.T, v any) {
		t.Helper()
		switch tv := v.(type) {
		case map[string]any:
			for k, val := range tv {
				norm := strings.ToLower(strings.ReplaceAll(k, "_", "-"))
				if norm == "skip-cert-verify" {
					t.Errorf("skip-cert-verify option %q leaked when Insecure=false: %+v", k, tv)
				}
				assertNoSkipCertVerify(t, val)
			}
		case []any:
			for _, elem := range tv {
				assertNoSkipCertVerify(t, elem)
			}
		}
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, err := generator.ClashProxy(tc.node, tc.node.Name)
			if err != nil {
				t.Fatalf("ClashProxy() error = %v", err)
			}
			assertNoSkipCertVerify(t, m)
		})
	}
}

func TestTestReal_SanitizesAdapterErrorNoCredentialLeak(t *testing.T) {
	const secret = "super-secret-fixture-credential-12345"
	n := &subscription.Node{
		Name: "BAD-HY", Type: "hysteria", Server: "hy.example.com", Port: 443,
		Password: secret,
		ClashOpts: map[string]any{
			"type":     "hysteria",
			"server":   "hy.example.com",
			"port":     443,
			"auth-str": secret,
			"up":       secret, // invalid speed string forces mihomo ParseProxy error echoing value
		},
	}
	d := NewDetector(1, time.Second, time.Second)
	res := d.TestNode(context.Background(), n, "real")
	if res.Available {
		t.Fatalf("expected failure for invalid hysteria config, got %+v", res)
	}
	if strings.Contains(res.Error, secret) {
		t.Fatalf("testReal leaked credential in error: %q", res.Error)
	}
	if res.Error != "create proxy adapter failed" {
		t.Errorf("Error = %q, want sanitized fixed message", res.Error)
	}
}
