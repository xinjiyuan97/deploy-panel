package api

import (
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"

	"github.com/xinjiyuan97/deployment/internal/auth"
	"github.com/xinjiyuan97/deployment/internal/deploy"
	"github.com/xinjiyuan97/deployment/internal/store"
)

func (s *Server) handleListApps(w http.ResponseWriter, r *http.Request) {
	apps, err := s.store.ListApps(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}

	// Health probes cost a round trip each; the list view skips them and the
	// detail view runs them. A dashboard that takes three seconds because it is
	// probing twelve ports is a dashboard nobody leaves open.
	withHealth := r.URL.Query().Get("health") == "1"

	views := make([]*deploy.AppView, 0, len(apps))
	for i := range apps {
		view, err := s.deploy.View(r.Context(), &apps[i], withHealth)
		if err != nil {
			s.fail(w, err)
			return
		}
		views = append(views, view)
	}
	writeJSON(w, http.StatusOK, map[string]any{"apps": views})
}

func (s *Server) app(r *http.Request) (*store.App, error) {
	return s.store.AppByName(r.Context(), r.PathValue("name"))
}

func (s *Server) handleGetApp(w http.ResponseWriter, r *http.Request) {
	app, err := s.app(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	view, err := s.deploy.View(r.Context(), app, true)
	if err != nil {
		s.fail(w, err)
		return
	}
	deployments, err := s.store.ListDeployments(r.Context(), app.ID, 20)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"app": view, "deployments": deployments})
}

type createAppRequest struct {
	Name         string `json:"name"`
	Description  string `json:"description"`
	ExecArgs     string `json:"exec_args"`
	Env          string `json:"env"`
	Workdir      string `json:"workdir"`
	PortEnv      string `json:"port_env"`
	HealthPath   string `json:"health_path"`
	Domain       string `json:"domain"`
	UpstreamName string `json:"upstream_name"`
	CanaryHeader string `json:"canary_header"`
	ManageNginx  bool   `json:"manage_nginx"`
}

func (s *Server) handleCreateApp(w http.ResponseWriter, r *http.Request) {
	var req createAppRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, err)
		return
	}
	app, err := s.deploy.CreateApp(r.Context(), deploy.CreateAppInput(req), auth.Actor(r.Context()))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, app)
}

type updateAppRequest struct {
	Description  *string `json:"description"`
	ExecArgs     *string `json:"exec_args"`
	Env          *string `json:"env"`
	Workdir      *string `json:"workdir"`
	PortEnv      *string `json:"port_env"`
	HealthPath   *string `json:"health_path"`
	Domain       *string `json:"domain"`
	UpstreamName *string `json:"upstream_name"`
	CanaryHeader *string `json:"canary_header"`
	ManageNginx  *bool   `json:"manage_nginx"`
}

// handleUpdateApp patches only the fields present in the body. Pointers rather
// than a full replace so the UI can save one field without having to send back
// everything it did not touch.
func (s *Server) handleUpdateApp(w http.ResponseWriter, r *http.Request) {
	app, err := s.app(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	var req updateAppRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, err)
		return
	}

	assign(&app.Description, req.Description)
	assign(&app.ExecArgs, req.ExecArgs)
	assign(&app.Env, req.Env)
	assign(&app.Workdir, req.Workdir)
	assign(&app.PortEnv, req.PortEnv)
	assign(&app.HealthPath, req.HealthPath)
	assign(&app.Domain, req.Domain)
	assign(&app.UpstreamName, req.UpstreamName)
	assign(&app.CanaryHeader, req.CanaryHeader)
	if req.ManageNginx != nil {
		app.ManageNginx = *req.ManageNginx
	}

	if err := s.store.UpdateApp(r.Context(), app); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, "app.update", app.Name, "", true)

	// Config that feeds the generated nginx file has changed; regenerate so the
	// file on disk never lags behind what the UI shows.
	if app.ManageNginx {
		if err := s.deploy.SetCanaryWeight(r.Context(), app, app.CanaryWeight, auth.Actor(r.Context())); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"app": app, "nginx_warning": err.Error()})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"app": app})
}

func assign(dst *string, src *string) {
	if src != nil {
		*dst = strings.TrimSpace(*src)
	}
}

func (s *Server) handleDeleteApp(w http.ResponseWriter, r *http.Request) {
	app, err := s.app(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	purge := r.URL.Query().Get("purge") == "1"
	if err := s.deploy.DeleteApp(r.Context(), app, purge, auth.Actor(r.Context())); err != nil {
		// The app row is gone even when cleanup partially failed, so this is a
		// warning rather than an error the UI should treat as "nothing happened".
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "warning": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ---------------------------------------------------------------- releases

// handleUploadRelease streams a multipart binary to disk without buffering it
// in memory. mime/multipart's Reader is used directly instead of
// ParseMultipartForm, which would spool a 300MB binary through a temp file
// first and double the disk write.
func (s *Server) handleUploadRelease(w http.ResponseWriter, r *http.Request) {
	app, err := s.app(r)
	if err != nil {
		s.fail(w, err)
		return
	}

	contentType := r.Header.Get("Content-Type")
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil || !strings.HasPrefix(mediaType, "multipart/") {
		writeErr(w, http.StatusBadRequest, "请使用 multipart/form-data 上传")
		return
	}

	reader := multipart.NewReader(r.Body, params["boundary"])
	var (
		version    string
		notes      string
		entrypoint string
		uploaded   *store.Release
	)

	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			s.fail(w, err)
			return
		}

		switch part.FormName() {
		case "version":
			version = readSmall(part)
		case "notes":
			notes = readSmall(part)
		case "entrypoint":
			entrypoint = readSmall(part)
		case "file":
			// The file part must come last so its metadata is already known.
			uploaded, err = s.deploy.SaveReleaseWithEntrypoint(r.Context(), app, version, part.FileName(),
				entrypoint, notes, auth.Actor(r.Context()), part)
			part.Close()
			if err != nil {
				s.audit(r, "release.upload", app.Name, err.Error(), false)
				s.fail(w, err)
				return
			}
		default:
			part.Close()
		}
	}

	if uploaded == nil {
		writeErr(w, http.StatusBadRequest, "缺少 file 字段")
		return
	}
	writeJSON(w, http.StatusCreated, uploaded)
}

func readSmall(r io.Reader) string {
	b, _ := io.ReadAll(io.LimitReader(r, 4096))
	return strings.TrimSpace(string(b))
}

func (s *Server) handleDeleteRelease(w http.ResponseWriter, r *http.Request) {
	app, err := s.app(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	id, err := pathInt(r, "id")
	if err != nil {
		s.fail(w, err)
		return
	}
	release, err := s.store.ReleaseByID(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if release.AppID != app.ID {
		writeErr(w, http.StatusNotFound, "该版本不属于此应用")
		return
	}
	if err := s.deploy.DeleteRelease(r.Context(), app, release, auth.Actor(r.Context())); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ---------------------------------------------------------------- rollout

type deployRequest struct {
	ReleaseID       int64  `json:"release_id"`
	Slot            string `json:"slot"`
	CanaryWeight    *int   `json:"canary_weight"`
	SkipHealthCheck bool   `json:"skip_health_check"`
}

func (s *Server) handleDeploy(w http.ResponseWriter, r *http.Request) {
	app, err := s.app(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	var req deployRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, err)
		return
	}
	release, err := s.store.ReleaseByID(r.Context(), req.ReleaseID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if release.AppID != app.ID {
		writeErr(w, http.StatusBadRequest, "该版本不属于此应用")
		return
	}

	// -1 means "leave the weight where it is"; the default for a fresh canary
	// deploy is 0, i.e. start it up but send it nothing until asked.
	weight := 0
	if req.CanaryWeight != nil {
		weight = *req.CanaryWeight
	}

	result, err := s.deploy.Deploy(r.Context(), app, release, deploy.DeployOptions{
		Slot:            req.Slot,
		CanaryWeight:    weight,
		SkipHealthCheck: req.SkipHealthCheck,
	}, auth.Actor(r.Context()))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "result": result})
		return
	}
	writeJSON(w, http.StatusOK, result)
}

type canaryRequest struct {
	Weight int `json:"weight"`
}

func (s *Server) handleCanary(w http.ResponseWriter, r *http.Request) {
	app, err := s.app(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	var req canaryRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, err)
		return
	}
	if err := s.deploy.SetCanaryWeight(r.Context(), app, req.Weight, auth.Actor(r.Context())); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "canary_weight": req.Weight})
}

func (s *Server) handlePromote(w http.ResponseWriter, r *http.Request) {
	app, err := s.app(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := s.deploy.Promote(r.Context(), app, auth.Actor(r.Context())); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "active_slot": app.ActiveSlot})
}

func (s *Server) handleRollback(w http.ResponseWriter, r *http.Request) {
	app, err := s.app(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := s.deploy.Rollback(r.Context(), app, auth.Actor(r.Context())); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "canary_weight": 0})
}

type controlRequest struct {
	Action string `json:"action"`
}

func (s *Server) handleSlotControl(w http.ResponseWriter, r *http.Request) {
	app, err := s.app(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	slot, err := slotParam(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	var req controlRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, err)
		return
	}
	out, err := s.deploy.Control(r.Context(), app, slot, req.Action, auth.Actor(r.Context()))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "output": out})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": out})
}

func (s *Server) handleSlotLogs(w http.ResponseWriter, r *http.Request) {
	app, err := s.app(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	slot, err := slotParam(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	out, logErr := s.deploy.Logs(r.Context(), app, slot, queryInt(r, "lines", 300))
	resp := map[string]any{"logs": out}
	if logErr != nil {
		resp["error"] = logErr.Error()
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleDeployments(w http.ResponseWriter, r *http.Request) {
	app, err := s.app(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	deployments, err := s.store.ListDeployments(r.Context(), app.ID, queryInt(r, "limit", 50))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deployments": deployments})
}

// handleNginxPreview renders the config the panel would write at a given
// weight, so the canary slider can show the exact upstream block before the
// operator commits to it.
func (s *Server) handleNginxPreview(w http.ResponseWriter, r *http.Request) {
	app, err := s.app(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	weight := queryInt(r, "weight", app.CanaryWeight)
	writeJSON(w, http.StatusOK, map[string]any{
		"path":    s.nginxAppPath(app.Name),
		"content": s.deploy.PreviewConfig(app, weight),
		"weight":  weight,
	})
}

func (s *Server) nginxAppPath(name string) string {
	return fmt.Sprintf("%s", s.nginx.AppConfigPath(name))
}
