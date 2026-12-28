package instance

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLockDatabase(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "data", "data.db")
	unlock, err := Lock(path)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	alias := filepath.Join(dir, "alias.db")
	if err := os.Link(path, alias); err != nil {
		t.Fatal(err)
	}
	for _, duplicate := range []string{alias, path} {
		if release, err := Lock(duplicate); err == nil {
			release()
			t.Fatal("second lock succeeded")
		}
	}
	other, err := Lock(filepath.Join(dir, "other.db"))
	if err != nil {
		t.Fatal(err)
	}
	other()
	unlock()
	again, err := Lock(path)
	if err != nil {
		t.Fatal(err)
	}
	again()
}
