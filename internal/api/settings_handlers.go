package api

import (
	"net/http"
	"strings"

	"github.com/xinjiyuan97/deployment/internal/systemsettings"
)

func (s *Server) handleFeatureSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := s.settings.Features(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

func (s *Server) handleSaveFeatureSettings(w http.ResponseWriter, r *http.Request) {
	var settings systemsettings.FeatureSettings
	if err := decode(r, &settings); err != nil {
		s.fail(w, err)
		return
	}
	if err := s.settings.SaveFeatures(r.Context(), settings); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, "settings.features", "", "功能开关已更新", true)
	writeJSON(w, http.StatusOK, settings)
}

func (s *Server) handleOAuthSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := s.settings.OAuth(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"settings":      settings,
		"callback_urls": s.oauthCallbackURLs(r),
	})
}

func (s *Server) handleSaveOAuthSettings(w http.ResponseWriter, r *http.Request) {
	var settings systemsettings.OAuthSettings
	if err := decode(r, &settings); err != nil {
		s.fail(w, err)
		return
	}
	saved, err := s.settings.SaveOAuth(r.Context(), settings)
	if err != nil {
		s.audit(r, "settings.oauth", "", err.Error(), false)
		s.fail(w, err)
		return
	}
	s.audit(r, "settings.oauth", "", "OAuth Provider 配置已更新（密钥未写入审计）", true)
	writeJSON(w, http.StatusOK, map[string]any{
		"settings":      saved,
		"callback_urls": s.oauthCallbackURLs(r),
	})
}

func (s *Server) oauthCallbackURLs(r *http.Request) map[string]string {
	base := strings.TrimRight(s.cfg.BaseURL, "/")
	if base == "" {
		scheme := "http"
		if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
			scheme = "https"
		}
		host := r.Host
		base = scheme + "://" + host
	}
	return map[string]string{
		"feishu":   base + "/api/auth/oauth/feishu/callback",
		"dingtalk": base + "/api/auth/oauth/dingtalk/callback",
		"generic":  base + "/api/auth/oauth/generic/callback",
	}
}

func (s *Server) handleSMTPSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := s.settings.SMTP(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

func (s *Server) handleSaveSMTPSettings(w http.ResponseWriter, r *http.Request) {
	var settings systemsettings.SMTPSettings
	if err := decode(r, &settings); err != nil {
		s.fail(w, err)
		return
	}
	saved, err := s.settings.SaveSMTP(r.Context(), settings)
	if err != nil {
		s.audit(r, "settings.smtp", settings.Host, err.Error(), false)
		s.fail(w, err)
		return
	}
	s.audit(r, "settings.smtp", saved.Host, "SMTP 配置已更新（密码未写入审计）", true)
	writeJSON(w, http.StatusOK, saved)
}

type testSMTPRequest struct {
	Recipient string `json:"recipient"`
}

func (s *Server) handleTestSMTP(w http.ResponseWriter, r *http.Request) {
	var req testSMTPRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, err)
		return
	}
	features, err := s.settings.Features(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	if !features.SMTPEnabled {
		writeErr(w, http.StatusForbidden, "邮件通知总开关尚未启用")
		return
	}
	settings, err := s.settings.SMTPWithSecret(r.Context())
	if err == nil {
		err = systemsettings.SendTestEmail(r.Context(), settings, req.Recipient)
	}
	if err != nil {
		s.audit(r, "settings.smtp.test", req.Recipient, err.Error(), false)
		s.fail(w, err)
		return
	}
	s.audit(r, "settings.smtp.test", req.Recipient, "测试邮件已发送", true)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
