package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/taliove/proxyhub/internal/store"
)

func TestPortableInitAndBackup(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "personal data")
	if err := runBackup([]string{"--data-dir", dir}, io.Discard); err == nil {
		t.Fatal("backup created a missing instance")
	}
	if err := runInit([]string{
		"--data-dir", dir, "--domain", "proxy.example.com", "--username", "portable",
		"--site-path", testSitePath, "--password-stdin",
	}, strings.NewReader("local fixture only\n"), io.Discard); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := runBackup([]string{"--data-dir", dir}, &out); err != nil {
		t.Fatal(err)
	}
	path := strings.TrimSpace(out.String())
	if filepath.Dir(path) != filepath.Join(dir, "backup") {
		t.Fatalf("unexpected snapshot path %s", path)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	copyDB, err := store.OpenForTesting(path)
	if err != nil {
		t.Fatal(err)
	}
	defer copyDB.Close()
	if ok, err := copyDB.IsSystemInitialized(); err != nil || !ok {
		t.Fatalf("restored database is not initialized: %v", err)
	}
}
