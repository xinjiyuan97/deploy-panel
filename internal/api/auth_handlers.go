package api

import (
	"errors"
	"net/http"
	"runtime"
	"time"

	"github.com/xinjiyuan97/deployment/internal/auth"
	"github.com/xinjiyuan97/deployment/internal/store"
)

type bootstrapResponse struct {
	NeedsSetup bool         `json:"needs_setup"`
	User       *store.User  `json:"user"`
	CSRFToken  string       `json:"csrf_token,omitempty"`
	Features   featureFlags `json:"features"`
}

type featureFlags struct {
	Terminal bool   `json:"terminal"`
	Platform string `json:"platform"`
	// Systemd is false on macOS, where the apps page still renders but its
	// service controls will not work. Saying so up front beats a wall of
	// "systemctl: command not found".
	Systemd bool `json:"systemd"`
}

// handleBootstrap is the first request the SPA makes. It answers three
// questions at once — is there an admin account yet, am I logged in, and which
// features does this host support — so the app can render without a waterfall.
func (s *Server) handleBootstrap(w http.ResponseWriter, r *http.Request) {
	count, err := s.store.CountUsers(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}

	resp := bootstrapResponse{
		NeedsSetup: count == 0,
		Features: featureFlags{
			Terminal: s.terminal.Enabled(),
			Platform: runtime.GOOS,
			Systemd:  runtime.GOOS == "linux",
		},
	}

	// Reuse the auth middleware's logic without the 401: an anonymous visitor
	// gets the same payload minus the user.
	if user, sess, err := s.authenticated(r); err == nil {
		resp.User = user
		resp.CSRFToken = sess.CSRFToken
	}
	writeJSON(w, http.StatusOK, resp)
}

// authenticated is a non-failing variant of the middleware check.
func (s *Server) authenticated(r *http.Request) (*store.User, *store.Session, error) {
	cookie, err := r.Cookie(s.cfg.Session.CookieName)
	if err != nil || cookie.Value == "" {
		return nil, nil, errors.New("no session")
	}
	sess, err := s.store.SessionByID(r.Context(), cookie.Value)
	if err != nil {
		return nil, nil, err
	}
	user, err := s.store.UserByID(r.Context(), sess.UserID)
	if err != nil {
		return nil, nil, err
	}
	return user, sess, nil
}

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type loginResponse struct {
	User           *store.User `json:"user,omitempty"`
	CSRFToken      string      `json:"csrf_token,omitempty"`
	Requires2FA    bool        `json:"requires_2fa,omitempty"`
	ChallengeToken string      `json:"challenge_token,omitempty"`
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, err)
		return
	}

	user, err := s.auth.AuthenticatePassword(r.Context(), req.Username, req.Password, auth.ClientIP(r))
	if err != nil {
		s.store.Audit(r.Context(), store.AuditEntry{
			Actor: req.Username, Action: "auth.login", OK: false,
			Detail: err.Error(), IP: auth.ClientIP(r),
		})
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	if totp, err := s.store.UserTOTP(r.Context(), user.ID); err == nil && totp.Enabled {
		challenge, err := s.auth.NewLoginChallenge(user.ID, auth.ClientIP(r), r.UserAgent())
		if err != nil {
			s.fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, loginResponse{Requires2FA: true, ChallengeToken: challenge})
		return
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.fail(w, err)
		return
	}

	sess, err := s.auth.CreateLoginSession(r.Context(), user, auth.ClientIP(r), r.UserAgent())
	if err != nil {
		s.fail(w, err)
		return
	}

	s.auth.SetSessionCookie(w, sess)
	s.store.Audit(r.Context(), store.AuditEntry{
		Actor: user.Username, Action: "auth.login", OK: true, IP: auth.ClientIP(r),
	})
	writeJSON(w, http.StatusOK, loginResponse{User: user, CSRFToken: sess.CSRFToken})
}

type verifyTwoFactorLoginRequest struct {
	ChallengeToken string `json:"challenge_token"`
	Code           string `json:"code"`
}

func (s *Server) handleVerifyTwoFactorLogin(w http.ResponseWriter, r *http.Request) {
	var req verifyTwoFactorLoginRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, err)
		return
	}
	userID, err := s.auth.ConsumeLoginChallenge(req.ChallengeToken, auth.ClientIP(r), r.UserAgent())
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	totp, err := s.store.UserTOTP(r.Context(), userID)
	if err != nil || !totp.Enabled || !auth.VerifyTOTP(totp.Secret, req.Code, time.Now()) {
		s.store.Audit(r.Context(), store.AuditEntry{
			Actor: "2fa-challenge", Action: "auth.login.2fa", OK: false,
			Detail: auth.ErrInvalidTOTP.Error(), IP: auth.ClientIP(r),
		})
		writeErr(w, http.StatusUnauthorized, auth.ErrInvalidTOTP.Error())
		return
	}
	user, err := s.store.UserByID(r.Context(), userID)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.auth.CompleteLoginChallenge(req.ChallengeToken)
	sess, err := s.auth.CreateLoginSession(r.Context(), user, auth.ClientIP(r), r.UserAgent())
	if err != nil {
		s.fail(w, err)
		return
	}
	s.auth.SetSessionCookie(w, sess)
	s.store.Audit(r.Context(), store.AuditEntry{
		Actor: user.Username, Action: "auth.login", OK: true,
		Detail: "已通过双重验证", IP: auth.ClientIP(r),
	})
	writeJSON(w, http.StatusOK, loginResponse{User: user, CSRFToken: sess.CSRFToken})
}

// handleSetup creates the first admin account. It is unauthenticated by
// necessity and therefore refuses to do anything once any user exists.
func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) {
	count, err := s.store.CountUsers(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	if count > 0 {
		writeErr(w, http.StatusForbidden, "面板已完成初始化")
		return
	}

	var req loginRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, err)
		return
	}
	if err := auth.ValidatePassword(req.Password); err != nil {
		s.fail(w, err)
		return
	}
	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		s.fail(w, err)
		return
	}
	user, err := s.store.CreateUser(r.Context(), req.Username, hash, "admin")
	if err != nil {
		s.fail(w, err)
		return
	}

	sess, err := s.store.CreateSession(r.Context(), user.ID,
		time.Duration(s.cfg.Session.TTL), auth.ClientIP(r), r.UserAgent())
	if err != nil {
		s.fail(w, err)
		return
	}
	s.auth.SetSessionCookie(w, sess)
	s.store.Audit(r.Context(), store.AuditEntry{
		Actor: user.Username, Action: "auth.setup", OK: true, IP: auth.ClientIP(r),
	})
	writeJSON(w, http.StatusOK, loginResponse{User: user, CSRFToken: sess.CSRFToken})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if sess := auth.SessionFrom(r.Context()); sess != nil {
		_ = s.auth.Logout(r.Context(), sess.ID)
	}
	s.auth.ClearSessionCookie(w)
	s.audit(r, "auth.logout", "", "", true)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFrom(r.Context())
	sess := auth.SessionFrom(r.Context())
	writeJSON(w, http.StatusOK, loginResponse{User: user, CSRFToken: sess.CSRFToken})
}

type changePasswordRequest struct {
	OldPassword string `json:"old_password"`
	NewPassword string `json:"new_password"`
}

func (s *Server) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	var req changePasswordRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, err)
		return
	}
	user := auth.UserFrom(r.Context())
	sess := auth.SessionFrom(r.Context())

	if err := s.auth.ChangePassword(r.Context(), user, req.OldPassword, req.NewPassword, sess.ID); err != nil {
		s.audit(r, "auth.password", user.Username, err.Error(), false)
		s.fail(w, err)
		return
	}

	// Every session was invalidated, including this one; clear the cookie so the
	// SPA drops straight to the login screen instead of 401-ing on its next call.
	s.auth.ClearSessionCookie(w)
	s.audit(r, "auth.password", user.Username, "密码已修改，所有会话已失效", true)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "relogin": true})
}

func (s *Server) handleTwoFactorStatus(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFrom(r.Context())
	totp, err := s.store.UserTOTP(r.Context(), user.ID)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusOK, map[string]any{"enabled": false})
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled": totp.Enabled, "confirmed_at": totp.ConfirmedAt,
	})
}

func (s *Server) handleTwoFactorSetup(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFrom(r.Context())
	if current, err := s.store.UserTOTP(r.Context(), user.ID); err == nil && current.Enabled {
		writeErr(w, http.StatusConflict, "双重验证已经启用，如需更换验证器请先关闭")
		return
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.fail(w, err)
		return
	}
	secret, err := auth.GenerateTOTPSecret()
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := s.store.SavePendingTOTP(r.Context(), user.ID, secret); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, "auth.2fa.setup", user.Username, "已生成待确认密钥", true)
	writeJSON(w, http.StatusOK, map[string]string{
		"secret": secret, "otpauth_uri": auth.TOTPUri("Panel", user.Username, secret),
	})
}

type twoFactorCodeRequest struct {
	Code string `json:"code"`
}

func (s *Server) handleTwoFactorEnable(w http.ResponseWriter, r *http.Request) {
	var req twoFactorCodeRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, err)
		return
	}
	user := auth.UserFrom(r.Context())
	totp, err := s.store.UserTOTP(r.Context(), user.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if !auth.VerifyTOTP(totp.Secret, req.Code, time.Now()) {
		s.audit(r, "auth.2fa.enable", user.Username, auth.ErrInvalidTOTP.Error(), false)
		writeErr(w, http.StatusBadRequest, auth.ErrInvalidTOTP.Error())
		return
	}
	if err := s.store.EnableTOTP(r.Context(), user.ID); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, "auth.2fa.enable", user.Username, "双重验证已启用", true)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

type disableTwoFactorRequest struct {
	Password string `json:"password"`
	Code     string `json:"code"`
}

func (s *Server) handleTwoFactorDisable(w http.ResponseWriter, r *http.Request) {
	var req disableTwoFactorRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, err)
		return
	}
	user := auth.UserFrom(r.Context())
	if err := auth.VerifyUserPassword(user, req.Password); err != nil {
		s.audit(r, "auth.2fa.disable", user.Username, err.Error(), false)
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	totp, err := s.store.UserTOTP(r.Context(), user.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if !totp.Enabled || !auth.VerifyTOTP(totp.Secret, req.Code, time.Now()) {
		s.audit(r, "auth.2fa.disable", user.Username, auth.ErrInvalidTOTP.Error(), false)
		writeErr(w, http.StatusBadRequest, auth.ErrInvalidTOTP.Error())
		return
	}
	if err := s.store.DeleteTOTP(r.Context(), user.ID); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, "auth.2fa.disable", user.Username, "双重验证已关闭", true)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
