package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// sseServer replays a canned SSE body and records the request payload, so the
// adapters can be tested against the exact wire format each API emits.
func sseServer(t *testing.T, body string, captured *map[string]any) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if captured != nil {
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, captured)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, body)
	}))
}

func collect(t *testing.T, p Provider, req Request) (*Completion, []Chunk) {
	t.Helper()
	var chunks []Chunk
	completion, err := p.Stream(context.Background(), req, func(c Chunk) error {
		chunks = append(chunks, c)
		return nil
	})
	if err != nil {
		t.Fatalf("Stream 失败: %v", err)
	}
	return completion, chunks
}

// ---------------------------------------------------------------- anthropic

const anthropicStream = `event: message_start
data: {"type":"message_start","message":{"usage":{"input_tokens":42}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking"}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"先看看槽位"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: content_block_start
data: {"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"我来查一下。"}}

event: content_block_start
data: {"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_01","name":"get_app"}}

event: content_block_delta
data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"name\":"}}

event: content_block_delta
data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"\"demo\"}"}}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":17}}

event: message_stop
data: {"type":"message_stop"}

`

func TestAnthropicStreamParsesTextThinkingAndTools(t *testing.T) {
	server := sseServer(t, anthropicStream, nil)
	defer server.Close()

	p := NewAnthropicProvider(server.URL, "sk-test", "claude-opus-5", "adaptive", "high")
	completion, chunks := collect(t, p, Request{Messages: []Msg{{Role: "user", Content: "hi"}}})

	if completion.Text != "我来查一下。" {
		t.Errorf("正文解析错误: %q", completion.Text)
	}
	if completion.Reasoning != "先看看槽位" {
		t.Errorf("思考内容解析错误: %q", completion.Reasoning)
	}
	if completion.StopReason != "tool_use" {
		t.Errorf("stop_reason 错误: %q", completion.StopReason)
	}
	if completion.Usage.InputTokens != 42 || completion.Usage.OutputTokens != 17 {
		t.Errorf("usage 解析错误: %+v", completion.Usage)
	}

	if len(completion.ToolCalls) != 1 {
		t.Fatalf("应解析出 1 个工具调用: %+v", completion.ToolCalls)
	}
	call := completion.ToolCalls[0]
	if call.ID != "toolu_01" || call.Name != "get_app" {
		t.Errorf("工具调用元信息错误: %+v", call)
	}
	// The argument JSON arrives split across deltas and is only valid once joined.
	if call.Arguments != `{"name":"demo"}` {
		t.Errorf("参数拼接错误: %q", call.Arguments)
	}

	var kinds []string
	for _, c := range chunks {
		kinds = append(kinds, c.Kind)
	}
	if strings.Join(kinds, ",") != "reasoning,text,tool_start,tool_delta,tool_delta" {
		t.Errorf("chunk 序列不符合预期: %v", kinds)
	}
}

// budget_tokens is rejected with a 400 on Opus 5 / Sonnet 5 / Fable 5; adaptive
// thinking is the only supported mode, and display must be requested explicitly
// or the reasoning blocks stream empty.
func TestAnthropicRequestUsesAdaptiveThinking(t *testing.T) {
	var payload map[string]any
	server := sseServer(t, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n", &payload)
	defer server.Close()

	p := NewAnthropicProvider(server.URL, "sk-test", "claude-opus-5", "adaptive", "xhigh")
	collect(t, p, Request{Messages: []Msg{{Role: "user", Content: "hi"}}, MaxTokens: 4096})

	thinking, ok := payload["thinking"].(map[string]any)
	if !ok {
		t.Fatalf("请求体缺少 thinking: %+v", payload)
	}
	if thinking["type"] != "adaptive" {
		t.Errorf("thinking.type 应为 adaptive: %v", thinking["type"])
	}
	if thinking["display"] != "summarized" {
		t.Errorf("display 应为 summarized，否则思考块会是空的: %v", thinking["display"])
	}
	if _, present := thinking["budget_tokens"]; present {
		t.Error("不应发送 budget_tokens：当前模型会返回 400")
	}

	outputConfig, ok := payload["output_config"].(map[string]any)
	if !ok || outputConfig["effort"] != "xhigh" {
		t.Errorf("effort 应写入 output_config: %+v", payload["output_config"])
	}
}

func TestAnthropicThinkingOffOmitsParameter(t *testing.T) {
	var payload map[string]any
	server := sseServer(t, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n", &payload)
	defer server.Close()

	p := NewAnthropicProvider(server.URL, "sk-test", "claude-opus-5", "off", "")
	collect(t, p, Request{Messages: []Msg{{Role: "user", Content: "hi"}}})

	if _, present := payload["thinking"]; present {
		t.Error("thinking=off 时应完全省略该参数")
	}
}

// Anthropic puts tool results in a *user* turn as tool_result blocks, and
// consecutive results must share one message — splitting them teaches the model
// to stop calling tools in parallel.
func TestBuildAnthropicMessagesBatchesToolResults(t *testing.T) {
	msgs := buildAnthropicMessages([]Msg{
		{Role: "user", Content: "查两个应用"},
		{Role: "assistant", Content: "好的", ToolCalls: []ToolCall{
			{ID: "a", Name: "get_app", Arguments: `{"name":"one"}`},
			{ID: "b", Name: "get_app", Arguments: `{"name":"two"}`},
		}},
		{Role: "tool", ToolCallID: "a", Content: `{"ok":true}`},
		{Role: "tool", ToolCallID: "b", Content: `{"ok":true}`},
		{Role: "user", Content: "谢谢"},
	})

	if len(msgs) != 4 {
		t.Fatalf("期望 4 条消息（user, assistant, 合并的 tool_result, user），实际 %d: %+v", len(msgs), msgs)
	}

	assistant := msgs[1]
	blocks := assistant["content"].([]map[string]any)
	if len(blocks) != 3 {
		t.Fatalf("assistant 应有 text + 2 个 tool_use 块，实际 %d", len(blocks))
	}
	if blocks[1]["type"] != "tool_use" || blocks[1]["id"] != "a" {
		t.Errorf("tool_use 块不正确: %+v", blocks[1])
	}
	// Arguments must be parsed into an object; sending the raw string is rejected.
	if _, ok := blocks[1]["input"].(map[string]any); !ok {
		t.Errorf("input 应为对象而非字符串: %T", blocks[1]["input"])
	}

	results := msgs[2]
	if results["role"] != "user" {
		t.Errorf("tool_result 必须放在 user 轮里，实际 %v", results["role"])
	}
	resultBlocks := results["content"].([]map[string]any)
	if len(resultBlocks) != 2 {
		t.Fatalf("两个工具结果应合并进同一条消息，实际 %d 条块", len(resultBlocks))
	}
}

func TestBuildAnthropicMessagesSendsImageBlocks(t *testing.T) {
	msgs := buildAnthropicMessages([]Msg{{
		Role:    "user",
		Content: "这个报错是什么意思？",
		Attachments: []Attachment{
			{MediaType: "image/png", Filename: "shot.png", Data: "AAAA"},
		},
	}})

	if len(msgs) != 1 {
		t.Fatalf("应产生 1 条消息: %+v", msgs)
	}
	blocks := msgs[0]["content"].([]map[string]any)
	if len(blocks) != 2 {
		t.Fatalf("应有图片块 + 文本块，实际 %d", len(blocks))
	}

	// Image before text: it grounds the answer better, and it is the ordering
	// both vendors' own examples use.
	if blocks[0]["type"] != "image" {
		t.Errorf("图片应排在文本之前: %+v", blocks[0])
	}
	source := blocks[0]["source"].(map[string]any)
	if source["type"] != "base64" || source["media_type"] != "image/png" || source["data"] != "AAAA" {
		t.Errorf("图片块格式不正确: %+v", source)
	}
	if blocks[1]["type"] != "text" {
		t.Errorf("第二块应为文本: %+v", blocks[1])
	}
}

// A screenshot with no typed text is a real turn and must not be dropped.
func TestBuildAnthropicMessagesKeepsImageOnlyTurn(t *testing.T) {
	msgs := buildAnthropicMessages([]Msg{{
		Role:        "user",
		Attachments: []Attachment{{MediaType: "image/png", Data: "AAAA"}},
	}})

	if len(msgs) != 1 {
		t.Fatalf("只有图片的消息不应被丢弃: %+v", msgs)
	}
	if blocks := msgs[0]["content"].([]map[string]any); len(blocks) != 1 {
		t.Errorf("应只有图片块，实际 %d 块", len(blocks))
	}
}

// ---------------------------------------------------------------- openai

const openAIStream = `data: {"choices":[{"delta":{"reasoning_content":"想一下"},"finish_reason":null}]}

data: {"choices":[{"delta":{"content":"好的"},"finish_reason":null}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"get_app","arguments":"{\"name\":"}}]},"finish_reason":null}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"demo\"}"}}]},"finish_reason":null}]}

data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":11,"completion_tokens":5,"total_tokens":16}}

data: [DONE]

`

func TestOpenAIStreamParsesDeltasAndToolCalls(t *testing.T) {
	server := sseServer(t, openAIStream, nil)
	defer server.Close()

	p := NewOpenAIProvider(server.URL, "sk-test", "gpt-4o-mini")
	completion, _ := collect(t, p, Request{Messages: []Msg{{Role: "user", Content: "hi"}}})

	if completion.Text != "好的" {
		t.Errorf("正文错误: %q", completion.Text)
	}
	// DeepSeek and friends put chain-of-thought in reasoning_content.
	if completion.Reasoning != "想一下" {
		t.Errorf("reasoning_content 未被识别: %q", completion.Reasoning)
	}
	if completion.StopReason != "tool_calls" {
		t.Errorf("finish_reason 错误: %q", completion.StopReason)
	}
	if completion.Usage.TotalTokens != 16 {
		t.Errorf("usage 错误: %+v", completion.Usage)
	}

	if len(completion.ToolCalls) != 1 {
		t.Fatalf("应有 1 个工具调用: %+v", completion.ToolCalls)
	}
	// Only the first fragment carries the id; later ones are keyed by index alone.
	if completion.ToolCalls[0].Arguments != `{"name":"demo"}` {
		t.Errorf("按 index 续拼参数失败: %q", completion.ToolCalls[0].Arguments)
	}
}

func TestOpenAIRequestShapesToolsAndMessages(t *testing.T) {
	var payload map[string]any
	server := sseServer(t, "data: [DONE]\n\n", &payload)
	defer server.Close()

	p := NewOpenAIProvider(server.URL, "sk-test", "gpt-4o-mini")
	collect(t, p, Request{
		System: "你是运维助手",
		Messages: []Msg{
			{Role: "user", Content: "查一下"},
			{Role: "assistant", ToolCalls: []ToolCall{{ID: "c1", Name: "list_apps", Arguments: "{}"}}},
			{Role: "tool", ToolCallID: "c1", ToolName: "list_apps", Content: `{"apps":[]}`},
		},
		Tools: []ToolSpec{{Name: "list_apps", Description: "列出应用", Parameters: map[string]any{"type": "object"}}},
	})

	messages := payload["messages"].([]any)
	if len(messages) != 4 {
		t.Fatalf("system 应作为第一条消息注入，共 4 条，实际 %d", len(messages))
	}
	if first := messages[0].(map[string]any); first["role"] != "system" {
		t.Errorf("第一条应为 system: %v", first["role"])
	}
	// Unlike Anthropic, OpenAI uses a dedicated "tool" role rather than a user turn.
	if last := messages[3].(map[string]any); last["role"] != "tool" || last["tool_call_id"] != "c1" {
		t.Errorf("工具结果消息不正确: %+v", last)
	}

	tools := payload["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("工具未被发送: %+v", payload["tools"])
	}
	fn := tools[0].(map[string]any)["function"].(map[string]any)
	if fn["name"] != "list_apps" {
		t.Errorf("工具名错误: %v", fn["name"])
	}
}

func TestOpenAIUserMessageShape(t *testing.T) {
	// Without images the content stays a plain string: some OpenAI-compatible
	// servers reject the array form outright, and the panel has to keep working
	// against them.
	plain := oaUserMessage(Msg{Role: "user", Content: "有哪些应用"})
	if _, ok := plain.Content.(string); !ok {
		t.Errorf("无附件时 content 应为字符串，实际 %T", plain.Content)
	}

	withImage := oaUserMessage(Msg{
		Role:        "user",
		Content:     "看看这个",
		Attachments: []Attachment{{MediaType: "image/png", Data: "AAAA"}},
	})
	blocks, ok := withImage.Content.([]map[string]any)
	if !ok {
		t.Fatalf("有附件时 content 应为数组，实际 %T", withImage.Content)
	}
	if len(blocks) != 2 || blocks[0]["type"] != "image_url" {
		t.Fatalf("应有 image_url 块: %+v", blocks)
	}

	// OpenAI wants the full data: URL here, unlike Anthropic's split source object.
	imageURL := blocks[0]["image_url"].(map[string]any)["url"].(string)
	if imageURL != "data:image/png;base64,AAAA" {
		t.Errorf("image_url 应为完整 data URL，实际 %q", imageURL)
	}
}

func TestProviderSurfacesUpstreamErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"message":"invalid x-api-key"}}`)
	}))
	defer server.Close()

	p := NewAnthropicProvider(server.URL, "sk-bad", "claude-opus-5", "adaptive", "")
	_, err := p.Stream(context.Background(), Request{Messages: []Msg{{Role: "user", Content: "hi"}}},
		func(Chunk) error { return nil })

	if err == nil {
		t.Fatal("上游 401 应返回错误")
	}
	// The operator needs the upstream's own message to know it is the key.
	if !strings.Contains(err.Error(), "invalid x-api-key") {
		t.Errorf("错误信息应包含上游返回的内容: %v", err)
	}
}

// A server that streams bare tokens instead of JSON is common in small local
// setups; the SSE reader must not choke on it mid-stream.
func TestReadSSEHandlesMultiLineData(t *testing.T) {
	var payloads []string
	err := readSSE(strings.NewReader("data: line one\ndata: line two\n\ndata: second\n\n"),
		func(_, data string) error {
			payloads = append(payloads, data)
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if len(payloads) != 2 || payloads[0] != "line one\nline two" || payloads[1] != "second" {
		t.Fatalf("多行 data 应按换行拼接: %#v", payloads)
	}
}
