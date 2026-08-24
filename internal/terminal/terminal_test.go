package terminal

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/xinjiyuan97/deployment/internal/config"
	"github.com/xinjiyuan97/deployment/internal/store"
)

func newTestService(t *testing.T, mutate func(*config.TerminalConfig)) *Service {
	t.Helper()

	db, err := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	cfg := config.TerminalConfig{
		Shell:   "/bin/sh",
		Enabled: true,
		// Reaping is driven by a one-minute ticker; tests exercise the predicate
		// directly rather than waiting for it.
		DetachedTimeout: config.Duration(time.Hour),
		ScrollbackBytes: 64 << 10,
		MaxSessions:     3,
	}
	if mutate != nil {
		mutate(&cfg)
	}

	svc := New(cfg, db)
	t.Cleanup(svc.Shutdown)
	return svc
}

// fakeClient stands in for an attached browser.
type fakeClient struct {
	mu   sync.Mutex
	data []byte
}

func (c *fakeClient) attachment() *attachment {
	return &attachment{send: func(b []byte) error {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.data = append(c.data, b...)
		return nil
	}}
}

func (c *fakeClient) text() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return string(c.data)
}

// waitFor polls until cond holds, so tests do not race a shell's startup.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("等待超时: %s", what)
}

func TestCreateStartsShellBeforeAnyoneAttaches(t *testing.T) {
	svc := newTestService(t, nil)

	sess, err := svc.Create(context.Background(), "构建", "tester")
	if err != nil {
		t.Fatal(err)
	}

	info := sess.Info()
	if info.PID == 0 {
		t.Error("会话应已启动一个进程")
	}
	if info.Clients != 0 {
		t.Errorf("刚创建时不应有客户端，实际 %d", info.Clients)
	}
	if info.Name != "构建" {
		t.Errorf("名称未保留: %q", info.Name)
	}

	// The point of a session-owned pump: output is captured with nobody watching.
	if err := sess.Write([]byte("echo detached-output-marker\n")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "无人连接时也应捕获输出", func() bool {
		sess.mu.Lock()
		defer sess.mu.Unlock()
		return strings.Contains(string(sess.scrollback.Bytes()), "detached-output-marker")
	})
}

// The whole reason for the change: a command started in one connection keeps
// running after that connection goes away, and its output is there on reattach.
func TestSessionSurvivesDetachAndReplaysOnReattach(t *testing.T) {
	svc := newTestService(t, nil)
	sess, err := svc.Create(context.Background(), "", "tester")
	if err != nil {
		t.Fatal(err)
	}

	first := &fakeClient{}
	firstAtt := first.attachment()
	sess.attach(firstAtt)

	if err := sess.Write([]byte("echo before-detach\n")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "第一个客户端应收到输出", func() bool {
		return strings.Contains(first.text(), "before-detach")
	})

	// Browser goes away.
	sess.detach(firstAtt)
	if got := sess.Info().Clients; got != 0 {
		t.Fatalf("分离后不应有客户端，实际 %d", got)
	}

	// Work continues with nobody watching.
	if err := sess.Write([]byte("echo while-detached\n")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "分离期间的输出应进入回放缓冲", func() bool {
		sess.mu.Lock()
		defer sess.mu.Unlock()
		return strings.Contains(string(sess.scrollback.Bytes()), "while-detached")
	})

	// A new browser attaches and gets the whole screen back.
	second := &fakeClient{}
	backlog := sess.attach(second.attachment())
	replay := string(backlog)

	if !strings.Contains(replay, "before-detach") {
		t.Error("重连回放应包含断开之前的输出")
	}
	if !strings.Contains(replay, "while-detached") {
		t.Error("重连回放应包含断开期间的输出")
	}

	// And it is live again.
	if err := sess.Write([]byte("echo after-reattach\n")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "重连后应恢复实时输出", func() bool {
		return strings.Contains(second.text(), "after-reattach")
	})
}

func TestTwoClientsShareOneSession(t *testing.T) {
	svc := newTestService(t, nil)
	sess, err := svc.Create(context.Background(), "", "tester")
	if err != nil {
		t.Fatal(err)
	}

	a, b := &fakeClient{}, &fakeClient{}
	sess.attach(a.attachment())
	sess.attach(b.attachment())

	if got := sess.Info().Clients; got != 2 {
		t.Fatalf("应有 2 个客户端，实际 %d", got)
	}

	if err := sess.Write([]byte("echo shared-marker\n")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "两个客户端都应收到同一份输出", func() bool {
		return strings.Contains(a.text(), "shared-marker") && strings.Contains(b.text(), "shared-marker")
	})
}

// Sizing a shared session to the largest client would draw content the smaller
// one cannot see; full-screen programs then render garbage there.
func TestResizeUsesSmallestAttachedViewport(t *testing.T) {
	svc := newTestService(t, nil)
	sess, err := svc.Create(context.Background(), "", "tester")
	if err != nil {
		t.Fatal(err)
	}

	big, small := &fakeClient{}, &fakeClient{}
	bigAtt, smallAtt := big.attachment(), small.attachment()
	sess.attach(bigAtt)
	sess.attach(smallAtt)

	sess.Resize(bigAtt, 200, 60)
	sess.Resize(smallAtt, 80, 24)

	info := sess.Info()
	if info.Cols != 80 || info.Rows != 24 {
		t.Errorf("应取最小视口 80x24，实际 %dx%d", info.Cols, info.Rows)
	}

	// When the small client leaves, the session can grow to fit the one left.
	sess.detach(smallAtt)
	info = sess.Info()
	if info.Cols != 200 || info.Rows != 60 {
		t.Errorf("小窗口离开后应放大到 200x60，实际 %dx%d", info.Cols, info.Rows)
	}
}

// With nobody attached the size must stay put: reflowing to 0x0 would destroy
// the layout of a full-screen program running in a detached session.
func TestSizeIsKeptWhileDetached(t *testing.T) {
	svc := newTestService(t, nil)
	sess, err := svc.Create(context.Background(), "", "tester")
	if err != nil {
		t.Fatal(err)
	}

	client := &fakeClient{}
	att := client.attachment()
	sess.attach(att)
	sess.Resize(att, 132, 43)
	sess.detach(att)

	info := sess.Info()
	if info.Cols != 132 || info.Rows != 43 {
		t.Errorf("分离后应保留原尺寸，实际 %dx%d", info.Cols, info.Rows)
	}
}

func TestScrollbackIsBounded(t *testing.T) {
	svc := newTestService(t, func(c *config.TerminalConfig) { c.ScrollbackBytes = 1024 })
	sess, err := svc.Create(context.Background(), "", "tester")
	if err != nil {
		t.Fatal(err)
	}

	// Enough output to wrap the buffer several times over.
	if err := sess.Write([]byte("for i in $(seq 1 400); do echo line-$i-padding-padding; done\n")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "应产生足够多的输出", func() bool {
		sess.mu.Lock()
		defer sess.mu.Unlock()
		return strings.Contains(string(sess.scrollback.Bytes()), "line-400")
	})

	sess.mu.Lock()
	size := len(sess.scrollback.Bytes())
	sess.mu.Unlock()

	if size > 1024 {
		t.Errorf("回放缓冲应被限制在 1024 字节内，实际 %d", size)
	}
}

func TestRingBufferKeepsTail(t *testing.T) {
	r := newRingBuffer(10)
	r.Write([]byte("abcdefgh"))
	r.Write([]byte("ijklmn"))

	// Only the newest bytes matter: they are the ones that redraw the screen.
	if got := string(r.Bytes()); got != "efghijklmn" {
		t.Errorf("应保留最后 10 字节，实际 %q", got)
	}

	// A single write larger than the whole buffer must not overflow it.
	r.Write([]byte("0123456789ABCDE"))
	if got := string(r.Bytes()); got != "56789ABCDE" {
		t.Errorf("超长写入应截取尾部，实际 %q", got)
	}
}

func TestMaxSessionsIsEnforced(t *testing.T) {
	svc := newTestService(t, func(c *config.TerminalConfig) { c.MaxSessions = 2 })
	ctx := context.Background()

	for i := range 2 {
		if _, err := svc.Create(ctx, "", "tester"); err != nil {
			t.Fatalf("第 %d 个会话应创建成功: %v", i+1, err)
		}
	}
	if _, err := svc.Create(ctx, "", "tester"); err == nil {
		t.Error("超过上限应被拒绝")
	}

	// Killing one frees a slot.
	sessions := svc.List()
	if err := svc.Kill(ctx, sessions[0].ID, "tester"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(ctx, "", "tester"); err != nil {
		t.Errorf("关闭一个之后应能再创建: %v", err)
	}
}

func TestKillRemovesSessionAndStopsShell(t *testing.T) {
	svc := newTestService(t, nil)
	ctx := context.Background()

	sess, err := svc.Create(ctx, "", "tester")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Kill(ctx, sess.ID, "tester"); err != nil {
		t.Fatal(err)
	}

	if _, ok := svc.Get(sess.ID); ok {
		t.Error("关闭后应从注册表移除")
	}
	if err := svc.Kill(ctx, sess.ID, "tester"); err == nil {
		t.Error("重复关闭应报错而不是静默成功")
	}

	// The pump goroutine must exit, or every killed session leaks one.
	select {
	case <-sess.done:
	case <-time.After(5 * time.Second):
		t.Error("会话的读取协程未退出")
	}
}

func TestExitedShellIsReported(t *testing.T) {
	svc := newTestService(t, nil)
	sess, err := svc.Create(context.Background(), "", "tester")
	if err != nil {
		t.Fatal(err)
	}

	if err := sess.Write([]byte("exit\n")); err != nil {
		t.Fatal(err)
	}

	select {
	case <-sess.done:
	case <-time.After(5 * time.Second):
		t.Fatal("shell 退出后读取协程应结束")
	}

	waitFor(t, "会话应标记为已退出", func() bool { return sess.Info().Exited })
	if sess.Info().ExitMessage == "" {
		t.Error("应给出退出说明")
	}

	// Writing to a dead session must fail rather than silently vanish.
	if err := sess.Write([]byte("echo nope\n")); err == nil {
		t.Error("向已结束的会话写入应报错")
	}
}

func TestListIsOrderedByCreation(t *testing.T) {
	svc := newTestService(t, nil)
	ctx := context.Background()

	first, _ := svc.Create(ctx, "第一个", "tester")
	time.Sleep(10 * time.Millisecond)
	second, _ := svc.Create(ctx, "第二个", "tester")

	list := svc.List()
	if len(list) != 2 {
		t.Fatalf("应有 2 个会话，实际 %d", len(list))
	}
	if list[0].ID != first.ID || list[1].ID != second.ID {
		t.Error("列表应按创建时间排序，否则标签页顺序每次刷新都会变")
	}
}

func TestShutdownClosesEverything(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	svc := New(config.TerminalConfig{
		Shell: "/bin/sh", Enabled: true,
		DetachedTimeout: config.Duration(time.Hour), ScrollbackBytes: 4096,
	}, db)

	sess, err := svc.Create(context.Background(), "", "tester")
	if err != nil {
		t.Fatal(err)
	}
	svc.Shutdown()

	if len(svc.List()) != 0 {
		t.Error("Shutdown 后注册表应为空")
	}
	select {
	case <-sess.done:
	case <-time.After(5 * time.Second):
		t.Error("Shutdown 应终止所有会话的读取协程")
	}

	// Shutdown must be safe to call twice: main defers it and a signal path may
	// also reach it.
	svc.Shutdown()
}

func TestCreateRejectedWhenDisabled(t *testing.T) {
	svc := newTestService(t, func(c *config.TerminalConfig) { c.Enabled = false })
	if _, err := svc.Create(context.Background(), "", "tester"); err == nil {
		t.Error("禁用终端时不应允许创建会话")
	}
}

func TestAttachDisconnectDoesNotPanic(t *testing.T) {
	svc := newTestService(t, nil)
	sess, err := svc.Create(context.Background(), "", "tester")
	if err != nil {
		t.Fatal(err)
	}

	returned := make(chan struct{})
	panicValue := make(chan any, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			panicValue <- recover()
			close(returned)
		}()
		svc.Attach(w, r, sess.ID, "tester")
	}))
	t.Cleanup(server.Close)

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http")
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}

	waitFor(t, "WebSocket 客户端应完成 attach", func() bool {
		return sess.Info().Clients == 1
	})
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}

	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("断开 WebSocket 后 Attach 未返回")
	}
	if got := <-panicValue; got != nil {
		t.Fatalf("断开 WebSocket 不应 panic: %v", got)
	}
}

// The tmux passthrough is what gives sessions that survive a panel restart;
// without per-session substitution every tab would attach to one tmux session.
func TestExpandArgsSubstitutesSessionID(t *testing.T) {
	got := expandArgs([]string{"new-session", "-A", "-s", "panel-{{session}}"}, "abc123")
	want := []string{"new-session", "-A", "-s", "panel-abc123"}

	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("参数替换错误: %v", got)
	}

	// Arguments without the placeholder pass through untouched.
	if plain := expandArgs([]string{"-l"}, "abc123"); plain[0] != "-l" {
		t.Errorf("不含占位符的参数不应被改动: %v", plain)
	}
}

func TestSameOriginCheck(t *testing.T) {
	cases := []struct {
		origin, host string
		allowed      bool
	}{
		{"", "panel.example.com", true},                                    // non-browser client
		{"https://panel.example.com", "panel.example.com", true},           // same origin
		{"http://panel.example.com", "panel.example.com", true},            // same origin, plain http
		{"https://evil.example.com", "panel.example.com", false},           // cross origin
		{"https://panel.example.com.evil.com", "panel.example.com", false}, // suffix trick
	}

	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "/api/terminal/ws", nil)
		req.Host = tc.host
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		if got := sameOrigin(req); got != tc.allowed {
			t.Errorf("origin=%q host=%q 期望 %v，实际 %v", tc.origin, tc.host, tc.allowed, got)
		}
	}
}
