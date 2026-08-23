package agent

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/xinjiyuan97/deployment/internal/config"
	"github.com/xinjiyuan97/deployment/internal/deploy"
	"github.com/xinjiyuan97/deployment/internal/nginxcfg"
	"github.com/xinjiyuan97/deployment/internal/scheduler"
	"github.com/xinjiyuan97/deployment/internal/store"
)

// ---------------------------------------------------------------- harness

// captureEmitter records every event instead of writing SSE.
type captureEmitter struct {
	mu     sync.Mutex
	events []Event
	done   bool
	failed string
}

func (c *captureEmitter) Emit(e Event) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, e)
	return nil
}

func (c *captureEmitter) Done() { c.done = true }

func (c *captureEmitter) Fail(msg string) {
	c.failed = msg
	_ = c.Emit(Event{Type: "error", Error: msg})
}

func (c *captureEmitter) types() []string {
	out := make([]string, 0, len(c.events))
	for _, e := range c.events {
		out = append(out, e.Type)
	}
	return out
}

func (c *captureEmitter) find(kind string) *Event {
	for i := range c.events {
		if c.events[i].Type == kind {
			return &c.events[i]
		}
	}
	return nil
}

func (c *captureEmitter) text() string {
	var b strings.Builder
	for _, e := range c.events {
		if e.Type == "text-delta" {
			b.WriteString(e.Delta)
		}
	}
	return b.String()
}

// scriptedProvider returns a pre-programmed completion per round, so the loop's
// behaviour can be tested without a network call or an API key.
type scriptedProvider struct {
	rounds []Completion
	calls  int
	seen   [][]Msg
}

func (p *scriptedProvider) Name() string { return "scripted" }

func (p *scriptedProvider) Stream(_ context.Context, req Request, emit func(Chunk) error) (*Completion, error) {
	p.seen = append(p.seen, append([]Msg(nil), req.Messages...))

	if p.calls >= len(p.rounds) {
		return &Completion{Text: "（脚本已用尽）", StopReason: "end_turn"}, nil
	}
	completion := p.rounds[p.calls]
	p.calls++

	if completion.Text != "" {
		if err := emit(Chunk{Kind: "text", Text: completion.Text}); err != nil {
			return nil, err
		}
	}
	for _, tc := range completion.ToolCalls {
		if err := emit(Chunk{Kind: "tool_start", ToolCallID: tc.ID, ToolName: tc.Name}); err != nil {
			return nil, err
		}
		if err := emit(Chunk{Kind: "tool_delta", ToolCallID: tc.ID, Text: tc.Arguments}); err != nil {
			return nil, err
		}
	}
	return &completion, nil
}

func newTestRunner(t *testing.T) (*Runner, *store.Store) {
	t.Helper()

	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	nginxMgr := nginxcfg.New(config.NginxConfig{
		Bin:         "/usr/bin/true",
		ManagedDirs: []string{dir},
		CanaryDir:   dir,
		TestCmd:     []string{"/usr/bin/true"},
		ReloadCmd:   []string{"/usr/bin/true"},
	}, db)

	deploySvc := deploy.New(config.DeployConfig{
		Root:           filepath.Join(dir, "apps"),
		SystemdDir:     filepath.Join(dir, "systemd"),
		SystemctlBin:   "/usr/bin/true",
		JournalctlBin:  "/bin/echo",
		MaxUploadBytes: 1 << 20,
		PortRangeStart: 19500,
		PortRangeEnd:   19600,
	}, db, nginxMgr)

	sched := scheduler.New(db, "/bin/sh")

	return NewRunner(db, deploySvc, nginxMgr, sched, "/bin/sh"), db
}

func newToolbox(r *Runner, db *store.Store, settings Settings) *Toolbox {
	return &Toolbox{
		Store: db, Deploy: r.deploy, Nginx: r.nginx, Scheduler: r.scheduler,
		Shell: "/bin/sh", Actor: "tester", Settings: settings,
	}
}

func seedConversation(t *testing.T, db *store.Store, id string) {
	t.Helper()
	if _, err := db.CreateConversation(context.Background(), id, "test", "ops"); err != nil {
		t.Fatal(err)
	}
}

// ---------------------------------------------------------------- tests

func TestLoopStreamsPlainText(t *testing.T) {
	r, db := newTestRunner(t)
	seedConversation(t, db, "c1")

	settings := DefaultSettings()
	tb := newToolbox(r, db, settings)
	provider := &scriptedProvider{rounds: []Completion{{Text: "一切正常。", StopReason: "end_turn"}}}
	out := &captureEmitter{}

	r.loop(context.Background(), out, provider, tb, settings, "c1",
		[]Msg{{Role: "user", Content: "状态如何"}}, visibleTools(tb))

	if got := out.text(); got != "一切正常。" {
		t.Fatalf("文本不正确: %q", got)
	}
	if out.find("message-end") == nil {
		t.Fatalf("缺少 message-end: %v", out.types())
	}
	if !out.done {
		t.Fatal("流未正常结束")
	}

	// The assistant turn must be persisted, or reopening the conversation loses it.
	messages, err := db.ListMessages(context.Background(), "c1")
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 1 || messages[0].Role != "assistant" {
		t.Fatalf("应持久化一条 assistant 消息: %+v", messages)
	}
}

// @agent-chat/core's store tracks the in-flight assistant message by an id it
// generates locally, but its reducer overwrites message.id with whatever a
// `message-start` event carries. Sending one makes the two disagree: every
// later flush fails to find the message and silently drops the deltas, so the
// reply streams perfectly on the wire and renders as nothing at all.
func TestMessageStartCarriesNoID(t *testing.T) {
	r, db := newTestRunner(t)
	ctx := context.Background()

	out := &captureEmitter{}
	r.Run(ctx, out, ChatRequest{
		ConversationID: "c1",
		Messages: []uiMessage{{
			Role: "user",
			Parts: []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			}{{Type: "text", Text: "你好"}},
		}},
	}, "tester")

	start := out.find("message-start")
	if start == nil {
		t.Fatalf("应发出 message-start: %v", out.types())
	}
	if start.ID != "" {
		t.Errorf("message-start 不应携带 id（会导致前端丢弃所有增量），实际 %q", start.ID)
	}

	if out.text() == "" {
		t.Error("应流式输出文本")
	}
	_ = db
}

func TestLoopExecutesReadToolAndContinues(t *testing.T) {
	r, db := newTestRunner(t)
	seedConversation(t, db, "c1")

	settings := DefaultSettings()
	tb := newToolbox(r, db, settings)
	provider := &scriptedProvider{rounds: []Completion{
		{ToolCalls: []ToolCall{{ID: "call_1", Name: "list_apps", Arguments: "{}"}}, StopReason: "tool_calls"},
		{Text: "当前没有应用。", StopReason: "end_turn"},
	}}
	out := &captureEmitter{}

	r.loop(context.Background(), out, provider, tb, settings, "c1",
		[]Msg{{Role: "user", Content: "有哪些应用"}}, visibleTools(tb))

	for _, want := range []string{"tool-input-start", "tool-input-available", "tool-executing", "tool-output"} {
		if out.find(want) == nil {
			t.Errorf("缺少事件 %s: %v", want, out.types())
		}
	}
	if provider.calls != 2 {
		t.Fatalf("工具执行后应再调用一次模型，实际调用 %d 次", provider.calls)
	}

	// The second request must include the tool result, correctly paired.
	second := provider.seen[1]
	var toolMsg *Msg
	for i := range second {
		if second[i].Role == "tool" {
			toolMsg = &second[i]
		}
	}
	if toolMsg == nil {
		t.Fatalf("第二轮请求应包含工具结果: %+v", second)
	}
	if toolMsg.ToolCallID != "call_1" {
		t.Errorf("工具结果的 call id 不匹配: %q", toolMsg.ToolCallID)
	}
	if !strings.Contains(toolMsg.Content, "apps") {
		t.Errorf("工具结果内容异常: %s", toolMsg.Content)
	}
}

// With the write switch off, mutating tools must not even be offered. Advertising
// a tool and then refusing every call wastes a round trip and teaches the model
// that failures are normal.
func TestWriteToolsHiddenWhenNotAllowed(t *testing.T) {
	r, db := newTestRunner(t)

	readOnly := newToolbox(r, db, DefaultSettings())
	names := map[string]bool{}
	for _, tool := range visibleTools(readOnly) {
		names[tool.Spec.Name] = true
	}
	if names["set_canary_weight"] || names["run_command"] || names["nginx_write_file"] {
		t.Fatalf("只读模式下不应暴露变更类工具: %v", names)
	}
	if !names["list_apps"] || !names["service_logs"] {
		t.Fatalf("只读工具应始终可用: %v", names)
	}

	writable := DefaultSettings()
	writable.AllowWrite = true
	names = map[string]bool{}
	for _, tool := range visibleTools(newToolbox(r, db, writable)) {
		names[tool.Spec.Name] = true
	}
	if !names["set_canary_weight"] {
		t.Error("开启变更后应暴露 set_canary_weight")
	}
	if names["run_command"] {
		t.Error("run_command 需要单独的 allow_shell 开关")
	}
}

// A model that names a gated tool anyway (a stale tool list, a hallucination)
// must get a clear refusal rather than silent execution.
func TestGatedToolIsRefusedNotExecuted(t *testing.T) {
	r, db := newTestRunner(t)
	seedConversation(t, db, "c1")

	settings := DefaultSettings() // AllowWrite false
	tb := newToolbox(r, db, settings)
	provider := &scriptedProvider{rounds: []Completion{
		{ToolCalls: []ToolCall{{ID: "c1", Name: "rollback_app", Arguments: `{"name":"whatever"}`}}},
		{Text: "已说明限制。", StopReason: "end_turn"},
	}}
	out := &captureEmitter{}

	// Pass the full registry to simulate a model calling a tool it should not see.
	r.loop(context.Background(), out, provider, tb, settings, "c1",
		[]Msg{{Role: "user", Content: "回滚"}}, Registry())

	toolErr := out.find("tool-error")
	if toolErr == nil {
		t.Fatalf("应产生 tool-error: %v", out.types())
	}
	if !strings.Contains(toolErr.Error, "允许 Agent 执行变更") {
		t.Errorf("拒绝原因应说明是哪个开关: %q", toolErr.Error)
	}
	if out.find("tool-executing") != nil {
		t.Error("被拒绝的工具不应进入执行状态")
	}
}

// Shell commands stop the turn and wait for a click. The turn must end cleanly
// with a confirmation card rather than hanging or executing.
func TestShellToolPausesForApproval(t *testing.T) {
	r, db := newTestRunner(t)
	seedConversation(t, db, "c1")

	settings := DefaultSettings()
	settings.AllowWrite = true
	settings.AllowShell = true
	tb := newToolbox(r, db, settings)

	provider := &scriptedProvider{rounds: []Completion{{
		ToolCalls: []ToolCall{{
			ID:        "call_sh",
			Name:      "run_command",
			Arguments: `{"command":"echo hello","reason":"验证 shell 通路"}`,
		}},
	}}}
	out := &captureEmitter{}

	r.loop(context.Background(), out, provider, tb, settings, "c1",
		[]Msg{{Role: "user", Content: "跑个命令"}}, visibleTools(tb))

	card := out.find("a2ui")
	if card == nil {
		t.Fatalf("应发出确认卡片: %v", out.types())
	}
	if card.SurfaceID != "approve-call_sh" {
		t.Errorf("surface id 不正确: %q", card.SurfaceID)
	}

	// The card has to name components the default A2UI registry actually has,
	// or it renders as a fallback placeholder with no clickable button.
	var spec map[string]any
	if err := json.Unmarshal(card.Spec, &spec); err != nil {
		t.Fatalf("卡片不是合法 JSON: %v", err)
	}
	if spec["type"] != "Card" {
		t.Errorf("根节点应为 Card: %v", spec["type"])
	}
	if !strings.Contains(string(card.Spec), `"onClick"`) {
		t.Error("按钮应通过 onClick 描述符回传 action")
	}
	if !strings.Contains(string(card.Spec), "echo hello") {
		t.Error("卡片应展示将要执行的命令")
	}

	end := out.find("message-end")
	if end == nil || end.FinishReason != "tool-approval" {
		t.Fatalf("应以 tool-approval 结束: %+v", end)
	}
	if out.find("tool-executing") != nil {
		t.Fatal("未确认前不应执行命令")
	}

	if len(r.pending) != 1 {
		t.Fatalf("应登记一条待确认调用，实际 %d", len(r.pending))
	}
}

func TestResumeApprovalExecutesAndRejects(t *testing.T) {
	for _, approved := range []bool{true, false} {
		r, db := newTestRunner(t)
		seedConversation(t, db, "c1")

		settings := DefaultSettings()
		settings.AllowWrite = true
		settings.AllowShell = true
		tb := newToolbox(r, db, settings)

		r.pending["call_sh"] = &pendingCall{
			ConversationID: "c1",
			Call: ToolCall{
				ID: "call_sh", Name: "run_command",
				Arguments: `{"command":"echo approved-output","reason":"test"}`,
			},
		}

		out := &captureEmitter{}
		history := []Msg{{Role: "user", Content: "跑个命令"}}

		if ok := r.resumeApproval(context.Background(), out, tb, "c1", &history,
			&ToolApproval{CallID: "call_sh", Approved: approved}); !ok {
			t.Fatal("应成功匹配待确认调用")
		}

		if len(r.pending) != 0 {
			t.Error("处理后应清除待确认记录")
		}

		last := history[len(history)-1]
		if last.Role != "tool" || last.ToolCallID != "call_sh" {
			t.Fatalf("应追加对应的工具结果: %+v", last)
		}

		if approved {
			if out.find("tool-output") == nil {
				t.Errorf("确认后应执行: %v", out.types())
			}
			if !strings.Contains(last.Content, "approved-output") {
				t.Errorf("结果应包含命令输出: %s", last.Content)
			}
		} else {
			if out.find("tool-output") != nil {
				t.Error("拒绝后不应执行")
			}
			if !strings.Contains(last.Content, "拒绝") {
				t.Errorf("结果应说明被拒绝: %s", last.Content)
			}
		}
	}
}

// A stale approval (panel restarted, or a double click) must be reported rather
// than silently running a command the operator has lost track of.
func TestResumeApprovalRejectsUnknownCall(t *testing.T) {
	r, db := newTestRunner(t)
	seedConversation(t, db, "c1")

	tb := newToolbox(r, db, DefaultSettings())
	out := &captureEmitter{}
	history := []Msg{}

	if ok := r.resumeApproval(context.Background(), out, tb, "c1", &history,
		&ToolApproval{CallID: "nope", Approved: true}); ok {
		t.Fatal("未知的 call id 应返回 false")
	}
	if e := out.find("error"); e == nil || !strings.Contains(e.Error, "失效") {
		t.Errorf("应提示确认请求已失效: %+v", out.events)
	}
}

// An assistant turn whose tool_use never got a result is rejected outright by
// both provider APIs. It happens whenever the panel restarts mid-turn, so the
// history loader has to repair it.
func TestLoadHistoryRepairsDanglingToolCalls(t *testing.T) {
	r, db := newTestRunner(t)
	ctx := context.Background()
	seedConversation(t, db, "c1")

	user, _ := json.Marshal(Msg{Role: "user", Content: "跑个命令"})
	assistant, _ := json.Marshal(Msg{
		Role:      "assistant",
		ToolCalls: []ToolCall{{ID: "orphan", Name: "run_command", Arguments: "{}"}},
	})
	if err := db.AppendMessage(ctx, "c1", "user", user); err != nil {
		t.Fatal(err)
	}
	if err := db.AppendMessage(ctx, "c1", "assistant", assistant); err != nil {
		t.Fatal(err)
	}

	history, err := r.loadHistory(ctx, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 3 {
		t.Fatalf("应补上一条合成的工具结果，实际 %d 条: %+v", len(history), history)
	}
	last := history[2]
	if last.Role != "tool" || last.ToolCallID != "orphan" {
		t.Fatalf("补上的应是对应的 tool 结果: %+v", last)
	}
}

func TestUIMessagesRendersToolParts(t *testing.T) {
	r, db := newTestRunner(t)
	ctx := context.Background()
	seedConversation(t, db, "c1")

	user, _ := json.Marshal(Msg{Role: "user", Content: "有哪些应用"})
	assistant, _ := json.Marshal(Msg{
		Role:      "assistant",
		Reasoning: "先查一下",
		Content:   "没有应用。",
		ToolCalls: []ToolCall{{ID: "t1", Name: "list_apps", Arguments: `{}`}},
	})
	toolResult, _ := json.Marshal(Msg{
		Role: "tool", ToolCallID: "t1", ToolName: "list_apps", Content: `{"apps":[]}`,
	})
	for _, m := range [][2]any{{"user", user}, {"assistant", assistant}, {"tool", toolResult}} {
		if err := db.AppendMessage(ctx, "c1", m[0].(string), m[1].([]byte)); err != nil {
			t.Fatal(err)
		}
	}

	messages, err := r.UIMessages(ctx, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 2 {
		t.Fatalf("tool 消息应被折叠进 assistant，实际 %d 条", len(messages))
	}

	parts := messages[1]["parts"].([]map[string]any)
	kinds := []string{}
	for _, p := range parts {
		kinds = append(kinds, p["type"].(string))
	}
	want := []string{"reasoning", "text", "tool"}
	if strings.Join(kinds, ",") != strings.Join(want, ",") {
		t.Fatalf("part 顺序/类型不对: %v", kinds)
	}

	toolPart := parts[2]
	if toolPart["state"] != "output-available" {
		t.Errorf("有结果的工具应为 output-available: %v", toolPart["state"])
	}
	if toolPart["output"] == nil {
		t.Error("工具结果应被附加到 part 上")
	}
}

func TestSystemPromptReflectsPermissions(t *testing.T) {
	r, db := newTestRunner(t)

	readOnly := DefaultSettings()
	prompt := systemPrompt(readOnly, newToolbox(r, db, readOnly))
	if !strings.Contains(prompt, "只读模式") {
		t.Error("只读时提示词应说明限制")
	}

	writable := DefaultSettings()
	writable.AllowWrite = true
	writable.SystemPrompt = "灰度一次不要超过 10%"
	prompt = systemPrompt(writable, newToolbox(r, db, writable))
	if strings.Contains(prompt, "只读模式") {
		t.Error("允许变更时不应再说只读")
	}
	if !strings.Contains(prompt, "灰度一次不要超过 10%") {
		t.Error("自定义提示词应被追加")
	}
}

func TestSettingsNeverSerializeAPIKey(t *testing.T) {
	s := DefaultSettings()
	s.APIKey = "sk-super-secret"

	encoded, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "super-secret") {
		t.Fatalf("API Key 不应出现在 JSON 里: %s", encoded)
	}
	if !strings.Contains(string(encoded), `"has_api_key":true`) {
		t.Errorf("应告知前端已配置 Key: %s", encoded)
	}
}

// Saving with a blank key means "keep the stored one" — the UI never round-trips
// the real value, so treating blank as "clear it" would wipe a working setup.
func TestSaveSettingsKeepsExistingKeyWhenBlank(t *testing.T) {
	_, db := newTestRunner(t)
	ctx := context.Background()

	first := DefaultSettings()
	first.Provider = "anthropic"
	first.APIKey = "sk-original"
	if err := SaveSettings(ctx, db, first); err != nil {
		t.Fatal(err)
	}

	second := DefaultSettings()
	second.Provider = "anthropic"
	second.Model = "claude-sonnet-5"
	second.APIKey = ""
	if err := SaveSettings(ctx, db, second); err != nil {
		t.Fatal(err)
	}

	loaded, err := LoadSettings(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.APIKey != "sk-original" {
		t.Errorf("空 Key 不应清除已保存的值，实际 %q", loaded.APIKey)
	}
	if loaded.Model != "claude-sonnet-5" {
		t.Errorf("其他字段应被更新，实际 %q", loaded.Model)
	}
}

func TestBuildProviderFallsBackToMockWithoutKey(t *testing.T) {
	s := DefaultSettings()
	s.Provider = "anthropic"
	if _, ok := s.BuildProvider().(*MockProvider); !ok {
		t.Error("没有 API Key 时应回退到 mock provider")
	}

	s.APIKey = "sk-test"
	if _, ok := s.BuildProvider().(*AnthropicProvider); !ok {
		t.Error("配置了 Key 应使用 Anthropic provider")
	}

	// A local OpenAI-compatible endpoint legitimately needs no key.
	local := DefaultSettings()
	local.Provider = "openai"
	local.BaseURL = "http://127.0.0.1:11434/v1"
	if _, ok := local.BuildProvider().(*OpenAIProvider); !ok {
		t.Error("本地端点无需 Key 也应使用 OpenAI provider")
	}
}
