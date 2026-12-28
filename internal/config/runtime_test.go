package config

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func TestPortableFirstRun(t *testing.T) {
	t.Chdir(t.TempDir())
	dir := filepath.Join(t.TempDir(), "personal data")
	opts := RuntimeOptions{DataDir: dir, Port: 8123}
	if _, err := opts.Load(false); err == nil {
		t.Fatal("maintenance command created a configuration")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("unexpected state directory: %v", err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			r, err := opts.Load(true)
			if err != nil {
				t.Error(err)
				return
			}
			if r.Server.Port != 8123 || r.Server.Host != "127.0.0.1" || r.Server.MFAOptional || r.Storage.Path != filepath.Join(dir, "data", "data.db") || r.Backup.Dir != filepath.Join(dir, "backup") || !r.Backup.Enabled || r.Backup.Keep != 7 {
				t.Error("unexpected portable defaults")
			}
		})
	}
	wg.Wait()
	path := filepath.Join(dir, "config.yaml")
	for _, p := range []string{dir, path} {
		info, err := os.Stat(p)
		if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
			t.Fatalf("insecure or missing %s: %v", p, err)
		}
	}
	custom := bytes.Replace(defaultYAML, []byte("port: 8080"), []byte("port: 9000"), 1)
	if err := os.WriteFile(path, custom, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := opts.Load(true); err != nil {
		t.Fatal(err)
	}
	r, err := (RuntimeOptions{ConfigPath: path}).Load(false)
	if err != nil || r.Server.Port != 9000 || r.Storage.Path != filepath.Join(dir, "data", "data.db") {
		t.Fatalf("explicit config or temporary override changed persistent settings: %v", err)
	}
	if err := os.WriteFile(path, []byte("server: ["), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := opts.Load(true); err == nil {
		t.Fatal("malformed configuration overwritten or ignored")
	}
}

func TestPortableLocationAndLegacy(t *testing.T) {
	bin, cwd := t.TempDir(), t.TempDir()
	var opts RuntimeOptions
	loc, err := opts.locate(bin, cwd)
	if err != nil || loc.path != filepath.Join(bin, "var", "config.yaml") || !loc.portable {
		t.Fatalf("default location: %+v %v", loc, err)
	}
	legacy := []byte("server: {port: 8010}\nhealth_check: {interval: 1m, latency_threshold: 200, test_url: 'https://example.com'}\nfilter: {nodes_per_region: 4}\n")
	if err := os.WriteFile(filepath.Join(cwd, "config.yaml"), legacy, 0600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(cwd)
	r, err := opts.Load(true)
	if err != nil || r.Server.Port != 8010 || r.Backup.Enabled || r.Storage.Path != filepath.Join(cwd, "var", "data", "data.db") {
		t.Fatalf("legacy working directory changed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(bin, "config.yaml"), legacy, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := opts.locate(bin, cwd); err == nil {
		t.Fatal("must not guess between two configurations")
	}
	work, args, err := (RuntimeOptions{ConfigPath: "config.yaml", Port: 8088}).ServiceArgs()
	if err != nil || work != cwd || len(args) != 4 || args[1] != filepath.Join(cwd, "config.yaml") || args[3] != "8088" {
		t.Fatalf("unexpected legacy service: %s %v %v", work, args, err)
	}
	loc, err = opts.locate(bin, t.TempDir())
	if err != nil || loc.workDir != bin || loc.portable {
		t.Fatalf("legacy executable directory: %+v %v", loc, err)
	}
	if _, err := (RuntimeOptions{ConfigPath: "missing.yaml"}).Load(true); err == nil {
		t.Fatal("missing explicit config must fail")
	}
}

func TestRuntimeOptionValidation(t *testing.T) {
	for _, args := range [][]string{{"--port=0"}, {"--port=-1"}, {"--port=65536"}, {"--data-dir="}, {"--config="}, {"--config=a", "--data-dir=b"}} {
		var opts RuntimeOptions
		fs := flag.NewFlagSet("test", flag.ContinueOnError)
		fs.SetOutput(new(strings.Builder))
		opts.Bind(fs, true)
		if fs.Parse(args) == nil {
			if _, _, err := opts.ServiceArgs(); err == nil {
				t.Fatalf("accepted %v", args)
			}
		}
	}
}
