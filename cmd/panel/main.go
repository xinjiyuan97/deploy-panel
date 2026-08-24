// Command panel is a lightweight server control panel: web terminal, visual
// nginx configuration, binary deployment with nginx-driven canary rollout,
// scheduled tasks, and a chat agent that can drive all of it.
//
// It is a single binary with the frontend embedded and SQLite for state — the
// whole thing is one file plus one data directory, which is the point.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/xinjiyuan97/deployment/internal/agent"
	"github.com/xinjiyuan97/deployment/internal/api"
	"github.com/xinjiyuan97/deployment/internal/auth"
	"github.com/xinjiyuan97/deployment/internal/config"
	"github.com/xinjiyuan97/deployment/internal/deploy"
	"github.com/xinjiyuan97/deployment/internal/installer"
	"github.com/xinjiyuan97/deployment/internal/nginxcfg"
	"github.com/xinjiyuan97/deployment/internal/scheduler"
	"github.com/xinjiyuan97/deployment/internal/selfupdate"
	"github.com/xinjiyuan97/deployment/internal/store"
	"github.com/xinjiyuan97/deployment/internal/systemsettings"
	"github.com/xinjiyuan97/deployment/internal/terminal"
	"github.com/xinjiyuan97/deployment/internal/webui"
	"github.com/xinjiyuan97/deployment/web"
)

var version = "dev"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "panel:", err)
		os.Exit(1)
	}
}

func run() error {
	var (
		configPath  = flag.String("config", envOr("PANEL_CONFIG", "/etc/panel/config.json"), "配置文件路径")
		showVersion = flag.Bool("version", false, "打印版本后退出")
		resetUser   = flag.String("reset-password", "", "重置指定用户的密码并退出")
		printConfig = flag.Bool("print-config", false, "打印最终生效的配置后退出")
		logLevel    = flag.String("log-level", envOr("PANEL_LOG_LEVEL", "info"), "日志级别: debug|info|warn|error")
		applyUpdate = flag.String("apply-update", "", "内部参数：应用已暂存的 Panel 更新")
	)
	flag.Parse()
	if *applyUpdate != "" {
		return selfupdate.RunHelper(*applyUpdate)
	}

	if *showVersion {
		fmt.Println("panel", version)
		return nil
	}

	logger := newLogger(*logLevel)
	slog.SetDefault(logger)

	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	if *printConfig {
		return printJSON(cfg)
	}

	for _, dir := range []string{cfg.DataDir, cfg.BackupDir(), cfg.UploadDir(), cfg.Deploy.Root} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return fmt.Errorf("创建目录 %s: %w", dir, err)
		}
	}
	// The canary directory has to exist before the first app is created —
	// writeAtomic creates its temp file there. In production it is
	// /etc/nginx/conf.d and already exists; in a dev tree it does not.
	if cfg.Nginx.CanaryDir != "" {
		if err := os.MkdirAll(cfg.Nginx.CanaryDir, 0o755); err != nil {
			logger.Warn("无法创建 nginx 配置目录，托管 nginx 的应用将无法保存配置",
				"dir", cfg.Nginx.CanaryDir, "error", err)
		}
	}

	db, err := store.Open(cfg.DBPath())
	if err != nil {
		return err
	}
	defer db.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *resetUser != "" {
		return resetPassword(ctx, db, *resetUser)
	}

	if err := bootstrapAdmin(ctx, db, logger); err != nil {
		return err
	}

	authSvc := auth.New(db, cfg.Session)
	nginxMgr := nginxcfg.New(cfg.Nginx, db)
	nginxMonitor := nginxcfg.NewMonitor(cfg, nginxMgr)
	deploySvc := deploy.New(cfg.Deploy, db, nginxMgr)
	settingsSvc := systemsettings.New(db)
	installerSvc := installer.New(ctx, db)
	defer installerSvc.Shutdown()
	sched := scheduler.New(db, cfg.Terminal.Shell)
	termSvc := terminal.New(cfg.Terminal, db)
	agentRunner := agent.NewRunner(db, deploySvc, nginxMgr, sched, cfg.Terminal.Shell)
	selfUpdater := selfupdate.New(selfupdate.Options{
		CurrentVersion: version,
		DataDir:        cfg.DataDir,
		Listen:         cfg.Listen,
		SystemctlBin:   cfg.Deploy.SystemctlBin,
		MaxUploadBytes: cfg.Deploy.MaxUploadBytes,
		Logger:         logger,
	})

	if err := sched.Start(ctx); err != nil {
		// A single unparseable cron expression should not stop the panel from
		// starting — the operator needs the UI to go fix it.
		logger.Warn("启动定时任务调度器时有问题", "error", err)
	}
	defer sched.Stop()
	// Terminal sessions hold live PTYs and process groups. They were started
	// with Setsid, so without this they would outlive the panel as orphans that
	// nobody can ever reattach to.
	defer termSvc.Shutdown()

	go purgeSessions(ctx, db, logger)

	server := api.New(api.Options{
		Config:       cfg,
		Store:        db,
		Auth:         authSvc,
		Nginx:        nginxMgr,
		NginxMonitor: nginxMonitor,
		Deploy:       deploySvc,
		Installer:    installerSvc,
		Settings:     settingsSvc,
		Scheduler:    sched,
		Terminal:     termSvc,
		Agent:        agentRunner,
		SelfUpdate:   selfUpdater,
		Version:      version,
		Logger:       logger,
		Assets:       webui.Handler(web.Dist()),
	})

	httpServer := &http.Server{
		Addr:    cfg.Listen,
		Handler: server.Handler(),
		// No WriteTimeout: SSE streams and PTY WebSockets are long-lived by
		// design, and a write deadline would cut them off mid-session. The read
		// header timeout still covers slowloris on the handshake.
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("控制面板已启动",
			"listen", cfg.Listen, "version", version,
			"data_dir", cfg.DataDir, "terminal", cfg.Terminal.Enabled)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		logger.Info("收到退出信号，正在优雅停止")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return httpServer.Shutdown(shutdownCtx)
}

// bootstrapAdmin creates the first account when the database is empty and
// prints the generated password once. It is printed rather than written to a
// file so it lands in the operator's terminal or journald and nowhere else.
func bootstrapAdmin(ctx context.Context, db *store.Store, logger *slog.Logger) error {
	count, err := db.CountUsers(ctx)
	if err != nil {
		return err
	}
	if count > 0 {
		return nil
	}

	// An explicit env var lets an automated install skip the printed password.
	username := envOr("PANEL_ADMIN_USER", "")
	password := os.Getenv("PANEL_ADMIN_PASSWORD")
	if username == "" && password == "" {
		// Leave the database empty: the SPA shows a first-run setup form, which
		// is a better experience than copying a password out of a log.
		logger.Info("尚未创建任何账号，请在浏览器中完成首次初始化")
		return nil
	}
	if username == "" {
		username = "admin"
	}
	if password == "" {
		password, err = auth.GeneratePassword()
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "\n  已创建管理员账号\n    用户名: %s\n    密码:   %s\n  这段信息只显示这一次，请立刻保存。\n\n",
			username, password)
	}
	if err := auth.ValidatePassword(password); err != nil {
		return fmt.Errorf("PANEL_ADMIN_PASSWORD 不符合要求: %w", err)
	}

	hash, err := auth.HashPassword(password)
	if err != nil {
		return err
	}
	if _, err := db.CreateUser(ctx, username, hash, "admin"); err != nil {
		return err
	}
	return nil
}

func resetPassword(ctx context.Context, db *store.Store, username string) error {
	user, err := db.UserByName(ctx, username)
	if err != nil {
		return fmt.Errorf("找不到用户 %s: %w", username, err)
	}
	password, err := auth.GeneratePassword()
	if err != nil {
		return err
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		return err
	}
	if err := db.UpdatePassword(ctx, user.ID, hash); err != nil {
		return err
	}
	// Existing sessions keep working otherwise, which defeats the point of a
	// reset done because someone lost control of the account.
	if err := db.DeleteUserSessions(ctx, user.ID); err != nil {
		return err
	}
	fmt.Printf("已重置 %s 的密码，所有会话已失效\n新密码: %s\n", username, password)
	return nil
}

func purgeSessions(ctx context.Context, db *store.Store, logger *slog.Logger) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := db.PurgeExpiredSessions(ctx); err != nil {
				logger.Warn("清理过期会话失败", "error", err)
			}
		}
	}
}

func newLogger(level string) *slog.Logger {
	var lvl slog.Level
	switch level {
	case "debug":
		lvl = slog.LevelDebug
	case "warn":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lvl}))
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
