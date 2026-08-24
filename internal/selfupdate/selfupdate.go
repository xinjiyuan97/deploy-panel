// Package selfupdate validates and applies updates to the panel binary itself.
//
// The HTTP process never replaces itself directly. It starts a detached copy
// of the current (known-good) binary as a helper. The helper backs up the
// current executable, installs the staged candidate, restarts the systemd
// service, and restores the backup if the expected version does not become
// healthy in time.
package selfupdate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/elf"
	"debug/macho"
	"debug/pe"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

const serviceName = "panel"

type Options struct {
	CurrentVersion string
	DataDir        string
	Listen         string
	SystemctlBin   string
	MaxUploadBytes int64
	Logger         *slog.Logger
}

type Service struct {
	version        string
	dataDir        string
	listen         string
	systemctlBin   string
	maxUploadBytes int64
	logger         *slog.Logger
}

type Result struct {
	State       string    `json:"state"`
	Message     string    `json:"message"`
	FromVersion string    `json:"from_version"`
	ToVersion   string    `json:"to_version"`
	SHA256      string    `json:"sha256,omitempty"`
	Size        int64     `json:"size,omitempty"`
	BackupPath  string    `json:"backup_path,omitempty"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type Status struct {
	Available      bool    `json:"available"`
	Reason         string  `json:"reason,omitempty"`
	CurrentVersion string  `json:"current_version"`
	Platform       string  `json:"platform"`
	Arch           string  `json:"arch"`
	BinaryPath     string  `json:"binary_path"`
	ServiceName    string  `json:"service_name"`
	Last           *Result `json:"last,omitempty"`
}

type Candidate struct {
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
	Size    int64  `json:"size"`
}

type applySpec struct {
	TargetPath   string `json:"target_path"`
	StagedPath   string `json:"staged_path"`
	BackupPath   string `json:"backup_path"`
	SystemctlBin string `json:"systemctl_bin"`
	ServiceName  string `json:"service_name"`
	HealthURL    string `json:"health_url"`
	StatusPath   string `json:"status_path"`
	LockPath     string `json:"lock_path"`
	FromVersion  string `json:"from_version"`
	ToVersion    string `json:"to_version"`
	SHA256       string `json:"sha256"`
	Size         int64  `json:"size"`
}

func New(opts Options) *Service {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{
		version: opts.CurrentVersion, dataDir: opts.DataDir, listen: opts.Listen,
		systemctlBin: opts.SystemctlBin, maxUploadBytes: opts.MaxUploadBytes, logger: logger,
	}
}

func (s *Service) Status() Status {
	executable, err := os.Executable()
	_, systemdErr := os.Stat("/run/systemd/system")
	_, systemctlErr := exec.LookPath(s.systemctlBin)
	status := Status{
		CurrentVersion: s.version,
		Platform:       runtime.GOOS,
		Arch:           runtime.GOARCH,
		BinaryPath:     executable,
		ServiceName:    serviceName,
	}
	if last, err := readResult(s.statusPath()); err == nil {
		status.Last = last
	}
	switch {
	case runtime.GOOS != "linux":
		status.Reason = "面板自动更新仅支持使用 systemd 的 Linux 主机"
	case err != nil:
		status.Reason = "无法确定当前 Panel 可执行文件路径: " + err.Error()
	case s.systemctlBin == "":
		status.Reason = "未配置 systemctl 可执行文件"
	case systemdErr != nil:
		status.Reason = "当前主机没有运行 systemd，无法自动重启 Panel"
	case systemctlErr != nil:
		status.Reason = "找不到 systemctl 可执行文件: " + s.systemctlBin
	case s.maxUploadBytes <= 0:
		status.Reason = "上传大小上限配置无效"
	default:
		status.Available = true
	}
	return status
}

func (s *Service) StageAndApply(ctx context.Context, filename string, body io.Reader) (*Candidate, error) {
	status := s.Status()
	if !status.Available {
		return nil, errors.New(status.Reason)
	}
	if err := validateSystemdService(ctx, s.systemctlBin, serviceName); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(s.updateDir(), 0o750); err != nil {
		return nil, err
	}
	lockPath := filepath.Join(s.updateDir(), "update.lock")
	if err := acquireUpdateLock(lockPath); err != nil {
		return nil, err
	}
	keepLock := false
	defer func() {
		if !keepLock {
			_ = os.Remove(lockPath)
		}
	}()
	target := status.BinaryPath
	if target == "" || !filepath.IsAbs(target) {
		return nil, errors.New("当前 Panel 可执行文件路径无效")
	}

	staged, err := os.CreateTemp(filepath.Dir(target), ".panel-update-*")
	if err != nil {
		return nil, fmt.Errorf("无法在 Panel 程序目录暂存新版本: %w", err)
	}
	stagedPath := staged.Name()
	keepStaged := false
	defer func() {
		staged.Close()
		if !keepStaged {
			_ = os.Remove(stagedPath)
		}
	}()

	hasher := sha256.New()
	written, err := io.Copy(io.MultiWriter(staged, hasher), io.LimitReader(body, s.maxUploadBytes+1))
	if err != nil {
		return nil, fmt.Errorf("写入 Panel 更新文件: %w", err)
	}
	if written == 0 {
		return nil, errors.New("上传的 Panel 更新文件为空")
	}
	if written > s.maxUploadBytes {
		return nil, fmt.Errorf("Panel 更新文件超过上限 %d 字节", s.maxUploadBytes)
	}
	if err := staged.Sync(); err != nil {
		return nil, err
	}
	if err := staged.Close(); err != nil {
		return nil, err
	}
	if err := os.Chmod(stagedPath, 0o755); err != nil {
		return nil, err
	}

	candidateVersion, err := validateCandidate(ctx, target, stagedPath)
	if err != nil {
		return nil, err
	}
	if candidateVersion == s.version {
		return nil, fmt.Errorf("上传版本与当前版本相同 (%s)", s.version)
	}

	candidate := &Candidate{
		Version: candidateVersion,
		SHA256:  hex.EncodeToString(hasher.Sum(nil)),
		Size:    written,
	}
	backupPath := filepath.Join(s.updateDir(), "panel.previous")
	healthURL, err := localHealthURL(s.listen)
	if err != nil {
		return nil, err
	}
	spec := applySpec{
		TargetPath: target, StagedPath: stagedPath, BackupPath: backupPath,
		SystemctlBin: s.systemctlBin, ServiceName: serviceName, HealthURL: healthURL,
		StatusPath: s.statusPath(), LockPath: lockPath,
		FromVersion: s.version, ToVersion: candidate.Version,
		SHA256: candidate.SHA256, Size: candidate.Size,
	}
	specPath := filepath.Join(s.updateDir(), fmt.Sprintf("apply-%d.json", time.Now().UnixNano()))
	if err := writeJSONAtomic(specPath, spec, 0o600); err != nil {
		return nil, err
	}
	if err := writeResult(s.statusPath(), Result{
		State: "scheduled", Message: "更新已上传并通过校验，等待替换当前版本",
		FromVersion: s.version, ToVersion: candidate.Version, SHA256: candidate.SHA256,
		Size: candidate.Size, UpdatedAt: time.Now(),
	}); err != nil {
		_ = os.Remove(specPath)
		return nil, err
	}
	if err := s.startHelper(target, specPath); err != nil {
		_ = os.Remove(specPath)
		_ = writeResult(s.statusPath(), Result{
			State: "failed", Message: "启动 Panel 更新助手失败: " + err.Error(),
			FromVersion: s.version, ToVersion: candidate.Version, SHA256: candidate.SHA256,
			Size: candidate.Size, UpdatedAt: time.Now(),
		})
		return nil, err
	}
	keepStaged = true
	keepLock = true
	s.logger.Info("Panel 自更新已排队", "from", s.version, "to", candidate.Version,
		"filename", filepath.Base(filename), "sha256", candidate.SHA256[:16])
	return candidate, nil
}

func acquireUpdateLock(path string) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		_, _ = fmt.Fprintf(file, "pid=%d started=%s\n", os.Getpid(), time.Now().Format(time.RFC3339))
		return file.Close()
	}
	if !os.IsExist(err) {
		return err
	}
	info, statErr := os.Stat(path)
	if statErr == nil && time.Since(info.ModTime()) > 15*time.Minute {
		if removeErr := os.Remove(path); removeErr == nil {
			return acquireUpdateLock(path)
		}
	}
	return errors.New("已有 Panel 更新正在执行，请等待完成后再试")
}

func validateSystemdService(ctx context.Context, systemctlBin, name string) error {
	checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(checkCtx, systemctlBin, "show", name,
		"--property=LoadState", "--property=KillMode").CombinedOutput()
	if checkCtx.Err() != nil {
		return errors.New("检查 Panel systemd 服务超时")
	}
	if err != nil {
		return fmt.Errorf("无法读取 %s.service 状态: %w (%s)", name, err, strings.TrimSpace(string(out)))
	}
	properties := string(out)
	if !strings.Contains(properties, "LoadState=loaded") {
		return fmt.Errorf("未找到已加载的 %s.service，无法自动重启", name)
	}
	if !strings.Contains(properties, "KillMode=process") {
		return fmt.Errorf("%s.service 必须配置 KillMode=process 才能安全执行自动回滚", name)
	}
	return nil
}

func (s *Service) startHelper(executable, specPath string) error {
	logPath := filepath.Join(s.updateDir(), "update.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	cmd := exec.Command(executable, "-apply-update", specPath)
	cmd.Stdin = nil
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		logFile.Close()
		return fmt.Errorf("启动 Panel 更新助手: %w", err)
	}
	logFile.Close()
	return cmd.Process.Release()
}

func (s *Service) updateDir() string  { return filepath.Join(s.dataDir, "updates") }
func (s *Service) statusPath() string { return filepath.Join(s.updateDir(), "status.json") }

func validateCandidate(ctx context.Context, currentPath, candidatePath string) (string, error) {
	if err := sameBinaryPlatform(currentPath, candidatePath); err != nil {
		return "", err
	}
	checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(checkCtx, candidatePath, "-version")
	output := cappedBuffer{max: 64 << 10}
	cmd.Stdout = &output
	cmd.Stderr = &output
	err := cmd.Run()
	if checkCtx.Err() != nil {
		return "", errors.New("新版 Panel 执行版本校验超时")
	}
	if err != nil {
		return "", fmt.Errorf("新版 Panel 无法执行版本校验: %w (%s)", err, strings.TrimSpace(output.String()))
	}
	line := strings.TrimSpace(output.String())
	if !strings.HasPrefix(line, "panel ") || strings.Contains(line, "\n") {
		return "", fmt.Errorf("上传文件不是有效的 Panel 可执行文件，版本输出为 %q", line)
	}
	version := strings.TrimSpace(strings.TrimPrefix(line, "panel "))
	if version == "" || len(version) > 128 || strings.ContainsAny(version, " \t\r\n") {
		return "", errors.New("新版 Panel 未返回版本号")
	}
	return version, nil
}

type cappedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	originalLen := len(p)
	remaining := b.max - b.buf.Len()
	if remaining > 0 {
		if len(p) > remaining {
			p = p[:remaining]
		}
		_, _ = b.buf.Write(p)
	}
	return originalLen, nil
}

func (b *cappedBuffer) String() string { return b.buf.String() }

func sameBinaryPlatform(currentPath, candidatePath string) error {
	switch runtime.GOOS {
	case "linux":
		current, err := elf.Open(currentPath)
		if err != nil {
			return fmt.Errorf("读取当前 Panel ELF 信息: %w", err)
		}
		defer current.Close()
		candidate, err := elf.Open(candidatePath)
		if err != nil {
			return errors.New("上传文件不是 Linux ELF 可执行文件")
		}
		defer candidate.Close()
		if current.Machine != candidate.Machine || current.Class != candidate.Class {
			return fmt.Errorf("新版 Panel 架构不匹配，当前为 %s/%s", runtime.GOOS, runtime.GOARCH)
		}
	case "darwin":
		current, err := macho.Open(currentPath)
		if err != nil {
			return fmt.Errorf("读取当前 Panel Mach-O 信息: %w", err)
		}
		defer current.Close()
		candidate, err := macho.Open(candidatePath)
		if err != nil {
			return errors.New("上传文件不是 macOS Mach-O 可执行文件")
		}
		defer candidate.Close()
		if current.Cpu != candidate.Cpu {
			return fmt.Errorf("新版 Panel 架构不匹配，当前为 %s/%s", runtime.GOOS, runtime.GOARCH)
		}
	case "windows":
		current, err := pe.Open(currentPath)
		if err != nil {
			return fmt.Errorf("读取当前 Panel PE 信息: %w", err)
		}
		defer current.Close()
		candidate, err := pe.Open(candidatePath)
		if err != nil {
			return errors.New("上传文件不是 Windows PE 可执行文件")
		}
		defer candidate.Close()
		if current.Machine != candidate.Machine {
			return fmt.Errorf("新版 Panel 架构不匹配，当前为 %s/%s", runtime.GOOS, runtime.GOARCH)
		}
	default:
		return fmt.Errorf("不支持校验 %s 平台的可执行文件", runtime.GOOS)
	}
	return nil
}

func localHealthURL(listen string) (string, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "", fmt.Errorf("无法从 listen=%q 生成更新健康检查地址: %w", listen, err)
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/api/health", nil
}

// RunHelper is invoked by the hidden -apply-update mode of the panel binary.
func RunHelper(specPath string) error {
	defer os.Remove(specPath)
	defer os.Remove(filepath.Join(filepath.Dir(specPath), "update.lock"))
	data, err := os.ReadFile(specPath)
	if err != nil {
		return err
	}
	var spec applySpec
	if err := json.Unmarshal(data, &spec); err != nil {
		return err
	}
	defer os.Remove(spec.LockPath)
	time.Sleep(time.Second) // let the upload response reach the browser

	update := func(state, message string) {
		_ = writeResult(spec.StatusPath, Result{
			State: state, Message: message, FromVersion: spec.FromVersion, ToVersion: spec.ToVersion,
			SHA256: spec.SHA256, Size: spec.Size, BackupPath: spec.BackupPath, UpdatedAt: time.Now(),
		})
	}
	update("installing", "正在备份当前版本并安装新版本")
	if err := copyFile(spec.TargetPath, spec.BackupPath); err != nil {
		update("failed", "备份当前 Panel 失败: "+err.Error())
		return err
	}
	if err := os.Rename(spec.StagedPath, spec.TargetPath); err != nil {
		update("failed", "替换 Panel 可执行文件失败: "+err.Error())
		return err
	}
	_ = syncDir(filepath.Dir(spec.TargetPath))

	update("restarting", "新版本已安装，正在重启 Panel")
	restartErr := restartService(spec.SystemctlBin, spec.ServiceName)
	if restartErr == nil {
		restartErr = waitForVersion(spec.HealthURL, spec.ToVersion, 45*time.Second)
	}
	if restartErr == nil {
		update("success", "Panel 已成功更新并恢复服务")
		return nil
	}

	update("rolling_back", "新版本启动失败，正在恢复上一版本: "+restartErr.Error())
	if err := copyFile(spec.BackupPath, spec.TargetPath); err != nil {
		update("failed", "自动回滚失败: "+err.Error())
		return fmt.Errorf("新版本失败 (%v)，且回滚失败: %w", restartErr, err)
	}
	if err := restartService(spec.SystemctlBin, spec.ServiceName); err != nil {
		update("failed", "已恢复旧文件，但重启失败: "+err.Error())
		return err
	}
	if err := waitForVersion(spec.HealthURL, spec.FromVersion, 45*time.Second); err != nil {
		update("failed", "旧版本已恢复，但健康检查失败: "+err.Error())
		return err
	}
	update("rolled_back", "新版本启动失败，已自动恢复上一版本")
	return nil
}

func restartService(systemctlBin, name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, systemctlBin, "restart", name).CombinedOutput()
	if err != nil {
		return fmt.Errorf("重启 %s 失败: %w (%s)", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func waitForVersion(url, expected string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	client := &http.Client{Timeout: 2 * time.Second}
	var lastErr error
	for time.Now().Before(deadline) {
		resp, err := client.Get(url)
		if err == nil {
			var body struct {
				OK      bool   `json:"ok"`
				Version string `json:"version"`
			}
			decodeErr := json.NewDecoder(resp.Body).Decode(&body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK && decodeErr == nil && body.OK && body.Version == expected {
				return nil
			}
			lastErr = fmt.Errorf("健康接口返回 HTTP %d version=%q", resp.StatusCode, body.Version)
		} else {
			lastErr = err
		}
		time.Sleep(time.Second)
	}
	return fmt.Errorf("等待 Panel %s 就绪超时: %v", expected, lastErr)
}

func copyFile(source, destination string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(destination), ".panel-copy-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := io.Copy(tmp, in); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(info.Mode().Perm()); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, destination); err != nil {
		return err
	}
	return syncDir(filepath.Dir(destination))
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func writeResult(path string, result Result) error {
	return writeJSONAtomic(path, result, 0o600)
}

func readResult(path string) (*Result, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var result Result
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

func writeJSONAtomic(path string, value any, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".json-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	encoder := json.NewEncoder(tmp)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}
