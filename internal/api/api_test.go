package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xinjiyuan97/deployment/internal/agent"
)

func request(body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/api/thing", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return req
}

func TestHealthReportsExactPanelVersionWithoutCaching(t *testing.T) {
	server := &Server{version: "v1.2.3"}
	recorder := httptest.NewRecorder()
	server.handleHealth(recorder, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("health status = %d", recorder.Code)
	}
	if recorder.Header().Get("Cache-Control") != "no-store" {
		t.Error("更新健康检查不得被缓存")
	}
	var body struct {
		OK      bool   `json:"ok"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !body.OK || body.Version != "v1.2.3" {
		t.Fatalf("health response = %+v", body)
	}
}

type strictPayload struct {
	Name string `json:"name"`
}

// Strict decoding is what stops a typo'd field from producing a save that
// "worked" and changed nothing.
func TestDecodeRejectsUnknownFields(t *testing.T) {
	var dst strictPayload
	if err := decode(request(`{"name":"ok","nmae":"typo"}`), &dst); err == nil {
		t.Fatal("未知字段应被拒绝")
	}
	if err := decode(request(`{"name":"ok"}`), &dst); err != nil {
		t.Fatalf("合法请求体不应被拒绝: %v", err)
	}
}

// The chat client posts complete ChatMessage objects — id, createdAt, status,
// reactions, metadata — of which the server models only role and parts. Strict
// decoding here turned every single chat request into a 400.
func TestDecodeLenientAcceptsFullChatMessages(t *testing.T) {
	const body = `{
		"messages": [{
			"id": "asst_01",
			"role": "user",
			"parts": [{"type": "text", "text": "当前有哪些应用？"}],
			"createdAt": 1756000000000,
			"status": "complete",
			"reactions": [],
			"metadata": {"source": "ui"}
		}],
		"conversation_id": "conv-1"
	}`

	var req agent.ChatRequest
	if err := decodeLenient(request(body), &req, defaultMaxBodyBytes); err != nil {
		t.Fatalf("完整的 ChatMessage 应被接受: %v", err)
	}

	if req.ConversationID != "conv-1" {
		t.Errorf("conversation_id 未解析: %q", req.ConversationID)
	}
	if len(req.Messages) != 1 || req.Messages[0].Role != "user" {
		t.Fatalf("消息未解析: %+v", req.Messages)
	}

	// The same body under strict decoding is exactly the failure this guards.
	var strictReq agent.ChatRequest
	if err := decode(request(body), &strictReq); err == nil {
		t.Error("这个用例的意义在于严格解码会失败；如果它通过了，说明保护已经失效")
	}
}

func TestDecodeLenientReadsToolApproval(t *testing.T) {
	var req agent.ChatRequest
	err := decodeLenient(request(`{
		"messages": [],
		"conversation_id": "c1",
		"tool_approval": {"call_id": "call_sh", "approved": true}
	}`), &req, defaultMaxBodyBytes)
	if err != nil {
		t.Fatal(err)
	}

	if req.ToolApproval == nil {
		t.Fatal("tool_approval 未解析")
	}
	if req.ToolApproval.CallID != "call_sh" || !req.ToolApproval.Approved {
		t.Errorf("tool_approval 内容不正确: %+v", req.ToolApproval)
	}
}

// Every response, including the SPA shell, carries the same defensive headers.
func TestSecurityHeaders(t *testing.T) {
	handler := securityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	headers := rec.Header()
	if headers.Get("X-Frame-Options") != "DENY" {
		t.Error("应禁止被 iframe 嵌套")
	}
	if headers.Get("X-Content-Type-Options") != "nosniff" {
		t.Error("应禁止 MIME 嗅探")
	}

	csp := headers.Get("Content-Security-Policy")
	if csp == "" {
		t.Fatal("应设置 CSP")
	}
	// The panel renders model output. An eval-capable CSP would undo the
	// A2UI renderer's whole no-eval design.
	if strings.Contains(csp, "unsafe-eval") {
		t.Error("CSP 不应允许 unsafe-eval")
	}
	// The terminal is a WebSocket; blocking ws: would break it silently.
	if !strings.Contains(csp, "ws:") {
		t.Error("CSP 需要放行 WebSocket 连接")
	}
	// index.html loads /theme.js from the same origin; script-src must not need
	// unsafe-inline for it (see web/public/theme.js).
	if strings.Contains(csp, "script-src") && strings.Contains(csp, "'unsafe-inline'") {
		if !strings.Contains(csp, "style-src 'self' 'unsafe-inline'") {
			t.Error("unsafe-inline 只应出现在 style-src 上")
		}
	}
}
