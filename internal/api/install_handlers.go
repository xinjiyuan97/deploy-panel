package api

import (
	"net/http"

	"github.com/xinjiyuan97/deployment/internal/auth"
)

func (s *Server) handleInstallers(w http.ResponseWriter, r *http.Request) {
	features, err := s.settings.Features(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	jobs, err := s.store.ListInstallJobs(r.Context(), queryInt(r, "limit", 20))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":  features.QuickInstallEnabled,
		"manager":  s.installer.Manager(),
		"packages": s.installer.Catalog(),
		"jobs":     jobs,
	})
}

type startInstallRequest struct {
	Confirm string `json:"confirm"`
}

func (s *Server) handleStartInstall(w http.ResponseWriter, r *http.Request) {
	features, err := s.settings.Features(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	if !features.QuickInstallEnabled {
		writeErr(w, http.StatusForbidden, "快捷安装尚未在设置中启用")
		return
	}
	var req startInstallRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, err)
		return
	}
	job, err := s.installer.Start(r.Context(), r.PathValue("id"), req.Confirm, auth.Actor(r.Context()))
	if err != nil {
		s.audit(r, "system.install.start", r.PathValue("id"), err.Error(), false)
		s.fail(w, err)
		return
	}
	s.audit(r, "system.install.start", job.PackageID, "任务已创建", true)
	writeJSON(w, http.StatusAccepted, job)
}

func (s *Server) handleInstallJob(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt(r, "id")
	if err != nil {
		s.fail(w, err)
		return
	}
	job, err := s.store.InstallJobByID(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, job)
}
