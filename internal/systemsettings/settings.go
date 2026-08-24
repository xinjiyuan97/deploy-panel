// Package systemsettings stores runtime-editable panel options in SQLite.
// Secrets are persisted server-side and removed from every read response.
package systemsettings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"net/url"
	"strings"

	"github.com/xinjiyuan97/deployment/internal/store"
)

const (
	featuresKey = "system.features.v1"
	oauthKey    = "system.oauth.v1"
	smtpKey     = "system.smtp.v1"
)

type Service struct{ store *store.Store }

func New(s *store.Store) *Service { return &Service{store: s} }

type FeatureSettings struct {
	QuickInstallEnabled bool `json:"quick_install_enabled"`
	NginxMonitorEnabled bool `json:"nginx_monitor_enabled"`
	OAuthLoginEnabled   bool `json:"oauth_login_enabled"`
	SMTPEnabled         bool `json:"smtp_enabled"`
}

func DefaultFeatures() FeatureSettings {
	return FeatureSettings{NginxMonitorEnabled: true}
}

func (s *Service) Features(ctx context.Context) (FeatureSettings, error) {
	settings := DefaultFeatures()
	err := s.load(ctx, featuresKey, &settings)
	return settings, err
}

func (s *Service) SaveFeatures(ctx context.Context, settings FeatureSettings) error {
	return s.save(ctx, featuresKey, settings)
}

type OAuthProvider struct {
	Enabled          bool   `json:"enabled"`
	ClientID         string `json:"client_id"`
	ClientSecret     string `json:"client_secret,omitempty"`
	HasClientSecret  bool   `json:"has_client_secret"`
	AuthorizationURL string `json:"authorization_url"`
	TokenURL         string `json:"token_url"`
	UserInfoURL      string `json:"user_info_url"`
	Scopes           string `json:"scopes"`
	UsernameClaim    string `json:"username_claim"`
}

type OAuthSettings struct {
	Feishu   OAuthProvider `json:"feishu"`
	DingTalk OAuthProvider `json:"dingtalk"`
	Generic  OAuthProvider `json:"generic"`
}

func DefaultOAuth() OAuthSettings {
	return OAuthSettings{
		Feishu: OAuthProvider{
			AuthorizationURL: "https://accounts.feishu.cn/open-apis/authen/v1/authorize",
			TokenURL:         "https://open.feishu.cn/open-apis/authen/v2/oauth/token",
			UserInfoURL:      "https://open.feishu.cn/open-apis/authen/v1/user_info",
			Scopes:           "contact:user.base:readonly",
			UsernameClaim:    "data.name",
		},
		DingTalk: OAuthProvider{
			AuthorizationURL: "https://login.dingtalk.com/oauth2/auth",
			TokenURL:         "https://api.dingtalk.com/v1.0/oauth2/userAccessToken",
			UserInfoURL:      "https://api.dingtalk.com/v1.0/contact/users/me",
			Scopes:           "openid",
			UsernameClaim:    "nick",
		},
		Generic: OAuthProvider{
			Scopes:        "openid profile email",
			UsernameClaim: "preferred_username",
		},
	}
}

func (s *Service) OAuth(ctx context.Context) (OAuthSettings, error) {
	settings := DefaultOAuth()
	if err := s.load(ctx, oauthKey, &settings); err != nil {
		return settings, err
	}
	settings.Feishu = redactProvider(settings.Feishu)
	settings.DingTalk = redactProvider(settings.DingTalk)
	settings.Generic = redactProvider(settings.Generic)
	return settings, nil
}

// OAuthWithSecrets is for the server-side authorization-code exchange only.
// HTTP handlers must use OAuth, which redacts all client secrets.
func (s *Service) OAuthWithSecrets(ctx context.Context) (OAuthSettings, error) {
	settings := DefaultOAuth()
	err := s.load(ctx, oauthKey, &settings)
	return settings, err
}

func (s *Service) SaveOAuth(ctx context.Context, incoming OAuthSettings) (OAuthSettings, error) {
	current := DefaultOAuth()
	if err := s.load(ctx, oauthKey, &current); err != nil {
		return OAuthSettings{}, err
	}

	incoming.Feishu = preserveProviderSecret(incoming.Feishu, current.Feishu)
	incoming.DingTalk = preserveProviderSecret(incoming.DingTalk, current.DingTalk)
	incoming.Generic = preserveProviderSecret(incoming.Generic, current.Generic)
	for name, provider := range map[string]OAuthProvider{
		"飞书": incoming.Feishu, "钉钉": incoming.DingTalk, "基础 OAuth": incoming.Generic,
	} {
		if err := validateOAuthProvider(name, provider); err != nil {
			return OAuthSettings{}, err
		}
	}
	if err := s.save(ctx, oauthKey, incoming); err != nil {
		return OAuthSettings{}, err
	}
	return s.OAuth(ctx)
}

func preserveProviderSecret(next, current OAuthProvider) OAuthProvider {
	if strings.TrimSpace(next.ClientSecret) == "" {
		next.ClientSecret = current.ClientSecret
	}
	// This is response-only metadata. Never let a submitted false value clear a
	// secret, and never persist it as the source of truth.
	next.HasClientSecret = false
	return next
}

func redactProvider(provider OAuthProvider) OAuthProvider {
	provider.HasClientSecret = provider.ClientSecret != ""
	provider.ClientSecret = ""
	return provider
}

func validateOAuthProvider(name string, provider OAuthProvider) error {
	if !provider.Enabled {
		return nil
	}
	if strings.TrimSpace(provider.ClientID) == "" || strings.TrimSpace(provider.ClientSecret) == "" {
		return fmt.Errorf("%s 启用前必须填写 Client ID 和 Client Secret", name)
	}
	for label, raw := range map[string]string{
		"授权地址":     provider.AuthorizationURL,
		"Token 地址": provider.TokenURL,
		"用户信息地址":   provider.UserInfoURL,
	} {
		u, err := url.ParseRequestURI(strings.TrimSpace(raw))
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return fmt.Errorf("%s的%s必须是完整的 HTTPS 地址", name, label)
		}
	}
	return nil
}

type SMTPSettings struct {
	Enabled     bool   `json:"enabled"`
	Host        string `json:"host"`
	Port        int    `json:"port"`
	Username    string `json:"username"`
	Password    string `json:"password,omitempty"`
	HasPassword bool   `json:"has_password"`
	FromName    string `json:"from_name"`
	FromAddress string `json:"from_address"`
	TLSMode     string `json:"tls_mode"`
}

func DefaultSMTP() SMTPSettings { return SMTPSettings{Port: 587, TLSMode: "starttls"} }

func (s *Service) SMTP(ctx context.Context) (SMTPSettings, error) {
	settings := DefaultSMTP()
	if err := s.load(ctx, smtpKey, &settings); err != nil {
		return settings, err
	}
	settings.HasPassword = settings.Password != ""
	settings.Password = ""
	return settings, nil
}

// SMTPWithSecret is only for the server-side test sender.
func (s *Service) SMTPWithSecret(ctx context.Context) (SMTPSettings, error) {
	settings := DefaultSMTP()
	err := s.load(ctx, smtpKey, &settings)
	return settings, err
}

func (s *Service) SaveSMTP(ctx context.Context, incoming SMTPSettings) (SMTPSettings, error) {
	current := DefaultSMTP()
	if err := s.load(ctx, smtpKey, &current); err != nil {
		return SMTPSettings{}, err
	}
	if strings.TrimSpace(incoming.Password) == "" {
		incoming.Password = current.Password
	}
	incoming.HasPassword = false
	if err := validateSMTP(incoming); err != nil {
		return SMTPSettings{}, err
	}
	if err := s.save(ctx, smtpKey, incoming); err != nil {
		return SMTPSettings{}, err
	}
	return s.SMTP(ctx)
}

func validateSMTP(settings SMTPSettings) error {
	if settings.TLSMode != "starttls" && settings.TLSMode != "tls" && settings.TLSMode != "none" {
		return errors.New("SMTP TLS 模式必须是 starttls、tls 或 none")
	}
	if settings.Port <= 0 || settings.Port > 65535 {
		return errors.New("SMTP 端口必须在 1 到 65535 之间")
	}
	if !settings.Enabled {
		return nil
	}
	if strings.TrimSpace(settings.Host) == "" {
		return errors.New("启用 SMTP 前必须填写服务器地址")
	}
	if _, err := mail.ParseAddress(settings.FromAddress); err != nil {
		return errors.New("发件邮箱格式不正确")
	}
	return nil
}

func (s *Service) load(ctx context.Context, key string, dst any) error {
	raw, err := s.store.GetSetting(ctx, key)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(raw), dst); err != nil {
		return fmt.Errorf("解析设置 %s: %w", key, err)
	}
	return nil
}

func (s *Service) save(ctx context.Context, key string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return s.store.SetSetting(ctx, key, string(data))
}
