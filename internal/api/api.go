// Package api wires every subsystem to an HTTP route and serves the embedded
// SPA. Routing uses net/http's own pattern matching (Go 1.22+) rather than a
// third-party router: the panel has a few dozen routes and no need for
// middleware chains beyond auth.
package api

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/xinjiyuan97/deployment/internal/agent"
	"github.com/xinjiyuan97/deployment/internal/auth"
	"github.com/xinjiyuan97/deployment/internal/config"
	"github.com/xinjiyuan97/deployment/internal/deploy"
	"github.com/xinjiyuan97/deployment/internal/installer"
	"github.com/xinjiyuan97/deployment/internal/nginxcfg"
	"github.com/xinjiyuan97/deployment/internal/scheduler"
	"github.com/xinjiyuan97/deployment/internal/selfupdate"
	"github.com/xinjiyuan97/deployment/internal/store"
	"github.com/xinjiyuan97/deployment/internal/systemsettings"
	"github.com/xinjiyuan97/deployment/internal/terminal"
)

type Server struct {
	cfg        config.Config
	store      *store.Store
	auth       *auth.Service
	nginx      *nginxcfg.Manager
	nginxMon   *nginxcfg.Monitor
	deploy     *deploy.Service
	installer  *installer.Service
	settings   *systemsettings.Service
	scheduler  *scheduler.Scheduler
	terminal   *terminal.Service
	agent      *agent.Runner
	selfUpdate *selfupdate.Service
	version    string
	log        *slog.Logger
	assets     http.Handler

	oauthMu     sync.Mutex
	oauthStates map[string]oauthState
}

type Options struct {
	Config       config.Config
	Store        *store.Store
	Auth         *auth.Service
	Nginx        *nginxcfg.Manager
	NginxMonitor *nginxcfg.Monitor
	Deploy       *deploy.Service
	Installer    *installer.Service
	Settings     *systemsettings.Service
	Scheduler    *scheduler.Scheduler
	Terminal     *terminal.Service
	Agent        *agent.Runner
	SelfUpdate   *selfupdate.Service
	Version      string
	Logger       *slog.Logger
	Assets       http.Handler
}

func New(o Options) *Server {
	return &Server{
		cfg: o.Config, store: o.Store, auth: o.Auth, nginx: o.Nginx,
		nginxMon: o.NginxMonitor, installer: o.Installer, settings: o.Settings,
		deploy: o.Deploy, scheduler: o.Scheduler, terminal: o.Terminal,
		agent: o.Agent, selfUpdate: o.SelfUpdate, version: o.Version,
		log: o.Logger, assets: o.Assets,
		oauthStates: make(map[string]oauthState),
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	// Unauthenticated: everything needed to render the login screen.
	mux.HandleFunc("GET /api/health", s.handleHealth)
	mux.HandleFunc("GET /api/bootstrap", s.handleBootstrap)
	mux.HandleFunc("POST /api/auth/login", s.handleLogin)
	mux.HandleFunc("POST /api/auth/2fa/verify", s.handleVerifyTwoFactorLogin)
	mux.HandleFunc("GET /api/auth/oauth/providers", s.handleOAuthProviders)
	mux.HandleFunc("GET /api/auth/oauth/{provider}/start", s.handleOAuthStart)
	mux.HandleFunc("GET /api/auth/oauth/{provider}/callback", s.handleOAuthCallback)
	mux.HandleFunc("POST /api/auth/setup", s.handleSetup)

	api := http.NewServeMux()
	api.HandleFunc("POST /api/auth/logout", s.handleLogout)
	api.HandleFunc("GET /api/auth/me", s.handleMe)
	api.HandleFunc("POST /api/auth/password", s.handleChangePassword)
	api.HandleFunc("GET /api/auth/2fa", s.handleTwoFactorStatus)
	api.HandleFunc("POST /api/auth/2fa/setup", s.handleTwoFactorSetup)
	api.HandleFunc("POST /api/auth/2fa/enable", s.handleTwoFactorEnable)
	api.HandleFunc("POST /api/auth/2fa/disable", s.handleTwoFactorDisable)

	api.HandleFunc("GET /api/system/overview", s.handleSystemOverview)
	api.HandleFunc("GET /api/system/audit", s.handleAudit)
	api.HandleFunc("GET /api/system/installers", s.handleInstallers)
	api.HandleFunc("POST /api/system/installers/{id}", s.handleStartInstall)
	api.HandleFunc("GET /api/system/install-jobs/{id}", s.handleInstallJob)
	api.HandleFunc("GET /api/system/update", s.handlePanelUpdateStatus)
	api.HandleFunc("POST /api/system/update", s.handlePanelUpdate)

	api.HandleFunc("GET /api/settings/features", s.handleFeatureSettings)
	api.HandleFunc("PUT /api/settings/features", s.handleSaveFeatureSettings)
	api.HandleFunc("GET /api/settings/oauth", s.handleOAuthSettings)
	api.HandleFunc("PUT /api/settings/oauth", s.handleSaveOAuthSettings)
	api.HandleFunc("GET /api/settings/smtp", s.handleSMTPSettings)
	api.HandleFunc("PUT /api/settings/smtp", s.handleSaveSMTPSettings)
	api.HandleFunc("POST /api/settings/smtp/test", s.handleTestSMTP)

	api.HandleFunc("GET /api/nginx/files", s.handleNginxFiles)
	api.HandleFunc("GET /api/nginx/file", s.handleNginxReadFile)
	api.HandleFunc("PUT /api/nginx/file", s.handleNginxWriteFile)
	api.HandleFunc("DELETE /api/nginx/file", s.handleNginxDeleteFile)
	api.HandleFunc("POST /api/nginx/parse", s.handleNginxParse)
	api.HandleFunc("POST /api/nginx/render", s.handleNginxRender)
	api.HandleFunc("POST /api/nginx/test", s.handleNginxTest)
	api.HandleFunc("POST /api/nginx/reload", s.handleNginxReload)
	api.HandleFunc("GET /api/nginx/status", s.handleNginxStatus)
	api.HandleFunc("GET /api/nginx/logs", s.handleNginxLogs)
	api.HandleFunc("GET /api/nginx/backups", s.handleNginxBackups)
	api.HandleFunc("GET /api/nginx/backups/{id}", s.handleNginxBackup)
	api.HandleFunc("POST /api/nginx/backups/{id}/restore", s.handleNginxRestore)

	api.HandleFunc("GET /api/apps", s.handleListApps)
	api.HandleFunc("POST /api/apps", s.handleCreateApp)
	api.HandleFunc("GET /api/apps/{name}", s.handleGetApp)
	api.HandleFunc("PATCH /api/apps/{name}", s.handleUpdateApp)
	api.HandleFunc("DELETE /api/apps/{name}", s.handleDeleteApp)
	api.HandleFunc("POST /api/apps/{name}/releases", s.handleUploadRelease)
	api.HandleFunc("DELETE /api/apps/{name}/releases/{id}", s.handleDeleteRelease)
	api.HandleFunc("POST /api/apps/{name}/deploy", s.handleDeploy)
	api.HandleFunc("POST /api/apps/{name}/canary", s.handleCanary)
	api.HandleFunc("POST /api/apps/{name}/promote", s.handlePromote)
	api.HandleFunc("POST /api/apps/{name}/rollback", s.handleRollback)
	api.HandleFunc("POST /api/apps/{name}/slots/{slot}/control", s.handleSlotControl)
	api.HandleFunc("GET /api/apps/{name}/slots/{slot}/logs", s.handleSlotLogs)
	api.HandleFunc("GET /api/apps/{name}/deployments", s.handleDeployments)
	api.HandleFunc("GET /api/apps/{name}/nginx-preview", s.handleNginxPreview)

	api.HandleFunc("GET /api/cron", s.handleListCron)
	api.HandleFunc("POST /api/cron", s.handleCreateCron)
	api.HandleFunc("PATCH /api/cron/{id}", s.handleUpdateCron)
	api.HandleFunc("DELETE /api/cron/{id}", s.handleDeleteCron)
	api.HandleFunc("POST /api/cron/{id}/run", s.handleRunCron)
	api.HandleFunc("GET /api/cron/{id}/runs", s.handleCronRuns)

	api.HandleFunc("GET /api/agent/settings", s.handleAgentSettings)
	api.HandleFunc("PUT /api/agent/settings", s.handleSaveAgentSettings)
	api.HandleFunc("POST /api/agent/chat", s.handleAgentChat)
	api.HandleFunc("GET /api/agent/conversations/{id}", s.handleGetConversation)
	api.HandleFunc("DELETE /api/agent/conversations/{id}", s.handleDeleteConversation)

	// Terminal sessions outlive the connections attached to them, so their
	// lifecycle is plain REST; only the attach is a WebSocket.
	api.HandleFunc("GET /api/terminal/sessions", s.handleListTerminalSessions)
	api.HandleFunc("POST /api/terminal/sessions", s.handleCreateTerminalSession)
	api.HandleFunc("PATCH /api/terminal/sessions/{id}", s.handleRenameTerminalSession)
	api.HandleFunc("DELETE /api/terminal/sessions/{id}", s.handleKillTerminalSession)

	mux.Handle("/api/", s.auth.Require(api))

	// The terminal upgrade takes its CSRF token from the query string, because
	// the browser WebSocket API cannot set request headers.
	ws := http.NewServeMux()
	ws.HandleFunc("GET /api/terminal/ws", s.handleTerminalAttach)
	mux.Handle("/api/terminal/ws", s.auth.RequireWS(ws))

	mux.Handle("/", s.assets)

	return securityHeaders(mux)
}

// securityHeaders applies the same defensive headers to every response,
// including the SPA. The CSP is tight but has to allow inline styles: xterm.js
// and the chat component both set element styles directly.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Content-Security-Policy",
			"default-src 'self'; "+
				"img-src 'self' data: blob:; "+
				"style-src 'self' 'unsafe-inline'; "+
				"font-src 'self' data:; "+
				"connect-src 'self' ws: wss:; "+
				"frame-ancestors 'none'; "+
				"base-uri 'self'; "+
				"form-action 'self'")
		next.ServeHTTP(w, r)
	})
}

// ---------------------------------------------------------------- helpers

func writeJSON(w http.ResponseWriter, code int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	if payload == nil {
		return
	}
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		// The status line is already out; all that is left is a log line.
		slog.Debug("write json response", "error", err)
	}
}

type errorBody struct {
	Error  string `json:"error"`
	Detail string `json:"detail,omitempty"`
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, errorBody{Error: msg})
}

// fail maps a domain error onto a status code. Not-found and validation errors
// are the common cases; everything else is a 500 with the message preserved,
// because in a single-operator tool hiding the cause helps nobody.
func (s *Server) fail(w http.ResponseWriter, err error) {
	switch {
	case err == nil:
		return
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "资源不存在")
	case errors.Is(err, nginxcfg.ErrOutsideManagedDirs):
		writeErr(w, http.StatusForbidden, err.Error())
	default:
		writeErr(w, http.StatusBadRequest, err.Error())
	}
}

// Body size ceilings.
//
// The default covers a large nginx config pasted into the editor. The chat
// endpoint needs far more headroom: attachments arrive as base64 data URLs, so
// the composer's own limit of 4 files × 4 MiB lands at roughly 21 MiB on the
// wire before any JSON overhead. A ceiling below that truncates the body and
// surfaces as a JSON parse error, which says nothing about the real cause.
const (
	defaultMaxBodyBytes = 8 << 20
	chatMaxBodyBytes    = 32 << 20
)

// decode parses a JSON body, rejecting unknown fields.
//
// Strictness is deliberate for the panel's own forms: a typo'd field name would
// otherwise be silently dropped and the operator would see a save that "worked"
// and changed nothing.
func decode(r *http.Request, dst any) error {
	return decodeWith(r, dst, true, defaultMaxBodyBytes)
}

// decodeLenient is for payloads the panel does not fully own. @agent-chat/core
// posts complete ChatMessage objects — id, createdAt, status, reactions,
// metadata — of which the server models only role and parts. Rejecting the rest
// would make every chat request a 400.
func decodeLenient(r *http.Request, dst any, maxBytes int64) error {
	return decodeWith(r, dst, false, maxBytes)
}

func decodeWith(r *http.Request, dst any, strict bool, maxBytes int64) error {
	body := io.LimitReader(r.Body, maxBytes)
	dec := json.NewDecoder(body)
	if strict {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(dst); err != nil {
		return errors.New("请求体解析失败: " + err.Error())
	}
	return nil
}

func pathInt(r *http.Request, name string) (int64, error) {
	return strconv.ParseInt(r.PathValue(name), 10, 64)
}

func queryInt(r *http.Request, name string, def int) int {
	v := r.URL.Query().Get(name)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}

func (s *Server) audit(r *http.Request, action, target, detail string, ok bool) {
	s.store.Audit(r.Context(), store.AuditEntry{
		Actor:  auth.Actor(r.Context()),
		Action: action,
		Target: target,
		Detail: detail,
		OK:     ok,
		IP:     auth.ClientIP(r),
	})
}

func slotParam(r *http.Request) (string, error) {
	slot := strings.ToLower(r.PathValue("slot"))
	if slot != store.SlotBlue && slot != store.SlotGreen {
		return "", errors.New("槽位必须是 blue 或 green")
	}
	return slot, nil
}
