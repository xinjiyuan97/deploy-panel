package deploy

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/xinjiyuan97/deployment/internal/config"
	"github.com/xinjiyuan97/deployment/internal/store"
)

// systemd is a thin wrapper over systemctl/journalctl.
//
// Generated units are named panel-<app>-<slot>.service and live in a directory
// the panel owns. ExecStart points at a per-slot `current` symlink rather than
// at a versioned path, so deploying a new release is a symlink swap plus a
// restart — and rolling back is the same swap in reverse, with no unit rewrite.
type systemd struct {
	cfg config.DeployConfig
}

func (s systemd) unitName(app, slot string) string {
	return fmt.Sprintf("panel-%s-%s.service", sanitize(app), slot)
}

func (s systemd) unitPath(app, slot string) string {
	return filepath.Join(s.cfg.SystemdDir, s.unitName(app, slot))
}

type UnitStatus struct {
	Unit        string     `json:"unit"`
	Slot        string     `json:"slot"`
	Port        int        `json:"port"`
	Loaded      bool       `json:"loaded"`
	ActiveState string     `json:"active_state"` // active | inactive | failed | activating…
	SubState    string     `json:"sub_state"`    // running | dead | exited…
	MainPID     int        `json:"main_pid"`
	NRestarts   int        `json:"n_restarts"`
	Since       *time.Time `json:"since"`
	Memory      int64      `json:"memory_bytes"`
	Error       string     `json:"error,omitempty"`
}

// Status queries one unit. A missing systemctl or a unit that was never
// installed is reported in the struct rather than as an error: the apps page
// should still render when half the services have never been deployed.
func (s systemd) Status(ctx context.Context, app, slot string, port int) UnitStatus {
	st := UnitStatus{Unit: s.unitName(app, slot), Slot: slot, Port: port}

	out, err := run(ctx, 10*time.Second, s.cfg.SystemctlBin,
		"show", st.Unit,
		"-p", "LoadState", "-p", "ActiveState", "-p", "SubState",
		"-p", "MainPID", "-p", "NRestarts", "-p", "ExecMainStartTimestamp",
		"-p", "MemoryCurrent")
	if err != nil {
		st.Error = strings.TrimSpace(out)
		if st.Error == "" {
			st.Error = err.Error()
		}
		return st
	}

	scanner := bufio.NewScanner(strings.NewReader(out))
	for scanner.Scan() {
		key, value, ok := strings.Cut(scanner.Text(), "=")
		if !ok {
			continue
		}
		switch key {
		case "LoadState":
			st.Loaded = value == "loaded"
		case "ActiveState":
			st.ActiveState = value
		case "SubState":
			st.SubState = value
		case "MainPID":
			st.MainPID, _ = strconv.Atoi(value)
		case "NRestarts":
			st.NRestarts, _ = strconv.Atoi(value)
		case "MemoryCurrent":
			// systemd reports [not set] for units that are not running.
			if n, err := strconv.ParseInt(value, 10, 64); err == nil {
				st.Memory = n
			}
		case "ExecMainStartTimestamp":
			if value != "" && value != "n/a" {
				// e.g. "Mon 2026-08-23 10:42:01 UTC"
				if t, err := time.Parse("Mon 2006-01-02 15:04:05 MST", value); err == nil {
					st.Since = &t
				}
			}
		}
	}
	return st
}

func (s systemd) Logs(ctx context.Context, app, slot string, lines int) (string, error) {
	if lines <= 0 || lines > 5000 {
		lines = 300
	}
	return run(ctx, 20*time.Second, s.cfg.JournalctlBin,
		"-u", s.unitName(app, slot), "-n", strconv.Itoa(lines),
		"--no-pager", "-o", "short-iso")
}

func (s systemd) DaemonReload(ctx context.Context) (string, error) {
	return run(ctx, 30*time.Second, s.cfg.SystemctlBin, "daemon-reload")
}

func (s systemd) Control(ctx context.Context, verb, app, slot string) (string, error) {
	return run(ctx, 60*time.Second, s.cfg.SystemctlBin, verb, s.unitName(app, slot))
}

func (s systemd) EnableNow(ctx context.Context, app, slot string) (string, error) {
	return run(ctx, 60*time.Second, s.cfg.SystemctlBin, "enable", "--now", s.unitName(app, slot))
}

func (s systemd) DisableNow(ctx context.Context, app, slot string) (string, error) {
	return run(ctx, 60*time.Second, s.cfg.SystemctlBin, "disable", "--now", s.unitName(app, slot))
}

// WriteUnit renders and installs the unit file. Returns whether the content
// actually changed, so callers can skip a daemon-reload when nothing moved.
func (s systemd) WriteUnit(app *store.App, slot string, execStart string) (changed bool, err error) {
	content := s.renderUnit(app, slot, execStart)
	path := s.unitPath(app.Name, slot)

	if existing, err := os.ReadFile(path); err == nil && string(existing) == content {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return false, fmt.Errorf("写入 unit 文件 %s: %w", path, err)
	}
	return true, nil
}

func (s systemd) RemoveUnit(app, slot string) error {
	err := os.Remove(s.unitPath(app, slot))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func (s systemd) renderUnit(app *store.App, slot, execStart string) string {
	var b strings.Builder
	b.WriteString("# 由控制面板自动生成，请勿手动修改。\n")
	b.WriteString("[Unit]\n")
	desc := app.Description
	if desc == "" {
		desc = app.Name
	}
	fmt.Fprintf(&b, "Description=%s (%s slot) — managed by panel\n", desc, slot)
	b.WriteString("After=network-online.target\n")
	b.WriteString("Wants=network-online.target\n")
	// StartLimit* live in [Unit], not [Service] — systemd moved them in v229 and
	// silently ignores them (with a log warning) if they appear under [Service].
	// Without a burst limit a binary that crashes on start respawns forever;
	// with one, the unit ends up `failed`, which is visible on the apps page.
	b.WriteString("StartLimitBurst=5\n")
	b.WriteString("StartLimitIntervalSec=60\n\n")

	b.WriteString("[Service]\n")
	b.WriteString("Type=simple\n")
	fmt.Fprintf(&b, "ExecStart=%s\n", execStart)

	workdir := app.Workdir
	if workdir == "" {
		workdir = filepath.Dir(execStart)
	}
	fmt.Fprintf(&b, "WorkingDirectory=%s\n", workdir)

	// Port arrives via the environment file too, but naming it here makes the
	// unit self-documenting when someone runs `systemctl cat`.
	portEnv := app.PortEnv
	if portEnv == "" {
		portEnv = "PORT"
	}
	fmt.Fprintf(&b, "Environment=%s=%d\n", portEnv, app.Port(slot))
	fmt.Fprintf(&b, "Environment=PANEL_APP=%s\n", app.Name)
	fmt.Fprintf(&b, "Environment=PANEL_SLOT=%s\n", slot)
	// `-` prefix: a missing env file is not a startup failure.
	fmt.Fprintf(&b, "EnvironmentFile=-%s\n", s.envPath(app.Name, slot))

	if s.cfg.RunAsUser != "" {
		fmt.Fprintf(&b, "User=%s\n", s.cfg.RunAsUser)
	}
	if s.cfg.RunAsGroup != "" {
		fmt.Fprintf(&b, "Group=%s\n", s.cfg.RunAsGroup)
	}

	b.WriteString("Restart=always\n")
	b.WriteString("RestartSec=2\n")
	b.WriteString("LimitNOFILE=65535\n")
	b.WriteString("KillSignal=SIGTERM\n")
	b.WriteString("TimeoutStopSec=30\n")
	b.WriteString("StandardOutput=journal\n")
	b.WriteString("StandardError=journal\n")
	fmt.Fprintf(&b, "SyslogIdentifier=panel-%s-%s\n", sanitize(app.Name), slot)
	b.WriteString("\n[Install]\n")
	b.WriteString("WantedBy=multi-user.target\n")
	return b.String()
}

// envPath is the per-slot EnvironmentFile the panel rewrites on every deploy.
func (s systemd) envPath(app, slot string) string {
	return filepath.Join(s.cfg.Root, sanitize(app), slot, "env")
}

func run(ctx context.Context, timeout time.Duration, name string, args ...string) (string, error) {
	if name == "" {
		return "", fmt.Errorf("命令未配置")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if ctx.Err() != nil {
		return text, fmt.Errorf("命令超时: %s %s", name, strings.Join(args, " "))
	}
	if err != nil {
		if text == "" {
			text = err.Error()
		}
		return text, fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return text, nil
}

func sanitize(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r + 32)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "app"
	}
	return out
}
