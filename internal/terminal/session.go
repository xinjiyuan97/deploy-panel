package terminal

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
)

// Session is a PTY that outlives the WebSocket connections attached to it.
//
// This is the tmux model, and the reason for it is the same: a deploy, a
// migration or a `tail -f` should not die because a laptop lid closed. The PTY
// and its read pump belong to the session, not to any connection; browsers
// attach and detach around them.
//
// What a session survives: closing the tab, reloading the page, losing the
// network, attaching from a second browser. What it does not survive: the panel
// process exiting — see Manager.Shutdown for why that is deliberate.
type Session struct {
	ID        string
	Name      string
	Owner     string
	CreatedAt time.Time

	ptmx *os.File
	cmd  *exec.Cmd

	mu           sync.Mutex
	scrollback   *ringBuffer
	clients      map[*attachment]struct{}
	cols, rows   uint16
	lastActivity time.Time
	detachedAt   time.Time
	exited       bool
	exitMessage  string

	done chan struct{}
}

// attachment is one attached WebSocket.
type attachment struct {
	send  func(data []byte) error
	cols  uint16
	rows  uint16
}

// SessionInfo is the JSON view of a session.
type SessionInfo struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Owner     string    `json:"owner"`
	CreatedAt time.Time `json:"created_at"`
	// Clients is how many browsers are watching right now. 0 means detached but
	// still running.
	Clients      int       `json:"clients"`
	Cols         uint16    `json:"cols"`
	Rows         uint16    `json:"rows"`
	LastActivity time.Time `json:"last_activity"`
	Exited       bool      `json:"exited"`
	ExitMessage  string    `json:"exit_message,omitempty"`
	PID          int       `json:"pid"`
}

func (s *Session) Info() SessionInfo {
	s.mu.Lock()
	defer s.mu.Unlock()

	pid := 0
	if s.cmd != nil && s.cmd.Process != nil {
		pid = s.cmd.Process.Pid
	}
	return SessionInfo{
		ID: s.ID, Name: s.Name, Owner: s.Owner, CreatedAt: s.CreatedAt,
		Clients: len(s.clients), Cols: s.cols, Rows: s.rows,
		LastActivity: s.lastActivity, Exited: s.exited, ExitMessage: s.exitMessage,
		PID: pid,
	}
}

// pump reads the PTY forever, feeding the scrollback and every attached client.
//
// One goroutine per session rather than per connection: with a per-connection
// reader, a detached session would have nobody draining the PTY and the shell
// would block on a full pipe as soon as it produced 64KB of output.
func (s *Session) pump() {
	defer close(s.done)

	buf := make([]byte, 8192)
	for {
		n, err := s.ptmx.Read(buf)
		if n > 0 {
			chunk := make([]byte, n)
			copy(chunk, buf[:n])
			s.broadcast(chunk)
		}
		if err != nil {
			s.markExited(err)
			return
		}
	}
}

func (s *Session) broadcast(data []byte) {
	s.mu.Lock()
	s.scrollback.Write(data)
	s.lastActivity = time.Now()
	clients := make([]*attachment, 0, len(s.clients))
	for c := range s.clients {
		clients = append(clients, c)
	}
	s.mu.Unlock()

	for _, c := range clients {
		// A client that cannot keep up is dropped by its own read loop; a write
		// error here just means it is already going away.
		_ = c.send(data)
	}
}

func (s *Session) markExited(err error) {
	s.mu.Lock()
	s.exited = true
	if s.exitMessage == "" {
		s.exitMessage = describeExit(s.cmd, err)
	}
	s.mu.Unlock()
}

func describeExit(cmd *exec.Cmd, err error) string {
	if cmd != nil {
		if state, waitErr := cmd.Process.Wait(); waitErr == nil && state != nil {
			return fmt.Sprintf("shell 已退出（退出码 %d）", state.ExitCode())
		}
	}
	if err != nil {
		return "会话已结束"
	}
	return "会话已结束"
}

// Write forwards keystrokes to the shell.
func (s *Session) Write(data []byte) error {
	s.mu.Lock()
	s.lastActivity = time.Now()
	exited := s.exited
	s.mu.Unlock()

	if exited {
		return fmt.Errorf("会话已结束")
	}
	_, err := s.ptmx.Write(data)
	return err
}

// attach registers a client and returns the scrollback to replay into it.
func (s *Session) attach(c *attachment) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.clients[c] = struct{}{}
	s.detachedAt = time.Time{}
	return s.scrollback.Bytes()
}

func (s *Session) detach(c *attachment) {
	s.mu.Lock()
	delete(s.clients, c)
	if len(s.clients) == 0 {
		s.detachedAt = time.Now()
	}
	s.mu.Unlock()

	s.applySize()
}

// Resize records a client's viewport and re-applies the session size.
func (s *Session) Resize(c *attachment, cols, rows uint16) {
	if cols == 0 || rows == 0 {
		return
	}
	s.mu.Lock()
	c.cols, c.rows = cols, rows
	s.mu.Unlock()

	s.applySize()
}

// applySize sets the PTY to the smallest attached viewport.
//
// Same rule tmux uses for a shared session: sizing to the largest client would
// draw content the smaller one cannot see, and full-screen programs would
// render garbage there. The smallest window is the only size everyone can render.
func (s *Session) applySize() {
	s.mu.Lock()
	cols, rows := uint16(0), uint16(0)
	for c := range s.clients {
		if c.cols == 0 || c.rows == 0 {
			continue
		}
		if cols == 0 || c.cols < cols {
			cols = c.cols
		}
		if rows == 0 || c.rows < rows {
			rows = c.rows
		}
	}
	if cols == 0 || rows == 0 {
		// Nobody attached: keep the last size so a detached full-screen program
		// does not reflow to 0x0 and lose its layout.
		s.mu.Unlock()
		return
	}
	changed := cols != s.cols || rows != s.rows
	s.cols, s.rows = cols, rows
	ptmx := s.ptmx
	s.mu.Unlock()

	if changed && ptmx != nil {
		_ = pty.Setsize(ptmx, &pty.Winsize{Cols: cols, Rows: rows})
	}
}

// close terminates the shell and everything it started.
func (s *Session) close() {
	s.mu.Lock()
	if s.exitMessage == "" {
		s.exitMessage = "会话已被关闭"
	}
	s.exited = true
	ptmx := s.ptmx
	cmd := s.cmd
	s.mu.Unlock()

	if cmd != nil && cmd.Process != nil {
		// Negative pid targets the whole process group: the shell's children —
		// an ssh, a top, a running deploy — must go too, or they hold the PTY
		// open forever with nobody reading it.
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGHUP)
		go func() {
			time.Sleep(3 * time.Second)
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}()
	}
	if ptmx != nil {
		_ = ptmx.Close()
	}
}

// ---------------------------------------------------------------- ring buffer

// ringBuffer keeps the last `limit` bytes of terminal output so a reattaching
// browser can redraw the screen.
//
// Raw bytes, escape sequences and all: replaying them is what reconstructs the
// screen. Storing decoded text instead would lose colour, cursor position and
// anything drawn by a full-screen program.
type ringBuffer struct {
	buf   []byte
	limit int
}

func newRingBuffer(limit int) *ringBuffer {
	if limit <= 0 {
		limit = 256 << 10
	}
	return &ringBuffer{buf: make([]byte, 0, limit), limit: limit}
}

func (r *ringBuffer) Write(p []byte) {
	if len(p) >= r.limit {
		r.buf = append(r.buf[:0], p[len(p)-r.limit:]...)
		return
	}
	if overflow := len(r.buf) + len(p) - r.limit; overflow > 0 {
		r.buf = append(r.buf[:0], r.buf[overflow:]...)
	}
	r.buf = append(r.buf, p...)
}

func (r *ringBuffer) Bytes() []byte {
	out := make([]byte, len(r.buf))
	copy(out, r.buf)
	return out
}

// ---------------------------------------------------------------- helpers

// expandArgs substitutes {{session}} in the shell arguments with the session id.
//
// This is what makes the tmux passthrough usable: with
//
//	"shell": "tmux", "args": ["new-session", "-A", "-s", "panel-{{session}}"]
//
// each panel session gets its own tmux session instead of every browser tab
// fighting over one, and the shells then survive a panel restart too.
func expandArgs(args []string, sessionID string) []string {
	out := make([]string, len(args))
	for i, arg := range args {
		out[i] = strings.ReplaceAll(arg, "{{session}}", sessionID)
	}
	return out
}
