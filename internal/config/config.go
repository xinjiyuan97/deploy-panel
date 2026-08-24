// Package config loads panel configuration from a JSON file, with environment
// overrides and defaults that work on a stock Debian/Ubuntu box.
//
// Anything a user is expected to change at runtime (LLM keys, model names) lives
// in the settings table instead — see internal/store. This file is for things
// that must be known before the database is even open.
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	// Listen is the address the panel binds to, e.g. "127.0.0.1:8088".
	// Bind to loopback and front it with nginx + TLS unless you have a reason not to.
	Listen string `json:"listen"`
	// DataDir holds the SQLite database, uploaded release binaries and backups.
	DataDir string `json:"data_dir"`
	// BaseURL is only used to build absolute links in logs; optional.
	BaseURL string `json:"base_url"`

	Nginx    NginxConfig    `json:"nginx"`
	Deploy   DeployConfig   `json:"deploy"`
	Terminal TerminalConfig `json:"terminal"`
	Session  SessionConfig  `json:"session"`
}

type NginxConfig struct {
	// Bin is the nginx executable, used for `-t` and `-s reload`.
	Bin string `json:"bin"`
	// MainConf is nginx.conf, passed to `nginx -t -c` so validation matches reality.
	MainConf string `json:"main_conf"`
	// ManagedDirs are the directories the panel is allowed to list and edit.
	// Every path the API touches is resolved and checked against this list, so a
	// caller cannot walk out with "../../etc/shadow".
	ManagedDirs []string `json:"managed_dirs"`
	// CanaryDir is where the panel writes the upstream files it owns entirely.
	CanaryDir string `json:"canary_dir"`
	// TestCmd/ReloadCmd override the default `nginx -t` / `nginx -s reload`
	// invocation — set them to a sudo wrapper when the panel is not root.
	TestCmd   []string `json:"test_cmd"`
	ReloadCmd []string `json:"reload_cmd"`
}

type DeployConfig struct {
	// Root holds per-app release binaries: <root>/<app>/releases/<version>/<bin>.
	Root string `json:"root"`
	// SystemdDir is where generated unit files go.
	SystemdDir string `json:"systemd_dir"`
	// RunAsUser/RunAsGroup are written into the generated units. Empty means root.
	RunAsUser  string `json:"run_as_user"`
	RunAsGroup string `json:"run_as_group"`
	// SystemctlBin is the systemctl executable (or a sudo wrapper).
	SystemctlBin string `json:"systemctl_bin"`
	// JournalctlBin is used to tail service logs.
	JournalctlBin string `json:"journalctl_bin"`
	// MaxUploadBytes caps a single binary upload.
	MaxUploadBytes int64 `json:"max_upload_bytes"`
	// PortRange is the pool the panel allocates slot ports from.
	PortRangeStart int `json:"port_range_start"`
	PortRangeEnd   int `json:"port_range_end"`
}

type TerminalConfig struct {
	// Shell is the program spawned in the PTY.
	Shell string `json:"shell"`
	// Args are passed to Shell; defaults to a login shell.
	Args []string `json:"args"`
	// Enabled turns the whole web-terminal feature off. It is the single most
	// dangerous surface in the panel, so it gets its own switch.
	Enabled bool `json:"enabled"`
	// DetachedTimeout kills a session that nobody has been attached to — and
	// that has produced no output — for this long. Sessions persist across
	// disconnects on purpose, so without a bound a forgotten tab would leak a
	// root shell forever. Zero disables reaping entirely.
	DetachedTimeout Duration `json:"detached_timeout"`
	// ScrollbackBytes is how much raw output each session retains for replay
	// when a browser reattaches.
	ScrollbackBytes int `json:"scrollback_bytes"`
	// MaxSessions caps concurrent terminal sessions. Zero means unlimited.
	MaxSessions int `json:"max_sessions"`
}

type SessionConfig struct {
	// TTL is how long a login lasts.
	TTL Duration `json:"ttl"`
	// CookieSecure marks the session cookie Secure. Keep it true in production;
	// it has to be false to test over plain http on localhost.
	CookieSecure bool `json:"cookie_secure"`
	// CookieName lets two panels coexist on one host.
	CookieName string `json:"cookie_name"`
}

// Duration is a time.Duration that round-trips through JSON as "30m".
type Duration time.Duration

func (d Duration) String() string { return time.Duration(d).String() }

func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(time.Duration(d).String())
}

func (d *Duration) UnmarshalJSON(b []byte) error {
	var raw any
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	switch v := raw.(type) {
	case string:
		parsed, err := time.ParseDuration(v)
		if err != nil {
			return err
		}
		*d = Duration(parsed)
	case float64:
		// Bare numbers are seconds — nobody means nanoseconds when hand-editing JSON.
		*d = Duration(time.Duration(v) * time.Second)
	default:
		return fmt.Errorf("cannot parse %T as duration", raw)
	}
	return nil
}

func Default() Config {
	return Config{
		Listen:  "127.0.0.1:8088",
		DataDir: "/var/lib/panel",
		Nginx: NginxConfig{
			Bin:      "nginx",
			MainConf: "/etc/nginx/nginx.conf",
			ManagedDirs: []string{
				"/etc/nginx/conf.d",
				"/etc/nginx/sites-available",
				"/etc/nginx/sites-enabled",
			},
			CanaryDir: "/etc/nginx/conf.d",
		},
		Deploy: DeployConfig{
			Root:           "/var/lib/panel/apps",
			SystemdDir:     "/etc/systemd/system",
			SystemctlBin:   "systemctl",
			JournalctlBin:  "journalctl",
			MaxUploadBytes: 512 << 20, // 512 MiB
			PortRangeStart: 19000,
			PortRangeEnd:   19999,
		},
		Terminal: TerminalConfig{
			Shell:   defaultShell(),
			Enabled: true,
			// A day is long enough that a session survives an overnight gap,
			// short enough that a shell forgotten on a Friday is gone by Monday.
			DetachedTimeout: Duration(24 * time.Hour),
			ScrollbackBytes: 256 << 10,
			MaxSessions:     10,
		},
		Session: SessionConfig{
			TTL:          Duration(12 * time.Hour),
			CookieSecure: true,
			CookieName:   "panel_session",
		},
	}
}

func defaultShell() string {
	if s := os.Getenv("SHELL"); s != "" {
		return s
	}
	for _, candidate := range []string{"/bin/bash", "/bin/sh"} {
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return "/bin/sh"
}

// Load reads path (if it exists), applies environment overrides and fills in
// derived defaults. A missing file is not an error: the zero-config path should
// start and let the operator do everything from the UI.
func Load(path string) (Config, error) {
	cfg := Default()

	if path != "" {
		data, err := os.ReadFile(path)
		switch {
		case err == nil:
			if err := json.Unmarshal(data, &cfg); err != nil {
				return cfg, fmt.Errorf("parse %s: %w", path, err)
			}
		case os.IsNotExist(err):
			// Fall through to defaults.
		default:
			return cfg, fmt.Errorf("read %s: %w", path, err)
		}
	}

	applyEnv(&cfg)

	// Relative paths are resolved against the working directory rather than
	// rejected, so a dev config can say ".dev-data/nginx" and still satisfy the
	// absolute-path invariant the managed-directory check relies on.
	cfg.DataDir = absolutize(cfg.DataDir)
	cfg.Deploy.Root = absolutize(cfg.Deploy.Root)
	cfg.Deploy.SystemdDir = absolutize(cfg.Deploy.SystemdDir)
	cfg.Nginx.CanaryDir = absolutize(cfg.Nginx.CanaryDir)
	cfg.Nginx.MainConf = absolutize(cfg.Nginx.MainConf)
	for i, dir := range cfg.Nginx.ManagedDirs {
		cfg.Nginx.ManagedDirs[i] = absolutize(dir)
	}

	if cfg.Deploy.Root == "" {
		cfg.Deploy.Root = filepath.Join(cfg.DataDir, "apps")
	}
	if len(cfg.Terminal.Args) == 0 {
		cfg.Terminal.Args = []string{"-l"}
	}
	if cfg.Session.CookieName == "" {
		cfg.Session.CookieName = "panel_session"
	}
	if cfg.Nginx.CanaryDir == "" && len(cfg.Nginx.ManagedDirs) > 0 {
		cfg.Nginx.CanaryDir = cfg.Nginx.ManagedDirs[0]
	}

	return cfg, cfg.validate()
}

func applyEnv(cfg *Config) {
	if v := os.Getenv("PANEL_LISTEN"); v != "" {
		cfg.Listen = v
	}
	if v := os.Getenv("PANEL_DATA_DIR"); v != "" {
		cfg.DataDir = v
	}
	if v := os.Getenv("PANEL_NGINX_BIN"); v != "" {
		cfg.Nginx.Bin = v
	}
	if v := os.Getenv("PANEL_NGINX_CONF"); v != "" {
		cfg.Nginx.MainConf = v
	}
	if v := os.Getenv("PANEL_NGINX_DIRS"); v != "" {
		cfg.Nginx.ManagedDirs = splitList(v)
	}
	if v := os.Getenv("PANEL_SYSTEMD_DIR"); v != "" {
		cfg.Deploy.SystemdDir = v
	}
	if v := os.Getenv("PANEL_DEPLOY_ROOT"); v != "" {
		cfg.Deploy.Root = v
	}
	if v := os.Getenv("PANEL_COOKIE_SECURE"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			cfg.Session.CookieSecure = b
		}
	}
	if v := os.Getenv("PANEL_TERMINAL_ENABLED"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			cfg.Terminal.Enabled = b
		}
	}
	if v := os.Getenv("PANEL_TERMINAL_SHELL"); v != "" {
		cfg.Terminal.Shell = v
	}
	if v := os.Getenv("PANEL_TERMINAL_MAX_SESSIONS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			cfg.Terminal.MaxSessions = n
		}
	}
}

// absolutize turns a relative path into an absolute one, leaving empty strings
// alone (several fields treat "" as "not configured").
func absolutize(path string) string {
	if path == "" || filepath.IsAbs(path) {
		return path
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	return abs
}

func splitList(v string) []string {
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func (c Config) validate() error {
	if c.Listen == "" {
		return fmt.Errorf("listen must not be empty")
	}
	if c.DataDir == "" {
		return fmt.Errorf("data_dir must not be empty")
	}
	if c.Deploy.PortRangeStart <= 0 || c.Deploy.PortRangeEnd <= c.Deploy.PortRangeStart {
		return fmt.Errorf("invalid deploy port range %d-%d", c.Deploy.PortRangeStart, c.Deploy.PortRangeEnd)
	}
	for _, dir := range c.Nginx.ManagedDirs {
		if !filepath.IsAbs(dir) {
			return fmt.Errorf("nginx.managed_dirs entry %q must be absolute", dir)
		}
	}
	return nil
}

// DBPath is where the SQLite file lives.
func (c Config) DBPath() string { return filepath.Join(c.DataDir, "panel.db") }

// BackupDir holds nginx config backups taken before every write.
func (c Config) BackupDir() string { return filepath.Join(c.DataDir, "nginx-backups") }

// UploadDir is a staging area for in-flight uploads.
func (c Config) UploadDir() string { return filepath.Join(c.DataDir, "uploads") }
