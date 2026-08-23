// Package nginxcfg reads, edits, validates and reloads nginx configuration.
//
// Two invariants hold for every write:
//
//  1. The target path is inside one of the configured managed directories.
//     Paths are cleaned and symlinks resolved before the check, so neither
//     "../../etc/shadow" nor a planted symlink escapes.
//  2. Nothing is left broken. The previous content is snapshotted into the
//     database, the new content is written atomically, `nginx -t` runs, and a
//     failed test rolls the file back before the error is returned. The operator
//     sees nginx's own message; nginx keeps serving the old config.
package nginxcfg

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/xinjiyuan97/deployment/internal/config"
	"github.com/xinjiyuan97/deployment/internal/store"
)

var (
	ErrOutsideManagedDirs = errors.New("路径不在允许管理的 nginx 目录内")
	ErrNotRegularFile     = errors.New("不是普通文件")
)

type Manager struct {
	cfg   config.NginxConfig
	store *store.Store

	// writeMu serialises config writes and reloads. Two concurrent editors both
	// passing `nginx -t` and then both reloading is harmless; two concurrent
	// writers rolling each other back is not.
	writeMu sync.Mutex
}

func New(cfg config.NginxConfig, s *store.Store) *Manager {
	return &Manager{cfg: cfg, store: s}
}

func (m *Manager) ManagedDirs() []string { return m.cfg.ManagedDirs }
func (m *Manager) CanaryDir() string     { return m.cfg.CanaryDir }

// ---------------------------------------------------------------- paths

// Resolve validates that path points inside a managed directory and returns the
// cleaned absolute path. The file itself need not exist (creating new configs is
// allowed), but its parent directory must.
func (m *Manager) Resolve(path string) (string, error) {
	if path == "" {
		return "", ErrOutsideManagedDirs
	}
	if !filepath.IsAbs(path) {
		return "", ErrOutsideManagedDirs
	}
	clean := filepath.Clean(path)

	// Resolve the parent rather than the file: a not-yet-created file has no
	// symlink to follow, and resolving the directory is what stops a symlinked
	// conf.d from pointing somewhere unexpected.
	dir := filepath.Dir(clean)
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fmt.Errorf("解析目录 %s: %w", dir, err)
	}
	candidate := filepath.Join(realDir, filepath.Base(clean))

	// If the file exists and is itself a symlink (the sites-enabled pattern),
	// follow it and require the destination to be managed too.
	if target, err := filepath.EvalSymlinks(candidate); err == nil {
		candidate = target
	}

	for _, managed := range m.cfg.ManagedDirs {
		realManaged, err := filepath.EvalSymlinks(managed)
		if err != nil {
			realManaged = filepath.Clean(managed)
		}
		if candidate == realManaged || strings.HasPrefix(candidate, realManaged+string(os.PathSeparator)) {
			return candidate, nil
		}
	}
	return "", ErrOutsideManagedDirs
}

type FileEntry struct {
	Path      string    `json:"path"`
	Name      string    `json:"name"`
	Dir       string    `json:"dir"`
	Size      int64     `json:"size"`
	ModTime   time.Time `json:"mod_time"`
	IsSymlink bool      `json:"is_symlink"`
	LinkTo    string    `json:"link_to,omitempty"`
	Managed   bool      `json:"managed"`
}

// List enumerates every regular file (one level deep) in the managed dirs.
// Directories that do not exist are skipped rather than reported as errors —
// sites-available is Debian-only and its absence on RHEL is not a problem.
func (m *Manager) List() ([]FileEntry, error) {
	seen := map[string]bool{}
	out := []FileEntry{}

	for _, dir := range m.cfg.ManagedDirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("读取 %s: %w", dir, err)
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			full := filepath.Join(dir, e.Name())
			if seen[full] {
				continue
			}
			seen[full] = true

			fe := FileEntry{Path: full, Name: e.Name(), Dir: dir, Managed: true}
			if info, err := e.Info(); err == nil {
				fe.Size = info.Size()
				fe.ModTime = info.ModTime()
				fe.IsSymlink = info.Mode()&os.ModeSymlink != 0
			}
			if fe.IsSymlink {
				if target, err := os.Readlink(full); err == nil {
					fe.LinkTo = target
				}
				// Symlinks report the link's own size; show the target's.
				if info, err := os.Stat(full); err == nil {
					fe.Size = info.Size()
				}
			}
			out = append(out, fe)
		}
	}

	// The main nginx.conf is read-only context: useful to look at, not managed.
	if m.cfg.MainConf != "" && !seen[m.cfg.MainConf] {
		if info, err := os.Stat(m.cfg.MainConf); err == nil {
			out = append(out, FileEntry{
				Path: m.cfg.MainConf, Name: filepath.Base(m.cfg.MainConf),
				Dir: filepath.Dir(m.cfg.MainConf), Size: info.Size(),
				ModTime: info.ModTime(), Managed: false,
			})
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Dir != out[j].Dir {
			return out[i].Dir < out[j].Dir
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// ReadFile returns the content of a managed file, or of nginx.conf (read-only).
func (m *Manager) ReadFile(path string) (string, error) {
	resolved, err := m.resolveForRead(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", ErrNotRegularFile
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// resolveForRead also allows the main nginx.conf, which is displayed but never
// written by the panel.
func (m *Manager) resolveForRead(path string) (string, error) {
	if m.cfg.MainConf != "" && filepath.Clean(path) == filepath.Clean(m.cfg.MainConf) {
		return filepath.Clean(path), nil
	}
	return m.Resolve(path)
}

// ---------------------------------------------------------------- write

type WriteResult struct {
	Path       string `json:"path"`
	BackupID   int64  `json:"backup_id"`
	TestOutput string `json:"test_output"`
	Reloaded   bool   `json:"reloaded"`
	RolledBack bool   `json:"rolled_back"`
}

// WriteFile replaces a managed config file, validating before it commits.
// When reload is false the new content is left in place after a successful
// `nginx -t` but the running nginx is untouched — useful for staging several
// edits and reloading once.
func (m *Manager) WriteFile(ctx context.Context, path, content, actor, note string, reload bool) (*WriteResult, error) {
	resolved, err := m.Resolve(path)
	if err != nil {
		return nil, err
	}

	m.writeMu.Lock()
	defer m.writeMu.Unlock()

	previous, existed, err := readIfExists(resolved)
	if err != nil {
		return nil, err
	}

	res := &WriteResult{Path: resolved}
	if existed {
		id, err := m.store.SaveNginxBackup(ctx, resolved, previous, actor, note)
		if err != nil {
			return nil, fmt.Errorf("保存备份失败，已中止写入: %w", err)
		}
		res.BackupID = id
	}

	if err := writeAtomic(resolved, []byte(content)); err != nil {
		return nil, err
	}

	testOut, testErr := m.Test(ctx)
	res.TestOutput = testOut
	if testErr != nil {
		// Put the old content back (or remove the file we just created) before
		// reporting, so a bad edit never survives the request that made it.
		if existed {
			_ = writeAtomic(resolved, []byte(previous))
		} else {
			_ = os.Remove(resolved)
		}
		res.RolledBack = true
		return res, fmt.Errorf("nginx -t 校验未通过，已回滚:\n%s", testOut)
	}

	if reload {
		// reloadLocked, not Reload: writeMu is already held here and Reload takes
		// it again, which would deadlock every write that asks for a reload.
		reloadOut, reloadErr := m.reloadLocked(ctx)
		res.TestOutput = strings.TrimSpace(testOut + "\n" + reloadOut)
		if reloadErr != nil {
			return res, fmt.Errorf("配置已写入且校验通过，但 reload 失败:\n%s", reloadOut)
		}
		res.Reloaded = true
	}
	return res, nil
}

// DeleteFile removes a managed config, snapshotting it first so it can be
// restored from the backup list.
func (m *Manager) DeleteFile(ctx context.Context, path, actor string) error {
	resolved, err := m.Resolve(path)
	if err != nil {
		return err
	}

	m.writeMu.Lock()
	defer m.writeMu.Unlock()

	previous, existed, err := readIfExists(resolved)
	if err != nil {
		return err
	}
	if !existed {
		return os.ErrNotExist
	}
	if _, err := m.store.SaveNginxBackup(ctx, resolved, previous, actor, "删除前备份"); err != nil {
		return fmt.Errorf("保存备份失败，已中止删除: %w", err)
	}
	if err := os.Remove(resolved); err != nil {
		return err
	}
	if out, err := m.Test(ctx); err != nil {
		// Removing a file can break an include; undo it.
		_ = writeAtomic(resolved, []byte(previous))
		return fmt.Errorf("删除后 nginx -t 未通过，已恢复文件:\n%s", out)
	}
	return nil
}

// Restore writes a stored backup back to its original path.
func (m *Manager) Restore(ctx context.Context, backupID int64, actor string, reload bool) (*WriteResult, error) {
	backup, err := m.store.NginxBackupByID(ctx, backupID)
	if err != nil {
		return nil, err
	}
	return m.WriteFile(ctx, backup.Path, backup.Content, actor,
		fmt.Sprintf("回滚到备份 #%d (%s)", backup.ID, backup.CreatedAt.Format(time.RFC3339)), reload)
}

// ---------------------------------------------------------------- nginx cli

// Test runs `nginx -t`. The combined output is returned in both the success and
// failure case: nginx writes its "syntax is ok" line to stderr too.
func (m *Manager) Test(ctx context.Context) (string, error) {
	args := m.cfg.TestCmd
	if len(args) == 0 {
		args = []string{m.cfg.Bin, "-t"}
		if m.cfg.MainConf != "" {
			args = append(args, "-c", m.cfg.MainConf)
		}
	}
	return runCommand(ctx, 30*time.Second, args)
}

func (m *Manager) Reload(ctx context.Context) (string, error) {
	m.writeMu.Lock()
	defer m.writeMu.Unlock()
	return m.reloadLocked(ctx)
}

// reloadLocked exists so WriteFile, which already holds writeMu, can reload
// without deadlocking on it.
func (m *Manager) reloadLocked(ctx context.Context) (string, error) {
	args := m.cfg.ReloadCmd
	if len(args) == 0 {
		args = []string{m.cfg.Bin, "-s", "reload"}
		if m.cfg.MainConf != "" {
			args = append(args, "-c", m.cfg.MainConf)
		}
	}
	return runCommand(ctx, 30*time.Second, args)
}

// Version reports `nginx -v` output, used by the dashboard to show whether
// nginx is even installed.
func (m *Manager) Version(ctx context.Context) (string, error) {
	out, err := runCommand(ctx, 5*time.Second, []string{m.cfg.Bin, "-v"})
	return strings.TrimSpace(out), err
}

func runCommand(ctx context.Context, timeout time.Duration, args []string) (string, error) {
	if len(args) == 0 {
		return "", errors.New("empty command")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if ctx.Err() != nil {
		return text, fmt.Errorf("命令超时: %s", strings.Join(args, " "))
	}
	if err != nil {
		if text == "" {
			text = err.Error()
		}
		return text, fmt.Errorf("%s: %w", strings.Join(args, " "), err)
	}
	return text, nil
}

// ---------------------------------------------------------------- helpers

func readIfExists(path string) (string, bool, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return string(data), true, nil
}

// writeAtomic writes via a temp file in the same directory plus rename, so a
// crash mid-write cannot leave nginx with a half-file it will refuse to load.
func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".panel-*.tmp")
	if err != nil {
		return fmt.Errorf("创建临时文件: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op once the rename succeeds

	mode := os.FileMode(0o644)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, mode); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
