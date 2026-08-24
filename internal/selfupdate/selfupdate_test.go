package selfupdate

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestLocalHealthURL(t *testing.T) {
	tests := []struct {
		listen string
		want   string
	}{
		{listen: "127.0.0.1:8088", want: "http://127.0.0.1:8088/api/health"},
		{listen: "0.0.0.0:9000", want: "http://127.0.0.1:9000/api/health"},
		{listen: "[::]:8080", want: "http://127.0.0.1:8080/api/health"},
	}
	for _, test := range tests {
		got, err := localHealthURL(test.listen)
		if err != nil {
			t.Fatalf("localHealthURL(%q): %v", test.listen, err)
		}
		if got != test.want {
			t.Errorf("localHealthURL(%q) = %q, want %q", test.listen, got, test.want)
		}
	}
}

func TestValidateSystemdServiceRequiresLoadedUnitAndProcessKillMode(t *testing.T) {
	dir := t.TempDir()
	valid := filepath.Join(dir, "systemctl-valid")
	if err := os.WriteFile(valid, []byte("#!/bin/sh\nprintf 'LoadState=loaded\\nKillMode=process\\n'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := validateSystemdService(context.Background(), valid, "panel"); err != nil {
		t.Fatalf("合法的 panel.service 状态应通过: %v", err)
	}

	unsafe := filepath.Join(dir, "systemctl-unsafe")
	if err := os.WriteFile(unsafe, []byte("#!/bin/sh\nprintf 'LoadState=loaded\\nKillMode=control-group\\n'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := validateSystemdService(context.Background(), unsafe, "panel"); err == nil {
		t.Fatal("KillMode=control-group 会杀死更新助手，必须拒绝")
	}
}

func TestAcquireUpdateLockRejectsConcurrentAndRecoversStaleLock(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "update.lock")
	if err := acquireUpdateLock(lockPath); err != nil {
		t.Fatal(err)
	}
	if err := acquireUpdateLock(lockPath); err == nil {
		t.Fatal("并发更新应被锁拒绝")
	}
	stale := time.Now().Add(-20 * time.Minute)
	if err := os.Chtimes(lockPath, stale, stale); err != nil {
		t.Fatal(err)
	}
	if err := acquireUpdateLock(lockPath); err != nil {
		t.Fatalf("过期锁应可自动恢复: %v", err)
	}
}

func TestSameBinaryPlatformRejectsNonExecutable(t *testing.T) {
	current, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	invalid := filepath.Join(t.TempDir(), "not-a-binary")
	if err := os.WriteFile(invalid, []byte("not a panel executable"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := sameBinaryPlatform(current, invalid); err == nil {
		t.Fatalf("%s/%s 应拒绝非可执行格式文件", runtime.GOOS, runtime.GOARCH)
	}
}

func TestCopyFileReplacesDestinationAtomically(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	destination := filepath.Join(dir, "destination")
	if err := os.WriteFile(source, []byte("new panel"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(destination, []byte("old panel"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := copyFile(source, destination); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(destination)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "new panel" {
		t.Fatalf("目标内容为 %q", data)
	}
	info, err := os.Stat(destination)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("目标权限为 %o", info.Mode().Perm())
	}
}
