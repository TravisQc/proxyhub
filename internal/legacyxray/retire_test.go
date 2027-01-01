package legacyxray

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/taliove/proxyhub/internal/store"
)

func TestMain(m *testing.M) {
	if os.Getenv("PROXYHUB_LEGACY_XRAY_TEST_HELPER") == "1" {
		if len(os.Args) != 3 || os.Args[1] != "-c" {
			os.Exit(2)
		}
		data, err := os.ReadFile(os.Args[2])
		if err != nil {
			os.Exit(3)
		}
		var config struct {
			Inbounds []struct {
				Port int `json:"port"`
			} `json:"inbounds"`
		}
		if json.Unmarshal(data, &config) != nil || len(config.Inbounds) != 1 {
			os.Exit(4)
		}
		listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", config.Inbounds[0].Port))
		if err != nil {
			os.Exit(5)
		}
		fmt.Println("ready")
		for {
			connection, err := listener.Accept()
			if err != nil {
				os.Exit(6)
			}
			connection.Close()
		}
	}
	os.Exit(m.Run())
}

type fakeStore struct {
	rows    []store.LegacyXrayRetirement
	deleted []int64
}

func (s *fakeStore) ListLegacyXrayRetirements() ([]store.LegacyXrayRetirement, error) {
	return s.rows, nil
}
func (s *fakeStore) DeleteLegacyXrayRetirement(id int64) error {
	s.deleted = append(s.deleted, id)
	s.rows = nil
	return nil
}

type fakeProcess struct {
	identity        processIdentity
	beforeTerminate func(*fakeProcess)
	killed, waited  bool
}

func (p *fakeProcess) Identity() (processIdentity, error) { return p.identity, nil }
func (p *fakeProcess) Terminate(expected processIdentity) error {
	if p.beforeTerminate != nil {
		p.beforeTerminate(p)
	}
	if !sameProcessIdentity(expected, p.identity) {
		return errors.New("PID was reused")
	}
	p.killed = true
	return nil
}
func (p *fakeProcess) Wait(context.Context) error { p.waited = true; return nil }
func (p *fakeProcess) Close() error               { return nil }

func retirementFixture(t *testing.T) (Config, *fakeStore, *fakeProcess, string) {
	t.Helper()
	base := t.TempDir()
	root := filepath.Join(base, "runtime", "xray")
	config := filepath.Join(root, "7", "xray_config.json")
	if err := os.MkdirAll(filepath.Dir(config), 0700); err != nil {
		t.Fatal(err)
	}
	data := []byte(`{"inbounds":[{"tag":"socks-in","listen":"127.0.0.1","port":31000,"protocol":"socks"}],"outbounds":[]}`)
	if err := os.WriteFile(config, data, 0600); err != nil {
		t.Fatal(err)
	}
	name := "xray"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	// Unix executables have no suffix, so keep the binary outside the managed
	// runtime directory whose basename must also remain xray.
	binary := filepath.Join(base, "bin", name)
	if err := os.MkdirAll(filepath.Dir(binary), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binary, []byte("synthetic executable"), 0755); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(binary)
	if err != nil {
		t.Fatal(err)
	}
	p := &fakeProcess{identity: processIdentity{Executable: binary, Arguments: []string{binary, "-c", config}, StartToken: "start-1", ExecutableInfo: info}}
	state := &fakeStore{rows: []store.LegacyXrayRetirement{{UserID: 7, Port: 31000, ConfigPath: config, PID: 43210, Status: "running"}}}
	cfg := Config{Store: state, WorkDir: root, XrayBin: binary, openProcess: func(int) (processHandle, error) { return p, nil }}
	return cfg, state, p, config
}

func TestRetireVerifiedProcessAndFilesIdempotently(t *testing.T) {
	cfg, state, p, path := retirementFixture(t)
	if err := Run(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if !p.killed || !p.waited || len(state.deleted) != 1 {
		t.Fatal("verified process did not retire")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("config retained: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty user runtime directory retained: %v", err)
	}
	if err := Run(context.Background(), cfg); err != nil {
		t.Fatalf("repeat: %v", err)
	}
}

func TestRetireNeverKillsUnverifiedIdentity(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(Config, *fakeStore, *fakeProcess, string) Config
	}{
		{"reused PID", func(c Config, _ *fakeStore, p *fakeProcess, _ string) Config {
			p.beforeTerminate = func(p *fakeProcess) { p.identity.StartToken = "start-2" }
			return c
		}},
		{"different executable", func(c Config, _ *fakeStore, p *fakeProcess, _ string) Config {
			p.identity.Executable = filepath.Join(t.TempDir(), "other.exe")
			return c
		}},
		{"relative command config", func(c Config, _ *fakeStore, p *fakeProcess, _ string) Config {
			p.identity.Arguments[2] = "xray_config.json"
			return c
		}},
		{"different command config", func(c Config, _ *fakeStore, p *fakeProcess, _ string) Config {
			p.identity.Arguments[2] = filepath.Join(t.TempDir(), "xray_config.json")
			return c
		}},
		{"extra command arguments", func(c Config, _ *fakeStore, p *fakeProcess, _ string) Config {
			p.identity.Arguments = append(p.identity.Arguments, "--other")
			return c
		}},
		{"stored path outside managed directory", func(c Config, s *fakeStore, _ *fakeProcess, _ string) Config {
			s.rows[0].ConfigPath = filepath.Join(t.TempDir(), "xray_config.json")
			return c
		}},
		{"unknown file", func(c Config, _ *fakeStore, _ *fakeProcess, path string) Config {
			if err := os.WriteFile(filepath.Join(filepath.Dir(path), "unrelated.txt"), []byte("preserve"), 0600); err != nil {
				t.Fatal(err)
			}
			return c
		}},
		{"wrong listener", func(c Config, _ *fakeStore, _ *fakeProcess, path string) Config {
			if err := os.WriteFile(path, []byte(`{"inbounds":[]}`), 0600); err != nil {
				t.Fatal(err)
			}
			return c
		}},
		{"missing inspector", func(c Config, _ *fakeStore, _ *fakeProcess, _ string) Config {
			c.openProcess = func(int) (processHandle, error) { return nil, errors.New("identity inspection unavailable") }
			return c
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, state, p, path := retirementFixture(t)
			cfg = tc.mutate(cfg, state, p, path)
			if err := Run(context.Background(), cfg); err == nil {
				t.Fatal("uncertain retirement accepted")
			}
			if p.killed || len(state.deleted) != 0 {
				t.Fatal("unverified process killed or evidence removed")
			}
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("unverified files changed: %v", err)
			}
		})
	}
}

func TestRetireAbsentProcessCleansOnlyManagedFiles(t *testing.T) {
	cfg, state, p, path := retirementFixture(t)
	cfg.openProcess = func(int) (processHandle, error) { return nil, os.ErrNotExist }
	if err := Run(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if p.killed || len(state.deleted) != 1 {
		t.Fatal("missing process was signaled or retirement not acknowledged")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestRetireRejectsSymbolicLink(t *testing.T) {
	cfg, state, p, path := retirementFixture(t)
	outside := filepath.Join(t.TempDir(), "external.json")
	if err := os.WriteFile(outside, []byte("external data"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, path); err != nil {
		t.Skipf("symbolic links unavailable: %v", err)
	}
	if err := Run(context.Background(), cfg); err == nil {
		t.Fatal("symlink config accepted")
	}
	if p.killed || len(state.deleted) != 0 {
		t.Fatal("unsafe symbolic link retirement proceeded")
	}
	data, err := os.ReadFile(outside)
	if err != nil || string(data) != "external data" {
		t.Fatal("external file changed")
	}
}

func TestRetireRejectsDirectorySymbolicLinks(t *testing.T) {
	for _, level := range []string{"root", "user"} {
		t.Run(level, func(t *testing.T) {
			cfg, state, p, path := retirementFixture(t)
			target := cfg.WorkDir
			if level == "user" {
				target = filepath.Dir(path)
			}
			outside := filepath.Join(t.TempDir(), "outside")
			if err := os.Rename(target, outside); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, target); err != nil {
				t.Skipf("directory symbolic links unavailable: %v", err)
			}
			if err := Run(context.Background(), cfg); err == nil {
				t.Fatal("symbolic link directory accepted")
			}
			if p.killed || len(state.deleted) != 0 {
				t.Fatal("symbolic link directory was retired")
			}
			if _, err := os.Stat(path); err != nil {
				t.Fatal("outside config was removed", err)
			}
		})
	}
}

func TestNativeProcessIdentityReadsCurrentProcess(t *testing.T) {
	if runtime.GOOS != "windows" && runtime.GOOS != "linux" {
		t.Skip("platform does not expose safe process handles")
	}
	p, err := openProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	identity, err := p.Identity()
	if err != nil {
		t.Fatal(err)
	}
	if identity.StartToken == "" || identity.Executable == "" || len(identity.Arguments) == 0 {
		t.Fatalf("incomplete identity: %s", fmt.Sprint(identity))
	}
}

func TestNativeRetirementReleasesListener(t *testing.T) {
	if runtime.GOOS != "windows" && runtime.GOOS != "linux" {
		t.Skip("platform does not expose safe process handles")
	}
	cfg, state, _, path := retirementFixture(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	data := fmt.Sprintf(`{"inbounds":[{"tag":"socks-in","listen":"127.0.0.1","port":%d,"protocol":"socks"}]}`, port)
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(binary, "-c", path)
	command.Env = append(os.Environ(), "PROXYHUB_LEGACY_XRAY_TEST_HELPER=1")
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { command.Process.Kill(); command.Wait() })
	ready := make(chan error, 1)
	go func() {
		line, err := bufio.NewReader(stdout).ReadString('\n')
		if err == nil && line != "ready\n" {
			err = fmt.Errorf("unexpected helper readiness %q", line)
		}
		ready <- err
	}()
	select {
	case err := <-ready:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("helper did not bind listener")
	}
	cfg.XrayBin, cfg.openProcess = binary, nil
	state.rows[0].PID, state.rows[0].Port = command.Process.Pid, port
	if err := Run(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	rebound, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatalf("legacy listener was not released: %v", err)
	}
	rebound.Close()
	if len(state.deleted) != 1 {
		t.Fatal("verified native retirement was not acknowledged")
	}
}
