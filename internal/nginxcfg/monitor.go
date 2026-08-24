package nginxcfg

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/xinjiyuan97/deployment/internal/config"
)

type Monitor struct {
	manager       *Manager
	systemctlBin  string
	journalctlBin string
}

func NewMonitor(cfg config.Config, manager *Manager) *Monitor {
	return &Monitor{manager: manager, systemctlBin: cfg.Deploy.SystemctlBin, journalctlBin: cfg.Deploy.JournalctlBin}
}

type Status struct {
	Available   bool      `json:"available"`
	Version     string    `json:"version"`
	ConfigOK    bool      `json:"config_ok"`
	ConfigTest  string    `json:"config_test"`
	Loaded      bool      `json:"loaded"`
	ActiveState string    `json:"active_state"`
	SubState    string    `json:"sub_state"`
	MainPID     int       `json:"main_pid"`
	Restarts    int       `json:"restarts"`
	MemoryBytes int64     `json:"memory_bytes"`
	Since       string    `json:"since"`
	Error       string    `json:"error,omitempty"`
	CheckedAt   time.Time `json:"checked_at"`
}

func (m *Monitor) Status(ctx context.Context) Status {
	status := Status{CheckedAt: time.Now().UTC()}
	version, versionErr := m.manager.Version(ctx)
	status.Version = version
	status.Available = versionErr == nil
	test, testErr := m.manager.Test(ctx)
	status.ConfigTest = test
	status.ConfigOK = testErr == nil

	if runtime.GOOS != "linux" || m.systemctlBin == "" {
		status.Error = "systemd 状态仅在 Linux 上可用"
		return status
	}
	out, err := runCommand(ctx, 8*time.Second, []string{
		m.systemctlBin, "show", "nginx.service", "--no-pager",
		"--property=LoadState,ActiveState,SubState,MainPID,NRestarts,MemoryCurrent,ActiveEnterTimestamp",
	})
	if err != nil {
		status.Error = err.Error()
		return status
	}
	values := map[string]string{}
	for line := range strings.SplitSeq(out, "\n") {
		key, value, ok := strings.Cut(line, "=")
		if ok {
			values[key] = value
		}
	}
	status.Loaded = values["LoadState"] == "loaded"
	status.ActiveState = values["ActiveState"]
	status.SubState = values["SubState"]
	status.MainPID, _ = strconv.Atoi(values["MainPID"])
	status.Restarts, _ = strconv.Atoi(values["NRestarts"])
	status.MemoryBytes, _ = strconv.ParseInt(values["MemoryCurrent"], 10, 64)
	status.Since = values["ActiveEnterTimestamp"]
	return status
}

type LogResult struct {
	Kind      string    `json:"kind"`
	Source    string    `json:"source"`
	Content   string    `json:"content"`
	Lines     int       `json:"lines"`
	FetchedAt time.Time `json:"fetched_at"`
}

func (m *Monitor) Logs(ctx context.Context, kind string, lines int) (LogResult, error) {
	if lines < 1 {
		lines = 200
	}
	if lines > 1000 {
		lines = 1000
	}
	result := LogResult{Kind: kind, Lines: lines, FetchedAt: time.Now().UTC()}
	switch kind {
	case "access", "error":
		path := filepath.Join("/var/log/nginx", kind+".log")
		content, err := tailFile(path, lines)
		if err != nil {
			return result, fmt.Errorf("读取 %s: %w", path, err)
		}
		result.Source = path
		result.Content = content
		return result, nil
	case "journal":
		if runtime.GOOS != "linux" || m.journalctlBin == "" {
			return result, errors.New("journal 日志仅在 Linux 上可用")
		}
		if _, err := exec.LookPath(m.journalctlBin); err != nil {
			return result, errors.New("找不到 journalctl")
		}
		out, err := runCommand(ctx, 10*time.Second, []string{
			m.journalctlBin, "-u", "nginx.service", "-n", strconv.Itoa(lines), "--no-pager", "--output=short-iso",
		})
		if err != nil {
			return result, err
		}
		result.Source = "journalctl -u nginx.service"
		result.Content = truncateLog(out)
		return result, nil
	default:
		return result, errors.New("日志类型必须是 access、error 或 journal")
	}
}

func tailFile(path string, lines int) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil {
		return "", err
	}
	const maxRead = int64(1 << 20)
	start := stat.Size() - maxRead
	if start < 0 {
		start = 0
	}
	buf := make([]byte, stat.Size()-start)
	if _, err := file.ReadAt(buf, start); err != nil && !errors.Is(err, io.EOF) {
		// ReadAt returns io.EOF only when fewer bytes than requested were read;
		// the size came from the same open file, so any other failure is useful.
		return "", err
	}
	text := string(buf)
	if start > 0 {
		if cut := strings.IndexByte(text, '\n'); cut >= 0 {
			text = text[cut+1:]
		}
	}
	parts := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(parts) > lines {
		parts = parts[len(parts)-lines:]
	}
	return truncateLog(strings.Join(parts, "\n")), nil
}

func truncateLog(text string) string {
	const max = 512 << 10
	if len(text) <= max {
		return text
	}
	return "… 前面的日志已截断\n" + text[len(text)-max:]
}
