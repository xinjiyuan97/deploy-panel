package nginxcfg

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xinjiyuan97/deployment/internal/config"
	"github.com/xinjiyuan97/deployment/internal/store"
)

// newTestManager wires a Manager against a temp directory, with `nginx -t` and
// `nginx -s reload` replaced by /usr/bin/true so the write path can be tested
// on a machine with no nginx installed.
func newTestManager(t *testing.T) (*Manager, string) {
	t.Helper()

	dir := t.TempDir()
	confDir := filepath.Join(dir, "conf.d")
	if err := os.MkdirAll(confDir, 0o755); err != nil {
		t.Fatal(err)
	}

	db, err := store.Open(filepath.Join(dir, "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	return New(config.NginxConfig{
		Bin:         "/usr/bin/true",
		ManagedDirs: []string{confDir},
		CanaryDir:   confDir,
		TestCmd:     []string{"/usr/bin/true"},
		ReloadCmd:   []string{"/usr/bin/true"},
	}, db), confDir
}

func TestResolveRejectsPathsOutsideManagedDirs(t *testing.T) {
	m, confDir := newTestManager(t)

	bad := []string{
		"/etc/shadow",
		filepath.Join(confDir, "..", "..", "etc", "passwd"),
		"relative.conf",
		"",
	}
	for _, path := range bad {
		if _, err := m.Resolve(path); !errors.Is(err, ErrOutsideManagedDirs) && err == nil {
			t.Errorf("Resolve(%q) 应被拒绝，实际通过了", path)
		}
	}

	if _, err := m.Resolve(filepath.Join(confDir, "site.conf")); err != nil {
		t.Errorf("受管目录内的路径应被接受: %v", err)
	}
}

// A file that does not exist yet must still resolve — creating a new config is
// a normal operation.
func TestResolveAllowsNewFiles(t *testing.T) {
	m, confDir := newTestManager(t)
	if _, err := m.Resolve(filepath.Join(confDir, "brand-new.conf")); err != nil {
		t.Fatalf("新文件应可解析: %v", err)
	}
}

// WriteFile holds writeMu and reloads inside that lock. A reload path that takes
// the same mutex deadlocks every save-with-reload — which is exactly what
// happened once, so it gets a test with a deadline.
func TestWriteFileWithReloadDoesNotDeadlock(t *testing.T) {
	m, confDir := newTestManager(t)
	path := filepath.Join(confDir, "site.conf")

	done := make(chan error, 1)
	go func() {
		_, err := m.WriteFile(context.Background(), path, "server { listen 80; }\n", "tester", "", true)
		done <- err
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("写入失败: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("WriteFile(reload=true) 超时——很可能是 writeMu 死锁")
	}

	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "listen 80") {
		t.Fatalf("文件内容不正确: %q %v", data, err)
	}
}

// A failed `nginx -t` must leave the previous content on disk. Anything else
// means one bad edit takes the site down.
func TestWriteFileRollsBackOnFailedTest(t *testing.T) {
	m, confDir := newTestManager(t)
	path := filepath.Join(confDir, "site.conf")

	if _, err := m.WriteFile(context.Background(), path, "# good\n", "tester", "", false); err != nil {
		t.Fatal(err)
	}

	// /usr/bin/false stands in for a failing `nginx -t`.
	m.cfg.TestCmd = []string{"/usr/bin/false"}

	res, err := m.WriteFile(context.Background(), path, "# broken\n", "tester", "", false)
	if err == nil {
		t.Fatal("校验失败时 WriteFile 应返回错误")
	}
	if res == nil || !res.RolledBack {
		t.Fatal("结果应标记已回滚")
	}

	data, _ := os.ReadFile(path)
	if string(data) != "# good\n" {
		t.Fatalf("应回滚到原内容，实际为 %q", data)
	}
}

// A file that did not exist before a failed write must not be left behind as an
// empty or broken config, because conf.d/*.conf globs would pick it up.
func TestWriteFileRemovesNewFileOnFailedTest(t *testing.T) {
	m, confDir := newTestManager(t)
	m.cfg.TestCmd = []string{"/usr/bin/false"}
	path := filepath.Join(confDir, "new.conf")

	if _, err := m.WriteFile(context.Background(), path, "# broken\n", "tester", "", false); err == nil {
		t.Fatal("应返回错误")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("校验失败的新文件应被删除")
	}
}

func TestWriteFileStoresBackupAndRestores(t *testing.T) {
	m, confDir := newTestManager(t)
	ctx := context.Background()
	path := filepath.Join(confDir, "site.conf")

	if _, err := m.WriteFile(ctx, path, "# v1\n", "tester", "", false); err != nil {
		t.Fatal(err)
	}
	res, err := m.WriteFile(ctx, path, "# v2\n", "tester", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if res.BackupID == 0 {
		t.Fatal("覆盖已有文件时应产生备份")
	}

	if _, err := m.Restore(ctx, res.BackupID, "tester", false); err != nil {
		t.Fatalf("回滚失败: %v", err)
	}
	data, _ := os.ReadFile(path)
	if string(data) != "# v1\n" {
		t.Fatalf("回滚后内容应为 v1，实际 %q", data)
	}
}

func TestListSkipsMissingDirs(t *testing.T) {
	m, confDir := newTestManager(t)
	m.cfg.ManagedDirs = append(m.cfg.ManagedDirs, "/definitely/not/here")

	if err := os.WriteFile(filepath.Join(confDir, "a.conf"), []byte("# a\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	files, err := m.List()
	if err != nil {
		t.Fatalf("不存在的目录不应导致 List 失败: %v", err)
	}
	if len(files) != 1 || files[0].Name != "a.conf" {
		t.Fatalf("期望列出 1 个文件，实际 %+v", files)
	}
}
