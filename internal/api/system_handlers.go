package api

import (
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/xinjiyuan97/deployment/internal/auth"
	"github.com/xinjiyuan97/deployment/internal/selfupdate"
	"github.com/xinjiyuan97/deployment/internal/store"
)

type systemOverview struct {
	Hostname  string    `json:"hostname"`
	Platform  string    `json:"platform"`
	Arch      string    `json:"arch"`
	GoVersion string    `json:"go_version"`
	StartedAt time.Time `json:"started_at"`
	Uptime    float64   `json:"uptime_seconds"`
	LoadAvg   []float64 `json:"load_avg"`
	CPUCount  int       `json:"cpu_count"`

	Memory diskOrMem `json:"memory"`
	Disk   diskOrMem `json:"disk"`

	NginxVersion string `json:"nginx_version"`
	NginxOK      bool   `json:"nginx_ok"`
	NginxTest    string `json:"nginx_test"`

	Counts   map[string]int     `json:"counts"`
	Warnings []string           `json:"warnings"`
	Recent   []store.AuditEntry `json:"recent_audit"`
}

type diskOrMem struct {
	TotalBytes int64   `json:"total_bytes"`
	UsedBytes  int64   `json:"used_bytes"`
	Percent    float64 `json:"percent"`
	Available  bool    `json:"available"`
}

var processStart = time.Now()

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "version": s.version})
}

func (s *Server) handleSystemOverview(w http.ResponseWriter, r *http.Request) {
	host, _ := os.Hostname()

	overview := systemOverview{
		Hostname:  host,
		Platform:  runtime.GOOS,
		Arch:      runtime.GOARCH,
		GoVersion: runtime.Version(),
		StartedAt: processStart,
		CPUCount:  runtime.NumCPU(),
		LoadAvg:   readLoadAvg(),
		Uptime:    readUptime(),
		Memory:    readMemory(),
		Disk:      readDisk(s.cfg.DataDir),
		Counts:    map[string]int{},
		Warnings:  []string{},
	}

	if version, err := s.nginx.Version(r.Context()); err == nil {
		overview.NginxVersion = version
	} else {
		overview.Warnings = append(overview.Warnings, "未检测到 nginx，可执行文件: "+s.cfg.Nginx.Bin)
	}
	testOut, testErr := s.nginx.Test(r.Context())
	overview.NginxOK = testErr == nil
	overview.NginxTest = testOut

	apps, err := s.store.ListApps(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	overview.Counts["apps"] = len(apps)

	// Surface the two states an operator most needs to notice on a dashboard:
	// something is receiving canary traffic, or a slot is down.
	canarying := 0
	for i := range apps {
		if apps[i].CanaryWeight > 0 {
			canarying++
			overview.Warnings = append(overview.Warnings,
				apps[i].Name+" 正在灰度中，"+strconv.Itoa(apps[i].CanaryWeight)+"% 流量在 "+apps[i].IdleSlot()+" 槽位")
		}
	}
	overview.Counts["canarying"] = canarying

	jobs, err := s.store.ListCronJobs(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	overview.Counts["cron_jobs"] = len(jobs)
	failing := 0
	for i := range jobs {
		if jobs[i].LastRun != nil && jobs[i].LastRun.Status != "success" && jobs[i].LastRun.Status != "running" {
			failing++
		}
	}
	overview.Counts["cron_failing"] = failing

	if recent, err := s.store.ListAudit(r.Context(), 15); err == nil {
		overview.Recent = recent
	}

	if runtime.GOOS != "linux" {
		overview.Warnings = append(overview.Warnings,
			"当前不是 Linux，systemd 相关功能不可用（仅适合本地开发调试）")
	}

	writeJSON(w, http.StatusOK, overview)
}

func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request) {
	entries, err := s.store.ListAudit(r.Context(), queryInt(r, "limit", 100))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

func (s *Server) handlePanelUpdateStatus(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.selfUpdate == nil {
		writeJSON(w, http.StatusOK, selfupdate.Status{
			CurrentVersion: s.version,
			Platform:       runtime.GOOS,
			Arch:           runtime.GOARCH,
			Reason:         "面板自动更新服务未初始化",
			ServiceName:    "panel",
		})
		return
	}
	writeJSON(w, http.StatusOK, s.selfUpdate.Status())
}

func (s *Server) handlePanelUpdate(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFrom(r.Context())
	if user == nil || user.Role != "admin" {
		writeErr(w, http.StatusForbidden, "只有管理员可以更新 Panel")
		return
	}
	if s.selfUpdate == nil {
		writeErr(w, http.StatusServiceUnavailable, "面板自动更新服务未初始化")
		return
	}

	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || !strings.HasPrefix(mediaType, "multipart/") || params["boundary"] == "" {
		writeErr(w, http.StatusBadRequest, "请使用 multipart/form-data 上传 Panel 可执行文件")
		return
	}
	reader := multipart.NewReader(r.Body, params["boundary"])
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			s.fail(w, err)
			return
		}
		if part.FormName() != "file" {
			part.Close()
			continue
		}
		candidate, err := s.selfUpdate.StageAndApply(r.Context(), part.FileName(), part)
		part.Close()
		if err != nil {
			s.audit(r, "panel.update", part.FileName(), err.Error(), false)
			s.fail(w, err)
			return
		}
		s.audit(r, "panel.update", candidate.Version,
			"更新已校验并排队，sha256="+candidate.SHA256[:16], true)
		writeJSON(w, http.StatusAccepted, map[string]any{
			"scheduled": true,
			"candidate": candidate,
			"message":   "更新已上传并通过校验，Panel 即将重启",
		})
		return
	}
	writeErr(w, http.StatusBadRequest, "缺少 file 字段")
}

// ---------------------------------------------------------------- terminal

func (s *Server) handleListTerminalSessions(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"sessions": s.terminal.List(),
		"enabled":  s.terminal.Enabled(),
	})
}

type createTerminalSessionRequest struct {
	Name string `json:"name"`
}

func (s *Server) handleCreateTerminalSession(w http.ResponseWriter, r *http.Request) {
	var req createTerminalSessionRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, err)
		return
	}
	sess, err := s.terminal.Create(r.Context(), req.Name, auth.Actor(r.Context()))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, sess.Info())
}

func (s *Server) handleRenameTerminalSession(w http.ResponseWriter, r *http.Request) {
	var req createTerminalSessionRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, err)
		return
	}
	if err := s.terminal.Rename(r.PathValue("id"), req.Name); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleKillTerminalSession(w http.ResponseWriter, r *http.Request) {
	if err := s.terminal.Kill(r.Context(), r.PathValue("id"), auth.Actor(r.Context())); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleTerminalAttach is the WebSocket upgrade. The session must already
// exist: creating one here would mean a dropped connection silently spawns a
// second shell every time the browser retries.
func (s *Server) handleTerminalAttach(w http.ResponseWriter, r *http.Request) {
	s.terminal.Attach(w, r, r.URL.Query().Get("session"), auth.Actor(r.Context()))
}

// ---------------------------------------------------------------- /proc

// readLoadAvg returns nil on platforms without /proc, and the UI hides the
// widget rather than showing three zeros that look like an idle machine.
func readLoadAvg() []float64 {
	data, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return nil
	}
	fields := strings.Fields(string(data))
	if len(fields) < 3 {
		return nil
	}
	out := make([]float64, 0, 3)
	for _, f := range fields[:3] {
		v, err := strconv.ParseFloat(f, 64)
		if err != nil {
			return nil
		}
		out = append(out, v)
	}
	return out
}

func readUptime() float64 {
	data, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(data))
	if len(fields) == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(fields[0], 64)
	return v
}

// readMemory reports used memory as total-available, which is what "how much
// room is left" actually means on Linux; total-free would count the page cache
// as used and permanently read ~95%.
func readMemory() diskOrMem {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return diskOrMem{}
	}
	values := map[string]int64{}
	for line := range strings.SplitSeq(string(data), "\n") {
		key, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		kb, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil {
			continue
		}
		values[key] = kb * 1024
	}

	total := values["MemTotal"]
	available := values["MemAvailable"]
	if total == 0 {
		return diskOrMem{}
	}
	used := total - available
	return diskOrMem{
		TotalBytes: total,
		UsedBytes:  used,
		Percent:    float64(used) / float64(total) * 100,
		Available:  true,
	}
}

func readDisk(path string) diskOrMem {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return diskOrMem{}
	}
	blockSize := int64(stat.Bsize)
	total := int64(stat.Blocks) * blockSize
	// Bavail, not Bfree: the reserved-for-root blocks are not space this panel
	// can use, and reporting them as free overstates headroom.
	free := int64(stat.Bavail) * blockSize
	if total == 0 {
		return diskOrMem{}
	}
	used := total - free
	return diskOrMem{
		TotalBytes: total,
		UsedBytes:  used,
		Percent:    float64(used) / float64(total) * 100,
		Available:  true,
	}
}
