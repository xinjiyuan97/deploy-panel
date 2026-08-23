package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/xinjiyuan97/deployment/internal/store"
)

// Defaults. Opus 5 is the default Anthropic model; the OpenAI-compatible side
// has no sensible default endpoint, so it stays empty until configured.
const (
	DefaultAnthropicModel = "claude-opus-5"
	DefaultOpenAIBaseURL  = "https://api.openai.com/v1"
	settingsPrefix        = "agent."
)

// Settings are edited from the panel's settings page and stored in SQLite. The
// API key is never sent back to the browser — see Redacted.
type Settings struct {
	Provider     string  `json:"provider"` // anthropic | openai | mock
	BaseURL      string  `json:"base_url"`
	APIKey       string  `json:"api_key,omitempty"`
	Model        string  `json:"model"`
	MaxTokens    int     `json:"max_tokens"`
	Temperature  float64 `json:"temperature"`
	Thinking     string  `json:"thinking"` // adaptive | off  (Anthropic only)
	Effort       string  `json:"effort"`   // low | medium | high | xhigh | max
	SystemPrompt string  `json:"system_prompt"`
	// AllowWrite is the master switch for mutating tools. With it off the agent
	// can look at everything and change nothing, which is the right default for
	// a tool that can restart production services.
	AllowWrite bool `json:"allow_write"`
	// AllowShell additionally permits run_command. It is separate from
	// AllowWrite because arbitrary shell is a different order of risk from
	// "adjust a canary weight".
	AllowShell bool `json:"allow_shell"`

	// HasAPIKey tells the UI whether a key is stored without revealing it.
	HasAPIKey bool `json:"has_api_key"`
}

func DefaultSettings() Settings {
	return Settings{
		Provider:     "mock",
		BaseURL:      "",
		Model:        DefaultAnthropicModel,
		MaxTokens:    8192,
		Temperature:  0,
		Thinking:     "adaptive",
		Effort:       "high",
		SystemPrompt: "",
		AllowWrite:   false,
		AllowShell:   false,
	}
}

func LoadSettings(ctx context.Context, s *store.Store) (Settings, error) {
	cfg := DefaultSettings()
	all, err := s.AllSettings(ctx)
	if err != nil {
		return cfg, err
	}
	get := func(key string) (string, bool) {
		v, ok := all[settingsPrefix+key]
		return v, ok
	}

	if v, ok := get("provider"); ok {
		cfg.Provider = v
	}
	if v, ok := get("base_url"); ok {
		cfg.BaseURL = v
	}
	if v, ok := get("api_key"); ok {
		cfg.APIKey = v
	}
	if v, ok := get("model"); ok && v != "" {
		cfg.Model = v
	}
	if v, ok := get("max_tokens"); ok {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.MaxTokens = n
		}
	}
	if v, ok := get("temperature"); ok {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			cfg.Temperature = f
		}
	}
	if v, ok := get("thinking"); ok {
		cfg.Thinking = v
	}
	if v, ok := get("effort"); ok {
		cfg.Effort = v
	}
	if v, ok := get("system_prompt"); ok {
		cfg.SystemPrompt = v
	}
	if v, ok := get("allow_write"); ok {
		cfg.AllowWrite = v == "true"
	}
	if v, ok := get("allow_shell"); ok {
		cfg.AllowShell = v == "true"
	}
	cfg.HasAPIKey = cfg.APIKey != ""
	return cfg, nil
}

// SaveSettings persists everything except an empty API key, which means
// "leave the stored one alone" — the UI never round-trips the real value, so a
// blank field must not wipe it.
func SaveSettings(ctx context.Context, s *store.Store, in Settings) error {
	switch in.Provider {
	case "anthropic", "openai", "mock":
	default:
		return errors.New("provider 必须是 anthropic、openai 或 mock")
	}
	if in.MaxTokens <= 0 {
		in.MaxTokens = 8192
	}
	if in.Thinking != "off" {
		in.Thinking = "adaptive"
	}

	set := func(key, value string) error {
		return s.SetSetting(ctx, settingsPrefix+key, value)
	}
	pairs := [][2]string{
		{"provider", in.Provider},
		{"base_url", strings.TrimSpace(in.BaseURL)},
		{"model", strings.TrimSpace(in.Model)},
		{"max_tokens", strconv.Itoa(in.MaxTokens)},
		{"temperature", strconv.FormatFloat(in.Temperature, 'f', -1, 64)},
		{"thinking", in.Thinking},
		{"effort", in.Effort},
		{"system_prompt", in.SystemPrompt},
		{"allow_write", strconv.FormatBool(in.AllowWrite)},
		{"allow_shell", strconv.FormatBool(in.AllowShell)},
	}
	for _, kv := range pairs {
		if err := set(kv[0], kv[1]); err != nil {
			return err
		}
	}
	if strings.TrimSpace(in.APIKey) != "" {
		if err := set("api_key", strings.TrimSpace(in.APIKey)); err != nil {
			return err
		}
	}
	return nil
}

// Redacted strips the key for responses to the browser.
func (s Settings) Redacted() Settings {
	s.HasAPIKey = s.APIKey != ""
	s.APIKey = ""
	return s
}

// BuildProvider instantiates the configured backend. An unconfigured or
// keyless setup falls back to the mock provider rather than erroring, so the
// chat page is always usable and explains what to do.
func (s Settings) BuildProvider() Provider {
	switch s.Provider {
	case "anthropic":
		if s.APIKey == "" {
			return &MockProvider{Reason: "尚未配置 Anthropic API Key"}
		}
		return NewAnthropicProvider(s.BaseURL, s.APIKey, s.Model, s.Thinking, s.Effort)
	case "openai":
		base := s.BaseURL
		if base == "" {
			base = DefaultOpenAIBaseURL
		}
		// A local Ollama or vLLM needs no key, so an empty key is not fatal here.
		if s.APIKey == "" && strings.Contains(base, "api.openai.com") {
			return &MockProvider{Reason: "尚未配置 OpenAI API Key"}
		}
		return NewOpenAIProvider(base, s.APIKey, s.Model)
	default:
		return &MockProvider{}
	}
}

// MarshalJSON is defined so the key can never leak through a careless
// json.Marshal of the struct.
func (s Settings) MarshalJSON() ([]byte, error) {
	type alias Settings
	a := alias(s)
	a.HasAPIKey = a.APIKey != ""
	a.APIKey = ""
	return json.Marshal(a)
}
