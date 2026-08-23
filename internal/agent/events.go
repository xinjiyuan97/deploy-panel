// Package agent implements the chat endpoint that drives the panel's ops agent.
//
// The wire format is @agent-chat/core's own ChatEvent union, one JSON object per
// SSE `data:` line, which means the frontend needs no adapter: it constructs a
// plain createSSETransport and everything — streaming text, reasoning blocks,
// tool call states, generative UI cards — lands in the right place.
package agent

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
)

// Event mirrors the ChatEvent union in packages/core/src/events.ts. One struct
// with omitempty rather than a Go union: every event is a flat object and the
// discriminator is always `type`, so this stays readable and marshals correctly.
type Event struct {
	Type string `json:"type"`

	// message-start
	ID string `json:"id,omitempty"`

	// text-delta / reasoning-delta
	Delta string `json:"delta,omitempty"`

	// tool-*
	ToolCallID string `json:"toolCallId,omitempty"`
	Name       string `json:"name,omitempty"`
	Input      any    `json:"input,omitempty"`
	Output     any    `json:"output,omitempty"`

	// a2ui
	SurfaceID string          `json:"surfaceId,omitempty"`
	Spec      json.RawMessage `json:"spec,omitempty"`
	Data      any             `json:"data,omitempty"`

	// source
	URL     string `json:"url,omitempty"`
	Title   string `json:"title,omitempty"`
	Snippet string `json:"snippet,omitempty"`

	// message-end
	FinishReason string `json:"finishReason,omitempty"`
	Usage        *Usage `json:"usage,omitempty"`

	// error / tool-error
	Error string `json:"error,omitempty"`
}

type Usage struct {
	InputTokens  int `json:"inputTokens,omitempty"`
	OutputTokens int `json:"outputTokens,omitempty"`
	TotalTokens  int `json:"totalTokens,omitempty"`
}

// Emitter writes ChatEvents to an SSE response.
//
// It flushes after every event: buffering would defeat the entire point of
// streaming, and Go's default ResponseWriter buffers 4KB, which is several
// paragraphs of model output.
type Emitter struct {
	w       http.ResponseWriter
	flusher http.Flusher
	mu      sync.Mutex
	failed  error
}

func NewEmitter(w http.ResponseWriter) (*Emitter, error) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return nil, fmt.Errorf("response writer 不支持流式输出")
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache, no-transform")
	h.Set("Connection", "keep-alive")
	// nginx buffers proxied responses by default, which would hold the whole
	// stream until the model finishes. This header turns that off for the panel's
	// own reverse proxy without requiring config on the operator's side.
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	return &Emitter{w: w, flusher: flusher}, nil
}

func (e *Emitter) Emit(ev Event) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.failed != nil {
		return e.failed
	}

	payload, err := json.Marshal(ev)
	if err != nil {
		e.failed = err
		return err
	}
	if _, err := fmt.Fprintf(e.w, "data: %s\n\n", payload); err != nil {
		e.failed = err
		return err
	}
	e.flusher.Flush()
	return nil
}

// Done writes the sentinel the transport looks for. Sending it explicitly means
// a client that keeps the connection open (or a proxy that holds it) still sees
// a clean end of turn.
func (e *Emitter) Done() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.failed != nil {
		return
	}
	fmt.Fprint(e.w, "data: [DONE]\n\n")
	e.flusher.Flush()
}

func (e *Emitter) Fail(msg string) {
	_ = e.Emit(Event{Type: "error", Error: msg})
	_ = e.Emit(Event{Type: "message-end", FinishReason: "error"})
	e.Done()
}

// ---------------------------------------------------------------- a2ui specs

// a2uiConfirm builds the card shown when the agent wants to run something
// destructive. The card is data, not code: the renderer in @agent-chat/ui
// resolves it against a registry of allowed components and never evaluates
// anything the model wrote.
//
// Component and prop names below must match @agent-chat/ui's default registry —
// an unknown `type` renders as a fallback placeholder, which would leave the
// operator with no button to click.
func a2uiConfirm(callID, toolName, summary, detail string) json.RawMessage {
	children := []any{
		map[string]any{
			"type":  "Alert",
			"props": map[string]any{"tone": "warning", "text": summary},
		},
	}
	if strings.TrimSpace(detail) != "" {
		children = append(children, map[string]any{
			"type":  "CodeBlock",
			"props": map[string]any{"code": detail, "language": "bash"},
		})
	}
	children = append(children, map[string]any{
		"type":  "Row",
		"props": map[string]any{"gap": "sm"},
		"children": []any{
			map[string]any{
				"type": "Button",
				"props": map[string]any{
					"label":   "确认执行",
					"variant": "danger",
					// The descriptor shape the renderer expects: an object on
					// onClick, not a bare string.
					"onClick": map[string]any{
						"action":  "approve",
						"payload": map[string]any{"call_id": callID},
					},
				},
			},
			map[string]any{
				"type": "Button",
				"props": map[string]any{
					"label":   "取消",
					"variant": "ghost",
					"onClick": map[string]any{
						"action":  "reject",
						"payload": map[string]any{"call_id": callID},
					},
				},
			},
		},
	})

	spec := map[string]any{
		"type": "Card",
		"props": map[string]any{
			"title":    "需要确认：" + toolName,
			"subtitle": "这条操作不会自动执行，需要你点一下",
		},
		"children": children,
	}
	raw, _ := json.Marshal(spec)
	return raw
}

// a2uiResult renders a compact outcome banner after a mutating tool runs, so
// the important part of a wall of tool output is visible without expanding it.
func a2uiResult(title, body string, ok bool) json.RawMessage {
	tone := "success"
	if !ok {
		tone = "danger"
	}
	spec := map[string]any{
		"type": "Alert",
		"props": map[string]any{
			"tone":  tone,
			"title": title,
			"text":  body,
		},
	}
	raw, _ := json.Marshal(spec)
	return raw
}
