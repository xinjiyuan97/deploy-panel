package api

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/xinjiyuan97/deployment/internal/auth"
	"github.com/xinjiyuan97/deployment/internal/store"
	"github.com/xinjiyuan97/deployment/internal/systemsettings"
)

const oauthStateCookie = "panel_oauth_state"

type oauthState struct {
	Provider  string
	ExpiresAt time.Time
}

func (s *Server) handleOAuthProviders(w http.ResponseWriter, r *http.Request) {
	features, err := s.settings.Features(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	if !features.OAuthLoginEnabled {
		writeJSON(w, http.StatusOK, map[string]any{"providers": []any{}})
		return
	}
	settings, err := s.settings.OAuth(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	type providerView struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		StartURL string `json:"start_url"`
	}
	providers := []providerView{}
	for _, item := range []struct {
		id       string
		name     string
		provider systemsettings.OAuthProvider
	}{{"feishu", "飞书", settings.Feishu}, {"dingtalk", "钉钉", settings.DingTalk}, {"generic", "OAuth2", settings.Generic}} {
		if item.provider.Enabled && item.provider.ClientID != "" && item.provider.HasClientSecret {
			providers = append(providers, providerView{item.id, item.name, "/api/auth/oauth/" + item.id + "/start"})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"providers": providers})
}

func (s *Server) handleOAuthStart(w http.ResponseWriter, r *http.Request) {
	providerID := r.PathValue("provider")
	features, err := s.settings.Features(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	if !features.OAuthLoginEnabled {
		writeErr(w, http.StatusForbidden, "OAuth 登录尚未启用")
		return
	}
	settings, err := s.settings.OAuthWithSecrets(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	provider, ok := oauthProvider(settings, providerID)
	if !ok || !provider.Enabled || provider.ClientID == "" || provider.ClientSecret == "" {
		writeErr(w, http.StatusNotFound, "OAuth Provider 未启用或配置不完整")
		return
	}
	state, err := oauthRandomToken()
	if err != nil {
		s.fail(w, err)
		return
	}
	s.oauthMu.Lock()
	now := time.Now()
	for key, flow := range s.oauthStates {
		if now.After(flow.ExpiresAt) {
			delete(s.oauthStates, key)
		}
	}
	s.oauthStates[state] = oauthState{Provider: providerID, ExpiresAt: now.Add(10 * time.Minute)}
	s.oauthMu.Unlock()
	http.SetCookie(w, &http.Cookie{
		Name: oauthStateCookie, Value: state, Path: "/api/auth/oauth", HttpOnly: true,
		Secure: s.cfg.Session.CookieSecure, SameSite: http.SameSiteLaxMode, MaxAge: 600,
	})

	callback := s.oauthCallbackURLs(r)[providerID]
	params := url.Values{
		"client_id": {provider.ClientID}, "redirect_uri": {callback},
		"response_type": {"code"}, "state": {state}, "scope": {provider.Scopes},
	}
	if providerID == "dingtalk" {
		params.Set("prompt", "consent")
	}
	http.Redirect(w, r, provider.AuthorizationURL+"?"+params.Encode(), http.StatusFound)
}

func (s *Server) handleOAuthCallback(w http.ResponseWriter, r *http.Request) {
	providerID := r.PathValue("provider")
	state := r.URL.Query().Get("state")
	cookie, cookieErr := r.Cookie(oauthStateCookie)
	s.oauthMu.Lock()
	flow, exists := s.oauthStates[state]
	delete(s.oauthStates, state)
	s.oauthMu.Unlock()
	clearOAuthStateCookie(w, s.cfg.Session.CookieSecure)
	if cookieErr != nil || state == "" || subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(state)) != 1 ||
		!exists || flow.Provider != providerID || time.Now().After(flow.ExpiresAt) {
		s.oauthFailure(w, r, errors.New("OAuth state 校验失败，请重新登录"))
		return
	}
	if remoteErr := r.URL.Query().Get("error"); remoteErr != "" {
		s.oauthFailure(w, r, fmt.Errorf("OAuth 授权被拒绝: %s", remoteErr))
		return
	}
	code := r.URL.Query().Get("code")
	if code == "" {
		s.oauthFailure(w, r, errors.New("OAuth 回调缺少授权码"))
		return
	}
	settings, err := s.settings.OAuthWithSecrets(r.Context())
	if err != nil {
		s.oauthFailure(w, r, err)
		return
	}
	provider, ok := oauthProvider(settings, providerID)
	if !ok || !provider.Enabled {
		s.oauthFailure(w, r, errors.New("OAuth Provider 已被关闭"))
		return
	}
	callback := s.oauthCallbackURLs(r)[providerID]
	accessToken, err := exchangeOAuthCode(r, providerID, provider, code, callback)
	if err != nil {
		s.oauthFailure(w, r, err)
		return
	}
	profile, err := fetchOAuthProfile(r, providerID, provider, accessToken)
	if err != nil {
		s.oauthFailure(w, r, err)
		return
	}
	username, ok := lookupStringClaim(profile, provider.UsernameClaim)
	if !ok || strings.TrimSpace(username) == "" {
		s.oauthFailure(w, r, fmt.Errorf("用户信息中找不到用户名字段 %q", provider.UsernameClaim))
		return
	}
	user, err := s.store.UserByName(r.Context(), username)
	if err != nil || user.Disabled {
		s.oauthFailure(w, r, errors.New("OAuth 身份未匹配到可用的本地账号"))
		return
	}
	if totp, err := s.store.UserTOTP(r.Context(), user.ID); err == nil && totp.Enabled {
		challenge, err := s.auth.NewLoginChallenge(user.ID, auth.ClientIP(r), r.UserAgent())
		if err != nil {
			s.oauthFailure(w, r, err)
			return
		}
		http.Redirect(w, r, "/?oauth_challenge="+url.QueryEscape(challenge), http.StatusFound)
		return
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.oauthFailure(w, r, err)
		return
	}
	sess, err := s.auth.CreateLoginSession(r.Context(), user, auth.ClientIP(r), r.UserAgent())
	if err != nil {
		s.oauthFailure(w, r, err)
		return
	}
	s.auth.SetSessionCookie(w, sess)
	s.store.Audit(r.Context(), store.AuditEntry{
		Actor: user.Username, Action: "auth.login.oauth", Target: providerID,
		Detail: "OAuth 身份已映射到本地账号", OK: true, IP: auth.ClientIP(r),
	})
	http.Redirect(w, r, "/", http.StatusFound)
}

func oauthProvider(settings systemsettings.OAuthSettings, id string) (systemsettings.OAuthProvider, bool) {
	switch id {
	case "feishu":
		return settings.Feishu, true
	case "dingtalk":
		return settings.DingTalk, true
	case "generic":
		return settings.Generic, true
	default:
		return systemsettings.OAuthProvider{}, false
	}
}

func exchangeOAuthCode(r *http.Request, id string, provider systemsettings.OAuthProvider, code, callback string) (string, error) {
	var body io.Reader
	contentType := "application/x-www-form-urlencoded"
	if id == "feishu" {
		payload, _ := json.Marshal(map[string]string{
			"grant_type": "authorization_code", "client_id": provider.ClientID,
			"client_secret": provider.ClientSecret, "code": code, "redirect_uri": callback,
		})
		body = bytes.NewReader(payload)
		contentType = "application/json"
	} else if id == "dingtalk" {
		payload, _ := json.Marshal(map[string]string{
			"grantType": "authorization_code", "clientId": provider.ClientID,
			"clientSecret": provider.ClientSecret, "code": code,
		})
		body = bytes.NewReader(payload)
		contentType = "application/json"
	} else {
		body = strings.NewReader(url.Values{
			"grant_type": {"authorization_code"}, "client_id": {provider.ClientID},
			"client_secret": {provider.ClientSecret}, "code": {code}, "redirect_uri": {callback},
		}.Encode())
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, provider.TokenURL, body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return "", fmt.Errorf("OAuth Token 请求失败: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("OAuth Token 请求返回 HTTP %d", resp.StatusCode)
	}
	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		return "", errors.New("OAuth Token 响应不是有效 JSON")
	}
	claim := "access_token"
	if id == "dingtalk" {
		claim = "accessToken"
	}
	token, ok := lookupStringClaim(payload, claim)
	if !ok || token == "" {
		return "", errors.New("OAuth Token 响应缺少 access token")
	}
	return token, nil
}

func fetchOAuthProfile(r *http.Request, id string, provider systemsettings.OAuthProvider, token string) (map[string]any, error) {
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, provider.UserInfoURL, nil)
	if err != nil {
		return nil, err
	}
	if id == "dingtalk" {
		req.Header.Set("x-acs-dingtalk-access-token", token)
	} else {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return nil, fmt.Errorf("OAuth 用户信息请求失败: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("OAuth 用户信息请求返回 HTTP %d", resp.StatusCode)
	}
	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, errors.New("OAuth 用户信息响应不是有效 JSON")
	}
	return payload, nil
}

func lookupStringClaim(payload map[string]any, claim string) (string, bool) {
	var value any = payload
	for _, part := range strings.Split(claim, ".") {
		object, ok := value.(map[string]any)
		if !ok {
			return "", false
		}
		value, ok = object[part]
		if !ok {
			return "", false
		}
	}
	text, ok := value.(string)
	return text, ok
}

func oauthRandomToken() (string, error) {
	data := make([]byte, 32)
	if _, err := rand.Read(data); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

func clearOAuthStateCookie(w http.ResponseWriter, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name: oauthStateCookie, Value: "", Path: "/api/auth/oauth", HttpOnly: true,
		Secure: secure, SameSite: http.SameSiteLaxMode, MaxAge: -1,
	})
}

func (s *Server) oauthFailure(w http.ResponseWriter, r *http.Request, err error) {
	s.store.Audit(r.Context(), store.AuditEntry{
		Actor: "oauth", Action: "auth.login.oauth", Target: r.PathValue("provider"),
		Detail: err.Error(), OK: false, IP: auth.ClientIP(r),
	})
	http.Redirect(w, r, "/?oauth_error="+url.QueryEscape(err.Error()), http.StatusFound)
}
