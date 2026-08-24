package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
)

// AnthropicProvider speaks the Messages API directly over HTTP.
//
// Raw HTTP rather than the official Go SDK: this file has to satisfy the same
// Provider interface as the OpenAI-compatible adapter, and both are consumed by
// one agent loop. Pulling in an SDK for one of the two would mean two different
// streaming models and two different error shapes behind an interface whose
// whole job is to hide that difference.
type AnthropicProvider struct {
	BaseURL string
	APIKey  string
	Model   string
	// Thinking selects the extended-thinking mode: "adaptive" (default on
	// current models) or "off". budget_tokens is deliberately not exposed —
	// it is rejected with a 400 on Opus 5 / Sonnet 5 / Fable 5.
	Thinking string
	// Effort maps to output_config.effort: low | medium | high | xhigh | max.
	Effort string

	client *http.Client
}

const anthropicVersion = "2023-06-01"

func NewAnthropicProvider(baseURL, apiKey, model, thinking, effort string) *AnthropicProvider {
	if baseURL == "" {
		baseURL = "https://api.anthropic.com/v1"
	}
	if model == "" {
		model = DefaultAnthropicModel
	}
	return &AnthropicProvider{
		BaseURL:  strings.TrimRight(baseURL, "/"),
		APIKey:   apiKey,
		Model:    model,
		Thinking: thinking,
		Effort:   effort,
		client:   newHTTPClient(),
	}
}

func (p *AnthropicProvider) Name() string { return "anthropic" }

func (p *AnthropicProvider) Stream(ctx context.Context, req Request, emit func(Chunk) error) (*Completion, error) {
	payload := map[string]any{
		"model":      firstNonEmpty(req.Model, p.Model),
		"max_tokens": orDefault(req.MaxTokens, 8192),
		"messages":   buildAnthropicMessages(req.Messages),
		"stream":     true,
	}
	if req.System != "" {
		payload["system"] = req.System
	}
	if p.Thinking != "off" {
		// display:"summarized" matters — the default is "omitted", which streams
		// empty thinking blocks and makes the UI look like it hung before the
		// first token of the answer.
		payload["thinking"] = map[string]any{"type": "adaptive", "display": "summarized"}
	}
	if p.Effort != "" {
		payload["output_config"] = map[string]any{"effort": p.Effort}
	}
	if len(req.Tools) > 0 {
		tools := make([]map[string]any, 0, len(req.Tools))
		for _, t := range req.Tools {
			tools = append(tools, map[string]any{
				"name":         t.Name,
				"description":  t.Description,
				"input_schema": t.Parameters,
			})
		}
		payload["tools"] = tools
	}

	headers := map[string]string{
		"anthropic-version": anthropicVersion,
	}
	if p.APIKey != "" {
		headers["x-api-key"] = p.APIKey
	}

	resp, err := postJSON(ctx, p.client, p.BaseURL+"/messages", headers, payload)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var (
		text       strings.Builder
		reasoning  strings.Builder
		acc        = newToolAccumulator()
		completion = &Completion{}
		// Anthropic identifies streamed blocks by index; the tool id only appears
		// in content_block_start, so we keep the mapping for the delta events.
		blockKind = map[int]string{}
		blockID   = map[int]string{}
	)

	err = readSSE(resp.Body, func(eventName, data string) error {
		var ev struct {
			Type         string `json:"type"`
			Index        int    `json:"index"`
			ContentBlock struct {
				Type string `json:"type"`
				ID   string `json:"id"`
				Name string `json:"name"`
				Text string `json:"text"`
			} `json:"content_block"`
			Delta struct {
				Type        string `json:"type"`
				Text        string `json:"text"`
				Thinking    string `json:"thinking"`
				PartialJSON string `json:"partial_json"`
				StopReason  string `json:"stop_reason"`
			} `json:"delta"`
			Message struct {
				Usage struct {
					InputTokens  int `json:"input_tokens"`
					OutputTokens int `json:"output_tokens"`
				} `json:"usage"`
			} `json:"message"`
			Usage struct {
				InputTokens  int `json:"input_tokens"`
				OutputTokens int `json:"output_tokens"`
			} `json:"usage"`
			Error struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			return nil
		}
		kind := ev.Type
		if kind == "" {
			kind = eventName
		}

		switch kind {
		case "message_start":
			completion.Usage.InputTokens = ev.Message.Usage.InputTokens

		case "content_block_start":
			blockKind[ev.Index] = ev.ContentBlock.Type
			if ev.ContentBlock.Type == "tool_use" {
				blockID[ev.Index] = ev.ContentBlock.ID
				acc.start(ev.ContentBlock.ID, ev.ContentBlock.Name)
				return emit(Chunk{Kind: "tool_start", ToolCallID: ev.ContentBlock.ID, ToolName: ev.ContentBlock.Name})
			}
			if ev.ContentBlock.Type == "text" && ev.ContentBlock.Text != "" {
				text.WriteString(ev.ContentBlock.Text)
				return emit(Chunk{Kind: "text", Text: ev.ContentBlock.Text})
			}

		case "content_block_delta":
			switch ev.Delta.Type {
			case "text_delta":
				text.WriteString(ev.Delta.Text)
				return emit(Chunk{Kind: "text", Text: ev.Delta.Text})
			case "thinking_delta":
				reasoning.WriteString(ev.Delta.Thinking)
				return emit(Chunk{Kind: "reasoning", Text: ev.Delta.Thinking})
			case "input_json_delta":
				id := blockID[ev.Index]
				if id == "" {
					return nil
				}
				acc.appendArgs(id, ev.Delta.PartialJSON)
				return emit(Chunk{Kind: "tool_delta", ToolCallID: id, Text: ev.Delta.PartialJSON})
			}

		case "message_delta":
			if ev.Delta.StopReason != "" {
				completion.StopReason = ev.Delta.StopReason
			}
			if ev.Usage.OutputTokens > 0 {
				completion.Usage.OutputTokens = ev.Usage.OutputTokens
			}

		case "error":
			completion.StopReason = "error"
			if ev.Error.Message != "" {
				return &providerError{msg: ev.Error.Message}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	completion.Text = text.String()
	completion.Reasoning = reasoning.String()
	completion.ToolCalls = acc.result()
	completion.Usage.TotalTokens = completion.Usage.InputTokens + completion.Usage.OutputTokens
	if len(completion.ToolCalls) > 0 && completion.StopReason == "" {
		completion.StopReason = "tool_use"
	}
	return completion, nil
}

// buildAnthropicMessages converts the neutral history into Anthropic's block
// format. Two shape differences matter: assistant tool calls are `tool_use`
// blocks inside the assistant turn, and tool *results* are `tool_result` blocks
// inside a **user** turn — not a separate "tool" role as in the OpenAI schema.
func buildAnthropicMessages(msgs []Msg) []map[string]any {
	out := make([]map[string]any, 0, len(msgs))

	var pendingResults []map[string]any
	flushResults := func() {
		if len(pendingResults) == 0 {
			return
		}
		out = append(out, map[string]any{"role": "user", "content": pendingResults})
		pendingResults = nil
	}

	for _, m := range msgs {
		switch m.Role {
		case "tool":
			// Consecutive tool results must be batched into one user message;
			// splitting them teaches the model to stop calling tools in parallel.
			pendingResults = append(pendingResults, map[string]any{
				"type":        "tool_result",
				"tool_use_id": m.ToolCallID,
				"content":     m.Content,
			})

		case "assistant":
			flushResults()
			blocks := []map[string]any{}
			if strings.TrimSpace(m.Content) != "" {
				blocks = append(blocks, map[string]any{"type": "text", "text": m.Content})
			}
			for _, tc := range m.ToolCalls {
				var input any = map[string]any{}
				if strings.TrimSpace(tc.Arguments) != "" {
					_ = json.Unmarshal([]byte(tc.Arguments), &input)
				}
				blocks = append(blocks, map[string]any{
					"type":  "tool_use",
					"id":    tc.ID,
					"name":  tc.Name,
					"input": input,
				})
			}
			if len(blocks) == 0 {
				continue
			}
			out = append(out, map[string]any{"role": "assistant", "content": blocks})

		default:
			flushResults()
			if strings.TrimSpace(m.Content) == "" && len(m.Attachments) == 0 {
				continue
			}

			blocks := make([]map[string]any, 0, len(m.Attachments)+1)
			// Images first: putting them before the question measurably improves
			// how well the model grounds its answer in the picture.
			for _, att := range m.Attachments {
				blocks = append(blocks, map[string]any{
					"type": "image",
					"source": map[string]any{
						"type":       "base64",
						"media_type": att.MediaType,
						"data":       att.Data,
					},
				})
			}
			if strings.TrimSpace(m.Content) != "" {
				blocks = append(blocks, map[string]any{"type": "text", "text": m.Content})
			}
			out = append(out, map[string]any{"role": "user", "content": blocks})
		}
	}
	flushResults()
	return out
}

type providerError struct{ msg string }

func (e *providerError) Error() string { return e.msg }

func orDefault(v, def int) int {
	if v <= 0 {
		return def
	}
	return v
}
