package backup

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func liveDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0;
		CREATE TABLE sample (n INTEGER); INSERT INTO sample VALUES (42)`); err != nil {
		t.Fatal(err)
	}
	return db
}

func privateDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestCreateLiveWAL(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "it's a %23 #database.db")
	dir := filepath.Join(root, "it's a #backup", "snapshots")
	db := liveDB(t, src)
	if _, err := db.Exec(`BEGIN IMMEDIATE; INSERT INTO sample VALUES (99)`); err != nil {
		t.Fatal(err)
	}
	first, err := Create(t.Context(), src, dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`COMMIT`); err != nil {
		t.Fatal(err)
	}
	second, err := Create(t.Context(), src, dir)
	if err != nil || second == first {
		t.Fatalf("second snapshot: %q, %v", second, err)
	}
	for path, want := range map[string]int{first: 42, second: 141} {
		if filepath.Dir(path) != dir || !strings.HasPrefix(filepath.Base(path), "proxyhub-manual-") {
			t.Fatalf("unexpected manual path %q", path)
		}
		copyDB, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		var sum int
		err = copyDB.QueryRow(`SELECT sum(n) FROM sample`).Scan(&sum)
		copyDB.Close()
		if err != nil || sum != want {
			t.Fatalf("snapshot sum = %d, %v; want %d", sum, err, want)
		}
	}
	if runtime.GOOS != "windows" {
		for path, mode := range map[string]os.FileMode{dir: 0o700, first: 0o600, second: 0o600} {
			info, err := os.Stat(path)
			if err != nil || info.Mode().Perm() != mode {
				t.Fatalf("want %s mode %o, got %v, %v", path, mode, info, err)
			}
		}
	}
}

func TestFailureLeavesNoSnapshot(t *testing.T) {
	dir := privateDir(t)
	src := filepath.Join(t.TempDir(), "private-source.db")
	old := filepath.Join(dir, "proxyhub-auto-2000-01-01.db")
	if err := os.WriteFile(old, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if path, err := Daily(t.Context(), src, dir, 1); err == nil || path != "" || strings.Contains(err.Error(), src) {
		t.Fatalf("missing database: %q, %v", path, err)
	}
	if _, err := os.Stat(src); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("source created: %v", err)
	}
	if err := os.WriteFile(src, []byte("not a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if path, err := Daily(t.Context(), src, dir, 1); err == nil || path != "" {
		t.Fatalf("invalid source: %q, %v", path, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Create(ctx, src, dir); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(old) {
		t.Fatalf("unexpected backup contents: %v, %v", entries, err)
	}
}

func TestDailyRetention(t *testing.T) {
	dir := privateDir(t)
	src := filepath.Join(dir, "proxyhub-auto-1999-01-01.db")
	liveDB(t, src)
	manual, err := Create(t.Context(), src, dir)
	if err != nil {
		t.Fatal(err)
	}
	old := "proxyhub-auto-2000-01-01.db"
	keep := []string{"proxyhub-auto-2000-01-02.db", "proxyhub-auto-2000-02-31.db", "proxyhub-auto-2000-01-01.db.bak", "other.db"}
	for _, name := range append(keep, old) {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []int{0, 366} {
		if _, err := Daily(t.Context(), src, dir, n); err == nil {
			t.Fatalf("accepted keep %d", n)
		}
	}
	path, err := Daily(t.Context(), src, dir, 2)
	if err != nil || filepath.Base(path) != time.Now().UTC().Format("proxyhub-auto-2006-01-02.db") {
		t.Fatalf("daily: %q, %v", path, err)
	}
	if got, err := Daily(t.Context(), src, dir, 1); err != nil || got != "" {
		t.Fatalf("repeat: %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(dir, old)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old snapshot not pruned: %v", err)
	}
	for _, name := range append(keep, filepath.Base(src), filepath.Base(manual), filepath.Base(path)) {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDailyConcurrent(t *testing.T) {
	src := filepath.Join(t.TempDir(), "source.db")
	liveDB(t, src)
	dir := filepath.Join(t.TempDir(), "backups")
	results := make(chan string, 6)
	for range cap(results) {
		go func() {
			path, err := Daily(t.Context(), src, dir, 365)
			if err != nil {
				t.Error(err)
			}
			results <- path
		}()
	}
	winners := 0
	for range cap(results) {
		if <-results != "" {
			winners++
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil || winners != 1 || len(entries) != 1 {
		t.Fatalf("winners: %d, files: %v, error: %v", winners, entries, err)
	}
}

func TestNoUnsafeTargets(t *testing.T) {
	src := filepath.Join(t.TempDir(), "source.db")
	liveDB(t, src)
	dir := privateDir(t)
	if runtime.GOOS != "windows" {
		shared := t.TempDir()
		if err := os.Chmod(shared, 0o777); err != nil {
			t.Fatal(err)
		}
		if _, err := Create(t.Context(), src, shared); err == nil {
			t.Fatal("wrote to a directory writable by others")
		}
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("Windows symlink creation unavailable: %v", err)
		}
		t.Fatal(err)
	}
	if _, err := Create(t.Context(), src, link); err == nil {
		t.Fatal("followed backup directory link")
	}
	target := filepath.Join(t.TempDir(), "absent")
	today := filepath.Join(dir, time.Now().UTC().Format("proxyhub-auto-2006-01-02.db"))
	if err := os.Symlink(target, today); err != nil {
		t.Fatal(err)
	}
	if _, err := Daily(t.Context(), src, dir, 1); err == nil {
		t.Fatal("accepted destination link")
	}
	if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("wrote through symlink: %v", err)
	}
}
