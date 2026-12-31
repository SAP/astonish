package engine

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/SAP/astonish/pkg/config"
)

const testToken = "0123456789abcdef0123456789abcdef0123456789abcdef"

type runningEngine struct {
	base   string
	stdin  *io.PipeWriter
	done   chan error
	config string
}

// syncBuffer collects stdout and signals the first line.
type lineWriter struct {
	mu    sync.Mutex
	buf   strings.Builder
	first chan string
	sent  bool
}

func (l *lineWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf.Write(p)
	if !l.sent {
		if s := l.buf.String(); strings.Contains(s, "\n") {
			l.sent = true
			l.first <- strings.SplitN(s, "\n", 2)[0]
		}
	}
	return len(p), nil
}

func startEngine(t *testing.T, devOrigins ...string) *runningEngine {
	t.Helper()
	base := t.TempDir()
	pr, pw := io.Pipe()
	out := &lineWriter{first: make(chan string, 1)}
	done := make(chan error, 1)
	go func() {
		done <- Run(context.Background(), Options{Stdin: pr, Stdout: out, ConfigBase: base, Version: "test", DevOrigins: devOrigins})
	}()
	if _, err := fmt.Fprintf(pw, "%s\n", testToken); err != nil {
		t.Fatal(err)
	}
	var ready ReadyEvent
	select {
	case line := <-out.first:
		if err := json.Unmarshal([]byte(line), &ready); err != nil {
			t.Fatalf("ready line %q: %v", line, err)
		}
	case err := <-done:
		t.Fatalf("engine exited early: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("no ready line")
	}
	if ready.Event != "ready" || ready.Port == 0 || ready.API != APIVersion || ready.Version != "test" {
		t.Fatalf("unexpected ready event %+v", ready)
	}
	configDir, err := config.ConfigDirFromBase(base)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(configDir, "logs"); ready.LogDir != want {
		t.Fatalf("ready logDir = %q, want %q", ready.LogDir, want)
	}
	e := &runningEngine{base: fmt.Sprintf("http://127.0.0.1:%d", ready.Port), stdin: pw, done: done, config: base}
	t.Cleanup(func() {
		_ = pw.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	})
	return e
}

func (e *runningEngine) do(t *testing.T, method, path string, body io.Reader, hdr map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, e.base+path, body)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range hdr {
		if k == "Host" {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func auth(extra ...string) map[string]string {
	h := map[string]string{"Authorization": "Bearer " + testToken}
	for i := 0; i+1 < len(extra); i += 2 {
		h[extra[i]] = extra[i+1]
	}
	return h
}

func TestEngineAuthGuards(t *testing.T) {
	e := startEngine(t)
	cases := []struct {
		name string
		hdr  map[string]string
		want int
	}{
		{"token", auth(), http.StatusOK},
		{"no token", nil, http.StatusUnauthorized},
		{"wrong token", map[string]string{"Authorization": "Bearer nope"}, http.StatusUnauthorized},
		{"foreign origin", auth("Origin", "https://evil.example"), http.StatusForbidden},
		{"tauri origin", auth("Origin", "tauri://localhost"), http.StatusOK},
		{"windows origin", auth("Origin", "http://tauri.localhost"), http.StatusOK},
		{"dev origin not enabled", auth("Origin", "http://localhost:1420"), http.StatusForbidden},
		{"rebinding host", auth("Host", "evil.example"), http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := e.do(t, http.MethodGet, pathHealth, nil, tc.hdr)
			if resp.StatusCode != tc.want {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.want)
			}
		})
	}
	resp := e.do(t, http.MethodGet, pathHealth, nil, auth("Origin", "tauri://localhost"))
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "tauri://localhost" {
		t.Fatalf("ACAO = %q", got)
	}
}

func TestEnginePreflightAllowsEveryRouteMethod(t *testing.T) {
	const origin = "http://localhost:1420"
	e := startEngine(t, origin)
	resp := e.do(t, http.MethodGet, pathHealth, nil, auth("Origin", origin))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dev origin status = %d", resp.StatusCode)
	}
	for _, m := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		t.Run(m, func(t *testing.T) {
			pre := e.do(t, http.MethodOptions, pathConfigSummary, nil, map[string]string{"Origin": origin, "Access-Control-Request-Method": m})
			h := pre.Header
			if pre.StatusCode != http.StatusNoContent ||
				!strings.Contains(h.Get("Access-Control-Allow-Methods"), m) ||
				!strings.Contains(h.Get("Access-Control-Allow-Headers"), "Authorization") ||
				h.Get("Access-Control-Allow-Origin") != origin {
				t.Fatalf("preflight %s = %d %v", m, pre.StatusCode, h)
			}
		})
	}
}

// TestEnginePreflightAllowsStudioHeaders: Studio chat in the app (P5b) sends
// X-Requested-With and X-Astonish-Team on every gateway call; a preflight
// that does not allow them makes the webview drop every chat request.
func TestEnginePreflightAllowsStudioHeaders(t *testing.T) {
	const origin = "http://localhost:1420"
	e := startEngine(t, origin)
	pre := e.do(t, http.MethodOptions, pathRemote+"sessions", nil, map[string]string{
		"Origin": origin, "Access-Control-Request-Method": http.MethodGet,
		"Access-Control-Request-Headers": "authorization,x-requested-with,x-astonish-team",
	})
	allowed := strings.ToLower(pre.Header.Get("Access-Control-Allow-Headers"))
	for _, h := range []string{"authorization", "content-type", "x-requested-with", "x-astonish-team", "last-event-id"} {
		if !strings.Contains(allowed, h) {
			t.Fatalf("preflight does not allow %s: %q", h, allowed)
		}
	}
}

func TestEngineMethodsCoveredByCORS(t *testing.T) {
	allowed := map[string]bool{}
	for _, m := range strings.Split(corsMethods, ",") {
		allowed[strings.TrimSpace(m)] = true
	}
	for _, m := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		if !allowed[m] {
			t.Errorf("corsMethods %q lacks %s, which routes use", corsMethods, m)
		}
	}
}

func TestEngineHealthAndConfigSummary(t *testing.T) {
	e := startEngine(t)
	var health map[string]string
	if err := json.NewDecoder(e.do(t, http.MethodGet, pathHealth, nil, auth()).Body).Decode(&health); err != nil {
		t.Fatal(err)
	}
	if health["status"] != "ok" || !strings.HasPrefix(health["configDir"], e.config) {
		t.Fatalf("health = %v", health)
	}
	var s ConfigSummary
	if err := json.NewDecoder(e.do(t, http.MethodGet, pathConfigSummary, nil, auth()).Body).Decode(&s); err != nil {
		t.Fatal(err)
	}
	if s.ConfigExists || s.Configured || !s.NeedsSetup || len(s.Providers) != 0 {
		t.Fatalf("empty config summary = %+v", s)
	}
}

func TestConfigSummaryNeverLeaksSecrets(t *testing.T) {
	base := t.TempDir()
	dir := base + "/astonish"
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	yaml := "general:\n  default_provider: openai\n  default_model: gpt-4o\nproviders:\n  openai:\n    type: openai\n    api_key: sk-SECRET-VALUE\n"
	if err := os.WriteFile(dir+"/config.yaml", []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := LoadConfigSummary(base)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Configured || s.DefaultProvider != "openai" || s.DefaultModel != "gpt-4o" || len(s.Providers) != 1 {
		t.Fatalf("summary = %+v", s)
	}
	raw, _ := json.Marshal(s)
	if strings.Contains(string(raw), "SECRET") {
		t.Fatalf("summary leaks secret: %s", raw)
	}
}

func TestEngineRepositoriesAPI(t *testing.T) {
	e := startEngine(t)
	dir := t.TempDir()
	body := fmt.Sprintf(`{"path":%q}`, dir)
	if r := e.do(t, http.MethodPost, pathRepositories, strings.NewReader(body), auth()); r.StatusCode != http.StatusCreated {
		t.Fatalf("add = %d", r.StatusCode)
	}
	r := e.do(t, http.MethodPost, pathRepositories, strings.NewReader(body), auth())
	if r.StatusCode != http.StatusConflict {
		t.Fatalf("duplicate = %d", r.StatusCode)
	}
	if r := e.do(t, http.MethodPost, pathRepositories, strings.NewReader(`{"path":"relative"}`), auth()); r.StatusCode != http.StatusBadRequest {
		t.Fatalf("relative = %d", r.StatusCode)
	}
	var list struct {
		Repositories []Repository `json:"repositories"`
	}
	if err := json.NewDecoder(e.do(t, http.MethodGet, pathRepositories, nil, auth()).Body).Decode(&list); err != nil {
		t.Fatal(err)
	}
	if len(list.Repositories) != 1 {
		t.Fatalf("list = %+v", list)
	}
	id := list.Repositories[0].ID
	if r := e.do(t, http.MethodDelete, pathRepositories+"/"+id, nil, auth()); r.StatusCode != http.StatusNoContent {
		t.Fatalf("delete = %d", r.StatusCode)
	}
	if r := e.do(t, http.MethodDelete, pathRepositories+"/"+id, nil, auth()); r.StatusCode != http.StatusNotFound {
		t.Fatalf("delete again = %d", r.StatusCode)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("folder removed from disk: %v", err)
	}
}

func TestEngineSpikeSSE(t *testing.T) {
	old := spikeTick
	spikeTick = 10 * time.Millisecond
	t.Cleanup(func() { spikeTick = old })
	e := startEngine(t)
	resp := e.do(t, http.MethodGet, pathSpikeSSE+"?count=3", nil, auth())
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	sc := bufio.NewScanner(resp.Body)
	ticks, done := 0, false
	for sc.Scan() {
		switch sc.Text() {
		case "event: tick":
			ticks++
		case "event: done":
			done = true
		}
	}
	if ticks != 3 || !done {
		t.Fatalf("ticks=%d done=%v", ticks, done)
	}
}

func TestEngineSpikeWebSocket(t *testing.T) {
	e := startEngine(t)
	url := strings.Replace(e.base, "http", "ws", 1) + pathSpikeWS
	if _, _, err := websocket.DefaultDialer.Dial(url, nil); err == nil {
		t.Fatal("websocket without token connected")
	}
	conn, _, err := websocket.DefaultDialer.Dial(url+"?token="+testToken, http.Header{"Origin": {"tauri://localhost"}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.WriteMessage(websocket.TextMessage, []byte("ping")); err != nil {
		t.Fatal(err)
	}
	_, msg, err := conn.ReadMessage()
	if err != nil || string(msg) != "ping" {
		t.Fatalf("echo = %q %v", msg, err)
	}
	if _, _, err := websocket.DefaultDialer.Dial(url+"?token="+testToken, http.Header{"Origin": {"https://evil.example"}}); err == nil {
		t.Fatal("websocket from foreign origin connected")
	}
}

func TestEngineExitsOnStdinClose(t *testing.T) {
	e := startEngine(t)
	_ = e.stdin.Close()
	select {
	case err := <-e.done:
		if err != nil {
			t.Fatalf("Run returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("engine did not exit after stdin closed")
	}
}

func TestEngineRequiresToken(t *testing.T) {
	err := Run(context.Background(), Options{Stdin: strings.NewReader("short\n"), Stdout: io.Discard, ConfigBase: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "missing token") {
		t.Fatalf("err = %v", err)
	}
	err = Run(context.Background(), Options{Stdin: strings.NewReader(testToken + "\n"), Stdout: io.Discard, ConfigBase: t.TempDir(), Listen: "0.0.0.0:0"})
	if err == nil || !strings.Contains(err.Error(), "non-loopback") {
		t.Fatalf("non-loopback err = %v", err)
	}
}
