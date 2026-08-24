// Package terminal bridges a browser xterm.js session to a PTY on the server,
// with tmux-style persistent sessions.
//
// This is the most dangerous surface in the panel: it is a root shell reachable
// over HTTP. It is therefore gated three ways — the feature can be disabled
// entirely in config, the WebSocket upgrade requires a valid session *and* the
// session's CSRF token, and the Origin header must match the request host so a
// malicious page cannot open a socket with the user's cookie.
package terminal

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"github.com/gorilla/websocket"

	"github.com/xinjiyuan97/deployment/internal/config"
	"github.com/xinjiyuan97/deployment/internal/store"
)

var (
	ErrDisabled      = errors.New("web 终端已在配置中禁用")
	ErrSessionLimit  = errors.New("终端会话数已达上限")
	ErrNoSuchSession = errors.New("会话不存在或已结束")
)

type Service struct {
	cfg      config.TerminalConfig
	store    *store.Store
	upgrader websocket.Upgrader

	mu       sync.Mutex
	sessions map[string]*Session

	stop chan struct{}
	once sync.Once
}

func New(cfg config.TerminalConfig, s *store.Store) *Service {
	svc := &Service{
		cfg:      cfg,
		store:    s,
		sessions: make(map[string]*Session),
		stop:     make(chan struct{}),
		upgrader: websocket.Upgrader{
			ReadBufferSize:  4096,
			WriteBufferSize: 4096,
			CheckOrigin:     sameOrigin,
		},
	}
	if cfg.Enabled {
		go svc.reap()
	}
	return svc
}

func (s *Service) Enabled() bool { return s.cfg.Enabled }

// sameOrigin rejects cross-origin upgrades. The panel is a single-origin SPA;
// there is no legitimate reason for another site to open this socket, and the
// default gorilla behaviour (allow everything) would make the session cookie
// enough to get a shell from any page the user visits.
func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		// Non-browser clients (curl, a CLI) send no Origin. They also cannot be
		// tricked by a malicious page, and they still need a valid session.
		return true
	}
	trimmed := strings.TrimPrefix(strings.TrimPrefix(origin, "https://"), "http://")
	return trimmed == r.Host
}

// ---------------------------------------------------------------- registry

func (s *Service) List() []SessionInfo {
	s.mu.Lock()
	sessions := make([]*Session, 0, len(s.sessions))
	for _, sess := range s.sessions {
		sessions = append(sessions, sess)
	}
	s.mu.Unlock()

	out := make([]SessionInfo, 0, len(sessions))
	for _, sess := range sessions {
		out = append(out, sess.Info())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

func (s *Service) Get(id string) (*Session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[id]
	return sess, ok
}

// Create spawns a new PTY and registers it. The session starts running
// immediately, before any browser attaches.
func (s *Service) Create(ctx context.Context, name, owner string) (*Session, error) {
	if !s.cfg.Enabled {
		return nil, ErrDisabled
	}

	s.mu.Lock()
	if s.cfg.MaxSessions > 0 && len(s.sessions) >= s.cfg.MaxSessions {
		s.mu.Unlock()
		return nil, fmt.Errorf("%w（%d）", ErrSessionLimit, s.cfg.MaxSessions)
	}
	s.mu.Unlock()

	id, err := newSessionID()
	if err != nil {
		return nil, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = "会话 " + id[:4]
	}

	cmd := exec.Command(s.cfg.Shell, expandArgs(s.cfg.Args, id)...)
	cmd.Env = append(os.Environ(),
		"TERM=xterm-256color",
		"PANEL_TERMINAL=1",
		"PANEL_TERMINAL_SESSION="+id,
		"PANEL_USER="+owner,
	)
	// A new session with its own controlling terminal, so job control and Ctrl-C
	// behave and killing the leader takes the whole shell down with it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}

	// Start at a plausible size rather than 0x0: a program that runs before the
	// first browser attaches (the shell's own prompt, a profile script) would
	// otherwise wrap at column zero.
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: 120, Rows: 32})
	if err != nil {
		return nil, fmt.Errorf("无法启动终端: %w", err)
	}

	sess := &Session{
		ID: id, Name: name, Owner: owner, CreatedAt: time.Now(),
		ptmx: ptmx, cmd: cmd,
		scrollback:   newRingBuffer(s.cfg.ScrollbackBytes),
		clients:      make(map[*attachment]struct{}),
		cols:         120,
		rows:         32,
		lastActivity: time.Now(),
		detachedAt:   time.Now(),
		done:         make(chan struct{}),
	}

	s.mu.Lock()
	s.sessions[id] = sess
	s.mu.Unlock()

	go sess.pump()
	go s.watchExit(sess)

	s.store.Audit(ctx, store.AuditEntry{
		Actor: owner, Action: "terminal.session.create", Target: name, OK: true,
		Detail: fmt.Sprintf("id=%s pid=%d shell=%s", id, cmd.Process.Pid, s.cfg.Shell),
	})
	return sess, nil
}

// watchExit removes a session from the registry once its shell is gone. It
// lingers briefly so attached browsers can render the exit notice instead of
// seeing the session vanish out from under them.
func (s *Service) watchExit(sess *Session) {
	<-sess.done

	select {
	case <-time.After(30 * time.Second):
	case <-s.stop:
	}

	s.mu.Lock()
	delete(s.sessions, sess.ID)
	s.mu.Unlock()
}

func (s *Service) Kill(ctx context.Context, id, actor string) error {
	s.mu.Lock()
	sess, ok := s.sessions[id]
	if ok {
		delete(s.sessions, id)
	}
	s.mu.Unlock()

	if !ok {
		return ErrNoSuchSession
	}
	sess.close()

	s.store.Audit(ctx, store.AuditEntry{
		Actor: actor, Action: "terminal.session.kill", Target: sess.Name, OK: true,
		Detail: "id=" + id,
	})
	return nil
}

func (s *Service) Rename(id, name string) error {
	sess, ok := s.Get(id)
	if !ok {
		return ErrNoSuchSession
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("名称不能为空")
	}
	sess.mu.Lock()
	sess.Name = name
	sess.mu.Unlock()
	return nil
}

// reap kills sessions that nobody has been attached to for too long.
//
// Persistence has to be bounded or a forgotten tab leaks a root shell forever.
// The clock only runs while a session is detached *and* quiet: a `tail -f`
// nobody is watching still counts as alive, because output means the thing the
// session was opened for is still happening.
func (s *Service) reap() {
	timeout := time.Duration(s.cfg.DetachedTimeout)
	if timeout <= 0 {
		return
	}

	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-s.stop:
			return
		case <-ticker.C:
			now := time.Now()
			var expired []*Session

			s.mu.Lock()
			for id, sess := range s.sessions {
				sess.mu.Lock()
				idle := len(sess.clients) == 0 &&
					!sess.detachedAt.IsZero() &&
					now.Sub(sess.detachedAt) > timeout &&
					now.Sub(sess.lastActivity) > timeout
				sess.mu.Unlock()

				if idle {
					expired = append(expired, sess)
					delete(s.sessions, id)
				}
			}
			s.mu.Unlock()

			for _, sess := range expired {
				sess.close()
				s.store.Audit(context.Background(), store.AuditEntry{
					Actor: "system", Action: "terminal.session.expire", Target: sess.Name, OK: true,
					Detail: fmt.Sprintf("id=%s 分离超过 %s", sess.ID, timeout),
				})
			}
		}
	}
}

// Shutdown kills every session.
//
// Sessions are deliberately not left running across a panel restart: they were
// started with Setsid, so they would survive as orphans with a dangling PTY
// master and no way to ever reattach — a leak that looks like persistence.
// Operators who need shells to outlive the panel should point `shell` at tmux
// (see expandArgs), which is built for exactly that.
func (s *Service) Shutdown() {
	s.once.Do(func() { close(s.stop) })

	s.mu.Lock()
	sessions := make([]*Session, 0, len(s.sessions))
	for id, sess := range s.sessions {
		sessions = append(sessions, sess)
		delete(s.sessions, id)
	}
	s.mu.Unlock()

	for _, sess := range sessions {
		sess.close()
	}
}

func newSessionID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("生成会话 id: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// ---------------------------------------------------------------- websocket

// clientMessage is the JSON envelope the browser sends. Output flows back as
// raw binary frames — wrapping every chunk of shell output in JSON would triple
// the bytes on the wire for `tail -f`.
type clientMessage struct {
	Type string `json:"type"` // input | resize | ping
	Data string `json:"data,omitempty"`
	Cols uint16 `json:"cols,omitempty"`
	Rows uint16 `json:"rows,omitempty"`
}

// Attach upgrades the connection and wires it to an existing session.
func (s *Service) Attach(w http.ResponseWriter, r *http.Request, sessionID, actor string) {
	if !s.cfg.Enabled {
		http.Error(w, ErrDisabled.Error(), http.StatusForbidden)
		return
	}

	sess, ok := s.Get(sessionID)
	if !ok {
		http.Error(w, ErrNoSuchSession.Error(), http.StatusNotFound)
		return
	}

	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return // Upgrade already wrote a response.
	}
	defer conn.Close()

	client := &conn2{conn: conn, closed: make(chan struct{})}
	// Always release the session-exit relay when this attachment ends. Attach
	// can return for several reasons besides a WebSocket read error (for
	// example, a failed PTY write), so signalling from one deferred cleanup
	// keeps every path safe and avoids leaking the relay goroutine.
	defer close(client.closed)
	att := &attachment{send: func(data []byte) error {
		return client.write(websocket.BinaryMessage, data)
	}}

	// Replay the scrollback before going live. The browser resets its terminal
	// first, so the screen is always reconstructed from the server's buffer and
	// a reattach looks the same whether the tab was reloaded or never left.
	backlog := sess.attach(att)
	defer sess.detach(att)

	_ = client.write(websocket.TextMessage,
		fmt.Appendf(nil, `{"type":"attached","session":%q,"name":%q,"replay":%d}`,
			sess.ID, sess.Info().Name, len(backlog)))

	if len(backlog) > 0 {
		if err := client.write(websocket.BinaryMessage, backlog); err != nil {
			return
		}
	}
	if info := sess.Info(); info.Exited {
		_ = client.write(websocket.TextMessage,
			fmt.Appendf(nil, `{"type":"exit","message":%q}`, info.ExitMessage))
	}

	// Relay the session's death to this client without racing the read loop.
	go func() {
		select {
		case <-sess.done:
			_ = client.write(websocket.TextMessage,
				fmt.Appendf(nil, `{"type":"exit","message":%q}`, sess.Info().ExitMessage))
		case <-client.closed:
		}
	}()

	s.store.Audit(r.Context(), store.AuditEntry{
		Actor: actor, Action: "terminal.attach", Target: sess.Name, OK: true,
		Detail: "id=" + sess.ID,
	})

	conn.SetReadLimit(1 << 20)
	for {
		msgType, data, err := conn.ReadMessage()
		if err != nil {
			return
		}

		if msgType == websocket.BinaryMessage {
			// Raw binary is treated as keystrokes, which keeps paste of arbitrary
			// bytes (including invalid UTF-8) working.
			if err := sess.Write(data); err != nil {
				return
			}
			continue
		}

		var msg clientMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			continue
		}
		switch msg.Type {
		case "input":
			if err := sess.Write([]byte(msg.Data)); err != nil {
				return
			}
		case "resize":
			sess.Resize(att, msg.Cols, msg.Rows)
		case "ping":
			_ = client.write(websocket.TextMessage, []byte(`{"type":"pong"}`))
		}
	}
}

// conn2 serialises writes. gorilla panics if two goroutines write concurrently,
// and shell output, control messages and the exit notice come from three.
type conn2 struct {
	conn   *websocket.Conn
	mu     sync.Mutex
	closed chan struct{}
}

func (c *conn2) write(msgType int, data []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return c.conn.WriteMessage(msgType, data)
}
