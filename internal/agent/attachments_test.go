package agent

import (
	"encoding/base64"
	"strings"
	"testing"
)

func dataURL(mediaType string, payload []byte) string {
	return "data:" + mediaType + ";base64," + base64.StdEncoding.EncodeToString(payload)
}

// A 1x1 PNG, small enough to inline in a test.
var tinyPNG = []byte{
	0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a,
	0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R',
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4, 0x89,
}

func TestImageBecomesAttachment(t *testing.T) {
	res := processFileParts([]filePart{
		{URL: dataURL("image/png", tinyPNG), MediaType: "image/png", Name: "错误截图.png"},
	})

	if len(res.Images) != 1 {
		t.Fatalf("应产生 1 个图片附件: %+v", res)
	}
	img := res.Images[0]
	if img.MediaType != "image/png" || img.Filename != "错误截图.png" {
		t.Errorf("附件元信息不正确: %+v", img)
	}

	// Data must be raw base64 — the data: prefix belongs to the browser, not to
	// either provider's wire format.
	if strings.HasPrefix(img.Data, "data:") {
		t.Error("附件数据不应保留 data: 前缀")
	}
	decoded, err := base64.StdEncoding.DecodeString(img.Data)
	if err != nil || len(decoded) != len(tinyPNG) {
		t.Errorf("附件数据无法解码回原字节: %v", err)
	}
	if len(res.Notes) != 0 {
		t.Errorf("正常图片不应产生提示: %v", res.Notes)
	}
}

// Text files are inlined rather than attached: it costs a fraction of the
// tokens, it works against a model with no vision, and reading the log is what
// the operator actually wanted.
func TestTextFileIsInlinedNotAttached(t *testing.T) {
	res := processFileParts([]filePart{
		{URL: dataURL("text/plain", []byte("upstream failed\nconnection refused\n")),
			MediaType: "text/plain", Name: "error.log"},
	})

	if len(res.Images) != 0 {
		t.Error("文本文件不应变成图片附件")
	}
	if len(res.TextBlocks) != 1 {
		t.Fatalf("应内联为一段文本: %+v", res)
	}

	block := res.TextBlocks[0]
	for _, want := range []string{"error.log", "connection refused", "```log"} {
		if !strings.Contains(block, want) {
			t.Errorf("内联内容缺少 %q:\n%s", want, block)
		}
	}
}

// Browsers routinely report an empty or useless media type for .conf / .log /
// .env, so the extension has to be a fallback or those files get refused.
func TestTextDetectionFallsBackToExtension(t *testing.T) {
	res := processFileParts([]filePart{
		{URL: dataURL("application/octet-stream", []byte("server { listen 80; }")),
			MediaType: "application/octet-stream", Name: "site.conf"},
	})

	if len(res.TextBlocks) != 1 {
		t.Fatalf("应按扩展名识别为文本: %+v", res)
	}
	if !strings.Contains(res.TextBlocks[0], "```ini") {
		t.Errorf("应给出代码围栏语言:\n%s", res.TextBlocks[0])
	}
}

func TestFenceLanguageHints(t *testing.T) {
	cases := map[string]string{
		"a.json":      "json",
		"a.yaml":      "yaml",
		"deploy.sh":   "bash",
		"dump.sql":    "sql",
		"app.log":     "log",
		"nginx.conf":  "ini",
		"unknown.xyz": "",
	}
	for name, want := range cases {
		if got := fenceLanguage(name); got != want {
			t.Errorf("fenceLanguage(%q) = %q，期望 %q", name, got, want)
		}
	}
}

// One dropped log must not consume the whole context window.
func TestLongTextIsTruncatedAtALineBoundary(t *testing.T) {
	var b strings.Builder
	for i := 0; b.Len() < maxInlinedTextRune*2; i++ {
		b.WriteString("2026-08-24 ERROR something went wrong on line number ")
		b.WriteString(strings.Repeat("x", 40))
		b.WriteString("\n")
	}

	res := processFileParts([]filePart{
		{URL: dataURL("text/plain", []byte(b.String())), MediaType: "text/plain", Name: "big.log"},
	})

	if len(res.TextBlocks) != 1 {
		t.Fatalf("应产生一段内联文本: %+v", res)
	}
	block := res.TextBlocks[0]

	if len(block) > maxInlinedTextRune+512 {
		t.Errorf("截断后仍然过长: %d 字节", len(block))
	}
	if !strings.Contains(block, "只展示前") {
		t.Error("截断时应告知操作者，否则截断的日志看起来像完整的")
	}

	// The last retained line must be whole; half a log line invites a wrong
	// conclusion about what the log says.
	body := block[strings.Index(block, "\n```")+1:]
	body = strings.TrimSuffix(strings.TrimSpace(body), "```")
	lines := strings.Split(strings.TrimSpace(body), "\n")
	last := lines[len(lines)-1]
	if last != "" && !strings.HasSuffix(last, strings.Repeat("x", 40)) {
		t.Errorf("最后一行被截断在中间: %q", last)
	}
}

func TestBinaryDisguisedAsTextIsNotInjected(t *testing.T) {
	res := processFileParts([]filePart{
		{URL: dataURL("text/plain", []byte{0xff, 0xfe, 0x00, 0x01}), MediaType: "text/plain", Name: "weird.txt"},
	})

	if len(res.TextBlocks) != 1 {
		t.Fatalf("应给出一段说明: %+v", res)
	}
	// Injecting mojibake into the prompt is worse than saying it was skipped.
	if strings.Contains(res.TextBlocks[0], "```") {
		t.Errorf("非 UTF-8 内容不应被包进代码块:\n%s", res.TextBlocks[0])
	}
	if !strings.Contains(res.TextBlocks[0], "UTF-8") {
		t.Errorf("应说明原因:\n%s", res.TextBlocks[0])
	}
}

func TestOversizeImageIsRefusedWithAReason(t *testing.T) {
	huge := make([]byte, maxImageBytes+1)
	res := processFileParts([]filePart{
		{URL: dataURL("image/png", huge), MediaType: "image/png", Name: "huge.png"},
	})

	if len(res.Images) != 0 {
		t.Error("超限图片不应被发送")
	}
	if len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "huge.png") {
		t.Fatalf("应给出带文件名的提示: %v", res.Notes)
	}
	if !strings.Contains(res.Notes[0], "上限") {
		t.Errorf("提示应说明是大小超限: %q", res.Notes[0])
	}
}

func TestImageCountIsCapped(t *testing.T) {
	parts := make([]filePart, maxImagesPerTurn+2)
	for i := range parts {
		parts[i] = filePart{URL: dataURL("image/png", tinyPNG), MediaType: "image/png", Name: "shot.png"}
	}

	res := processFileParts(parts)
	if len(res.Images) != maxImagesPerTurn {
		t.Errorf("应最多保留 %d 张，实际 %d", maxImagesPerTurn, len(res.Images))
	}
	if len(res.Notes) != 2 {
		t.Errorf("被跳过的每张都应有提示: %v", res.Notes)
	}
}

func TestUnsupportedImageFormatIsNamed(t *testing.T) {
	res := processFileParts([]filePart{
		{URL: dataURL("image/bmp", []byte("BM")), MediaType: "image/bmp", Name: "old.bmp"},
	})

	if len(res.Images) != 0 {
		t.Error("模型不支持的图片格式不应被发送")
	}
	if len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "PNG") {
		t.Errorf("应说明支持哪些格式: %v", res.Notes)
	}
}

func TestUnsupportedBinaryIsSkipped(t *testing.T) {
	res := processFileParts([]filePart{
		{URL: dataURL("application/pdf", []byte("%PDF-1.7")), MediaType: "application/pdf", Name: "report.pdf"},
	})

	if len(res.Images) != 0 || len(res.TextBlocks) != 0 {
		t.Error("PDF 既不是文本也不是支持的图片，不应被发送")
	}
	if len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "report.pdf") {
		t.Errorf("应给出提示: %v", res.Notes)
	}
}

func TestMalformedDataURLIsReported(t *testing.T) {
	for _, url := range []string{
		"https://example.com/a.png",         // not inline
		"data:image/png;base64",             // no comma
		"data:image/png;base64,not-base64!", // undecodable
	} {
		res := processFileParts([]filePart{{URL: url, MediaType: "image/png", Name: "x.png"}})
		if len(res.Images) != 0 {
			t.Errorf("%q 不应产生附件", url)
		}
		if len(res.Notes) != 1 {
			t.Errorf("%q 应产生一条提示: %v", url, res.Notes)
		}
	}
}

func TestDecodeDataURL(t *testing.T) {
	mediaType, data, err := decodeDataURL(dataURL("image/webp", []byte("hello")), "")
	if err != nil {
		t.Fatal(err)
	}
	if mediaType != "image/webp" {
		t.Errorf("media type 解析错误: %q", mediaType)
	}
	if string(data) != "hello" {
		t.Errorf("数据解析错误: %q", data)
	}

	// The header may carry extra parameters; only the first token is the type.
	mediaType, _, err = decodeDataURL("data:text/plain;charset=utf-8;base64,aGk=", "")
	if err != nil {
		t.Fatal(err)
	}
	if mediaType != "text/plain" {
		t.Errorf("应忽略 charset 等参数，实际 %q", mediaType)
	}
}

// A screenshot with no typed text is a legitimate turn; so is text alone.
func TestComposeUserContent(t *testing.T) {
	only := composeUserContent("", attachmentResult{Images: []Attachment{{}}})
	if only != "" {
		t.Errorf("只有图片时正文应为空，由图片块承载: %q", only)
	}

	both := composeUserContent("看看这个日志", attachmentResult{TextBlocks: []string{"附件 `a.log`：\n\n```\nx\n```"}})
	if !strings.HasPrefix(both, "看看这个日志") {
		t.Errorf("用户输入应排在最前:\n%s", both)
	}
	if !strings.Contains(both, "a.log") {
		t.Errorf("内联文件应被拼进正文:\n%s", both)
	}
}
