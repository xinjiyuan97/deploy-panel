package agent

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// MockProvider is what runs before anyone configures a model.
//
// It exists so the whole agent surface — SSE plumbing, reasoning blocks, tool
// call rendering, conversation persistence — is exercised and demoable on a
// fresh install, and so the failure mode of "no API key" is a helpful message
// in the chat rather than a red toast.
type MockProvider struct {
	// Reason explains why the real provider was not used, if any.
	Reason string
}

func (p *MockProvider) Name() string { return "mock" }

func (p *MockProvider) Stream(ctx context.Context, req Request, emit func(Chunk) error) (*Completion, error) {
	last := ""
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role == "user" {
			last = req.Messages[i].Content
			break
		}
	}

	var b strings.Builder
	if p.Reason != "" {
		fmt.Fprintf(&b, "⚠️ **%s**，当前回复由内置的 mock provider 生成。\n\n", p.Reason)
	} else {
		b.WriteString("当前使用内置 **mock provider**，没有连接真实模型。\n\n")
	}
	b.WriteString("到 **设置 → Agent** 里选择 provider 并填入 API Key 即可接入真实模型：\n\n")
	b.WriteString("- `anthropic` — Claude Messages API，默认模型 `claude-opus-5`\n")
	b.WriteString("- `openai` — 任何 OpenAI 兼容端点（DeepSeek、vLLM、Ollama、网关都可以）\n\n")
	b.WriteString("接上之后，我可以帮你做这些事：\n\n")
	b.WriteString("| 能力 | 说明 |\n| --- | --- |\n")
	b.WriteString("| 查看服务 | 列出应用、槽位、版本、健康状态 |\n")
	b.WriteString("| 调整灰度 | 按百分比切流量，或一键回滚 |\n")
	b.WriteString("| 读写 nginx | 查看配置、语法校验、reload |\n")
	b.WriteString("| 定时任务 | 查看任务与最近执行结果 |\n")
	b.WriteString("| 执行命令 | 需要在设置里单独打开开关 |\n\n")
	if strings.TrimSpace(last) != "" {
		fmt.Fprintf(&b, "> 你刚才说的是：%s\n", strings.TrimSpace(last))
	}

	text := b.String()
	// Stream a few characters at a time so the typing animation and the
	// stick-to-bottom behaviour get exercised too.
	runes := []rune(text)
	const chunkSize = 6
	for i := 0; i < len(runes); i += chunkSize {
		end := min(i+chunkSize, len(runes))
		if err := emit(Chunk{Kind: "text", Text: string(runes[i:end])}); err != nil {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(12 * time.Millisecond):
		}
	}

	return &Completion{Text: text, StopReason: "end_turn"}, nil
}
