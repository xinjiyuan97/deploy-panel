package store

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOpenProtectsDatabaseFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "panel.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("database mode = %o, want 600", got)
	}
}
