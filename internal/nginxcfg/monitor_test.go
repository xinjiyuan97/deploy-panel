package nginxcfg

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTailFileReturnsOnlyRequestedLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "access.log")
	if err := os.WriteFile(path, []byte("one\ntwo\nthree\nfour\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := tailFile(path, 2)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(got) != "three\nfour" {
		t.Fatalf("unexpected tail: %q", got)
	}
}
