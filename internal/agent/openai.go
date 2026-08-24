package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
)

// OpenAIProvider talks to any endpoint that speaks /v1/chat/completions:
// OpenAI itself, DeepSeek, Moonshot, vLLM, Ollama, LiteLLM, most gateways.
//
// It is the default because "OpenAI-compatible" is the lingua franca — an
// operator who wants to point the panel at a model running on the same box can
// do it without the panel shipping a second adapter.
type OpenAIProvider struct {
	BaseURL string
	APIKey  string
	Model   string
	client  *http.Client
}

func NewOpenAIProvider(baseURL, apiKey, model string) *OpenAIProvider {
	if baseURL == "" {
		baseURL = "https://api.openai.com/v1"
	}
	return &OpenAIProvider{
		BaseURL: strings.TrimRight(baseURL, "/"),
		APIKey:  apiKey,
		Model:   model,
		client:  newHTTPClient(),
	}
}

func (p *OpenAIProvider) Name() string { return "openai" }

type oaMessage struct {
	Role string `json:"role"`
	// Content is a plain string for most turns and an array of content blocks
	// when a user turn carries images — the multimodal shape the API expects.
	Content    any          `json:"content,omitempty"`
	ToolCalls  []oaToolCall `json:"tool_calls,omitempty"`
	ToolCallID string       `json:"tool_call_id,omitempty"`
	Name       string       `json:"name,omitempty"`
}

type oaToolCall struct {
	Index    int        `json:"index,omitempty"`
	ID       string     `json:"id,omitempty"`
	Type     string     `json:"type,omitempty"`
	Function oaFunction `json:"function"`
}

type oaFunction struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

func (p *OpenAIProvider) Stream(ctx context.Context, req Request, emit func(Chunk) error) (*Completion, error) {
	messages := make([]oaMessage, 0, len(req.Messages)+1)
	if req.System != "" {
		messages = append(messages, oaMessage{Role: "system", Content: req.System})
	}
	for _, m := range req.Messages {
		switch m.Role {
		case "tool":
			messages = append(messages, oaMessage{
				Role: "tool", ToolCallID: m.ToolCallID, Name: m.ToolName, Content: m.Content,
			})
		case "assistant":
			msg := oaMessage{Role: "assistant", Content: m.Content}
			for i, tc := range m.ToolCalls {
				msg.ToolCalls = append(msg.ToolCalls, oaToolCall{
					Index: i, ID: tc.ID, Type: "function",
					Function: oaFunction{Name: tc.Name, Arguments: tc.Arguments},
				})
			}
			messages = append(messages, msg)
		default:
			messages = append(messages, oaUserMessage(m))
		}
	}

	payload := map[string]any{
		"model":    firstNonEmpty(req.Model, p.Model),
		"messages": messages,
		"stream":   true,
		// Ask for usage on the final chunk; endpoints that do not support it
		// ignore the option rather than erroring.
		"stream_options": map[string]any{"include_usage": true},
	}
	if req.MaxTokens > 0 {
		payload["max_tokens"] = req.MaxTokens
	}
	if req.Temperature > 0 {
		payload["temperature"] = req.Temperature
	}
	if len(req.Tools) > 0 {
		tools := make([]map[string]any, 0, len(req.Tools))
		for _, t := range req.Tools {
			tools = append(tools, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        t.Name,
					"description": t.Description,
					"parameters":  t.Parameters,
				},
			})
		}
		payload["tools"] = tools
		payload["tool_choice"] = "auto"
	}

	headers := map[string]string{}
	if p.APIKey != "" {
		headers["Authorization"] = "Bearer " + p.APIKey
	}

	resp, err := postJSON(ctx, p.client, p.BaseURL+"/chat/completions", headers, payload)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var (
		text      strings.Builder
		reasoning strings.Builder
		acc       = newToolAccumulator()
		// index→id, because OpenAI only sends the id on the first fragment of
		// each tool call and identifies later fragments by array index alone.
		indexToID  = map[int]string{}
		completion = &Completion{}
	)

	err = readSSE(resp.Body, func(_, data string) error {
		if data == "[DONE]" {
			return nil
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content          string       `json:"content"`
					ReasoningContent string       `json:"reasoning_content"` // DeepSeek
					Reasoning        string       `json:"reasoning"`         // some gateways
					ToolCalls        []oaToolCall `json:"tool_calls"`
				} `json:"delta"`
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
			Usage *struct {
				PromptTokens     int `json:"prompt_tokens"`
				CompletionTokens int `json:"completion_tokens"`
				TotalTokens      int `json:"total_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			// A malformed chunk is not worth aborting a half-streamed answer for.
			return nil
		}

		if chunk.Usage != nil {
			completion.Usage = Usage{
				InputTokens:  chunk.Usage.PromptTokens,
				OutputTokens: chunk.Usage.CompletionTokens,
				TotalTokens:  chunk.Usage.TotalTokens,
			}
		}
		if len(chunk.Choices) == 0 {
			return nil
		}
		choice := chunk.Choices[0]

		if r := firstNonEmpty(choice.Delta.ReasoningContent, choice.Delta.Reasoning); r != "" {
			reasoning.WriteString(r)
			if err := emit(Chunk{Kind: "reasoning", Text: r}); err != nil {
				return err
			}
		}
		if choice.Delta.Content != "" {
			text.WriteString(choice.Delta.Content)
			if err := emit(Chunk{Kind: "text", Text: choice.Delta.Content}); err != nil {
				return err
			}
		}

		for _, tc := range choice.Delta.ToolCalls {
			id := tc.ID
			if id == "" {
				id = indexToID[tc.Index]
			}
			if id == "" {
				continue
			}
			if _, known := indexToID[tc.Index]; !known {
				indexToID[tc.Index] = id
				acc.start(id, tc.Function.Name)
				if err := emit(Chunk{Kind: "tool_start", ToolCallID: id, ToolName: tc.Function.Name}); err != nil {
					return err
				}
			} else if tc.Function.Name != "" {
				acc.start(id, tc.Function.Name)
			}
			if tc.Function.Arguments != "" {
				acc.appendArgs(id, tc.Function.Arguments)
				if err := emit(Chunk{Kind: "tool_delta", ToolCallID: id, Text: tc.Function.Arguments}); err != nil {
					return err
				}
			}
		}

		if choice.FinishReason != "" {
			completion.StopReason = choice.FinishReason
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	completion.Text = text.String()
	completion.Reasoning = reasoning.String()
	completion.ToolCalls = acc.result()
	if len(completion.ToolCalls) > 0 && completion.StopReason == "" {
		completion.StopReason = "tool_calls"
	}
	return completion, nil
}

// oaUserMessage builds a user turn, switching to the multimodal array form only
// when there are images. A plain string is kept otherwise, because some
// OpenAI-compatible servers (older vLLM builds, a few gateways) reject the array
// form outright and the panel should keep working against them.
func oaUserMessage(m Msg) oaMessage {
	if len(m.Attachments) == 0 {
		return oaMessage{Role: "user", Content: m.Content}
	}

	blocks := make([]map[string]any, 0, len(m.Attachments)+1)
	for _, att := range m.Attachments {
		blocks = append(blocks, map[string]any{
			"type": "image_url",
			"image_url": map[string]any{
				"url": "data:" + att.MediaType + ";base64," + att.Data,
			},
		})
	}
	if strings.TrimSpace(m.Content) != "" {
		blocks = append(blocks, map[string]any{"type": "text", "text": m.Content})
	}
	return oaMessage{Role: "user", Content: blocks}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
