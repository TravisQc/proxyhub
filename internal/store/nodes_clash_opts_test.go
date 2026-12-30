package store

import (
	"testing"

	"github.com/taliove/proxyhub/internal/subscription"
)

func TestNodePool_ClashOptsRoundTrip(t *testing.T) {
	st := newTestStore(t)
	defer st.Close()

	node := &subscription.Node{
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
	}

	if err := st.SaveNodePool([]*subscription.Node{node}); err != nil {
		t.Fatalf("SaveNodePool() error = %v", err)
	}

	loaded, err := st.LoadNodePool()
	if err != nil {
		t.Fatalf("LoadNodePool() error = %v", err)
	}
	if len(loaded) != 1 {
		t.Fatalf("LoadNodePool() count = %d, want 1", len(loaded))
	}
	got := loaded[0]
	if got.Type != "hysteria2" {
		t.Errorf("Type = %q, want hysteria2", got.Type)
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
}
