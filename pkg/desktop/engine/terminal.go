//go:build !windows

package engine

import (
	"encoding/json"
	"log"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"github.com/gorilla/websocket"
)

const (
	// maxTerminals bounds the live shells one engine runs.
	maxTerminals = 16
	// terminalReadLimit bounds one WebSocket message from the client.
	terminalReadLimit = 1 << 20
	// terminalHangupGrace is how long a shell gets after SIGHUP.
	terminalHangupGrace = 2 * time.Second
)

// terminalManager tracks the live terminal shells so the engine can stop
// them all on exit.
type terminalManager struct {
	mu     sync.Mutex
	live   map[*terminal]struct{}
	closed bool
}

type terminal struct {
	cmd  *exec.Cmd
	ptmx *os.File
	done chan struct{}
	once sync.Once
}

func newTerminalManager() *terminalManager {
	return &terminalManager{live: map[*terminal]struct{}{}}
}

func (m *terminalManager) add(t *terminal) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || len(m.live) >= maxTerminals {
		return false
	}
	m.live[t] = struct{}{}
	return true
}

func (m *terminalManager) remove(t *terminal) {
	m.mu.Lock()
	delete(m.live, t)
	m.mu.Unlock()
}

func (m *terminalManager) full() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closed || len(m.live) >= maxTerminals
}

// stopAll hangs up every shell and refuses new ones.
func (m *terminalManager) stopAll() {
	m.mu.Lock()
	m.closed = true
	list := make([]*terminal, 0, len(m.live))
	for t := range m.live {
		list = append(list, t)
	}
	m.mu.Unlock()
	var wg sync.WaitGroup
	for _, t := range list {
		wg.Add(1)
		go func(t *terminal) { defer wg.Done(); t.stop() }(t)
	}
	wg.Wait()
}

// stop hangs up the shell's process group, kills it after a grace period
// and closes the PTY. Safe to call more than once.
func (t *terminal) stop() {
	t.once.Do(func() {
		if t.cmd.Process != nil {
			pgid := t.cmd.Process.Pid
			_ = syscall.Kill(-pgid, syscall.SIGHUP)
			select {
			case <-t.done:
			case <-time.After(terminalHangupGrace):
				_ = syscall.Kill(-pgid, syscall.SIGKILL)
				<-t.done
			}
		}
		_ = t.ptmx.Close()
	})
}

// terminalShell is the user's login shell: $SHELL from the login
// environment, else the platform default.
func terminalShell(env []string) string {
	if sh := envValue(env, "SHELL"); sh != "" {
		if _, err := os.Stat(sh); err == nil {
			return sh
		}
	}
	if runtime.GOOS == "darwin" {
		return "/bin/zsh"
	}
	if _, err := os.Stat("/bin/bash"); err == nil {
		return "/bin/bash"
	}
	return "/bin/sh"
}

// terminalResize is the JSON text frame xterm.js sends on resize.
type terminalResize struct {
	Type string `json:"type"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
}

// handleTerminal upgrades to a WebSocket and runs the user's login shell in
// the session folder on a PTY: binary frames carry terminal bytes both ways,
// text frames carry {type:"resize"}. One shell lives as long as one socket.
func (s *server) handleTerminal(w http.ResponseWriter, r *http.Request, root string) {
	if s.terminals.full() {
		writeError(w, http.StatusTooManyRequests, "too many terminals")
		return
	}
	upgrader := websocket.Upgrader{
		// requireLocalClient already validated Origin and Host.
		CheckOrigin: func(*http.Request) bool { return true },
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	conn.SetReadLimit(terminalReadLimit)

	env := LoginEnv(r.Context())
	shell := terminalShell(env)
	cmd := exec.Command(shell, "-l") // #nosec G204 -- the user's own login shell
	cmd.Dir = root
	cmd.Env = withEnv(env, "TERM=xterm-256color", "COLORTERM=truecolor", "ASTONISH_SESSION_DIR="+root)
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 24, Cols: 80})
	if err != nil {
		_ = conn.WriteMessage(websocket.TextMessage, []byte("\r\nCould not start the shell: "+err.Error()+"\r\n"))
		_ = conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseInternalServerErr, "shell failed"))
		return
	}
	t := &terminal{cmd: cmd, ptmx: ptmx, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(t.done)
	}()
	if !s.terminals.add(t) {
		t.stop()
		_ = conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseTryAgainLater, "too many terminals"))
		return
	}
	defer s.terminals.remove(t)
	defer t.stop()
	log.Printf("desktop-engine: terminal started (pid %d)", cmd.Process.Pid)

	var writeMu sync.Mutex
	// PTY -> socket.
	outDone := make(chan struct{})
	go func() {
		defer close(outDone)
		buf := make([]byte, 32<<10)
		for {
			n, err := ptmx.Read(buf)
			if n > 0 {
				writeMu.Lock()
				werr := conn.WriteMessage(websocket.BinaryMessage, buf[:n])
				writeMu.Unlock()
				if werr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	// Socket -> PTY, until the client goes away.
	inDone := make(chan struct{})
	go func() {
		defer close(inDone)
		for {
			mt, msg, err := conn.ReadMessage()
			if err != nil {
				return
			}
			switch mt {
			case websocket.BinaryMessage:
				if _, err := ptmx.Write(msg); err != nil {
					return
				}
			case websocket.TextMessage:
				var rs terminalResize
				if json.Unmarshal(msg, &rs) == nil && rs.Type == "resize" &&
					rs.Cols >= 1 && rs.Cols <= 1000 && rs.Rows >= 1 && rs.Rows <= 1000 {
					_ = pty.Setsize(ptmx, &pty.Winsize{Rows: uint16(rs.Rows), Cols: uint16(rs.Cols)}) // #nosec G115 -- bounded above
				}
			}
		}
	}()
	select {
	case <-inDone:
	case <-t.done:
		// Drain what the shell printed last before closing.
		select {
		case <-outDone:
		case <-time.After(500 * time.Millisecond):
		}
	}
	t.stop()
	writeMu.Lock()
	_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
	writeMu.Unlock()
	log.Printf("desktop-engine: terminal ended (pid %d)", cmd.Process.Pid)
}
