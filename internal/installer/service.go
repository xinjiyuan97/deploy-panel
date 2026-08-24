// Package installer provides a small, fixed package catalog and asynchronous
// install jobs. It never accepts a command or package name from the browser.
package installer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/xinjiyuan97/deployment/internal/store"
)

const maxOutputBytes = 256 << 10

type Package struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Command     string `json:"command"`
	Installed   bool   `json:"installed"`
	Available   bool   `json:"available"`
	Confirm     string `json:"confirm"`
}

type definition struct {
	id          string
	name        string
	description string
	binaries    []string
	packages    map[string]string
}

var definitions = []definition{
	{id: "nginx", name: "Nginx", description: "高性能 Web 与反向代理服务器", binaries: []string{"nginx"}, packages: map[string]string{"apt": "nginx", "dnf": "nginx", "yum": "nginx", "apk": "nginx"}},
	{id: "docker", name: "Docker", description: "容器运行时与命令行工具", binaries: []string{"docker"}, packages: map[string]string{"apt": "docker.io", "dnf": "docker", "yum": "docker", "apk": "docker"}},
	{id: "mysql", name: "MySQL", description: "MySQL 兼容关系型数据库服务", binaries: []string{"mysqld", "mysql"}, packages: map[string]string{"apt": "default-mysql-server", "dnf": "mysql-server", "yum": "mysql-server", "apk": "mariadb mariadb-client"}},
	{id: "postgres", name: "PostgreSQL", description: "可靠的开源关系型数据库", binaries: []string{"postgres", "psql"}, packages: map[string]string{"apt": "postgresql", "dnf": "postgresql-server", "yum": "postgresql-server", "apk": "postgresql"}},
	{id: "redis", name: "Redis", description: "内存键值数据库与缓存服务", binaries: []string{"redis-server"}, packages: map[string]string{"apt": "redis-server", "dnf": "redis", "yum": "redis", "apk": "redis"}},
}

type Service struct {
	ctx     context.Context
	store   *store.Store
	manager string

	mu     sync.Mutex
	active map[string]int64
	wg     sync.WaitGroup
}

func New(ctx context.Context, db *store.Store) *Service {
	s := &Service{ctx: ctx, store: db, manager: detectManager(), active: map[string]int64{}}
	_ = db.RecoverInstallJobs(context.Background())
	return s
}

func detectManager() string {
	if runtime.GOOS != "linux" {
		return ""
	}
	for _, name := range []string{"apt-get", "dnf", "yum", "apk"} {
		if _, err := exec.LookPath(name); err == nil {
			return strings.TrimSuffix(name, "-get")
		}
	}
	return ""
}

func (s *Service) Manager() string { return s.manager }

func (s *Service) Catalog() []Package {
	out := make([]Package, 0, len(definitions))
	for _, item := range definitions {
		command, ok := s.command(item)
		out = append(out, Package{
			ID: item.id, Name: item.name, Description: item.description,
			Command: command, Installed: anyBinary(item.binaries),
			Available: ok && os.Geteuid() == 0, Confirm: "INSTALL " + item.id,
		})
	}
	return out
}

func anyBinary(names []string) bool {
	for _, name := range names {
		if _, err := exec.LookPath(name); err == nil {
			return true
		}
	}
	return false
}

func (s *Service) command(item definition) (string, bool) {
	packages, ok := item.packages[s.manager]
	if !ok || packages == "" {
		return "", false
	}
	switch s.manager {
	case "apt":
		return "apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y " + packages, true
	case "dnf":
		return "dnf install -y " + packages, true
	case "yum":
		return "yum install -y " + packages, true
	case "apk":
		return "apk add --no-cache " + packages, true
	default:
		return "", false
	}
}

func (s *Service) Start(ctx context.Context, packageID, confirmation, actor string) (*store.InstallJob, error) {
	var selected *definition
	for i := range definitions {
		if definitions[i].id == packageID {
			selected = &definitions[i]
			break
		}
	}
	if selected == nil {
		return nil, errors.New("未知的安装项")
	}
	if confirmation != "INSTALL "+selected.id {
		return nil, errors.New("确认文字不匹配，请先核对命令预览")
	}
	command, ok := s.command(*selected)
	if !ok {
		return nil, errors.New("当前系统没有受支持的软件包管理器")
	}
	if os.Geteuid() != 0 {
		return nil, errors.New("快捷安装需要 Panel 以 root 身份运行")
	}

	s.mu.Lock()
	if id, exists := s.active[packageID]; exists {
		s.mu.Unlock()
		return nil, fmt.Errorf("该软件正在安装中（任务 #%d）", id)
	}
	job, err := s.store.CreateInstallJob(ctx, selected.id, selected.name, command, actor)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	s.active[packageID] = job.ID
	s.mu.Unlock()

	s.wg.Add(1)
	go s.run(job.ID, selected.id, selected.name, command, actor)
	return job, nil
}

func (s *Service) run(jobID int64, packageID, packageName, command, actor string) {
	defer s.wg.Done()
	defer func() {
		s.mu.Lock()
		delete(s.active, packageID)
		s.mu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(s.ctx, 30*time.Minute)
	defer cancel()
	_ = s.store.StartInstallJob(context.Background(), jobID)

	cmd := exec.CommandContext(ctx, "/bin/sh", "-lc", command)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		// Package managers spawn helpers. Killing the process group avoids leaving
		// dpkg/rpm running after the panel shuts down or the 30 minute limit fires.
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	var output limitedBuffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	err := cmd.Run()
	exitCode := 0
	status := "success"
	if err != nil {
		status = "failed"
		exitCode = -1
		if exitErr := new(exec.ExitError); errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		}
		if ctx.Err() != nil {
			_, _ = output.WriteString("\n安装任务超时或 Panel 正在停止。\n")
		}
	}
	_ = s.store.FinishInstallJob(context.Background(), jobID, status, output.String(), exitCode)
	s.store.Audit(context.Background(), store.AuditEntry{
		Actor: actor, Action: "system.install.finish", Target: packageID,
		Detail: fmt.Sprintf("任务 #%d，%s，退出码 %d", jobID, packageName, exitCode), OK: status == "success",
	})
}

// Shutdown waits for CommandContext to kill any active process groups and for
// their final state to reach SQLite before the database is closed.
func (s *Service) Shutdown() {
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
	}
}

type limitedBuffer struct {
	buf       bytes.Buffer
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	original := len(p)
	remaining := maxOutputBytes - b.buf.Len()
	if remaining > 0 {
		if len(p) > remaining {
			p = p[:remaining]
			b.truncated = true
		}
		_, _ = b.buf.Write(p)
	} else {
		b.truncated = true
	}
	return original, nil
}

func (b *limitedBuffer) WriteString(s string) (int, error) { return b.Write([]byte(s)) }

func (b *limitedBuffer) String() string {
	if b.truncated {
		return b.buf.String() + "\n… 输出超过 256 KiB，后续内容已截断。"
	}
	return b.buf.String()
}
