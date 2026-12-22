// Command codecloudsmoke drives a running Astonish daemon through the Code
// Cloud infrastructure (sessions, terminal, previews, modes, UI bundle)
// without needing a model provider. Stages are registered by per-file init()
// functions; add a new file for a new stage instead of editing this one.
//
// Usage: go run ./tests/codecloudsmoke -base http://localhost:9393 -stages all
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

type stage struct {
	name string
	run  func(*harness) error
}

var stages []stage

// register adds a stage; stages execute in registration (file name) order.
func register(name string, fn func(*harness) error) { stages = append(stages, stage{name, fn}) }

type harness struct {
	base   string
	token  string
	client *http.Client
	stage  string
	failed bool
	// email/password: cookie sign-in like Studio (multi-user daemons),
	// renewed before the 15-minute access cookie expires.
	email, password string
	loggedInAt      time.Time
	// created session IDs, deleted on exit as a safety net.
	created map[string]bool
}

type codeSession struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Status    string `json:"status"`
	Container string `json:"container"`
	Workspace string `json:"workspace"`
	IsRunning bool   `json:"isRunning"`
	Error     string `json:"error"`
}

// localhostDialer resolves *.localhost (preview hosts) to the loopback.
func localhostDialer() func(ctx context.Context, network, addr string) (net.Conn, error) {
	d := &net.Dialer{Timeout: 10 * time.Second}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err == nil && strings.HasSuffix(host, ".localhost") {
			addr = net.JoinHostPort("127.0.0.1", port)
		}
		return d.DialContext(ctx, network, addr)
	}
}

func newClient() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{
		Jar:       jar,
		Timeout:   200 * time.Second,
		Transport: &http.Transport{DialContext: localhostDialer()},
	}
}

func (h *harness) pass(step string) { fmt.Printf("PASS %s/%s\n", h.stage, step) }
func (h *harness) skip(step, why string) {
	fmt.Printf("SKIP %s/%s (%s)\n", h.stage, step, why)
}
func (h *harness) fail(step string, err error) error {
	h.failed = true
	return fmt.Errorf("%s/%s: %w", h.stage, step, err)
}

// ensureLogin signs in (again) with the cookie flow when credentials are
// configured and the last sign-in is older than ten minutes.
func (h *harness) ensureLogin() error {
	if h.email == "" || time.Since(h.loggedInAt) < 10*time.Minute {
		return nil
	}
	raw, _ := json.Marshal(map[string]string{"email": h.email, "password": h.password})
	resp, err := h.client.Post(h.base+"/api/auth/login", "application/json", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("login: HTTP %d %s", resp.StatusCode, data)
	}
	h.loggedInAt = time.Now()
	return nil
}

// authHeader sets the bearer token or the session cookies on hdr.
func (h *harness) authHeader(hdr http.Header) {
	if h.token != "" {
		hdr.Set("Authorization", "Bearer "+h.token)
	}
	if h.email != "" {
		// Cookie-authenticated mutations need Studio's CSRF header.
		hdr.Set("X-Requested-With", "XMLHttpRequest")
	}
	if h.email != "" && h.client.Jar != nil {
		if u, err := url.Parse(h.base); err == nil {
			var parts []string
			for _, c := range h.client.Jar.Cookies(u) {
				parts = append(parts, c.Name+"="+c.Value)
			}
			if len(parts) > 0 {
				hdr.Set("Cookie", strings.Join(parts, "; "))
			}
		}
	}
}

func (h *harness) request(method, path string, body any) (int, []byte, error) {
	if err := h.ensureLogin(); err != nil {
		return 0, nil, err
	}
	var rd io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, h.base+path, rd)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if h.token != "" {
		req.Header.Set("Authorization", "Bearer "+h.token)
	}
	if h.email != "" {
		req.Header.Set("X-Requested-With", "XMLHttpRequest")
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, data, nil
}

func (h *harness) createSession(title string) (*codeSession, error) {
	code, data, err := h.request(http.MethodPost, "/api/code/sessions", map[string]string{"title": title})
	if err != nil {
		return nil, err
	}
	if code != http.StatusCreated {
		return nil, fmt.Errorf("create session: HTTP %d %s", code, data)
	}
	var s codeSession
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, err
	}
	h.created[s.ID] = true
	return &s, nil
}

func (h *harness) getSession(id string) (int, *codeSession, error) {
	code, data, err := h.request(http.MethodGet, "/api/code/sessions/"+id, nil)
	if err != nil || code != http.StatusOK {
		return code, nil, err
	}
	var s codeSession
	return code, &s, json.Unmarshal(data, &s)
}

func (h *harness) deleteSession(id string) (int, error) {
	code, _, err := h.request(http.MethodDelete, "/api/code/sessions/"+id, nil)
	if code == http.StatusNoContent {
		delete(h.created, id)
	}
	return code, err
}

// waitFor polls cond until it returns true or the timeout elapses.
func waitFor(timeout time.Duration, cond func() (bool, error)) error {
	deadline := time.Now().Add(timeout)
	var last error
	for time.Now().Before(deadline) {
		ok, err := cond()
		if ok {
			return nil
		}
		last = err
		time.Sleep(time.Second)
	}
	if last != nil {
		return fmt.Errorf("timed out after %s: %w", timeout, last)
	}
	return fmt.Errorf("timed out after %s", timeout)
}

func (h *harness) waitRunning(id string, timeout time.Duration) error {
	return waitFor(timeout, func() (bool, error) {
		_, s, err := h.getSession(id)
		if err != nil || s == nil {
			return false, err
		}
		if s.Status == "error" {
			return false, fmt.Errorf("session error: %s", s.Error)
		}
		return s.Status == "running", fmt.Errorf("status %s", s.Status)
	})
}

// dialTerminal opens the session terminal WebSocket. It returns the HTTP
// status when the upgrade is refused.
func (h *harness) dialTerminal(id string) (*websocket.Conn, int, error) {
	u := "ws" + strings.TrimPrefix(h.base, "http") + "/api/code/sessions/" + id + "/terminal"
	if err := h.ensureLogin(); err != nil {
		return nil, 0, err
	}
	hdr := http.Header{}
	h.authHeader(hdr)
	dialer := websocket.Dialer{HandshakeTimeout: 30 * time.Second, NetDialContext: localhostDialer()}
	conn, resp, err := dialer.Dial(u, hdr)
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		return nil, status, err
	}
	return conn, http.StatusSwitchingProtocols, nil
}

// termExec runs cmd in a fresh terminal and waits for marker in the output.
func (h *harness) termExec(id, cmd, marker string, timeout time.Duration) (string, error) {
	conn, status, err := h.dialTerminal(id)
	if err != nil {
		return "", fmt.Errorf("terminal dial (HTTP %d): %w", status, err)
	}
	defer conn.Close()
	_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"resize","cols":200,"rows":50}`))
	if err := conn.WriteMessage(websocket.BinaryMessage, []byte(cmd+"\n")); err != nil {
		return "", err
	}
	var out strings.Builder
	msgs := make(chan []byte, 64)
	errc := make(chan error, 1)
	go func() {
		for {
			_, msg, err := conn.ReadMessage()
			if err != nil {
				errc <- err
				return
			}
			msgs <- msg
		}
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case <-timer.C:
			tail := out.String()
			if len(tail) > 400 {
				tail = tail[len(tail)-400:]
			}
			return out.String(), fmt.Errorf("marker %q not seen within %s; output tail: %q", marker, timeout, tail)
		case err := <-errc:
			return out.String(), err
		case msg := <-msgs:
			out.Write(msg)
			// The echoed command line also contains the marker text; require
			// it on its own line.
			for _, line := range strings.Split(out.String(), "\n") {
				line = ansiCSI.ReplaceAllString(line, "")
				if i := strings.LastIndex(strings.TrimRight(line, "\r"), "\r"); i >= 0 {
					line = line[i+1:]
				}
				if strings.TrimSpace(line) == marker {
					return out.String(), nil
				}
			}
		}
	}
}

func randToken() string { return fmt.Sprintf("%08x", rand.Uint32()) }

var ansiCSI = regexp.MustCompile(`\x1b\[[0-9;?]*[a-zA-Z]`)

func main() {
	base := flag.String("base", "http://localhost:9393", "daemon base URL")
	which := flag.String("stages", "all", "comma-separated stage names or 'all'")
	token := flag.String("token", os.Getenv("ASTONISH_TOKEN"), "optional bearer token")
	flag.Parse()

	h := &harness{base: strings.TrimRight(*base, "/"), token: *token, client: newClient(), created: map[string]bool{},
		email: os.Getenv("ASTONISH_CC_LOGIN_EMAIL"), password: os.Getenv("ASTONISH_CC_LOGIN_PASSWORD")}
	if h.email != "" {
		h.token = ""
		if err := h.ensureLogin(); err != nil {
			fmt.Printf("FAIL login: %v\n", err)
			os.Exit(1)
		}
	}
	want := map[string]bool{}
	for _, s := range strings.Split(*which, ",") {
		if s = strings.TrimSpace(s); s != "" {
			want[s] = true
		}
	}
	ran := 0
	var errs []error
	for _, st := range stages {
		if !want["all"] && !want[st.name] {
			continue
		}
		ran++
		h.stage = st.name
		fmt.Printf("=== stage %s\n", st.name)
		if err := st.run(h); err != nil {
			fmt.Printf("FAIL %v\n", err)
			errs = append(errs, err)
		}
	}
	for id := range h.created {
		_, _ = h.deleteSession(id)
	}
	if ran == 0 {
		fmt.Printf("FAIL no stage matched %q\n", *which)
		os.Exit(1)
	}
	if len(errs) > 0 || h.failed {
		fmt.Printf("RESULT: %d stage(s) failed\n", len(errs))
		os.Exit(1)
	}
	fmt.Println("RESULT: all stages passed")
}
