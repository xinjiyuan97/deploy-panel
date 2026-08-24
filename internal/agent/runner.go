package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/xinjiyuan97/deployment/internal/deploy"
	"github.com/xinjiyuan97/deployment/internal/nginxcfg"
	"github.com/xinjiyuan97/deployment/internal/scheduler"
	"github.com/xinjiyuan97/deployment/internal/store"
)

// maxToolRounds bounds the tool-call loop. A model that keeps calling tools
// without converging burns tokens and holds a connection open; ten rounds is
// well past anything a legitimate ops question needs.
const maxToolRounds = 10

type Runner struct {
	store     *store.Store
	deploy    *deploy.Service
	nginx     *nginxcfg.Manager
	scheduler *scheduler.Scheduler
	shell     string

	// pending holds shell commands awaiting an operator click, keyed by tool
	// call id. In memory only: a pending approval that does not survive a panel
	// restart is the safe failure mode.
	mu      sync.Mutex
	pending map[string]*pendingCall
}

type pendingCall struct {
	ConversationID string
	Call           ToolCall
	CreatedAt      time.Time
}

func NewRunner(s *store.Store, d *deploy.Service, n *nginxcfg.Manager, sch *scheduler.Scheduler, shell string) *Runner {
	return &Runner{
		store:     s,
		deploy:    d,
		nginx:     n,
		scheduler: sch,
		shell:     shell,
		pending:   make(map[string]*pendingCall),
	}
}

// ChatRequest is the JSON body the frontend posts. `messages` comes from
// @agent-chat/core; everything else is merged in through the transport's `body`
// option.
type ChatRequest struct {
	Messages       []uiMessage   `json:"messages"`
	ConversationID string        `json:"conversation_id"`
	ToolApproval   *ToolApproval `json:"tool_approval"`
}

type ToolApproval struct {
	CallID   string `json:"call_id"`
	Approved bool   `json:"approved"`
}

type uiMessage struct {
	Role    string   `json:"role"`
	Parts   []uiPart `json:"parts"`
	Content string   `json:"content"`
}

// uiPart covers the two part kinds the composer can produce. Everything else
// (reasoning, tool, a2ui) only ever flows server → client.
type uiPart struct {
	Type string `json:"type"`
	Text string `json:"text"`

	// File parts, as produced by useAttachments in inline mode.
	URL       string `json:"url"`
	MediaType string `json:"mediaType"`
	Name      string `json:"name"`
}

func (m uiMessage) text() string {
	if m.Content != "" {
		return m.Content
	}
	var b strings.Builder
	for _, p := range m.Parts {
		if p.Type == "text" {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

func (m uiMessage) files() []filePart {
	out := make([]filePart, 0, len(m.Parts))
	for _, p := range m.Parts {
		if p.Type == "file" && p.URL != "" {
			out = append(out, filePart{URL: p.URL, MediaType: p.MediaType, Name: p.Name})
		}
	}
	return out
}

// Run streams one assistant turn.
//
// The conversation history is rebuilt from the database rather than trusted
// from the request body. The client's copy is a rendering of the conversation,
// not its source of truth, and tool call/result pairing has to be exact or the
// upstream API rejects the whole request.
func (r *Runner) Run(ctx context.Context, w emitTarget, req ChatRequest, actor string) {
	emitter := w

	settings, err := LoadSettings(ctx, r.store)
	if err != nil {
		emitter.Fail("读取 Agent 设置失败: " + err.Error())
		return
	}

	convID := strings.TrimSpace(req.ConversationID)
	if convID == "" {
		convID = newID()
	}
	if _, err := r.store.ConversationByID(ctx, convID); err != nil {
		title := firstLine(lastUserMessage(req.Messages).text(), 40)
		if _, err := r.store.CreateConversation(ctx, convID, title, "ops"); err != nil {
			emitter.Fail("创建会话失败: " + err.Error())
			return
		}
	}

	history, err := r.loadHistory(ctx, convID)
	if err != nil {
		emitter.Fail("读取历史消息失败: " + err.Error())
		return
	}

	toolbox := &Toolbox{
		Store: r.store, Deploy: r.deploy, Nginx: r.nginx, Scheduler: r.scheduler,
		Shell: r.shell, Actor: actor, Settings: settings,
	}

	// Deliberately no `id`: the store keeps its own `activeMessageId` for the
	// in-flight assistant message, but the reducer's `message-start` handler
	// overwrites `message.id` with whatever the server sends. The two then
	// disagree, every later flush fails to find the message, and each delta is
	// dropped without an error — a reply that streams perfectly on the wire and
	// renders as nothing. The panel persists conversations server-side keyed by
	// conversation id, so it has no use for a client-visible message id anyway.
	_ = emitter.Emit(Event{Type: "message-start"})

	// A pending approval resumes the previous turn instead of starting a new one.
	if req.ToolApproval != nil {
		if !r.resumeApproval(ctx, emitter, toolbox, convID, &history, req.ToolApproval) {
			_ = emitter.Emit(Event{Type: "message-end", FinishReason: "stop"})
			emitter.Done()
			return
		}
	} else {
		last := lastUserMessage(req.Messages)
		userText := last.text()
		files := processFileParts(last.files())

		// A message carrying only an attachment is a legitimate turn ("看看这个"
		// with a screenshot), so emptiness is judged after the files are folded in.
		if strings.TrimSpace(userText) == "" && len(files.TextBlocks) == 0 && len(files.Images) == 0 {
			emitter.Fail("消息内容为空")
			return
		}

		msg := Msg{
			Role:        "user",
			Content:     composeUserContent(userText, files),
			Attachments: files.Images,
		}
		history = append(history, msg)
		if err := r.persist(ctx, convID, msg); err != nil {
			emitter.Fail("保存消息失败: " + err.Error())
			return
		}
		// The title comes from what the operator typed, not from an inlined log.
		_ = r.store.TouchConversation(ctx, convID, firstLine(userText, 40))

		// Refusals are surfaced in the stream so a skipped file is visible
		// immediately rather than inferred from a strange answer.
		for _, note := range files.Notes {
			_ = emitter.Emit(Event{Type: "error", Error: note})
		}
	}

	provider := settings.BuildProvider()
	tools := visibleTools(toolbox)

	r.loop(ctx, emitter, provider, toolbox, settings, convID, history, tools)
}

// emitTarget is the subset of Emitter the loop needs; an interface so tests can
// capture events without an http.ResponseWriter.
type emitTarget interface {
	Emit(Event) error
	Done()
	Fail(string)
}

func (r *Runner) loop(ctx context.Context, out emitTarget, provider Provider, tb *Toolbox,
	settings Settings, convID string, history []Msg, tools []Tool) {

	specs := make([]ToolSpec, 0, len(tools))
	byName := make(map[string]Tool, len(tools))
	for _, t := range tools {
		specs = append(specs, t.Spec)
		byName[t.Spec.Name] = t
	}

	for round := 0; round < maxToolRounds; round++ {
		req := Request{
			System:      systemPrompt(settings, tb),
			Messages:    history,
			Tools:       specs,
			Model:       settings.Model,
			MaxTokens:   settings.MaxTokens,
			Temperature: settings.Temperature,
		}

		var (
			textOpen      bool
			reasoningOpen bool
			startedTools  = map[string]bool{}
		)

		completion, err := provider.Stream(ctx, req, func(c Chunk) error {
			switch c.Kind {
			case "text":
				if reasoningOpen {
					_ = out.Emit(Event{Type: "reasoning-end"})
					reasoningOpen = false
				}
				if !textOpen {
					_ = out.Emit(Event{Type: "text-start"})
					textOpen = true
				}
				return out.Emit(Event{Type: "text-delta", Delta: c.Text})

			case "reasoning":
				if !reasoningOpen {
					_ = out.Emit(Event{Type: "reasoning-start"})
					reasoningOpen = true
				}
				return out.Emit(Event{Type: "reasoning-delta", Delta: c.Text})

			case "tool_start":
				if reasoningOpen {
					_ = out.Emit(Event{Type: "reasoning-end"})
					reasoningOpen = false
				}
				if textOpen {
					_ = out.Emit(Event{Type: "text-end"})
					textOpen = false
				}
				startedTools[c.ToolCallID] = true
				return out.Emit(Event{Type: "tool-input-start", ToolCallID: c.ToolCallID, Name: c.ToolName})

			case "tool_delta":
				return out.Emit(Event{Type: "tool-input-delta", ToolCallID: c.ToolCallID, Delta: c.Text})
			}
			return nil
		})

		if reasoningOpen {
			_ = out.Emit(Event{Type: "reasoning-end"})
		}
		if textOpen {
			_ = out.Emit(Event{Type: "text-end"})
		}

		if err != nil {
			if ctx.Err() != nil {
				// The browser went away mid-stream; nothing useful to report.
				return
			}
			out.Fail("模型调用失败: " + err.Error())
			return
		}

		assistant := Msg{
			Role:      "assistant",
			Content:   completion.Text,
			Reasoning: completion.Reasoning,
			ToolCalls: completion.ToolCalls,
		}
		history = append(history, assistant)
		_ = r.persist(ctx, convID, assistant)

		if len(completion.ToolCalls) == 0 {
			usage := completion.Usage
			_ = out.Emit(Event{Type: "message-end", FinishReason: firstNonEmpty(completion.StopReason, "stop"), Usage: &usage})
			out.Done()
			return
		}

		// Execute this round's tool calls.
		paused := false
		for _, call := range completion.ToolCalls {
			if !startedTools[call.ID] {
				// Some gateways deliver the whole tool call in one non-streaming
				// chunk; synthesise the start so the UI has a block to fill.
				_ = out.Emit(Event{Type: "tool-input-start", ToolCallID: call.ID, Name: call.Name})
			}
			args := parseArgs(call.Arguments)
			_ = out.Emit(Event{Type: "tool-input-available", ToolCallID: call.ID, Input: args})

			tool, known := byName[call.Name]
			if !known {
				result := map[string]any{"error": "未知工具 " + call.Name}
				_ = out.Emit(Event{Type: "tool-error", ToolCallID: call.ID, Error: "未知工具 " + call.Name})
				history = append(history, toolResult(call, result))
				_ = r.persist(ctx, convID, history[len(history)-1])
				continue
			}

			if !tb.Allowed(tool.Risk) {
				msg := riskDeniedMessage(tool.Risk)
				_ = out.Emit(Event{Type: "tool-error", ToolCallID: call.ID, Error: msg})
				history = append(history, toolResult(call, map[string]any{"error": msg}))
				_ = r.persist(ctx, convID, history[len(history)-1])
				continue
			}

			// Shell commands stop the turn and wait for a click.
			if tool.Risk == RiskShell {
				r.mu.Lock()
				r.pending[call.ID] = &pendingCall{ConversationID: convID, Call: call, CreatedAt: time.Now()}
				r.mu.Unlock()

				summary := "Agent 请求执行一条 shell 命令"
				if tool.Summarize != nil {
					if s := tool.Summarize(args); s != "" {
						summary = s
					}
				}
				_ = out.Emit(Event{
					Type:      "a2ui",
					SurfaceID: "approve-" + call.ID,
					Spec:      a2uiConfirm(call.ID, call.Name, summary, str(args, "command")),
				})
				paused = true
				break
			}

			_ = out.Emit(Event{Type: "tool-executing", ToolCallID: call.ID})
			result, runErr := tool.Run(ctx, tb, args)
			if runErr != nil {
				_ = out.Emit(Event{Type: "tool-error", ToolCallID: call.ID, Error: runErr.Error()})
				history = append(history, toolResult(call, map[string]any{"error": runErr.Error()}))
			} else {
				_ = out.Emit(Event{Type: "tool-output", ToolCallID: call.ID, Output: result})
				history = append(history, toolResult(call, result))
				if tool.Risk == RiskWrite && tool.Summarize != nil {
					_ = out.Emit(Event{
						Type:      "a2ui",
						SurfaceID: "done-" + call.ID,
						Spec:      a2uiResult("已执行", tool.Summarize(args), true),
					})
				}
			}
			_ = r.persist(ctx, convID, history[len(history)-1])
		}

		if paused {
			_ = out.Emit(Event{Type: "message-end", FinishReason: "tool-approval"})
			out.Done()
			return
		}
	}

	_ = out.Emit(Event{Type: "error", Error: fmt.Sprintf("工具调用超过 %d 轮，已停止", maxToolRounds)})
	_ = out.Emit(Event{Type: "message-end", FinishReason: "max-rounds"})
	out.Done()
}

// resumeApproval executes (or declines) a pending shell command and appends the
// result to history so the model can continue. Returns false when the approval
// could not be matched, in which case the caller ends the turn.
func (r *Runner) resumeApproval(ctx context.Context, out emitTarget, tb *Toolbox, convID string,
	history *[]Msg, approval *ToolApproval) bool {

	r.mu.Lock()
	pc, ok := r.pending[approval.CallID]
	delete(r.pending, approval.CallID)
	r.mu.Unlock()

	if !ok || pc.ConversationID != convID {
		_ = out.Emit(Event{Type: "error", Error: "该确认请求已失效，请重新提问"})
		return false
	}

	call := pc.Call
	args := parseArgs(call.Arguments)

	if !approval.Approved {
		result := map[string]any{"error": "操作者拒绝了这次执行"}
		_ = out.Emit(Event{Type: "tool-error", ToolCallID: call.ID, Error: "操作者已取消"})
		msg := toolResult(call, result)
		*history = append(*history, msg)
		_ = r.persist(ctx, convID, msg)
		return true
	}

	var tool *Tool
	for _, t := range Registry() {
		if t.Spec.Name == call.Name {
			candidate := t
			tool = &candidate
			break
		}
	}
	if tool == nil || !tb.Allowed(tool.Risk) {
		msg := toolResult(call, map[string]any{"error": "该工具当前不可用"})
		*history = append(*history, msg)
		_ = r.persist(ctx, convID, msg)
		return true
	}

	_ = out.Emit(Event{Type: "tool-executing", ToolCallID: call.ID})
	result, err := tool.Run(ctx, tb, args)
	if err != nil {
		_ = out.Emit(Event{Type: "tool-error", ToolCallID: call.ID, Error: err.Error()})
		result = map[string]any{"error": err.Error()}
	} else {
		_ = out.Emit(Event{Type: "tool-output", ToolCallID: call.ID, Output: result})
	}
	msg := toolResult(call, result)
	*history = append(*history, msg)
	_ = r.persist(ctx, convID, msg)
	return true
}

// ---------------------------------------------------------------- history

func (r *Runner) persist(ctx context.Context, convID string, m Msg) error {
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return r.store.AppendMessage(ctx, convID, m.Role, raw)
}

// loadHistory reads the stored provider-neutral messages and repairs any
// dangling tool call — an assistant turn whose tool_use never got a result,
// which happens if the panel restarted mid-turn. Both APIs reject that shape,
// so a synthetic result is the difference between a usable conversation and a
// permanently broken one.
func (r *Runner) loadHistory(ctx context.Context, convID string) ([]Msg, error) {
	stored, err := r.store.ListMessages(ctx, convID)
	if err != nil {
		return nil, err
	}

	out := make([]Msg, 0, len(stored))
	for _, s := range stored {
		var m Msg
		if err := json.Unmarshal(s.Parts, &m); err != nil {
			continue
		}
		out = append(out, m)
	}

	answered := map[string]bool{}
	for _, m := range out {
		if m.Role == "tool" && m.ToolCallID != "" {
			answered[m.ToolCallID] = true
		}
	}

	repaired := make([]Msg, 0, len(out))
	for _, m := range out {
		repaired = append(repaired, m)
		if m.Role != "assistant" {
			continue
		}
		for _, tc := range m.ToolCalls {
			if answered[tc.ID] {
				continue
			}
			repaired = append(repaired, Msg{
				Role:       "tool",
				ToolCallID: tc.ID,
				ToolName:   tc.Name,
				Content:    `{"error":"这次调用没有执行（面板重启或操作者未确认）"}`,
			})
			answered[tc.ID] = true
		}
	}
	return repaired, nil
}

// UIMessages converts stored history into the parts array @agent-chat/ui
// renders, so reopening a conversation shows the same thing it showed live.
func (r *Runner) UIMessages(ctx context.Context, convID string) ([]map[string]any, error) {
	history, err := r.loadHistory(ctx, convID)
	if err != nil {
		return nil, err
	}

	results := map[string]any{}
	for _, m := range history {
		if m.Role == "tool" {
			var parsed any
			if json.Unmarshal([]byte(m.Content), &parsed) != nil {
				parsed = m.Content
			}
			results[m.ToolCallID] = parsed
		}
	}

	out := []map[string]any{}
	for i, m := range history {
		if m.Role == "tool" {
			continue
		}
		parts := []map[string]any{}
		if m.Reasoning != "" {
			parts = append(parts, map[string]any{"type": "reasoning", "text": m.Reasoning})
		}
		// Images are rebuilt as data URLs so a reopened conversation shows the
		// screenshot the question was about, not just the question.
		for _, att := range m.Attachments {
			parts = append(parts, map[string]any{
				"type":      "file",
				"url":       "data:" + att.MediaType + ";base64," + att.Data,
				"mediaType": att.MediaType,
				"name":      att.Filename,
			})
		}
		if m.Content != "" {
			parts = append(parts, map[string]any{"type": "text", "text": m.Content})
		}
		for _, tc := range m.ToolCalls {
			part := map[string]any{
				"type":       "tool",
				"toolCallId": tc.ID,
				"name":       tc.Name,
				"state":      "output-available",
				"input":      parseArgs(tc.Arguments),
			}
			if res, ok := results[tc.ID]; ok {
				part["output"] = res
			} else {
				part["state"] = "input-available"
			}
			parts = append(parts, part)
		}
		if len(parts) == 0 {
			continue
		}
		out = append(out, map[string]any{
			"id":    fmt.Sprintf("%s-%d", convID, i),
			"role":  m.Role,
			"parts": parts,
		})
	}
	return out, nil
}

// ---------------------------------------------------------------- helpers

func visibleTools(tb *Toolbox) []Tool {
	all := Registry()
	out := make([]Tool, 0, len(all))
	for _, t := range all {
		// Tools the operator has switched off are not advertised at all. Offering
		// a tool and then refusing every call wastes a round trip and teaches the
		// model that failures are normal.
		if !tb.Allowed(t.Risk) {
			continue
		}
		out = append(out, t)
	}
	return out
}

func riskDeniedMessage(r Risk) string {
	switch r {
	case RiskWrite:
		return "该操作会修改服务状态，但面板设置里未开启「允许 Agent 执行变更」"
	case RiskShell:
		return "该操作需要执行 shell 命令，但面板设置里未开启「允许 Agent 执行命令」"
	}
	return "该操作不被允许"
}

func toolResult(call ToolCall, result any) Msg {
	payload, err := json.Marshal(result)
	if err != nil {
		payload = []byte(fmt.Sprintf(`{"error":%q}`, err.Error()))
	}
	return Msg{Role: "tool", ToolCallID: call.ID, ToolName: call.Name, Content: string(payload)}
}

func parseArgs(raw string) map[string]any {
	out := map[string]any{}
	if strings.TrimSpace(raw) == "" {
		return out
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return map[string]any{"_raw": raw}
	}
	return out
}

func lastUserMessage(messages []uiMessage) uiMessage {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "user" {
			return messages[i]
		}
	}
	return uiMessage{}
}

// composeUserContent stitches the typed text together with any inlined text
// attachments. Images are not mentioned here — they travel as real image blocks
// and the model sees them directly.
func composeUserContent(text string, files attachmentResult) string {
	sections := make([]string, 0, len(files.TextBlocks)+1)
	if trimmed := strings.TrimSpace(text); trimmed != "" {
		sections = append(sections, trimmed)
	}
	sections = append(sections, files.TextBlocks...)
	return strings.Join(sections, "\n\n")
}

func firstLine(s string, max int) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	runes := []rune(s)
	if len(runes) > max {
		return string(runes[:max]) + "…"
	}
	return s
}

func systemPrompt(settings Settings, tb *Toolbox) string {
	var b strings.Builder
	b.WriteString(`你是一台 Linux 服务器上运维控制面板里的助手。你通过工具观察和操作这台机器，回答要简短、具体、可执行。

工作方式:
- 先用只读工具把事实查清楚，再下结论。不要凭猜测回答"服务应该是正常的"。
- 引用具体数字：端口、权重、重启次数、退出码、日志里的那一行。
- 中文回答。命令、路径、配置片段用代码块。

这台机器上的发布模型:
- 每个应用有 blue / green 两个槽位，各自监听固定端口，长期都在运行。
- "稳定槽位"承载 (100 - 灰度权重)% 的流量，"灰度槽位"承载灰度权重的流量，由 nginx upstream 的 weight 控制。
- 调权重只 reload nginx，不重启任何进程；回滚就是把权重降到 0。
- 提升(promote)会把灰度槽位标记为新的稳定槽位，并把权重重置为 0。

出问题时的排查顺序: list_apps 看整体 → get_app 看具体槽位状态 → service_logs 看日志 → 必要时 nginx_test。
如果灰度槽位有问题而流量已经切过去了，先建议 rollback_app，再排查原因。`)

	if !settings.AllowWrite {
		b.WriteString("\n\n当前处于**只读模式**：你只能观察，不能修改任何东西。如果用户要求你做变更，说明需要在「设置 → Agent」里打开「允许执行变更」开关，并告诉他手动操作的步骤。")
	} else {
		b.WriteString("\n\n你可以执行变更操作。执行前先说明你要做什么以及为什么，做完之后确认结果。涉及流量切换时，先确认目标槽位是健康的。")
	}
	if settings.AllowShell {
		b.WriteString("\nrun_command 每次都需要操作者点击确认，所以只在其他工具都做不到时才用它，并且在 reason 里写清楚目的。")
	}
	if settings.SystemPrompt != "" {
		b.WriteString("\n\n---\n")
		b.WriteString(settings.SystemPrompt)
	}
	_ = tb
	return b.String()
}
