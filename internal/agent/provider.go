package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Msg is the provider-neutral conversation unit. Both adapters translate to and
// from it, which is what lets the panel switch between an OpenAI-compatible
// endpoint and Anthropic without the agent loop knowing.
type Msg struct {
	Role       string     `json:"role"` // user | assistant | tool
	Content    string     `json:"content,omitempty"`
	Reasoning  string     `json:"reasoning,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`   // assistant turns
	ToolCallID string     `json:"tool_call_id,omitempty"` // tool results
	ToolName   string     `json:"tool_name,omitempty"`
	// Attachments ride along with a user turn. Only images land here: text
	// files are folded into Content at send time, so history stays cheap and
	// still works against a model with no vision at all.
	Attachments []Attachment `json:"attachments,omitempty"`
}

// Attachment is an image the operator dropped into the composer.
//
// The bytes are kept inline as base64 rather than as a link: both APIs want
// them inline anyway, and a panel-hosted URL would have to be fetched by the
// provider from an address that is usually behind a firewall.
type Attachment struct {
	MediaType string `json:"media_type"`
	Filename  string `json:"filename,omitempty"`
	// Data is raw base64, without the `data:<type>;base64,` prefix.
	Data string `json:"data"`
}

type ToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"` // raw JSON text
}

// ToolSpec is a JSON-Schema function declaration, shaped the same for both
// providers modulo field names.
type ToolSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

type Request struct {
	System      string
	Messages    []Msg
	Tools       []ToolSpec
	Model       string
	MaxTokens   int
	Temperature float64
}

// Chunk is one incremental piece of a streamed response.
type Chunk struct {
	Kind string // text | reasoning | tool_start | tool_delta
	Text string
	// Tool fields, set for tool_* kinds.
	ToolCallID string
	ToolName   string
}

type Completion struct {
	Text       string
	Reasoning  string
	ToolCalls  []ToolCall
	StopReason string
	Usage      Usage
}

// Provider is the seam between the agent loop and an LLM API.
type Provider interface {
	Name() string
	Stream(ctx context.Context, req Request, emit func(Chunk) error) (*Completion, error)
}

// ---------------------------------------------------------------- shared http

func newHTTPClient() *http.Client {
	// No overall timeout: a streaming response legitimately stays open for
	// minutes. Cancellation comes from the request context, which is tied to the
	// browser connection.
	return &http.Client{
		Transport: &http.Transport{
			ResponseHeaderTimeout: 60 * time.Second,
			IdleConnTimeout:       90 * time.Second,
		},
	}
}

// readSSE walks an SSE body and hands each `data:` payload to fn. Returning
// io.EOF from fn stops cleanly.
func readSSE(body io.Reader, fn func(event, data string) error) error {
	scanner := bufio.NewScanner(body)
	// Model responses regularly exceed bufio's 64KB default on a single tool-call
	// argument line.
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	var eventName string
	var data strings.Builder

	dispatch := func() error {
		if data.Len() == 0 {
			eventName = ""
			return nil
		}
		payload := data.String()
		data.Reset()
		name := eventName
		eventName = ""
		return fn(name, payload)
	}

	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case line == "":
			if err := dispatch(); err != nil {
				return err
			}
		case strings.HasPrefix(line, ":"):
			// Comment / keepalive.
		case strings.HasPrefix(line, "event:"):
			eventName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return dispatch()
}

func postJSON(ctx context.Context, client *http.Client, url string, headers map[string]string, payload any) (*http.Response, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		return nil, fmt.Errorf("上游返回 %d: %s", resp.StatusCode, strings.TrimSpace(string(snippet)))
	}
	return resp, nil
}

// toolCallAccumulator reassembles tool calls that arrive as argument fragments.
// Both providers stream JSON arguments in pieces; neither guarantees the pieces
// are valid JSON on their own.
type toolCallAccumulator struct {
	order []string
	calls map[string]*ToolCall
}

func newToolAccumulator() *toolCallAccumulator {
	return &toolCallAccumulator{calls: map[string]*ToolCall{}}
}

func (a *toolCallAccumulator) start(id, name string) *ToolCall {
	if id == "" {
		id = fmt.Sprintf("call_%d", len(a.order)+1)
	}
	if existing, ok := a.calls[id]; ok {
		if name != "" {
			existing.Name = name
		}
		return existing
	}
	tc := &ToolCall{ID: id, Name: name}
	a.calls[id] = tc
	a.order = append(a.order, id)
	return tc
}

func (a *toolCallAccumulator) appendArgs(id, fragment string) {
	if tc, ok := a.calls[id]; ok {
		tc.Arguments += fragment
	}
}

func (a *toolCallAccumulator) result() []ToolCall {
	out := make([]ToolCall, 0, len(a.order))
	for _, id := range a.order {
		tc := a.calls[id]
		if strings.TrimSpace(tc.Arguments) == "" {
			tc.Arguments = "{}"
		}
		out = append(out, *tc)
	}
	return out
}
