package subscription

import "testing"

func TestCompileConnectionContextPreservesTLSAndTransport(t *testing.T) {
	n := identityFixture()
	n.SNI, n.Network = "", "ws"
	hosts := map[string]string{"example.com": "alias.example.com", "alias.example.com": "192.0.2.1"}
	got, err := CompileConnectionContext(n, hosts)
	if err != nil {
		t.Fatal(err)
	}
	if got.Server != "192.0.2.1" || got.SNI != "example.com" {
		t.Fatal("compiled dial target must preserve the original TLS identity")
	}
	opts, err := ConnectionOptions(got)
	if err != nil {
		t.Fatal(err)
	}
	ws := opts["ws-opts"].(map[string]any)
	if ws["headers"].(map[string]any)["Host"] != "example.com" {
		t.Fatal("mapping changed the implicit websocket Host")
	}
	if n.Server != "example.com" || n.SNI != "" || n.ClashOpts != nil {
		t.Fatal("context compilation mutated its input")
	}
}

func TestCompileConnectionContextSeparatesNecessaryMappings(t *testing.T) {
	n := identityFixture()
	a, err := CompileConnectionContext(n, map[string]string{"example.com": "192.0.2.1"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := CompileConnectionContext(n, map[string]string{"example.com": "192.0.2.2"})
	if err != nil {
		t.Fatal(err)
	}
	aID, err := ConnectionFingerprint(a)
	if err != nil {
		t.Fatal(err)
	}
	bID, err := ConnectionFingerprint(b)
	if err != nil {
		t.Fatal(err)
	}
	if aID == bID {
		t.Fatal("different effective host mappings were merged")
	}
}

func TestCompileConnectionContextRejectsCyclesAndExternalDependencies(t *testing.T) {
	if _, err := CompileConnectionContext(identityFixture(), map[string]string{"example.com": "alias.example.com", "alias.example.com": "example.com"}); err == nil {
		t.Fatal("host mapping cycle must fail explicitly")
	}
	n := identityFixture()
	n.ClashOpts = map[string]any{"dialer-proxy": "private-group"}
	if _, err := CompileConnectionContext(n, nil); err == nil {
		t.Fatal("a private group reference is not a self-contained node")
	}
}
