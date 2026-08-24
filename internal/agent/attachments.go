package agent

import (
	"encoding/base64"
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// Limits on what the composer may hand to the model.
//
// These are deliberately tighter than what a chat product would allow. Every
// image is stored in the conversation row and re-sent to the provider on every
// subsequent turn, so a 20MB screenshot is not a one-time cost — it is a tax on
// the rest of the conversation.
const (
	maxImageBytes      = 4 << 20 // 4 MiB per image, after decoding
	maxImagesPerTurn   = 4
	maxInlinedTextRune = 32 << 10 // a log file is summarised, not pasted whole
)

// imageTypes is the set both providers accept. Anything else is refused with a
// name rather than silently dropped: a screenshot that never reached the model
// produces a confusing answer, not an obvious failure.
var imageTypes = map[string]bool{
	"image/png":  true,
	"image/jpeg": true,
	"image/gif":  true,
	"image/webp": true,
}

// textTypes are folded into the message text instead of being sent as binary.
//
// Inlining is better than attaching for these: it costs a fraction of the
// tokens, it survives a model with no vision, and it is what the operator meant
// anyway — they want the agent to *read* the log, not look at it.
func isTextual(mediaType, filename string) bool {
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	switch {
	case strings.HasPrefix(mediaType, "text/"):
		return true
	case mediaType == "application/json", mediaType == "application/xml",
		mediaType == "application/x-yaml", mediaType == "application/yaml",
		mediaType == "application/toml", mediaType == "application/x-sh",
		mediaType == "application/javascript", mediaType == "application/sql":
		return true
	case strings.HasSuffix(mediaType, "+json"), strings.HasSuffix(mediaType, "+xml"):
		return true
	}

	// Browsers often report an empty or useless type for .log / .conf / .env,
	// so fall back to the extension.
	switch strings.ToLower(filepath.Ext(filename)) {
	case ".log", ".txt", ".conf", ".cfg", ".ini", ".env", ".md", ".json",
		".yaml", ".yml", ".toml", ".sh", ".sql", ".csv", ".xml", ".properties":
		return true
	}
	return false
}

// filePart is one `{type:'file'}` entry from the composer.
type filePart struct {
	URL       string
	MediaType string
	Name      string
}

// attachmentResult is what a turn's files become.
type attachmentResult struct {
	// TextBlocks are appended to the user's message, one fenced block per file.
	TextBlocks []string
	Images     []Attachment
	// Notes explain anything that was refused, so the operator sees it in the
	// transcript instead of wondering why the agent ignored their file.
	Notes []string
}

// processFileParts turns the composer's data URLs into something a provider can
// consume, applying the size and type policy above.
func processFileParts(parts []filePart) attachmentResult {
	var out attachmentResult

	for _, part := range parts {
		name := strings.TrimSpace(part.Name)
		if name == "" {
			name = "附件"
		}

		mediaType, raw, err := decodeDataURL(part.URL, part.MediaType)
		if err != nil {
			out.Notes = append(out.Notes, fmt.Sprintf("附件 %s 无法读取（%v），已跳过。", name, err))
			continue
		}

		switch {
		case isTextual(mediaType, name):
			out.TextBlocks = append(out.TextBlocks, inlineTextFile(name, raw))

		case strings.HasPrefix(mediaType, "image/"):
			if !imageTypes[mediaType] {
				out.Notes = append(out.Notes,
					fmt.Sprintf("附件 %s 的格式 %s 模型不支持，已跳过（可用 PNG / JPEG / GIF / WebP）。", name, mediaType))
				continue
			}
			if len(out.Images) >= maxImagesPerTurn {
				out.Notes = append(out.Notes,
					fmt.Sprintf("单轮最多 %d 张图片，%s 已跳过。", maxImagesPerTurn, name))
				continue
			}
			if len(raw) > maxImageBytes {
				out.Notes = append(out.Notes,
					fmt.Sprintf("图片 %s 有 %.1f MB，超过 %d MB 上限，已跳过。",
						name, float64(len(raw))/(1<<20), maxImageBytes>>20))
				continue
			}
			out.Images = append(out.Images, Attachment{
				MediaType: mediaType,
				Filename:  name,
				Data:      base64.StdEncoding.EncodeToString(raw),
			})

		default:
			out.Notes = append(out.Notes,
				fmt.Sprintf("附件 %s（%s）既不是文本也不是图片，已跳过。", name, mediaType))
		}
	}

	return out
}

// inlineTextFile renders a text attachment as a fenced block, truncated so one
// dropped log cannot consume the whole context window.
func inlineTextFile(name string, raw []byte) string {
	content := string(raw)

	// A file that claims to be text but is not gets summarised rather than
	// injected as mojibake.
	if !utf8.ValidString(content) {
		return fmt.Sprintf("附件 %s 不是有效的 UTF-8 文本（%d 字节），未展开。", name, len(raw))
	}

	truncated := false
	if len(content) > maxInlinedTextRune {
		// Cut at a line boundary so the model does not see half a log line.
		cut := content[:maxInlinedTextRune]
		if idx := strings.LastIndexByte(cut, '\n'); idx > maxInlinedTextRune/2 {
			cut = cut[:idx]
		}
		content = cut
		truncated = true
	}

	var b strings.Builder
	fmt.Fprintf(&b, "附件 `%s`", name)
	if truncated {
		fmt.Fprintf(&b, "（内容较长，只展示前 %d KB）", maxInlinedTextRune>>10)
	}
	b.WriteString("：\n\n```")
	b.WriteString(fenceLanguage(name))
	b.WriteString("\n")
	b.WriteString(strings.TrimRight(content, "\n"))
	b.WriteString("\n```")
	return b.String()
}

// fenceLanguage gives the code fence a hint, which measurably helps a model
// parse a config file correctly.
func fenceLanguage(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".json":
		return "json"
	case ".yaml", ".yml":
		return "yaml"
	case ".sh":
		return "bash"
	case ".sql":
		return "sql"
	case ".xml":
		return "xml"
	case ".md":
		return "markdown"
	case ".conf", ".cfg", ".ini", ".properties":
		return "ini"
	case ".log":
		return "log"
	}
	if strings.Contains(strings.ToLower(name), "nginx") {
		return "nginx"
	}
	return ""
}

// decodeDataURL parses `data:<media-type>;base64,<payload>`.
//
// The composer inlines files as data URLs, so this is the only shape that
// arrives in practice; anything else is rejected rather than guessed at.
func decodeDataURL(url, fallbackType string) (mediaType string, data []byte, err error) {
	if !strings.HasPrefix(url, "data:") {
		return "", nil, fmt.Errorf("不是内联附件")
	}

	header, payload, ok := strings.Cut(url[len("data:"):], ",")
	if !ok {
		return "", nil, fmt.Errorf("格式不完整")
	}

	mediaType = fallbackType
	isBase64 := false
	for i, token := range strings.Split(header, ";") {
		token = strings.TrimSpace(token)
		if token == "base64" {
			isBase64 = true
			continue
		}
		if i == 0 && token != "" {
			mediaType = token
		}
	}
	if mediaType == "" {
		mediaType = "application/octet-stream"
	}

	if !isBase64 {
		// Percent-encoded data URLs are legal but the composer never produces
		// them; treating the payload as raw text is the safe reading.
		return mediaType, []byte(payload), nil
	}

	decoded, decodeErr := base64.StdEncoding.DecodeString(payload)
	if decodeErr != nil {
		return "", nil, fmt.Errorf("base64 解码失败")
	}
	return mediaType, decoded, nil
}
