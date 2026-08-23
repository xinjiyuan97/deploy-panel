// Package deploy manages apps, uploaded release binaries, the two systemd slots
// each app runs in, and the nginx weight that decides how much traffic each slot
// receives.
//
// The rollout model in one paragraph: every app has a blue and a green slot,
// each permanently bound to its own port. A new binary is deployed into whichever
// slot is *not* currently marked stable, health-checked directly on its port, and
// only then given a share of traffic by rewriting the nginx upstream weights.
// Promotion flips which slot is called stable and pushes the weight to 100;
// rollback pushes it to 0. Neither operation restarts the slot that is serving.
package deploy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/xinjiyuan97/deployment/internal/config"
	"github.com/xinjiyuan97/deployment/internal/nginxcfg"
	"github.com/xinjiyuan97/deployment/internal/store"
)

var (
	ErrNoBinary       = errors.New("该槽位还没有部署任何版本")
	ErrPortsExhausted = errors.New("端口池已用尽，请在配置中扩大 deploy.port_range")

	nameRE    = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,40}$`)
	versionRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,60}$`)
)

type Service struct {
	cfg   config.DeployConfig
	store *store.Store
	nginx *nginxcfg.Manager
	sd    systemd

	// deployMu serialises deploys per app name. Two deploys into the same slot
	// racing on the `current` symlink would leave the unit pointing at a
	// half-written binary.
	deployMu sync.Map
}

func New(cfg config.DeployConfig, s *store.Store, n *nginxcfg.Manager) *Service {
	return &Service{cfg: cfg, store: s, nginx: n, sd: systemd{cfg: cfg}}
}

func (s *Service) lockApp(name string) func() {
	v, _ := s.deployMu.LoadOrStore(name, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// ---------------------------------------------------------------- layout

func (s *Service) appDir(app string) string      { return filepath.Join(s.cfg.Root, sanitize(app)) }
func (s *Service) releasesDir(app string) string { return filepath.Join(s.appDir(app), "releases") }
func (s *Service) slotDir(app, slot string) string {
	return filepath.Join(s.appDir(app), slot)
}

// currentLink is the path ExecStart points at.
func (s *Service) currentLink(app, slot string) string {
	return filepath.Join(s.slotDir(app, slot), "current")
}

// ---------------------------------------------------------------- apps

type CreateAppInput struct {
	Name         string
	Description  string
	ExecArgs     string
	Env          string
	Workdir      string
	PortEnv      string
	HealthPath   string
	Domain       string
	UpstreamName string
	CanaryHeader string
	ManageNginx  bool
}

func (s *Service) CreateApp(ctx context.Context, in CreateAppInput, actor string) (*store.App, error) {
	name := strings.ToLower(strings.TrimSpace(in.Name))
	if !nameRE.MatchString(name) {
		return nil, errors.New("应用名需为 2-41 位小写字母、数字、连字符或下划线，且以字母开头")
	}
	if _, err := s.store.AppByName(ctx, name); err == nil {
		return nil, fmt.Errorf("应用 %s 已存在", name)
	}

	blue, green, err := s.allocatePorts(ctx)
	if err != nil {
		return nil, err
	}

	upstream := strings.TrimSpace(in.UpstreamName)
	if upstream == "" {
		upstream = sanitize(name) + "_backend"
	}
	portEnv := strings.TrimSpace(in.PortEnv)
	if portEnv == "" {
		portEnv = "PORT"
	}

	app := &store.App{
		Name:         name,
		Description:  in.Description,
		ExecArgs:     in.ExecArgs,
		Env:          in.Env,
		Workdir:      in.Workdir,
		PortEnv:      portEnv,
		HealthPath:   strings.TrimSpace(in.HealthPath),
		BluePort:     blue,
		GreenPort:    green,
		ActiveSlot:   store.SlotBlue,
		CanaryWeight: 0,
		CanaryHeader: strings.TrimSpace(in.CanaryHeader),
		UpstreamName: upstream,
		Domain:       strings.TrimSpace(in.Domain),
		ManageNginx:  in.ManageNginx,
	}

	created, err := s.store.CreateApp(ctx, app)
	if err != nil {
		return nil, err
	}
	for _, slot := range []string{store.SlotBlue, store.SlotGreen} {
		if err := os.MkdirAll(s.slotDir(name, slot), 0o755); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(s.releasesDir(name), 0o755); err != nil {
		return nil, err
	}

	s.store.Audit(ctx, store.AuditEntry{Actor: actor, Action: "app.create", Target: name, OK: true,
		Detail: fmt.Sprintf("ports blue=%d green=%d upstream=%s", blue, green, upstream)})
	return created, nil
}

// allocatePorts hands out the next two free ports in the configured range,
// skipping anything another app already holds or that is currently bound.
func (s *Service) allocatePorts(ctx context.Context) (int, int, error) {
	used, err := s.store.UsedPorts(ctx)
	if err != nil {
		return 0, 0, err
	}
	found := []int{}
	for port := s.cfg.PortRangeStart; port <= s.cfg.PortRangeEnd && len(found) < 2; port++ {
		if used[port] || portInUse(port) {
			continue
		}
		found = append(found, port)
	}
	if len(found) < 2 {
		return 0, 0, ErrPortsExhausted
	}
	return found[0], found[1], nil
}

// portInUse is a best-effort check. A port that frees up between this call and
// the service actually starting is fine — systemd will report the bind failure.
func portInUse(port int) bool {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return true
	}
	ln.Close()
	return false
}

func (s *Service) DeleteApp(ctx context.Context, app *store.App, purgeFiles bool, actor string) error {
	unlock := s.lockApp(app.Name)
	defer unlock()

	var problems []string
	for _, slot := range []string{store.SlotBlue, store.SlotGreen} {
		if out, err := s.sd.DisableNow(ctx, app.Name, slot); err != nil {
			problems = append(problems, fmt.Sprintf("%s: %s", slot, out))
		}
		if err := s.sd.RemoveUnit(app.Name, slot); err != nil {
			problems = append(problems, err.Error())
		}
	}
	if _, err := s.sd.DaemonReload(ctx); err != nil {
		problems = append(problems, err.Error())
	}
	if app.ManageNginx {
		if err := s.nginx.RemoveAppConfig(ctx, app.Name, actor); err != nil && !os.IsNotExist(err) {
			problems = append(problems, err.Error())
		}
	}
	if purgeFiles {
		if err := os.RemoveAll(s.appDir(app.Name)); err != nil {
			problems = append(problems, err.Error())
		}
	}
	if err := s.store.DeleteApp(ctx, app.ID); err != nil {
		return err
	}

	s.store.Audit(ctx, store.AuditEntry{Actor: actor, Action: "app.delete", Target: app.Name, OK: true,
		Detail: strings.Join(problems, "; ")})
	if len(problems) > 0 {
		// The app row is gone either way; surface the leftovers so the operator
		// can clean up rather than discovering a stray unit weeks later.
		return fmt.Errorf("应用已删除，但以下清理步骤有问题: %s", strings.Join(problems, "; "))
	}
	return nil
}

// ---------------------------------------------------------------- uploads

type UploadResult struct {
	Release *store.Release `json:"release"`
}

// SaveRelease streams an uploaded binary to disk, hashing as it goes, and
// records it. The file is written to a temp path first so a truncated upload
// never becomes a deployable release.
func (s *Service) SaveRelease(ctx context.Context, app *store.App, version, filename, notes, actor string, body io.Reader) (*store.Release, error) {
	version = strings.TrimSpace(version)
	if version == "" {
		version = time.Now().Format("20060102-150405")
	}
	if !versionRE.MatchString(version) {
		return nil, errors.New("版本号只能包含字母、数字、点、下划线和连字符")
	}
	if filename == "" {
		filename = app.Name
	}
	filename = filepath.Base(filename)

	dir := filepath.Join(s.releasesDir(app.Name), version)
	if _, err := os.Stat(dir); err == nil {
		return nil, fmt.Errorf("版本 %s 已存在", version)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}

	target := filepath.Join(dir, filename)
	tmp, err := os.CreateTemp(dir, ".upload-*")
	if err != nil {
		return nil, err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		tmp.Close()
		os.Remove(tmpName)
		os.RemoveAll(dir)
	}

	hasher := sha256.New()
	limited := io.LimitReader(body, s.cfg.MaxUploadBytes+1)
	written, err := io.Copy(io.MultiWriter(tmp, hasher), limited)
	if err != nil {
		cleanup()
		return nil, fmt.Errorf("写入上传文件: %w", err)
	}
	if written > s.cfg.MaxUploadBytes {
		cleanup()
		return nil, fmt.Errorf("文件超过上限 %d 字节", s.cfg.MaxUploadBytes)
	}
	if written == 0 {
		cleanup()
		return nil, errors.New("上传内容为空")
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return nil, err
	}
	if err := os.Chmod(tmpName, 0o755); err != nil {
		cleanup()
		return nil, err
	}
	if err := os.Rename(tmpName, target); err != nil {
		cleanup()
		return nil, err
	}

	release, err := s.store.CreateRelease(ctx, &store.Release{
		AppID:      app.ID,
		Version:    version,
		Filename:   filename,
		Path:       target,
		SHA256:     hex.EncodeToString(hasher.Sum(nil)),
		Size:       written,
		Notes:      notes,
		UploadedBy: actor,
	})
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}

	s.store.Audit(ctx, store.AuditEntry{Actor: actor, Action: "release.upload", Target: app.Name, OK: true,
		Detail: fmt.Sprintf("version=%s size=%d sha256=%s", version, written, release.SHA256[:16])})
	return release, nil
}

func (s *Service) DeleteRelease(ctx context.Context, app *store.App, release *store.Release, actor string) error {
	states, err := s.store.SlotStates(ctx, app.ID)
	if err != nil {
		return err
	}
	for slot, st := range states {
		if st.ReleaseID != nil && *st.ReleaseID == release.ID {
			return fmt.Errorf("版本 %s 正在 %s 槽位运行，无法删除", release.Version, slot)
		}
	}
	if err := os.RemoveAll(filepath.Dir(release.Path)); err != nil {
		return err
	}
	if err := s.store.DeleteRelease(ctx, release.ID); err != nil {
		return err
	}
	s.store.Audit(ctx, store.AuditEntry{Actor: actor, Action: "release.delete", Target: app.Name, OK: true,
		Detail: "version=" + release.Version})
	return nil
}
