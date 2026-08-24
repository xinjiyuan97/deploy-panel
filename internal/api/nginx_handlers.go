package api

import (
	"net/http"
	"path/filepath"
	"strings"

	"github.com/xinjiyuan97/deployment/internal/auth"
	"github.com/xinjiyuan97/deployment/internal/nginxcfg"
)

type nginxFileView struct {
	nginxcfg.FileEntry
	Summary nginxcfg.FileSummary `json:"summary"`
	// PanelOwned marks the files the panel regenerates for canary routing.
	// Editing one by hand is legal but pointless; the UI warns instead of
	// blocking, because "the panel won't let me" is worse than a warning.
	PanelOwned bool `json:"panel_owned"`
}

func (s *Server) handleNginxFiles(w http.ResponseWriter, r *http.Request) {
	files, err := s.nginx.List()
	if err != nil {
		s.fail(w, err)
		return
	}

	out := make([]nginxFileView, 0, len(files))
	for _, f := range files {
		view := nginxFileView{
			FileEntry:  f,
			PanelOwned: strings.HasPrefix(filepath.Base(f.Path), "panel-"),
		}
		if content, err := s.nginx.ReadFile(f.Path); err == nil {
			view.Summary = nginxcfg.Summarize(content)
		}
		out = append(out, view)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"files":        out,
		"managed_dirs": s.nginx.ManagedDirs(),
		"main_conf":    s.cfg.Nginx.MainConf,
	})
}

func (s *Server) handleNginxReadFile(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	content, err := s.nginx.ReadFile(path)
	if err != nil {
		s.fail(w, err)
		return
	}
	parsed := nginxcfg.Parse(content)
	writeJSON(w, http.StatusOK, map[string]any{
		"path":        path,
		"content":     content,
		"tree":        parsed.Nodes,
		"parse_error": parsed.Error,
		"summary":     nginxcfg.Summarize(content),
		"panel_owned": strings.HasPrefix(filepath.Base(path), "panel-"),
	})
}

type writeFileRequest struct {
	Path string `json:"path"`
	// Exactly one of Content or Tree is used. The form editor sends a tree; the
	// text editor sends content. Rendering happens server-side so both paths go
	// through the same validate-backup-write-test-rollback sequence.
	Content string          `json:"content"`
	Tree    []nginxcfg.Node `json:"tree"`
	UseTree bool            `json:"use_tree"`
	Reload  bool            `json:"reload"`
	Note    string          `json:"note"`
}

func (s *Server) handleNginxWriteFile(w http.ResponseWriter, r *http.Request) {
	var req writeFileRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, err)
		return
	}

	content := req.Content
	if req.UseTree {
		if err := nginxcfg.Validate(req.Tree); err != nil {
			s.fail(w, err)
			return
		}
		content = nginxcfg.Render(req.Tree)
	}

	res, err := s.nginx.WriteFile(r.Context(), req.Path, content,
		auth.Actor(r.Context()), req.Note, req.Reload)
	if err != nil {
		s.audit(r, "nginx.write", req.Path, err.Error(), false)
		// The result carries the nginx -t output, which is the useful part.
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error":  err.Error(),
			"result": res,
		})
		return
	}
	s.audit(r, "nginx.write", req.Path, req.Note, true)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleNginxDeleteFile(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	if err := s.nginx.DeleteFile(r.Context(), path, auth.Actor(r.Context())); err != nil {
		s.audit(r, "nginx.delete", path, err.Error(), false)
		s.fail(w, err)
		return
	}
	s.audit(r, "nginx.delete", path, "", true)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

type parseRequest struct {
	Content string `json:"content"`
}

func (s *Server) handleNginxParse(w http.ResponseWriter, r *http.Request) {
	var req parseRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, err)
		return
	}
	result := nginxcfg.Parse(req.Content)
	writeJSON(w, http.StatusOK, map[string]any{
		"tree":        result.Nodes,
		"parse_error": result.Error,
		"summary":     nginxcfg.Summarize(req.Content),
	})
}

type renderRequest struct {
	Tree []nginxcfg.Node `json:"tree"`
}

// handleNginxRender turns the form editor's tree back into text without writing
// it, so the UI can show a diff before the operator commits.
func (s *Server) handleNginxRender(w http.ResponseWriter, r *http.Request) {
	var req renderRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, err)
		return
	}
	if err := nginxcfg.Validate(req.Tree); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"content": nginxcfg.Render(req.Tree)})
}

func (s *Server) handleNginxTest(w http.ResponseWriter, r *http.Request) {
	out, err := s.nginx.Test(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"ok": err == nil, "output": out})
}

func (s *Server) handleNginxReload(w http.ResponseWriter, r *http.Request) {
	out, err := s.nginx.Reload(r.Context())
	s.audit(r, "nginx.reload", "", out, err == nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": err == nil, "output": out})
}

func (s *Server) handleNginxStatus(w http.ResponseWriter, r *http.Request) {
	features, err := s.settings.Features(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	if !features.NginxMonitorEnabled {
		writeErr(w, http.StatusForbidden, "Nginx 运行监控尚未启用")
		return
	}
	writeJSON(w, http.StatusOK, s.nginxMon.Status(r.Context()))
}

func (s *Server) handleNginxLogs(w http.ResponseWriter, r *http.Request) {
	features, err := s.settings.Features(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	if !features.NginxMonitorEnabled {
		writeErr(w, http.StatusForbidden, "Nginx 运行监控尚未启用")
		return
	}
	logs, err := s.nginxMon.Logs(r.Context(), r.URL.Query().Get("kind"), queryInt(r, "lines", 200))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, logs)
}

func (s *Server) handleNginxBackups(w http.ResponseWriter, r *http.Request) {
	backups, err := s.store.ListNginxBackups(r.Context(),
		r.URL.Query().Get("path"), queryInt(r, "limit", 30))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"backups": backups})
}

func (s *Server) handleNginxBackup(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt(r, "id")
	if err != nil {
		s.fail(w, err)
		return
	}
	backup, err := s.store.NginxBackupByID(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, backup)
}

func (s *Server) handleNginxRestore(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt(r, "id")
	if err != nil {
		s.fail(w, err)
		return
	}
	res, err := s.nginx.Restore(r.Context(), id, auth.Actor(r.Context()), true)
	if err != nil {
		s.audit(r, "nginx.restore", r.PathValue("id"), err.Error(), false)
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "result": res})
		return
	}
	s.audit(r, "nginx.restore", res.Path, "", true)
	writeJSON(w, http.StatusOK, res)
}
