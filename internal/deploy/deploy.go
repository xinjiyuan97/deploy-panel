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
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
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

const (
	maxZIPEntries     = 10_000
	maxZIPExtractSize = int64(2 << 30)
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

// SaveRelease preserves the original single-binary API used by callers that do
// not need to choose an entrypoint inside an archive.
func (s *Service) SaveRelease(ctx context.Context, app *store.App, version, filename, notes, actor string, body io.Reader) (*store.Release, error) {
	return s.SaveReleaseWithEntrypoint(ctx, app, version, filename, "", notes, actor, body)
}

// SaveReleaseWithEntrypoint streams an uploaded executable or ZIP archive to
// disk, hashing as it goes, and records the resolved executable. ZIPs are
// extracted into their own package directory so Release.Path can continue to
// be used directly by the existing systemd deployment flow.
func (s *Service) SaveReleaseWithEntrypoint(ctx context.Context, app *store.App, version, filename, entrypoint, notes, actor string, body io.Reader) (*store.Release, error) {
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
	filename = path.Base(strings.ReplaceAll(filename, `\`, "/"))
	if filename == "." || filename == ".." || strings.IndexByte(filename, 0) >= 0 {
		return nil, errors.New("上传文件名无效")
	}

	dir := filepath.Join(s.releasesDir(app.Name), version)
	if _, err := os.Stat(dir); err == nil {
		return nil, fmt.Errorf("版本 %s 已存在", version)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}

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

	target := filepath.Join(dir, filename)
	if looksLikeZIP(filename, tmpName) {
		packageDir := filepath.Join(dir, "package")
		target, err = extractZIP(tmpName, packageDir, entrypoint, app.Name, zipExtractLimit(s.cfg.MaxUploadBytes))
		if err != nil {
			cleanup()
			return nil, err
		}
		if err := os.Remove(tmpName); err != nil {
			cleanup()
			return nil, err
		}
	} else {
		if strings.TrimSpace(entrypoint) != "" {
			cleanup()
			return nil, errors.New("入口文件只适用于 ZIP 安装包")
		}
		if err := os.Chmod(tmpName, 0o755); err != nil {
			cleanup()
			return nil, err
		}
		if err := os.Rename(tmpName, target); err != nil {
			cleanup()
			return nil, err
		}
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
		Detail: fmt.Sprintf("version=%s size=%d sha256=%s entrypoint=%s", version, written, release.SHA256[:16], target)})
	return release, nil
}

func looksLikeZIP(filename, filePath string) bool {
	if strings.EqualFold(path.Ext(filename), ".zip") {
		return true
	}
	f, err := os.Open(filePath)
	if err != nil {
		return false
	}
	defer f.Close()
	var signature [4]byte
	if _, err := io.ReadFull(f, signature[:]); err != nil {
		return false
	}
	switch string(signature[:]) {
	case "PK\x03\x04", "PK\x05\x06", "PK\x07\x08":
		return true
	default:
		return false
	}
}

func zipExtractLimit(uploadLimit int64) int64 {
	if uploadLimit <= 0 || uploadLimit > maxZIPExtractSize/4 {
		return maxZIPExtractSize
	}
	return uploadLimit * 4
}

type zipEntry struct {
	file *zip.File
	name string
}

func extractZIP(archivePath, destination, requestedEntrypoint, appName string, sizeLimit int64) (string, error) {
	archive, err := zip.OpenReader(archivePath)
	if err != nil {
		return "", fmt.Errorf("ZIP 安装包无效: %w", err)
	}
	defer archive.Close()

	if len(archive.File) > maxZIPEntries {
		return "", fmt.Errorf("ZIP 文件条目过多，最多允许 %d 个", maxZIPEntries)
	}

	entries := make([]zipEntry, 0, len(archive.File))
	kinds := make(map[string]bool, len(archive.File)) // true means directory
	requiredDirs := make(map[string]bool)
	var declaredSize uint64
	for _, file := range archive.File {
		name, err := cleanZIPPath(file.Name)
		if err != nil {
			return "", err
		}
		if _, exists := kinds[name]; exists {
			return "", fmt.Errorf("ZIP 包含重复路径 %q", file.Name)
		}

		mode := file.Mode()
		isDir := file.FileInfo().IsDir()
		if !isDir && mode&os.ModeType != 0 {
			return "", fmt.Errorf("ZIP 不允许符号链接或特殊文件: %s", file.Name)
		}
		if !isDir && requiredDirs[name] {
			return "", fmt.Errorf("ZIP 路径冲突: %s 同时是文件和目录", file.Name)
		}

		for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
			if parentIsDir, exists := kinds[parent]; exists && !parentIsDir {
				return "", fmt.Errorf("ZIP 路径冲突: %s 的父路径是文件", file.Name)
			}
			requiredDirs[parent] = true
		}
		if file.UncompressedSize64 > uint64(sizeLimit) || declaredSize > uint64(sizeLimit)-file.UncompressedSize64 {
			return "", fmt.Errorf("ZIP 解压后超过上限 %d 字节", sizeLimit)
		}
		declaredSize += file.UncompressedSize64
		kinds[name] = isDir
		entries = append(entries, zipEntry{file: file, name: name})
	}

	requested := strings.TrimSpace(requestedEntrypoint)
	if requested != "" {
		requested, err = cleanZIPPath(requested)
		if err != nil {
			return "", fmt.Errorf("入口文件无效: %w", err)
		}
		if isDir, exists := kinds[requested]; !exists || isDir {
			return "", fmt.Errorf("ZIP 中找不到入口文件 %q", requestedEntrypoint)
		}
	}

	if err := os.MkdirAll(destination, 0o755); err != nil {
		return "", err
	}
	remaining := sizeLimit
	for _, entry := range entries {
		target := filepath.Join(destination, filepath.FromSlash(entry.name))
		if entry.file.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return "", fmt.Errorf("创建 ZIP 目录 %s: %w", entry.name, err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return "", err
		}
		source, err := entry.file.Open()
		if err != nil {
			return "", fmt.Errorf("读取 ZIP 文件 %s: %w", entry.name, err)
		}
		perm := entry.file.Mode().Perm()
		if perm == 0 {
			perm = 0o644
		}
		output, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
		if err != nil {
			source.Close()
			return "", fmt.Errorf("解压 ZIP 文件 %s: %w", entry.name, err)
		}
		written, copyErr := io.Copy(output, io.LimitReader(source, remaining+1))
		closeErr := output.Close()
		sourceErr := source.Close()
		if copyErr != nil {
			return "", fmt.Errorf("解压 ZIP 文件 %s: %w", entry.name, copyErr)
		}
		if closeErr != nil {
			return "", closeErr
		}
		if sourceErr != nil {
			return "", fmt.Errorf("校验 ZIP 文件 %s: %w", entry.name, sourceErr)
		}
		if written > remaining {
			return "", fmt.Errorf("ZIP 解压后超过上限 %d 字节", sizeLimit)
		}
		remaining -= written
	}

	if requested == "" {
		requested, err = inferZIPEntrypoint(entries, appName)
		if err != nil {
			return "", err
		}
	}
	entrypointPath := filepath.Join(destination, filepath.FromSlash(requested))
	info, err := os.Stat(entrypointPath)
	if err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("ZIP 入口文件不可用: %s", requested)
	}
	if err := os.Chmod(entrypointPath, info.Mode().Perm()|0o111); err != nil {
		return "", fmt.Errorf("设置入口文件执行权限: %w", err)
	}
	return entrypointPath, nil
}

func cleanZIPPath(raw string) (string, error) {
	if raw == "" || strings.IndexByte(raw, 0) >= 0 {
		return "", errors.New("ZIP 包含空路径或非法字符")
	}
	normalized := strings.ReplaceAll(raw, `\`, "/")
	if path.IsAbs(normalized) || (len(normalized) >= 2 && normalized[1] == ':') {
		return "", fmt.Errorf("ZIP 包含绝对路径 %q", raw)
	}
	cleaned := path.Clean(normalized)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("ZIP 包含越界路径 %q", raw)
	}
	return strings.TrimSuffix(cleaned, "/"), nil
}

func inferZIPEntrypoint(entries []zipEntry, appName string) (string, error) {
	preferred := []string{appName, path.Join("bin", appName)}
	for _, candidate := range preferred {
		for _, entry := range entries {
			if entry.name == candidate && !entry.file.FileInfo().IsDir() {
				return candidate, nil
			}
		}
	}

	var executable []string
	var regular []string
	for _, entry := range entries {
		if entry.file.FileInfo().IsDir() || zipMetadataPath(entry.name) {
			continue
		}
		regular = append(regular, entry.name)
		if entry.file.Mode().Perm()&0o111 != 0 {
			executable = append(executable, entry.name)
		}
	}
	if len(executable) == 1 {
		return executable[0], nil
	}
	if len(executable) == 0 && len(regular) == 1 {
		return regular[0], nil
	}
	return "", errors.New("无法自动确定 ZIP 启动文件，请填写包内入口路径（例如 bin/server）")
}

func zipMetadataPath(name string) bool {
	if strings.HasPrefix(name, "__MACOSX/") {
		return true
	}
	for _, segment := range strings.Split(name, "/") {
		if strings.HasPrefix(segment, ".") {
			return true
		}
	}
	return false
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
	// ZIP entrypoints may be nested several directories below the version root.
	// Remove the version directory from the known layout rather than merely the
	// executable's parent, which would leave the rest of an extracted package.
	if !versionRE.MatchString(release.Version) {
		return errors.New("版本目录无效，已拒绝删除文件")
	}
	versionDir := filepath.Join(s.releasesDir(app.Name), release.Version)
	if err := os.RemoveAll(versionDir); err != nil {
		return err
	}
	if err := s.store.DeleteRelease(ctx, release.ID); err != nil {
		return err
	}
	s.store.Audit(ctx, store.AuditEntry{Actor: actor, Action: "release.delete", Target: app.Name, OK: true,
		Detail: "version=" + release.Version})
	return nil
}
