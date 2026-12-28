package service

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestUnitEscaping(t *testing.T) {
	unit, err := renderUnit("/opt/100% $HOME/proxyhub", "/home/a b%u/$HOME", []string{"--config", `/home/a b%u/${HOME}/"x"\c.yaml`})
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{
		`WorkingDirectory=/home/a b%%u/$HOME`,
		`ExecStart=":/opt/100%% $HOME/proxyhub" "--config" "/home/a b%%u/${HOME}/\"x\"\\c.yaml"`,
		`UMask=0077`,
		`NoNewPrivileges=yes`,
		`WantedBy=default.target`,
	} {
		if !strings.Contains(unit, "\n"+line+"\n") {
			t.Errorf("missing %q in:\n%s", line, unit)
		}
	}
	for _, bad := range []string{"/a\nExecStart=/b", "/a\r[Install]", "/a\x00b"} {
		for i := range 3 {
			v := []string{"/exe", "/work", "/config"}
			v[i] = bad
			if _, err := renderUnit(v[0], v[1], v[2:]); err == nil {
				t.Errorf("accepted %q in field %d", bad, i)
			}
		}
	}
}

type fakeCtl struct {
	calls []string
	err   error
}

func (f *fakeCtl) run(args ...string) error {
	f.calls = append(f.calls, strings.Join(args, " "))
	return f.err
}

func sandbox(t *testing.T) (manager, *fakeCtl, string) {
	t.Helper()
	root := t.TempDir()
	t.Chdir(root)
	for _, key := range []string{"HOME", "USERPROFILE", "AppData", "LOCALAPPDATA", "XDG_CONFIG_HOME", "XDG_DATA_HOME"} {
		t.Setenv(key, root)
	}
	dir, err := os.UserConfigDir()
	if err != nil || !strings.HasPrefix(dir, root) {
		t.Fatalf("unsafe test config directory: %q, %v", dir, err)
	}
	ctl := &fakeCtl{}
	return manager{goos: "linux", out: new(bytes.Buffer), systemctl: ctl.run}, ctl, filepath.Join(dir, "systemd", "user", "proxyhub.service")
}

func TestDryRunAndPlatform(t *testing.T) {
	m, ctl, path := sandbox(t)
	m.goos = "windows"
	data := "space %u ${HOME}"
	if err := m.run([]string{"install", "--dry-run", "--data-dir", data, "--port", "8123"}); err != nil {
		t.Fatal(err)
	}
	unit := m.out.(*bytes.Buffer).String()
	for _, want := range []string{"WorkingDirectory=", "ExecStart=", "--data-dir", "space %%u ${HOME}", "--port", "8123"} {
		if !strings.Contains(unit, want) {
			t.Errorf("missing %q in preview:\n%s", want, unit)
		}
	}
	for _, op := range []string{"install", "uninstall", "start", "stop", "restart", "status"} {
		if err := m.run([]string{op}); err == nil || !strings.Contains(err.Error(), "Linux") {
			t.Errorf("%s on non-Linux: %v", op, err)
		}
	}
	for _, name := range []string{filepath.Dir(path), data} {
		if _, err := os.Stat(name); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("unexpected path %q: %v", name, err)
		}
	}
	if len(ctl.calls) != 0 {
		t.Fatal(ctl.calls)
	}
}

func TestInvalidCommands(t *testing.T) {
	m, ctl, _ := sandbox(t)
	for _, args := range [][]string{
		nil, {"unknown"}, {"start", "extra"}, {"status", "--dry-run"}, {"install", "extra"},
		{"install", "--data-dir", "a", "--config", "b"}, {"install", "--port", "65536"},
		{"install", "--data-dir", "a\nExecStart=/b"},
	} {
		if err := m.run(args); err == nil {
			t.Errorf("accepted %q", args)
		}
	}
	if len(ctl.calls) != 0 {
		t.Fatal(ctl.calls)
	}
}

func TestLifecycle(t *testing.T) {
	m, ctl, path := sandbox(t)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("old config.yaml", []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, port := range []string{"8181", "8282"} {
		if err := m.run([]string{"install", "--config", "old config.yaml", "--port", port}); err != nil {
			t.Fatal(err)
		}
		unit, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		escape := strings.NewReplacer(`\`, `\\`, `%`, `%%`)
		for _, want := range []string{
			"WorkingDirectory=" + strings.ReplaceAll(cwd, "%", "%%") + "\n",
			`ExecStart=":` + escape.Replace(exe) + `"`,
			escape.Replace(filepath.Join(cwd, "old config.yaml")), port,
		} {
			if !strings.Contains(string(unit), want) {
				t.Fatalf("missing %q in installed unit:\n%s", want, unit)
			}
		}
	}
	for _, op := range []string{"start", "stop", "restart", "status", "uninstall"} {
		if err := m.run([]string{op}); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{
		"--user daemon-reload", "--user enable proxyhub.service",
		"--user daemon-reload", "--user enable proxyhub.service",
		"--user start proxyhub.service", "--user stop proxyhub.service", "--user restart proxyhub.service",
		"--user --no-pager status proxyhub.service", "--user disable --now proxyhub.service", "--user daemon-reload",
	}
	if !slices.Equal(ctl.calls, want) {
		t.Fatalf("systemctl calls: %q, want %q", ctl.calls, want)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unit still exists: %v", err)
	}
	if data, err := os.ReadFile("old config.yaml"); err != nil || string(data) != "keep" {
		t.Fatalf("configuration changed: %q, %v", data, err)
	}
}

func TestUninstallRechecksOwnership(t *testing.T) {
	m, _, path := sandbox(t)
	if err := m.run([]string{"install"}); err != nil {
		t.Fatal(err)
	}
	m.systemctl = func(...string) error {
		return os.WriteFile(path, []byte("replacement"), 0600)
	}
	if err := m.run([]string{"uninstall"}); err == nil {
		t.Fatal("uninstalled a replacement unit")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "replacement" {
		t.Fatalf("replacement unit changed: %q, %v", data, err)
	}
}

func TestRefuseUnmanaged(t *testing.T) {
	m, ctl, path := sandbox(t)
	if err := m.run([]string{"start"}); err == nil {
		t.Fatal("controlled missing unit")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	const old = "[Service]\nExecStart=/opt/other\n"
	if err := os.WriteFile(path, []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"install", "uninstall", "start", "stop", "restart", "status"} {
		if err := m.run([]string{op}); err == nil {
			t.Errorf("accepted %q for unmanaged unit", op)
		}
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != old || len(ctl.calls) != 0 {
		t.Fatalf("unmanaged unit modified: %q, %v, %v", data, err, ctl.calls)
	}
}

func TestCtlFailurePreservesUnit(t *testing.T) {
	m, ctl, path := sandbox(t)
	ctl.err = errors.New("no user bus")
	for _, op := range []string{"install", "uninstall"} {
		if err := m.run([]string{op}); !errors.Is(err, ctl.err) {
			t.Fatalf("%s: %v", op, err)
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
	}
	if len(ctl.calls) != 2 {
		t.Fatal(ctl.calls)
	}
}
