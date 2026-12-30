//go:build !windows

package engine

import (
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// terminalURL is the ws:// URL of session sid's terminal.
func (e *sessionEngine) terminalURL(sid string, withToken bool) string {
	u := strings.Replace(e.base, "http://", "ws://", 1) + e.sessionURL(sid, "terminal")
	if withToken {
		u += "?token=" + url.QueryEscape(testToken)
	}
	return u
}

// readUntil reads binary frames until the accumulated output contains want.
func readUntil(t *testing.T, conn *websocket.Conn, want string) string {
	t.Helper()
	var got strings.Builder
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(got.String(), want) {
		_ = conn.SetReadDeadline(deadline)
		_, msg, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("waiting for %q: %v (got %q)", want, err, got.String())
		}
		got.Write(msg)
	}
	return got.String()
}

// useLoginEnv makes LoginEnv return env for the rest of the test.
func useLoginEnv(t *testing.T, env []string) {
	t.Helper()
	t.Cleanup(setLoginEnvForTest(env))
}

func TestTerminalShellInSessionFolder(t *testing.T) {
	// A plain /bin/sh keeps the output free of the developer's prompt themes.
	useLoginEnv(t, withEnv(os.Environ(), "SHELL=/bin/sh", "PS1=$ ", "ENV="))
	e, dir := workbenchEngine(t, nil)
	hdr := http.Header{"Origin": {"tauri://localhost"}}
	conn, resp, err := websocket.DefaultDialer.Dial(e.terminalURL("s1", true), hdr)
	if err != nil {
		t.Fatalf("dial: %v (%v)", err, resp)
	}
	if err := conn.WriteMessage(websocket.BinaryMessage, []byte("echo ASTONISH_\"\"TERM_OK; echo \"CWD=$(pwd -P)\"\n")); err != nil {
		t.Fatal(err)
	}
	// One read loop for both lines: they often arrive in the same frame, and
	// a second readUntil would then wait for output that already came.
	if out := readUntil(t, conn, "CWD="+mustReal(t, dir)); !strings.Contains(out, "ASTONISH_TERM_OK") {
		t.Fatalf("no echo before the cwd line: %q", out)
	}
	if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"resize","cols":120,"rows":40}`)); err != nil {
		t.Fatal(err)
	}
	// Garbage text frames are ignored.
	_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"resize","cols":99999,"rows":0}`))
	_ = conn.WriteMessage(websocket.TextMessage, []byte(`not json`))
	if err := conn.WriteMessage(websocket.BinaryMessage, []byte("stty size\n")); err != nil {
		t.Fatal(err)
	}
	readUntil(t, conn, "40 120")
	if err := conn.WriteMessage(websocket.BinaryMessage, []byte("echo \"P\"\"ID=$$:\"\n")); err != nil {
		t.Fatal(err)
	}
	var acc strings.Builder
	re := regexp.MustCompile(`PID=(\d+):`)
	var m []string
	deadline := time.Now().Add(10 * time.Second)
	for m == nil {
		_ = conn.SetReadDeadline(deadline)
		_, msg, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("waiting for pid: %v (%q)", err, acc.String())
		}
		acc.Write(msg)
		m = re.FindStringSubmatch(acc.String())
	}
	pid, _ := strconv.Atoi(m[1])
	if pid <= 0 {
		t.Fatalf("no shell pid in %q", acc.String())
	}
	_ = conn.Close()
	deadline = time.Now().Add(5 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("shell %d still running after the socket closed", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestTerminalAuth(t *testing.T) {
	e, _ := workbenchEngine(t, nil)
	_, resp, err := websocket.DefaultDialer.Dial(e.terminalURL("s1", false), http.Header{"Origin": {"tauri://localhost"}})
	if err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no token: err=%v resp=%v, want 401", err, resp)
	}
	_, resp, err = websocket.DefaultDialer.Dial(e.terminalURL("s1", true), http.Header{"Origin": {"https://evil.example"}})
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("foreign origin: err=%v resp=%v, want 403", err, resp)
	}
	_, resp, err = websocket.DefaultDialer.Dial(e.terminalURL("unknown", true), http.Header{"Origin": {"tauri://localhost"}})
	if err == nil || resp == nil || resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown session: err=%v resp=%v, want 404", err, resp)
	}
	// ?token= is accepted only on terminal routes.
	if resp := e.do(t, http.MethodGet, e.sessionURL("s1", "files")+"?token="+testToken, nil, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("token query on files = %d, want 401", resp.StatusCode)
	}
}

func TestTerminalTokenQueryPaths(t *testing.T) {
	for path, want := range map[string]bool{
		pathSpikeWS: true,
		pathRepositories + "/r1/sessions/s1/terminal":   true,
		pathRepositories + "/r1/sessions/s1/files":      false,
		pathRepositories + "/r1/sessions/terminal":      false,
		pathRepositories + "/r1/sessions/s1/x/terminal": false,
		pathRepositories + "//sessions/s1/terminal":     false,
		"/local/v1/other/r1/sessions/s1/terminal":       false,
	} {
		if got := tokenQueryAllowed(path); got != want {
			t.Errorf("tokenQueryAllowed(%q) = %v, want %v", path, got, want)
		}
	}
}

func TestTerminalShellFallback(t *testing.T) {
	if got := terminalShell([]string{"SHELL=/does/not/exist"}); got == "/does/not/exist" {
		t.Fatal("missing $SHELL used")
	}
	if _, err := os.Stat("/bin/sh"); err == nil {
		if got := terminalShell([]string{"SHELL=/bin/sh"}); got != "/bin/sh" {
			t.Fatalf("shell = %q", got)
		}
	}
}
