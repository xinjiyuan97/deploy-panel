package api

import (
	"net/http"
	"strings"

	"github.com/xinjiyuan97/deployment/internal/auth"
	"github.com/xinjiyuan97/deployment/internal/scheduler"
	"github.com/xinjiyuan97/deployment/internal/store"
)

func (s *Server) handleListCron(w http.ResponseWriter, r *http.Request) {
	jobs, err := s.store.ListCronJobs(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	for i := range jobs {
		jobs[i].NextRun = s.scheduler.NextRun(&jobs[i])
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": jobs})
}

type cronRequest struct {
	Name       string `json:"name"`
	Schedule   string `json:"schedule"`
	Command    string `json:"command"`
	Workdir    string `json:"workdir"`
	Env        string `json:"env"`
	TimeoutSec int    `json:"timeout_sec"`
	Enabled    bool   `json:"enabled"`
}

func (s *Server) handleCreateCron(w http.ResponseWriter, r *http.Request) {
	var req cronRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, err)
		return
	}
	if err := validateCron(req); err != nil {
		s.fail(w, err)
		return
	}

	job, err := s.store.CreateCronJob(r.Context(), &store.CronJob{
		Name:       strings.TrimSpace(req.Name),
		Schedule:   strings.TrimSpace(req.Schedule),
		Command:    req.Command,
		Workdir:    req.Workdir,
		Env:        req.Env,
		TimeoutSec: orDefault(req.TimeoutSec, 300),
		Enabled:    req.Enabled,
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := s.scheduler.Reload(r.Context()); err != nil {
		s.log.Warn("reload scheduler", "error", err)
	}
	s.audit(r, "cron.create", job.Name, job.Schedule, true)
	job.NextRun = s.scheduler.NextRun(job)
	writeJSON(w, http.StatusCreated, job)
}

func (s *Server) handleUpdateCron(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt(r, "id")
	if err != nil {
		s.fail(w, err)
		return
	}
	job, err := s.store.CronJobByID(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}

	var req cronRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, err)
		return
	}
	if err := validateCron(req); err != nil {
		s.fail(w, err)
		return
	}

	job.Name = strings.TrimSpace(req.Name)
	job.Schedule = strings.TrimSpace(req.Schedule)
	job.Command = req.Command
	job.Workdir = req.Workdir
	job.Env = req.Env
	job.TimeoutSec = orDefault(req.TimeoutSec, 300)
	job.Enabled = req.Enabled

	if err := s.store.UpdateCronJob(r.Context(), job); err != nil {
		s.fail(w, err)
		return
	}
	if err := s.scheduler.Reload(r.Context()); err != nil {
		s.log.Warn("reload scheduler", "error", err)
	}
	s.audit(r, "cron.update", job.Name, job.Schedule, true)
	job.NextRun = s.scheduler.NextRun(job)
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) handleDeleteCron(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt(r, "id")
	if err != nil {
		s.fail(w, err)
		return
	}
	job, err := s.store.CronJobByID(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := s.store.DeleteCronJob(r.Context(), id); err != nil {
		s.fail(w, err)
		return
	}
	if err := s.scheduler.Reload(r.Context()); err != nil {
		s.log.Warn("reload scheduler", "error", err)
	}
	s.audit(r, "cron.delete", job.Name, "", true)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleRunCron triggers a job out of band and blocks until it finishes, so the
// UI can show the output immediately rather than polling for a run that may
// have taken 200ms.
func (s *Server) handleRunCron(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt(r, "id")
	if err != nil {
		s.fail(w, err)
		return
	}
	job, err := s.store.CronJobByID(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	run, err := s.scheduler.RunNow(r.Context(), job, auth.Actor(r.Context()))
	if err != nil {
		s.fail(w, err)
		return
	}
	// No audit entry here: the scheduler records every run itself, tagged
	// "manual:<user>". Writing a second one from the handler would double every
	// manually triggered job in the audit log.
	writeJSON(w, http.StatusOK, run)
}

func (s *Server) handleCronRuns(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt(r, "id")
	if err != nil {
		s.fail(w, err)
		return
	}
	runs, err := s.store.ListCronRuns(r.Context(), id, queryInt(r, "limit", 30))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func validateCron(req cronRequest) error {
	if strings.TrimSpace(req.Name) == "" {
		return errString("任务名不能为空")
	}
	if strings.TrimSpace(req.Command) == "" {
		return errString("命令不能为空")
	}
	// Parsing here means a bad expression is rejected at save time with the
	// parser's own message, instead of silently never firing.
	if _, err := scheduler.ParseSchedule(strings.TrimSpace(req.Schedule)); err != nil {
		return errString("cron 表达式无效: " + err.Error())
	}
	if req.TimeoutSec < 0 || req.TimeoutSec > 86400 {
		return errString("超时时间需在 0-86400 秒之间")
	}
	return nil
}

type errString string

func (e errString) Error() string { return string(e) }

func orDefault(v, def int) int {
	if v <= 0 {
		return def
	}
	return v
}
