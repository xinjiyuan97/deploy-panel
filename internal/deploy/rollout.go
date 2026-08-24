package deploy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/xinjiyuan97/deployment/internal/nginxcfg"
	"github.com/xinjiyuan97/deployment/internal/store"
)

// logBuf accumulates the human-readable transcript of a deploy, which is stored
// on the deployment row and shown in the UI. Every step appends to it, including
// failures, so a failed deploy explains itself without a trip to journalctl.
type logBuf struct{ b strings.Builder }

func (l *logBuf) step(format string, args ...any) {
	fmt.Fprintf(&l.b, "[%s] %s\n", time.Now().Format("15:04:05"), fmt.Sprintf(format, args...))
}

func (l *logBuf) raw(s string) {
	if s = strings.TrimSpace(s); s != "" {
		for line := range strings.SplitSeq(s, "\n") {
			l.b.WriteString("    | " + line + "\n")
		}
	}
}

func (l *logBuf) String() string { return l.b.String() }

type DeployOptions struct {
	// Slot to deploy into. Empty means the idle slot, which is the normal path.
	Slot string
	// CanaryWeight to apply once the slot is healthy. -1 leaves the current
	// weight alone (useful when redeploying the stable slot in place).
	CanaryWeight int
	// SkipHealthCheck deploys without waiting for the health endpoint.
	SkipHealthCheck bool
}

type DeployResult struct {
	DeploymentID int64  `json:"deployment_id"`
	Slot         string `json:"slot"`
	Status       string `json:"status"`
	Log          string `json:"log"`
	CanaryWeight int    `json:"canary_weight"`
}

// Deploy installs a release into a slot, restarts it, waits for health, and
// optionally shifts traffic to it.
//
// It is intentionally sequential and blocking: a deploy that returns before the
// service is actually up is a deploy the operator cannot trust, and the whole
// point of the two-slot layout is that the slow part happens off to the side
// while the stable slot keeps serving.
func (s *Service) Deploy(ctx context.Context, app *store.App, release *store.Release, opts DeployOptions, actor string) (*DeployResult, error) {
	unlock := s.lockApp(app.Name)
	defer unlock()

	slot := opts.Slot
	if slot == "" {
		slot = app.IdleSlot()
	}
	if slot != store.SlotBlue && slot != store.SlotGreen {
		return nil, fmt.Errorf("未知槽位 %q", slot)
	}

	log := &logBuf{}
	log.step("开始部署 %s 版本 %s 到 %s 槽位 (端口 %d)", app.Name, release.Version, slot, app.Port(slot))

	depID, err := s.store.StartDeployment(ctx, app.ID, &release.ID, slot, actor)
	if err != nil {
		return nil, err
	}
	result := &DeployResult{DeploymentID: depID, Slot: slot, CanaryWeight: app.CanaryWeight}

	fail := func(err error) (*DeployResult, error) {
		log.step("部署失败: %v", err)
		result.Status = "failed"
		result.Log = log.String()
		_ = s.store.FinishDeployment(ctx, depID, "failed", result.Log)
		s.store.Audit(ctx, store.AuditEntry{Actor: actor, Action: "app.deploy", Target: app.Name, OK: false,
			Detail: fmt.Sprintf("version=%s slot=%s err=%v", release.Version, slot, err)})
		return result, err
	}

	// Remember what was there so a failed rollout can go back.
	states, err := s.store.SlotStates(ctx, app.ID)
	if err != nil {
		return fail(err)
	}
	previousLink, hadPrevious := readLink(s.currentLink(app.Name, slot))

	// 1. Environment file.
	if err := s.writeEnvFile(app, slot); err != nil {
		return fail(err)
	}
	log.step("已写入环境变量文件 %s", s.sd.envPath(app.Name, slot))

	// 2. Point `current` at the new binary.
	if err := s.pointCurrent(app.Name, slot, release.Path); err != nil {
		return fail(err)
	}
	log.step("current -> %s", release.Path)

	// 3. Unit file, refreshed only when its content actually changes.
	execStart := s.execStart(app, slot)
	changed, err := s.sd.WriteUnit(app, slot, execStart)
	if err != nil {
		return fail(err)
	}
	if changed {
		log.step("已更新 unit 文件: %s", s.sd.unitPath(app.Name, slot))
		out, err := s.sd.DaemonReload(ctx)
		log.raw(out)
		if err != nil {
			return fail(fmt.Errorf("systemctl daemon-reload 失败: %w", err))
		}
	}

	// 4. Start (or restart) the slot.
	out, err := s.sd.EnableNow(ctx, app.Name, slot)
	log.raw(out)
	if err != nil {
		return fail(fmt.Errorf("systemctl enable --now 失败: %w", err))
	}
	out, err = s.sd.Control(ctx, "restart", app.Name, slot)
	log.raw(out)
	if err != nil {
		return fail(fmt.Errorf("systemctl restart 失败: %w", err))
	}
	log.step("服务已重启")

	// 5. Health gate. Traffic is not shifted until the new slot answers.
	if app.HealthPath != "" && !opts.SkipHealthCheck {
		log.step("等待健康检查 http://127.0.0.1:%d%s", app.Port(slot), app.HealthPath)
		if err := s.waitHealthy(ctx, app, slot, 60*time.Second, log); err != nil {
			// Put the old binary back and restart, so a failed canary leaves the
			// slot running whatever it ran before rather than a broken build.
			if hadPrevious {
				log.step("回滚 current 到 %s 并重启", previousLink)
				_ = s.pointCurrentRaw(app.Name, slot, previousLink)
				if out, rerr := s.sd.Control(ctx, "restart", app.Name, slot); rerr != nil {
					log.raw(out)
				}
			}
			return fail(err)
		}
		log.step("健康检查通过")
	} else if app.HealthPath == "" {
		log.step("未配置健康检查路径，跳过探活")
	} else {
		log.step("已按请求跳过健康检查（%s 未被验证就会开始接流量）", app.HealthPath)
	}

	if err := s.store.SetSlotRelease(ctx, app.ID, slot, release.ID); err != nil {
		return fail(err)
	}
	_ = states // retained for symmetry with rollback paths above

	// 6. Traffic.
	if opts.CanaryWeight >= 0 && app.ManageNginx {
		weight := opts.CanaryWeight
		if slot == app.ActiveSlot {
			// Deploying into the stable slot: the weight refers to the *other*
			// slot, so applying the caller's number verbatim would silently move
			// traffic away from what we just deployed.
			weight = app.CanaryWeight
			log.step("部署目标即当前稳定槽位，保持灰度权重 %d%% 不变", weight)
		}
		if err := s.applyWeight(ctx, app, weight, actor, log); err != nil {
			return fail(err)
		}
		result.CanaryWeight = weight
	}

	result.Status = "success"
	result.Log = log.String()
	log.step("部署完成")
	result.Log = log.String()
	_ = s.store.FinishDeployment(ctx, depID, "success", result.Log)
	s.store.Audit(ctx, store.AuditEntry{Actor: actor, Action: "app.deploy", Target: app.Name, OK: true,
		Detail: fmt.Sprintf("version=%s slot=%s weight=%d", release.Version, slot, result.CanaryWeight)})
	return result, nil
}

// SetCanaryWeight moves traffic between the stable and idle slot without
// touching either process.
func (s *Service) SetCanaryWeight(ctx context.Context, app *store.App, weight int, actor string) error {
	unlock := s.lockApp(app.Name)
	defer unlock()

	if weight < 0 || weight > 100 {
		return errors.New("权重必须在 0-100 之间")
	}
	if !app.ManageNginx {
		return errors.New("该应用未启用 nginx 托管，无法调整灰度权重")
	}

	log := &logBuf{}
	if err := s.applyWeight(ctx, app, weight, actor, log); err != nil {
		s.store.Audit(ctx, store.AuditEntry{Actor: actor, Action: "app.canary", Target: app.Name, OK: false,
			Detail: fmt.Sprintf("weight=%d err=%v", weight, err)})
		return err
	}
	s.store.Audit(ctx, store.AuditEntry{Actor: actor, Action: "app.canary", Target: app.Name, OK: true,
		Detail: fmt.Sprintf("weight=%d", weight)})
	return nil
}

func (s *Service) applyWeight(ctx context.Context, app *store.App, weight int, actor string, log *logBuf) error {
	if err := s.nginx.EnsureSharedSnippet(ctx, actor); err != nil {
		return fmt.Errorf("写入共享片段失败: %w", err)
	}
	up := s.upstreamFor(app, weight)
	res, err := s.nginx.ApplyAppConfig(ctx, up, actor)
	if err != nil {
		if res != nil {
			log.raw(res.TestOutput)
		}
		return err
	}
	log.step("nginx 已 reload，灰度权重 %d%% (稳定 %s:%d / 灰度 %s:%d)",
		weight, app.ActiveSlot, app.Port(app.ActiveSlot), app.IdleSlot(), app.Port(app.IdleSlot()))

	app.CanaryWeight = weight
	return s.store.UpdateApp(ctx, app)
}

func (s *Service) upstreamFor(app *store.App, weight int) nginxcfg.AppUpstream {
	return nginxcfg.AppUpstream{
		AppName:      app.Name,
		UpstreamName: app.UpstreamName,
		StablePort:   app.Port(app.ActiveSlot),
		CanaryPort:   app.Port(app.IdleSlot()),
		CanaryWeight: weight,
		CanaryHeader: app.CanaryHeader,
		Domain:       app.Domain,
		HealthPath:   app.HealthPath,
	}
}

// PreviewConfig renders what the nginx file would look like at a given weight,
// without writing anything.
func (s *Service) PreviewConfig(app *store.App, weight int) string {
	return nginxcfg.RenderAppConfig(s.upstreamFor(app, weight))
}

// Promote makes the canary slot the new stable slot and sends it all traffic.
//
// This is a bookkeeping flip plus one nginx reload: after it, "stable" points at
// the slot that was the canary, weight is reset to 0, and the *old* stable slot
// becomes the idle target for the next deploy. Nothing restarts, so promotion is
// as close to free as a release gets.
func (s *Service) Promote(ctx context.Context, app *store.App, actor string) error {
	unlock := s.lockApp(app.Name)
	defer unlock()

	states, err := s.store.SlotStates(ctx, app.ID)
	if err != nil {
		return err
	}
	target := app.IdleSlot()
	if st, ok := states[target]; !ok || st.ReleaseID == nil {
		return fmt.Errorf("%s 槽位还没有部署版本，无法提升", target)
	}

	log := &logBuf{}
	previousSlot := app.ActiveSlot
	previousWeight := app.CanaryWeight
	app.ActiveSlot = target
	if err := s.store.UpdateApp(ctx, app); err != nil {
		return err
	}
	// After the flip the new canary slot is the old stable one; it should receive
	// nothing until the next deploy explicitly gives it traffic.
	if app.ManageNginx {
		if err := s.applyWeight(ctx, app, 0, actor, log); err != nil {
			// ApplyAppConfig restores the previous nginx file on failure. Keep the
			// database aligned with that still-live routing state as well, otherwise
			// a failed final step in an automatic release would be shown as stable.
			app.ActiveSlot = previousSlot
			app.CanaryWeight = previousWeight
			if restoreErr := s.store.UpdateApp(ctx, app); restoreErr != nil {
				return fmt.Errorf("切换流量失败: %v；恢复应用状态也失败: %w", err, restoreErr)
			}
			return err
		}
	} else {
		app.CanaryWeight = 0
		if err := s.store.UpdateApp(ctx, app); err != nil {
			return err
		}
	}

	s.store.Audit(ctx, store.AuditEntry{Actor: actor, Action: "app.promote", Target: app.Name, OK: true,
		Detail: "active_slot=" + target})
	return nil
}

// Rollback sends every request back to the stable slot in one reload. It is the
// button an operator reaches for while something is on fire, so it does the
// least possible work: no restart, no unit rewrite, no health check.
func (s *Service) Rollback(ctx context.Context, app *store.App, actor string) error {
	return s.SetCanaryWeight(ctx, app, 0, actor)
}

// ---------------------------------------------------------------- health

func (s *Service) waitHealthy(ctx context.Context, app *store.App, slot string, timeout time.Duration, log *logBuf) error {
	url := fmt.Sprintf("http://127.0.0.1:%d%s", app.Port(slot), app.HealthPath)
	client := &http.Client{Timeout: 3 * time.Second}

	deadline := time.Now().Add(timeout)
	var lastErr error
	attempt := 0
	for time.Now().Before(deadline) {
		attempt++
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 400 {
				return nil
			}
			lastErr = fmt.Errorf("HTTP %d", resp.StatusCode)
		} else {
			lastErr = err
		}
		if attempt%5 == 0 {
			log.step("探活第 %d 次仍未就绪: %v", attempt, lastErr)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return fmt.Errorf("健康检查在 %s 内未通过 (%s): %v", timeout, url, lastErr)
}

// CheckHealth probes one slot once, for the status endpoint.
func (s *Service) CheckHealth(ctx context.Context, app *store.App, slot string) (bool, string) {
	if app.HealthPath == "" {
		return false, "未配置健康检查路径"
	}
	url := fmt.Sprintf("http://127.0.0.1:%d%s", app.Port(slot), app.HealthPath)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false, err.Error()
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return false, err.Error()
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 400 {
		return true, fmt.Sprintf("HTTP %d", resp.StatusCode)
	}
	return false, fmt.Sprintf("HTTP %d", resp.StatusCode)
}

// ---------------------------------------------------------------- status

type SlotView struct {
	Slot      string         `json:"slot"`
	Port      int            `json:"port"`
	IsActive  bool           `json:"is_active"`
	Weight    int            `json:"weight"`
	Release   *store.Release `json:"release"`
	Unit      UnitStatus     `json:"unit"`
	Healthy   *bool          `json:"healthy,omitempty"`
	HealthMsg string         `json:"health_msg,omitempty"`
}

type AppView struct {
	App        store.App       `json:"app"`
	Slots      []SlotView      `json:"slots"`
	Releases   []store.Release `json:"releases"`
	NginxFile  string          `json:"nginx_file"`
	NginxOwned bool            `json:"nginx_owned"`
}

// View assembles everything the app detail page needs in one round trip.
func (s *Service) View(ctx context.Context, app *store.App, withHealth bool) (*AppView, error) {
	states, err := s.store.SlotStates(ctx, app.ID)
	if err != nil {
		return nil, err
	}
	releases, err := s.store.ListReleases(ctx, app.ID)
	if err != nil {
		return nil, err
	}

	view := &AppView{App: *app, Releases: releases, NginxOwned: app.ManageNginx}
	if app.ManageNginx {
		view.NginxFile = s.nginx.AppConfigPath(app.Name)
	}

	for _, slot := range []string{store.SlotBlue, store.SlotGreen} {
		sv := SlotView{
			Slot:     slot,
			Port:     app.Port(slot),
			IsActive: slot == app.ActiveSlot,
			Unit:     s.sd.Status(ctx, app.Name, slot, app.Port(slot)),
		}
		if slot == app.ActiveSlot {
			sv.Weight = 100 - app.CanaryWeight
		} else {
			sv.Weight = app.CanaryWeight
		}
		if st, ok := states[slot]; ok {
			sv.Release = st.Release
		}
		if withHealth && app.HealthPath != "" {
			ok, msg := s.CheckHealth(ctx, app, slot)
			sv.Healthy = &ok
			sv.HealthMsg = msg
		}
		view.Slots = append(view.Slots, sv)
	}
	return view, nil
}

func (s *Service) Logs(ctx context.Context, app *store.App, slot string, lines int) (string, error) {
	return s.sd.Logs(ctx, app.Name, slot, lines)
}

// Control runs start/stop/restart against one slot.
func (s *Service) Control(ctx context.Context, app *store.App, slot, verb, actor string) (string, error) {
	switch verb {
	case "start", "stop", "restart":
	default:
		return "", fmt.Errorf("不支持的操作 %q", verb)
	}
	if _, err := os.Stat(s.currentLink(app.Name, slot)); err != nil && verb != "stop" {
		return "", ErrNoBinary
	}
	out, err := s.sd.Control(ctx, verb, app.Name, slot)
	s.store.Audit(ctx, store.AuditEntry{Actor: actor, Action: "app." + verb, Target: app.Name + "/" + slot,
		OK: err == nil, Detail: out})
	return out, err
}

// ---------------------------------------------------------------- files

func (s *Service) execStart(app *store.App, slot string) string {
	cmd := s.currentLink(app.Name, slot)
	if args := strings.TrimSpace(app.ExecArgs); args != "" {
		cmd += " " + args
	}
	return cmd
}

func (s *Service) writeEnvFile(app *store.App, slot string) error {
	dir := s.slotDir(app.Name, slot)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	portEnv := app.PortEnv
	if portEnv == "" {
		portEnv = "PORT"
	}

	var b strings.Builder
	b.WriteString("# 由控制面板生成，每次部署覆盖。\n")
	fmt.Fprintf(&b, "%s=%d\n", portEnv, app.Port(slot))
	fmt.Fprintf(&b, "PANEL_APP=%s\n", app.Name)
	fmt.Fprintf(&b, "PANEL_SLOT=%s\n", slot)
	for line := range strings.SplitSeq(app.Env, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !strings.Contains(line, "=") {
			continue
		}
		b.WriteString(line + "\n")
	}
	// 0640: env files routinely hold credentials and the deployed service runs
	// as a known user, so there is no reason for them to be world-readable.
	return os.WriteFile(s.sd.envPath(app.Name, slot), []byte(b.String()), 0o640)
}

// pointCurrent atomically repoints the slot's `current` symlink at a release.
func (s *Service) pointCurrent(app, slot, target string) error {
	return s.pointCurrentRaw(app, slot, target)
}

func (s *Service) pointCurrentRaw(app, slot, target string) error {
	link := s.currentLink(app, slot)
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		return err
	}
	tmp := link + ".tmp"
	_ = os.Remove(tmp)
	if err := os.Symlink(target, tmp); err != nil {
		return fmt.Errorf("创建符号链接: %w", err)
	}
	// Rename over an existing symlink is atomic; os.Symlink onto an existing
	// path is not, which would leave a window where ExecStart points nowhere.
	if err := os.Rename(tmp, link); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("替换 current 链接: %w", err)
	}
	return nil
}

func readLink(path string) (string, bool) {
	target, err := os.Readlink(path)
	if err != nil {
		return "", false
	}
	return target, true
}
