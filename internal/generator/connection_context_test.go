package generator

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/taliove/proxyhub/internal/subscription"
)

func TestShareConnectionRoundTripPreservesIdentity(t *testing.T) {
	const credential = "00000000-0000-0000-0000-000000000000"
	vmess, err := json.Marshal(map[string]any{"v": "2", "ps": "node", "add": "example.com", "port": 443, "id": credential, "aid": 0, "net": "ws", "type": "none", "host": "ws.example.com", "path": "/tunnel", "tls": "tls", "sni": "tls.example.com", "extension": map[string]any{"mode": "synthetic"}})
	if err != nil {
		t.Fatal(err)
	}
	links := []string{
		"vless://" + credential + "@example.com:443?type=ws&security=tls&sni=tls.example.com&path=%2Ftunnel&host=ws.example.com&extension=synthetic",
		"trojan://" + credential + "@example.com:443?type=ws&sni=tls.example.com&path=%2Ftunnel&host=ws.example.com&extension=synthetic",
		"anytls://" + credential + "@example.com:443?sni=tls.example.com&extension=synthetic",
		"ss://" + base64.RawURLEncoding.EncodeToString([]byte("aes-128-gcm:"+credential)) + "@example.com:443/?plugin=simple-obfs%3Bobfs%3Dhttp%3Bobfs-host%3Dws.example.com&extension=synthetic",
		"vmess://" + base64.StdEncoding.EncodeToString(vmess),
	}
	for _, link := range links {
		parsed := subscription.ParseWithStats(link, "private-source")
		if len(parsed.Nodes) != 1 {
			t.Fatalf("parse: %v", parsed.Failures)
		}
		t.Run(parsed.Nodes[0].Type, func(t *testing.T) {
			node, err := subscription.CompileConnectionContext(parsed.Nodes[0], map[string]string{"example.com": "192.0.2.1"})
			if err != nil {
				t.Fatal(err)
			}
			uri, err := GenerateShareURI(node)
			if err != nil {
				t.Fatal(err)
			}
			reparsed := subscription.ParseWithStats(uri, "another-private-source")
			if len(reparsed.Nodes) != 1 {
				t.Fatalf("reparse: %v", reparsed.Failures)
			}
			a, err := subscription.CanonicalConnectionConfig(node)
			if err != nil {
				t.Fatal(err)
			}
			b, err := subscription.CanonicalConnectionConfig(reparsed.Nodes[0])
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(a, b) {
				t.Fatal("export changed effective identity or lost retained options")
			}
		})
	}
}

func TestClashConnectionContextCompilesIntoIndependentProxy(t *testing.T) {
	content := "proxies:\n  - {name: node, type: vless, server: example.com, port: 443, uuid: 00000000-0000-0000-0000-000000000000, tls: true, network: ws}\nhosts:\n  example.com: 192.0.2.1\n"
	parsed := subscription.ParseWithStats(content, "private-source")
	if len(parsed.Nodes) != 1 {
		t.Fatalf("parse: %v", parsed.Failures)
	}
	proxy, err := ClashProxy(parsed.Nodes[0], "private-alias")
	if err != nil {
		t.Fatal(err)
	}
	if proxy["server"] != "192.0.2.1" || proxy["servername"] != "example.com" {
		t.Fatal("export depends on airport-global hosts or changed TLS identity")
	}
	if proxy["ws-opts"].(map[string]any)["headers"].(map[string]any)["Host"] != "example.com" {
		t.Fatal("export changed websocket Host")
	}
}
