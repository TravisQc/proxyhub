package subscription

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"
)

func identityFixture() *Node {
	return &Node{Type: "vless", Server: "example.com", Port: 443,
		UUID: "00000000-0000-0000-0000-000000000000", TLS: true, SNI: "tls.example.com"}
}

func identityBytes(t *testing.T, n *Node) []byte {
	t.Helper()
	b, err := CanonicalConnectionConfig(n)
	if err != nil {
		t.Fatalf("canonical config: %v", err)
	}
	return b
}

func TestCanonicalConnectionConfigIgnoresPresentationAndMapOrder(t *testing.T) {
	a, b := identityFixture(), identityFixture()
	a.Name, a.Source, a.Region, a.UserID = "private-a", "airport-a", "HK", 1
	b.Name, b.Source, b.Region, b.UserID = "private-b", "airport-b", "JP", 2
	b.ID, b.DisplayName, b.Available, b.LastCheck = "opaque-id", "alias", true, time.Now()
	a.ClashOpts = map[string]any{"ws-opts": map[string]any{"path": "/ws", "headers": map[string]any{"Host": "ws.example.com"}}}
	b.ClashOpts = map[string]any{"ws-opts": map[string]any{"headers": map[string]any{"Host": "ws.example.com"}, "path": "/ws"}}
	if !bytes.Equal(identityBytes(t, a), identityBytes(t, b)) {
		t.Fatal("presentation metadata or map order changed identity")
	}
	encoded, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encoded, []byte("fingerprint")) || bytes.Contains(encoded, []byte("ws-opts")) {
		t.Fatal("private identity configuration leaked into the node JSON")
	}
}

func TestCanonicalConnectionConfigSeparatesConnectionParameters(t *testing.T) {
	changes := map[string]func(*Node){
		"protocol":     func(n *Node) { n.Type, n.Password = "trojan", "synthetic-password" },
		"credential":   func(n *Node) { n.ClashOpts = map[string]any{"authentication": "synthetic-account"} },
		"sni":          func(n *Node) { n.SNI = "other.example.com" },
		"transport":    func(n *Node) { n.Network = "ws" },
		"grpc":         func(n *Node) { n.Network, n.GrpcServiceName = "grpc", "service" },
		"reality":      func(n *Node) { n.RealityPublicKey = "synthetic-public-key" },
		"retained":     func(n *Node) { n.ClashOpts = map[string]any{"extension": map[string]any{"mode": "alternate"}} },
		"share-option": func(n *Node) { n.ShareOptions = map[string]any{"extension": []string{"alternate"}} },
	}
	base := identityBytes(t, identityFixture())
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			n := identityFixture()
			change(n)
			if bytes.Equal(base, identityBytes(t, n)) {
				t.Fatal("effective connection difference was merged")
			}
		})
	}
}

func TestCanonicalConnectionConfigNormalizesDefaults(t *testing.T) {
	a, b := identityFixture(), identityFixture()
	b.Network = "tcp"
	b.ClashOpts = map[string]any{"name": "ignored", "network": "tcp", "tls": true, "server": "example.com", "port": 443}
	if !bytes.Equal(identityBytes(t, a), identityBytes(t, b)) {
		t.Fatal("equivalent parsed defaults must share an identity")
	}
}

func TestNodeKeyPrefersOpaqueIdentity(t *testing.T) {
	n := identityFixture()
	legacy := n.NodeKey()
	n.ID = "opaque-id"
	if n.NodeKey() != n.ID || n.LegacyNodeKey() != legacy {
		t.Fatal("stable identity and controlled legacy key are not distinct")
	}
}
