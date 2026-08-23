// Package terminal bridges a browser xterm.js session to a PTY on the server.
//
// This is the most dangerous surface in the panel: it is a root shell reachable
// over HTTP. It is therefore gated three ways — the feature can be disabled
// entirely in config, the WebSocket upgrade requires a valid session *and* the
// session's CSRF token, and the Origin header must match the request host so a
// malicious page cannot open a socket with the user's cookie.
package terminal

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"github.com/gorilla/websocket"

	"github.com/xinjiyuan97/deployment/internal/config"
	"github.com/xinjiyuan97/deployment/internal/store"
)

type Service struct {
	cfg      config.TerminalConfig
	store    *store.Store
	upgrader websocket.Upgrader
}

func New(cfg config.TerminalConfig, s *store.Store) *Service {
	return &Service{
		cfg:   cfg,
		store: s,
		upgrader: websocket.Upgrader{
			ReadBufferSize:  4096,
			WriteBufferSize: 4096,
			CheckOrigin:     sameOrigin,
		},
	}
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
	host := r.Host
	trimmed := strings.TrimPrefix(strings.TrimPrefix(origin, "https://"), "http://")
	return trimmed == host
}

// clientMessage is the JSON envelope the browser sends. Output flows back as
// raw binary frames — wrapping every chunk of shell output in JSON would triple
// the bytes on the wire for `tail -f`.
type clientMessage struct {
	Type string `json:"type"` // input | resize | ping
	Data string `json:"data,omitempty"`
	Cols uint16 `json:"cols,omitempty"`
	Rows uint16 `json:"rows,omitempty"`
}

// Handle upgrades the connection and pumps bytes until either side goes away.
func (s *Service) Handle(w http.ResponseWriter, r *http.Request, actor string) {
	if !s.cfg.Enabled {
		http.Error(w, "web 终端已在配置中禁用", http.StatusForbidden)
		return
	}

	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return // Upgrade already wrote a response.
	}
	defer conn.Close()

	cmd := exec.Command(s.cfg.Shell, s.cfg.Args...)
	cmd.Env = append(os.Environ(),
		"TERM=xterm-256color",
		"PANEL_TERMINAL=1",
		"PANEL_USER="+actor,
	)
	// A new session + controlling terminal, so job control and Ctrl-C behave and
	// killing the leader takes the whole shell down with it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}

	ptmx, err := pty.Start(cmd)
	if err != nil {
		writeClose(conn, fmt.Sprintf("无法启动终端: %v", err))
		s.store.Audit(r.Context(), store.AuditEntry{Actor: actor, Action: "terminal.open", OK: false, Detail: err.Error()})
		return
	}

	s.store.Audit(r.Context(), store.AuditEntry{
		Actor: actor, Action: "terminal.open", OK: true,
		Target: s.cfg.Shell, Detail: fmt.Sprintf("pid=%d", cmd.Process.Pid),
	})

	sess := &session{
		conn:        conn,
		ptmx:        ptmx,
		cmd:         cmd,
		idleTimeout: time.Duration(s.cfg.IdleTimeout),
	}
	defer func() {
		sess.close()
		s.store.Audit(r.Context(), store.AuditEntry{Actor: actor, Action: "terminal.close", OK: true,
			Detail: fmt.Sprintf("pid=%d", cmd.Process.Pid)})
	}()

	sess.run()
}

type session struct {
	conn *websocket.Conn
	ptmx *os.File
	cmd  *exec.Cmd

	idleTimeout time.Duration

	writeMu sync.Mutex
	closed  sync.Once
	done    chan struct{}
	lastAct time.Time
	actMu   sync.Mutex
}

func (s *session) run() {
	s.done = make(chan struct{})
	s.touch()

	go s.pumpPTYToClient()
	go s.watchIdle()

	s.pumpClientToPTY()
}

func (s *session) touch() {
	s.actMu.Lock()
	s.lastAct = time.Now()
	s.actMu.Unlock()
}

func (s *session) idleFor() time.Duration {
	s.actMu.Lock()
	defer s.actMu.Unlock()
	return time.Since(s.lastAct)
}

// pumpClientToPTY reads control messages and keystrokes from the browser.
func (s *session) pumpClientToPTY() {
	defer s.shutdown()

	s.conn.SetReadLimit(1 << 20)
	for {
		msgType, data, err := s.conn.ReadMessage()
		if err != nil {
			return
		}
		s.touch()

		if msgType == websocket.BinaryMessage {
			// Raw binary is treated as keystrokes, which keeps paste of arbitrary
			// bytes (including invalid UTF-8) working.
			if _, err := s.ptmx.Write(data); err != nil {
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
			if _, err := s.ptmx.Write([]byte(msg.Data)); err != nil {
				return
			}
		case "resize":
			if msg.Cols > 0 && msg.Rows > 0 {
				_ = pty.Setsize(s.ptmx, &pty.Winsize{Cols: msg.Cols, Rows: msg.Rows})
			}
		case "ping":
			s.send(websocket.TextMessage, []byte(`{"type":"pong"}`))
		}
	}
}

// pumpPTYToClient streams shell output back as binary frames.
func (s *session) pumpPTYToClient() {
	defer s.shutdown()

	buf := make([]byte, 8192)
	for {
		n, err := s.ptmx.Read(buf)
		if n > 0 {
			if err := s.send(websocket.BinaryMessage, buf[:n]); err != nil {
				return
			}
		}
		if err != nil {
			if err != io.EOF {
				s.send(websocket.TextMessage, []byte(`{"type":"exit"}`))
			}
			return
		}
	}
}

func (s *session) watchIdle() {
	if s.idleTimeout <= 0 {
		return
	}
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-ticker.C:
			if s.idleFor() > s.idleTimeout {
				s.send(websocket.TextMessage,
					fmt.Appendf(nil, `{"type":"timeout","message":"空闲超过 %s，会话已关闭"}`, s.idleTimeout))
				s.shutdown()
				return
			}
		}
	}
}

// send serialises writes: gorilla panics if two goroutines write concurrently,
// and output and control messages come from different ones.
func (s *session) send(msgType int, data []byte) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_ = s.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return s.conn.WriteMessage(msgType, data)
}

func (s *session) shutdown() {
	s.closed.Do(func() {
		close(s.done)
		s.close()
	})
}

func (s *session) close() {
	if s.ptmx != nil {
		s.ptmx.Close()
	}
	if s.cmd != nil && s.cmd.Process != nil {
		// Signal the whole session; the shell's children (an ssh, a top) must go
		// too or they hold the PTY open forever.
		_ = syscall.Kill(-s.cmd.Process.Pid, syscall.SIGHUP)
		go func() { _ = s.cmd.Wait() }()
	}
	_ = s.conn.Close()
}

func writeClose(conn *websocket.Conn, reason string) {
	_ = conn.WriteMessage(websocket.TextMessage,
		fmt.Appendf(nil, `{"type":"error","message":%q}`, reason))
	_ = conn.WriteControl(websocket.CloseMessage,
		websocket.FormatCloseMessage(websocket.CloseInternalServerErr, reason),
		time.Now().Add(time.Second))
}
