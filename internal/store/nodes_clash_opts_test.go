package store

import (
	"testing"

	"github.com/taliove/proxyhub/internal/subscription"
)

func TestNodePool_ClashOptsRoundTrip(t *testing.T) {
	st := newTestStore(t)
	defer st.Close()

	nodes := []*subscription.Node{
		{
			Name:     "HY2-01",
			Type:     "hysteria2",
			Server:   "hy2.example.com",
			Port:     443,
			Password: "fixture-password",
			SNI:      "hy2.example.com",
			TLS:      true,
			Insecure: true,
			Source:   "clash-airport",
			ClashOpts: map[string]any{
				"type":             "hysteria2",
				"server":           "hy2.example.com",
				"port":             443,
				"password":         "fixture-password",
				"sni":              "hy2.example.com",
				"obfs":             "salamander",
				"obfs-password":    "fixture-obfs",
				"up":               20,
				"skip-cert-verify": true,
			},
		},
		{
			Name:     "HTTP-STRICT",
			Type:     "http",
			Server:   "strict.example.com",
			Port:     443,
			TLS:      true,
			Insecure: false,
			Source:   "clash-airport",
		},
	}

	if err := st.SaveNodePool(nodes); err != nil {
		t.Fatalf("SaveNodePool() error = %v", err)
	}

	loaded, err := st.LoadNodePool()
	if err != nil {
		t.Fatalf("LoadNodePool() error = %v", err)
	}
	if len(loaded) != 2 {
		t.Fatalf("LoadNodePool() count = %d, want 2", len(loaded))
	}
	got := loaded[0]
	if got.Type != "hysteria2" {
		t.Errorf("Type = %q, want hysteria2", got.Type)
	}
	if !got.Insecure {
		t.Errorf("Insecure = false, want true")
	}
	if got.ClashOpts["obfs"] != "salamander" {
		t.Errorf("ClashOpts[obfs] = %v, want salamander", got.ClashOpts["obfs"])
	}
	if got.ClashOpts["obfs-password"] != "fixture-obfs" {
		t.Errorf("ClashOpts[obfs-password] = %v, want fixture-obfs", got.ClashOpts["obfs-password"])
	}
	if up, ok := got.ClashOpts["up"].(int); !ok || up != 20 {
		t.Errorf("ClashOpts[up] = %#v (%T), want int(20)", got.ClashOpts["up"], got.ClashOpts["up"])
	}
	if loaded[1].Insecure {
		t.Errorf("strict node Insecure = true, want false")
	}
}

func TestStore_BackfillsNodeInsecureFromClashOpts(t *testing.T) {
	st := newTestStore(t)
	defer st.Close()

	if err := st.SaveNodePool([]*subscription.Node{
		{
			Name: "HTTP-INSECURE", Type: "http", Server: "shared.example.com", Port: 443, TLS: true, Source: "clash", UserID: 1,
			ClashOpts: map[string]any{"type": "http", "server": "shared.example.com", "port": 443, "tls": true, "skip-cert-verify": true},
		},
		{
			Name: "HTTP-STRICT", Type: "http", Server: "shared.example.com", Port: 443, TLS: true, Source: "clash", UserID: 2,
			ClashOpts: map[string]any{"type": "http", "server": "shared.example.com", "port": 443, "tls": true},
		},
	}); err != nil {
		t.Fatalf("SaveNodePool() error = %v", err)
	}

	// 模拟从 034(无 insecure 列)升级到 035 的一次性回填行为。
	if _, err := st.db.Exec(`ALTER TABLE nodes DROP COLUMN insecure`); err != nil {
		t.Fatalf("drop insecure column: %v", err)
	}
	if err := st.addNodeInsecureColumn(); err != nil {
		t.Fatalf("addNodeInsecureColumn() error = %v", err)
	}

	loaded, err := st.LoadNodePool()
	if err != nil {
		t.Fatalf("LoadNodePool() error = %v", err)
	}
	if len(loaded) != 2 {
		t.Fatalf("LoadNodePool() count = %d, want 2", len(loaded))
	}
	if !loaded[0].Insecure {
		t.Errorf("backfilled node Insecure = false, want true")
	}
	if loaded[1].Insecure {
		t.Errorf("strict node Insecure = true, want false")
	}
}
