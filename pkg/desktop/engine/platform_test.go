package engine

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/client"
	"github.com/SAP/astonish/pkg/config"
)

// fakePlatform is an in-process Astonish platform: OAuth discovery,
// authorize (302 to the loopback redirect), token (PKCE, rotation, replay
// detection), revoke and /api/studio/whoami.
type fakePlatform struct {
	t   *testing.T
	srv *httptest.Server

	mu        sync.Mutex
	noWhoAmI  bool
	noDiscov  bool
	deny      bool
	desktop   int
	accessTTL int
	codes     map[string]string // code -> challenge
	refresh   map[string]bool   // live refresh tokens
	used      map[string]bool   // consumed refresh tokens
	access    map[string]bool
	revoked   []string
	seq       int
	refreshes int
	// whoamiStatus/whoamiBody, when set, replace the whoami answer.
	whoamiStatus int
	whoamiBody   string
	// refreshGate, when set, holds a refresh answer (already computed)
	// until it is closed; refreshStarted is signalled per refresh.
	refreshGate    chan struct{}
	refreshStarted chan struct{}
	// studio, when set, serves the other /api/studio/ routes (gateway tests).
	studio http.HandlerFunc
	// scope is the "scope" of token answers ("" omits it, like an older
	// server).
	scope string
	// cliScopes, when set, is advertised as astonish_cli_scopes.
	cliScopes []string
	// vnc, when set, serves /api/browser/vnc/ (the Bot viewer tests).
	vnc http.HandlerFunc
	// preview, when set, serves every request whose Host starts with a
	// p<hex>-<port>-preview label (the Code Cloud preview tests).
	preview http.HandlerFunc
}

func newFakePlatform(t *testing.T) *fakePlatform {
	t.Helper()
	f := &fakePlatform{t: t, desktop: 1, accessTTL: 900, codes: map[string]string{}, refresh: map[string]bool{}, used: map[string]bool{}, access: map[string]bool{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		off, cli := f.noDiscov, f.cliScopes
		f.mu.Unlock()
		if off {
			http.NotFound(w, nil)
			return
		}
		doc := map[string]any{"issuer": f.srv.URL, "authorization_endpoint": f.srv.URL + "/oauth/authorize", "token_endpoint": f.srv.URL + "/oauth/token"}
		if cli != nil {
			doc["astonish_cli_scopes"] = cli
		}
		writeJSON(w, http.StatusOK, doc)
	})
	mux.HandleFunc("GET /oauth/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		redirect, err := url.Parse(q.Get("redirect_uri"))
		if q.Get("client_id") != "astonish-cli" || err != nil || redirect.Hostname() != "127.0.0.1" || q.Get("code_challenge_method") != "S256" {
			http.Error(w, "bad authorize request", http.StatusBadRequest)
			return
		}
		v := url.Values{"state": {q.Get("state")}}
		f.mu.Lock()
		if f.deny {
			v.Set("error", "access_denied")
			v.Set("error_description", "user denied")
		} else {
			f.seq++
			code := fmt.Sprintf("code-%d", f.seq)
			f.codes[code] = q.Get("code_challenge")
			v.Set("code", code)
		}
		f.mu.Unlock()
		redirect.RawQuery = v.Encode()
		// Test fake: redirect_uri is checked above to be a 127.0.0.1 loopback callback.
		// #nosec G710 -- loopback-only redirect in a test fake.
		http.Redirect(w, r, redirect.String(), http.StatusFound)
	})
	mux.HandleFunc("POST /oauth/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.mu.Lock()
		bad := func() {
			f.mu.Unlock()
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": "invalid grant"})
		}
		var gate chan struct{}
		switch r.Form.Get("grant_type") {
		case "authorization_code":
			ch, ok := f.codes[r.Form.Get("code")]
			delete(f.codes, r.Form.Get("code"))
			sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
			if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != ch {
				bad()
				return
			}
		case "refresh_token":
			rt := r.Form.Get("refresh_token")
			if f.used[rt] || !f.refresh[rt] {
				bad()
				return
			}
			delete(f.refresh, rt)
			f.used[rt] = true
			f.refreshes++
			gate = f.refreshGate
			if f.refreshStarted != nil {
				select {
				case f.refreshStarted <- struct{}{}:
				default:
				}
			}
		default:
			bad()
			return
		}
		f.seq++
		at, rt := fmt.Sprintf("access-%d", f.seq), fmt.Sprintf("refresh-%d", f.seq)
		f.access[at], f.refresh[rt] = true, true
		ttl, scope := f.accessTTL, f.scope
		f.mu.Unlock()
		if gate != nil {
			select {
			case <-gate:
			case <-r.Context().Done():
				return
			}
		}
		answer := map[string]any{"access_token": at, "refresh_token": rt, "expires_in": ttl, "token_type": "Bearer"}
		if scope != "" {
			answer["scope"] = scope
		}
		writeJSON(w, http.StatusOK, answer)
	})
	mux.HandleFunc("POST /oauth/revoke", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.mu.Lock()
		f.revoked = append(f.revoked, r.Form.Get("token"))
		delete(f.refresh, r.Form.Get("token"))
		f.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /api/studio/whoami", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		off, level := f.noWhoAmI, f.desktop
		ok := f.access[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		status, body := f.whoamiStatus, f.whoamiBody
		f.mu.Unlock()
		if off {
			http.NotFound(w, r)
			return
		}
		if status != 0 {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
			return
		}
		if !ok {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"user": map[string]string{"id": "u1", "email": "dev@astonish.local", "displayName": "Dev Admin"},
			"org":  "acme", "team": "core",
			"server": map[string]any{"version": "9.9.9", "desktopApi": level},
		})
	})
	// studio also serves /api/apps (the remote-apps gateway family) and
	// /api/code (remote-code).
	studio := func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		h := f.studio
		f.mu.Unlock()
		if h == nil {
			http.NotFound(w, r)
			return
		}
		h(w, r)
	}
	mux.HandleFunc("/api/studio/", studio)
	mux.HandleFunc("/api/apps", studio)
	mux.HandleFunc("/api/apps/", studio)
	mux.HandleFunc("/api/code/", studio)
	mux.HandleFunc("/api/browser/vnc/", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		h := f.vnc
		f.mu.Unlock()
		if h == nil {
			http.NotFound(w, r)
			return
		}
		h(w, r)
	})
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		label, _, _ := strings.Cut(r.Host, ".")
		if previewHostRe.MatchString(label) {
			f.mu.Lock()
			h := f.preview
			f.mu.Unlock()
			if h != nil {
				h(w, r)
				return
			}
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakePlatform) revokedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.revoked)
}

func (f *fakePlatform) revokedList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.revoked...)
}

func (f *fakePlatform) refreshCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.refreshes
}

func (f *fakePlatform) set(fn func(f *fakePlatform)) {
	f.mu.Lock()
	fn(f)
	f.mu.Unlock()
}

// memSecrets is an in-memory PlatformSecrets.
type memSecrets struct {
	mu     sync.Mutex
	m      map[string]string
	setErr error
}

func newMemSecrets() *memSecrets { return &memSecrets{m: map[string]string{}} }

func (s *memSecrets) Get(a string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[a]
	if !ok {
		return "", ErrSecretNotFound
	}
	return v, nil
}

func (s *memSecrets) Set(a, v string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.setErr != nil {
		return s.setErr
	}
	s.m[a] = v
	return nil
}

func (s *memSecrets) Delete(a string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, a)
	return nil
}

func (s *memSecrets) len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.m)
}

type platformEngine struct {
	*runningEngine
	mu     *sync.Mutex
	opened *[]string
}

func startPlatformEngine(t *testing.T, secrets PlatformSecrets, base string) *platformEngine {
	t.Helper()
	if base == "" {
		base = t.TempDir()
	}
	pr, pw := io.Pipe()
	out := &lineWriter{first: make(chan string, 1)}
	done := make(chan error, 1)
	var mu sync.Mutex
	opened := []string{}
	op := func(name string, args []string, _ []string) error {
		mu.Lock()
		opened = append(opened, name+" "+strings.Join(args, " "))
		mu.Unlock()
		return nil
	}
	opts := Options{Stdin: pr, Stdout: out, ConfigBase: base, Version: "test", opener: op}
	if secrets != nil {
		opts.PlatformSecrets = secrets
	}
	go func() { done <- Run(context.Background(), opts) }()
	if _, err := fmt.Fprintf(pw, "%s\n", testToken); err != nil {
		t.Fatal(err)
	}
	var ready ReadyEvent
	select {
	case line := <-out.first:
		if err := json.Unmarshal([]byte(line), &ready); err != nil {
			t.Fatal(err)
		}
	case err := <-done:
		t.Fatalf("engine exited early: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("no ready line")
	}
	t.Cleanup(func() {
		_ = pw.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	})
	return &platformEngine{runningEngine: &runningEngine{base: fmt.Sprintf("http://127.0.0.1:%d", ready.Port), stdin: pw, done: done, config: base}, mu: &mu, opened: &opened}
}

func (e *platformEngine) call(t *testing.T, method, path, body string) (int, string) {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	resp := e.do(t, method, path, r, auth())
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (e *platformEngine) metaPath(t *testing.T) string {
	t.Helper()
	dir, err := config.ConfigDirFromBase(e.config)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "desktop", "platform.json")
}

type connectStart struct {
	FlowID       string `json:"flowId"`
	AuthorizeURL string `json:"authorizeUrl"`
	Opened       bool   `json:"opened"`
	Code         string `json:"code"`
	Error        string `json:"error"`
}

type connectPoll struct {
	Status   ConnectStatus `json:"status"`
	Code     ConnectError  `json:"code"`
	Error    string        `json:"error"`
	Platform *PlatformInfo `json:"platform"`
}

func (e *platformEngine) startConnect(t *testing.T, platformURL string, open bool) connectStart {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"url": platformURL, "open": open})
	st, out := e.call(t, http.MethodPost, pathPlatformConnect, string(body))
	if st != http.StatusCreated {
		t.Fatalf("connect: %d %s", st, out)
	}
	var cs connectStart
	if err := json.Unmarshal([]byte(out), &cs); err != nil {
		t.Fatal(err)
	}
	if cs.FlowID == "" || !strings.HasPrefix(cs.AuthorizeURL, platformURL+"/oauth/authorize?") {
		t.Fatalf("connect response: %s", out)
	}
	return cs
}

// followAuthorize plays the browser: the fake authorize redirects to the
// engine's loopback callback.
func followAuthorize(t *testing.T, authorizeURL string) {
	t.Helper()
	resp, err := http.Get(authorizeURL)
	if err != nil {
		t.Fatalf("follow authorize: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
}

func (e *platformEngine) waitFlow(t *testing.T, id string) (connectPoll, string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		st, out := e.call(t, http.MethodGet, pathPlatformConnect+"/"+id, "")
		if st != http.StatusOK {
			t.Fatalf("poll: %d %s", st, out)
		}
		var p connectPoll
		if err := json.Unmarshal([]byte(out), &p); err != nil {
			t.Fatal(err)
		}
		if p.Status != ConnectPending {
			return p, out
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("flow did not finish")
	return connectPoll{}, ""
}

func (e *platformEngine) platform(t *testing.T) (PlatformInfo, string) {
	t.Helper()
	st, out := e.call(t, http.MethodGet, pathPlatform, "")
	if st != http.StatusOK {
		t.Fatalf("platform: %d %s", st, out)
	}
	var info PlatformInfo
	if err := json.Unmarshal([]byte(out), &info); err != nil {
		t.Fatal(err)
	}
	return info, out
}

func noToken(t *testing.T, what, s string) {
	t.Helper()
	if strings.Contains(strings.ToLower(s), "token") || strings.Contains(s, "access-") || strings.Contains(s, "refresh-") {
		t.Fatalf("%s exposes a token: %s", what, s)
	}
}

func connectOK(t *testing.T, e *platformEngine, fp *fakePlatform) {
	t.Helper()
	cs := e.startConnect(t, fp.srv.URL, false)
	followAuthorize(t, cs.AuthorizeURL)
	p, out := e.waitFlow(t, cs.FlowID)
	if p.Status != ConnectDone || p.Platform == nil || p.Platform.Email != "dev@astonish.local" {
		t.Fatalf("flow: %s", out)
	}
	noToken(t, "flow status", out)
}

func TestPlatformConnectFlowStoresTokensNotInResponse(t *testing.T) {
	fp := newFakePlatform(t)
	sec := newMemSecrets()
	e := startPlatformEngine(t, sec, "")

	body, _ := json.Marshal(map[string]any{"url": fp.srv.URL + "/"})
	st, out := e.call(t, http.MethodPost, pathPlatformConnect, string(body))
	if st != http.StatusCreated {
		t.Fatalf("connect: %d %s", st, out)
	}
	var cs connectStart
	_ = json.Unmarshal([]byte(out), &cs)
	if !cs.Opened {
		t.Fatalf("browser not opened: %s", out)
	}
	e.mu.Lock()
	opened := append([]string{}, *e.opened...)
	e.mu.Unlock()
	if len(opened) != 1 || !strings.Contains(opened[0], cs.AuthorizeURL) {
		t.Fatalf("opened %v, want the authorize URL", opened)
	}
	followAuthorize(t, cs.AuthorizeURL)
	p, pout := e.waitFlow(t, cs.FlowID)
	if p.Status != ConnectDone || p.Platform == nil || p.Platform.State != PlatformConnected {
		t.Fatalf("flow: %s", pout)
	}
	noToken(t, "flow", pout)

	info, iout := e.platform(t)
	if info.State != PlatformConnected || info.URL != fp.srv.URL || info.Email != "dev@astonish.local" ||
		info.Org != "acme" || info.Team != "core" || info.ServerVersion != "9.9.9" || info.DisplayName != "Dev Admin" {
		t.Fatalf("platform: %s", iout)
	}
	noToken(t, "platform", iout)

	raw, err := sec.Get(fp.srv.URL)
	if err != nil {
		t.Fatalf("secret not stored: %v", err)
	}
	var tok platformTokens
	if err := json.Unmarshal([]byte(raw), &tok); err != nil || !strings.HasPrefix(tok.RefreshToken, "refresh-") || strings.Contains(raw, "access-") {
		t.Fatalf("stored secret: %v", err)
	}
	meta, err := os.ReadFile(e.metaPath(t))
	if err != nil {
		t.Fatal(err)
	}
	noToken(t, "platform.json", string(meta))
	fi, _ := os.Stat(e.metaPath(t))
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("platform.json mode %v", fi.Mode().Perm())
	}
	di, _ := os.Stat(filepath.Dir(e.metaPath(t)))
	if di.Mode().Perm() != 0o700 {
		t.Fatalf("desktop dir mode %v", di.Mode().Perm())
	}
}

func TestPlatformConnectTooOldRevokesAndStoresNothing(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(f *fakePlatform)
	}{
		{"no whoami", func(f *fakePlatform) { f.noWhoAmI = true }},
		{"desktopApi 0", func(f *fakePlatform) { f.desktop = 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fp := newFakePlatform(t)
			fp.set(tc.set)
			sec := newMemSecrets()
			e := startPlatformEngine(t, sec, "")
			cs := e.startConnect(t, fp.srv.URL, false)
			followAuthorize(t, cs.AuthorizeURL)
			p, out := e.waitFlow(t, cs.FlowID)
			if p.Status != ConnectFailed || p.Code != ConnectTooOld {
				t.Fatalf("flow: %s", out)
			}
			if fp.revokedCount() != 1 {
				t.Fatalf("revoked %d tokens, want 1", fp.revokedCount())
			}
			if sec.len() != 0 {
				t.Fatal("secret stored for a refused server")
			}
			if _, err := os.Stat(e.metaPath(t)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("platform.json written: %v", err)
			}
			if info, _ := e.platform(t); info.State != PlatformDisconnected {
				t.Fatalf("state %s", info.State)
			}
		})
	}
}

func TestPlatformConnectNotAstonish(t *testing.T) {
	fp := newFakePlatform(t)
	fp.set(func(f *fakePlatform) { f.noDiscov = true })
	e := startPlatformEngine(t, newMemSecrets(), "")
	body, _ := json.Marshal(map[string]any{"url": fp.srv.URL, "open": false})
	st, out := e.call(t, http.MethodPost, pathPlatformConnect, string(body))
	if st != http.StatusBadGateway || !strings.Contains(out, `"code":"not_astonish"`) {
		t.Fatalf("got %d %s", st, out)
	}
}

func TestPlatformConnectUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	dead := srv.URL
	srv.Close()
	e := startPlatformEngine(t, newMemSecrets(), "")
	body, _ := json.Marshal(map[string]any{"url": dead, "open": false})
	st, out := e.call(t, http.MethodPost, pathPlatformConnect, string(body))
	if st != http.StatusBadGateway || !strings.Contains(out, `"code":"unreachable"`) {
		t.Fatalf("got %d %s", st, out)
	}
}

func TestPlatformConnectInvalidURL(t *testing.T) {
	e := startPlatformEngine(t, newMemSecrets(), "")
	for _, u := range []string{"", "http://example.com", "ftp://x", "https://u:p@x.com", "https://x.com/?a=1"} {
		body, _ := json.Marshal(map[string]any{"url": u})
		st, out := e.call(t, http.MethodPost, pathPlatformConnect, string(body))
		if st != http.StatusBadRequest || !strings.Contains(out, `"code":"invalid_url"`) {
			t.Fatalf("%q: got %d %s", u, st, out)
		}
	}
}

func TestPlatformConnectCancel(t *testing.T) {
	fp := newFakePlatform(t)
	sec := newMemSecrets()
	e := startPlatformEngine(t, sec, "")
	cs := e.startConnect(t, fp.srv.URL, false)
	if st, out := e.call(t, http.MethodDelete, pathPlatformConnect+"/"+cs.FlowID, ""); st != http.StatusNoContent {
		t.Fatalf("cancel: %d %s", st, out)
	}
	p, out := e.waitFlow(t, cs.FlowID)
	if p.Status != ConnectCancelled {
		t.Fatalf("flow: %s", out)
	}
	if st, _ := e.call(t, http.MethodDelete, pathPlatformConnect+"/nope", ""); st != http.StatusNotFound {
		t.Fatalf("unknown cancel: %d", st)
	}
	if st, _ := e.call(t, http.MethodGet, pathPlatformConnect+"/nope", ""); st != http.StatusNotFound {
		t.Fatalf("unknown status: %d", st)
	}

	// A new connect cancels the pending one.
	a := e.startConnect(t, fp.srv.URL, false)
	b := e.startConnect(t, fp.srv.URL, false)
	if p, out := e.waitFlow(t, a.FlowID); p.Status != ConnectCancelled {
		t.Fatalf("first flow: %s", out)
	}
	followAuthorize(t, b.AuthorizeURL)
	if p, out := e.waitFlow(t, b.FlowID); p.Status != ConnectDone {
		t.Fatalf("second flow: %s", out)
	}
	// Cancelling a done flow keeps it done.
	_, _ = e.call(t, http.MethodDelete, pathPlatformConnect+"/"+b.FlowID, "")
	if p, out := e.waitFlow(t, b.FlowID); p.Status != ConnectDone {
		t.Fatalf("done flow after cancel: %s", out)
	}
	if sec.len() != 1 {
		t.Fatalf("secrets %d", sec.len())
	}
}

func TestPlatformConnectDenied(t *testing.T) {
	fp := newFakePlatform(t)
	fp.set(func(f *fakePlatform) { f.deny = true })
	sec := newMemSecrets()
	e := startPlatformEngine(t, sec, "")
	cs := e.startConnect(t, fp.srv.URL, false)
	followAuthorize(t, cs.AuthorizeURL)
	p, out := e.waitFlow(t, cs.FlowID)
	if p.Status != ConnectFailed || p.Code != ConnectDenied {
		t.Fatalf("flow: %s", out)
	}
	if sec.len() != 0 {
		t.Fatal("secret stored")
	}
}

func TestPlatformConnectKeychainFailureRevokes(t *testing.T) {
	fp := newFakePlatform(t)
	sec := newMemSecrets()
	sec.setErr = errors.New("keychain locked")
	e := startPlatformEngine(t, sec, "")
	cs := e.startConnect(t, fp.srv.URL, false)
	followAuthorize(t, cs.AuthorizeURL)
	p, out := e.waitFlow(t, cs.FlowID)
	if p.Status != ConnectFailed || !strings.Contains(p.Error, "Keychain") {
		t.Fatalf("flow: %s", out)
	}
	if fp.revokedCount() != 1 {
		t.Fatalf("revoked %d", fp.revokedCount())
	}
	if strings.Contains(out, "locked") {
		t.Fatalf("raw keychain error leaked: %s", out)
	}
}

func TestPlatformDisconnectRevokesAndClears(t *testing.T) {
	fp := newFakePlatform(t)
	sec := newMemSecrets()
	e := startPlatformEngine(t, sec, "")
	connectOK(t, e, fp)
	st, out := e.call(t, http.MethodPost, pathPlatformDisconnect, "")
	if st != http.StatusOK || !strings.Contains(out, `"state":"disconnected"`) {
		t.Fatalf("disconnect: %d %s", st, out)
	}
	fp.mu.Lock()
	revoked := append([]string{}, fp.revoked...)
	fp.mu.Unlock()
	if len(revoked) != 1 || !strings.HasPrefix(revoked[0], "refresh-") {
		t.Fatalf("revoked %v", revoked)
	}
	if sec.len() != 0 {
		t.Fatal("secret not deleted")
	}
	if _, err := os.Stat(e.metaPath(t)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("platform.json still there: %v", err)
	}
	// Idempotent.
	if st, out := e.call(t, http.MethodPost, pathPlatformDisconnect, ""); st != http.StatusOK || !strings.Contains(out, "disconnected") {
		t.Fatalf("second disconnect: %d %s", st, out)
	}
	if fp.revokedCount() != 1 {
		t.Fatal("second disconnect revoked again")
	}
}

func TestPlatformStatePersistsAcrossManagers(t *testing.T) {
	fp := newFakePlatform(t)
	base := t.TempDir()
	dir, err := config.ConfigDirFromBase(base)
	if err != nil {
		t.Fatal(err)
	}
	secPath := filepath.Join(dir, "desktop", "platform-secrets.enc")
	e := startPlatformEngine(t, &FileSecrets{Path: secPath}, base)
	connectOK(t, e, fp)
	_ = e.stdin.Close()
	<-e.done

	raw, err := os.ReadFile(secPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "refresh-") || strings.Contains(string(raw), "access-") {
		t.Fatal("secret file is not encrypted")
	}
	if fi, _ := os.Stat(secPath); fi.Mode().Perm() != 0o600 {
		t.Fatalf("secrets mode %v", fi.Mode().Perm())
	}

	e2 := startPlatformEngine(t, &FileSecrets{Path: secPath}, base)
	info, out := e2.platform(t)
	if info.State != PlatformConnected || info.Email != "dev@astonish.local" {
		t.Fatalf("after restart: %s", out)
	}
	m := newPlatformManager(&FileSecrets{Path: secPath}, dir, nil)
	if _, tok, err := m.accessToken(context.Background()); err != nil || !strings.HasPrefix(tok, "access-") {
		t.Fatalf("access token after restart: %v", err)
	}
}

func newTestManager(t *testing.T, fp *fakePlatform, sec PlatformSecrets) *platformManager {
	t.Helper()
	m := newPlatformManager(sec, t.TempDir(), nil)
	at, rt := "access-seed", "refresh-seed"
	fp.set(func(f *fakePlatform) { f.access[at], f.refresh[rt] = true, true })
	if _, err := m.store(context.Background(), nil, &platformMeta{URL: fp.srv.URL, Email: "dev@astonish.local"}, &client.Tokens{
		AccessToken: at, RefreshToken: rt, AccessExpiresAt: time.Now().Add(10 * time.Second), RefreshExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestPlatformAccessTokenRefreshRotates(t *testing.T) {
	fp := newFakePlatform(t)
	sec := newMemSecrets()
	m := newTestManager(t, fp, sec)

	// Concurrent callers share one refresh (mu serializes; the rotated
	// token is fresh, so the others reuse it).
	var wg sync.WaitGroup
	toks := make([]string, 8)
	errs := make([]error, 8)
	for i := range toks {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, toks[i], errs[i] = m.accessToken(context.Background())
		}(i)
	}
	wg.Wait()
	for i := range toks {
		if errs[i] != nil || toks[i] == "access-seed" || toks[i] != toks[0] {
			t.Fatalf("caller %d: %q %v", i, toks[i], errs[i])
		}
	}
	fp.mu.Lock()
	n := fp.refreshes
	fp.mu.Unlock()
	if n != 1 {
		t.Fatalf("refreshes %d, want 1", n)
	}
	tok, _ := m.loadTokens(fp.srv.URL)
	if tok.RefreshToken == "refresh-seed" || !strings.HasPrefix(tok.RefreshToken, "refresh-") {
		t.Fatal("rotated refresh token not stored")
	}
}

func TestPlatformAccessTokenInvalidGrantMarksExpired(t *testing.T) {
	fp := newFakePlatform(t)
	m := newTestManager(t, fp, newMemSecrets())
	fp.set(func(f *fakePlatform) { f.used["refresh-seed"] = true }) // replayed
	if _, _, err := m.accessToken(context.Background()); !errors.Is(err, errPlatformExpired) {
		t.Fatalf("err %v, want errPlatformExpired", err)
	}
	if info := m.info(); info.State != PlatformExpired || info.Email != "dev@astonish.local" {
		t.Fatalf("info %+v", info)
	}
	if _, _, err := m.accessToken(context.Background()); !errors.Is(err, errPlatformExpired) {
		t.Fatalf("second call: %v", err)
	}
}

func TestPlatformRoutes501WithoutSecrets(t *testing.T) {
	e := startPlatformEngine(t, nil, "")
	for _, r := range [][2]string{
		{http.MethodGet, pathPlatform}, {http.MethodGet, pathPlatformCLILogin},
		{http.MethodPost, pathPlatformConnect}, {http.MethodGet, pathPlatformConnect + "/x"},
		{http.MethodDelete, pathPlatformConnect + "/x"}, {http.MethodPost, pathPlatformDisconnect},
		{http.MethodPost, pathPlatformConnect + "/x" + pathPlatformConnectOpen},
	} {
		if st, out := e.call(t, r[0], r[1], ""); st != http.StatusNotImplemented {
			t.Fatalf("%s %s: %d %s", r[0], r[1], st, out)
		}
	}
}

func TestPlatformCLILogin(t *testing.T) {
	base := t.TempDir()
	e := startPlatformEngine(t, newMemSecrets(), base)
	st, out := e.call(t, http.MethodGet, pathPlatformCLILogin, "")
	if st != http.StatusOK || !strings.Contains(out, `"url":""`) {
		t.Fatalf("no CLI login: %d %s", st, out)
	}
	dir, _ := config.ConfigDirFromBase(base)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	yml := "url: https://Astonish.Example.com/\norg: acme\nteam: core\nuser_email: you@x.com\n"
	if err := os.WriteFile(filepath.Join(dir, "remote.yaml"), []byte(yml), 0o600); err != nil {
		t.Fatal(err)
	}
	st, out = e.call(t, http.MethodGet, pathPlatformCLILogin, "")
	var got map[string]string
	_ = json.Unmarshal([]byte(out), &got)
	if st != http.StatusOK || got["url"] != "https://astonish.example.com" || got["email"] != "you@x.com" {
		t.Fatalf("CLI login: %d %s", st, out)
	}
}

func TestNormalizePlatformURL(t *testing.T) {
	ok := map[string]string{
		" https://Astonish.Example.com/ ":    "https://astonish.example.com",
		"HTTPS://x.com:8443/base/":           "https://x.com:8443/base",
		"http://localhost:9494":              "http://localhost:9494",
		"http://127.0.0.1:8080/":             "http://127.0.0.1:8080",
		"http://[::1]:9494":                  "http://[::1]:9494",
		"https://platform.example.com/a/b//": "https://platform.example.com/a/b",
	}
	for in, want := range ok {
		got, err := normalizePlatformURL(in)
		if err != nil || got != want {
			t.Errorf("%q: got %q %v, want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "example.com", "http://example.com", "ftp://x.com", "https://u@x.com", "https://x.com?q=1", "https://x.com/#f", "https://", "javascript:alert(1)"} {
		if got, err := normalizePlatformURL(in); err == nil {
			t.Errorf("%q: accepted as %q", in, got)
		}
	}
}

// startManagerServer serves m's platform routes directly (no engine guard),
// so tests can set m's hooks. opened records the browser launches.
func startManagerServer(t *testing.T, m *platformManager) (*platformEngine, *[]string) {
	t.Helper()
	var mu sync.Mutex
	opened := []string{}
	m.opener = func(name string, args []string, _ []string) error {
		mu.Lock()
		opened = append(opened, name+" "+strings.Join(args, " "))
		mu.Unlock()
		return nil
	}
	mux := http.NewServeMux()
	(&server{platform: m}).registerPlatformRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &platformEngine{runningEngine: &runningEngine{base: srv.URL}, mu: &mu, opened: &opened}, &opened
}

// tryAuthorize is followAuthorize for a flow whose loopback may be gone.
func tryAuthorize(authorizeURL string) {
	if resp, err := http.Get(authorizeURL); err == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
}

func newTestManagerIn(t *testing.T, fp *fakePlatform, sec PlatformSecrets, dir string) *platformManager {
	t.Helper()
	m := newPlatformManager(sec, dir, nil)
	at, rt := "access-seed", "refresh-seed"
	fp.set(func(f *fakePlatform) { f.access[at], f.refresh[rt] = true, true })
	if _, err := m.store(context.Background(), nil, &platformMeta{URL: fp.srv.URL, Email: "dev@astonish.local"}, &client.Tokens{
		AccessToken: at, RefreshToken: rt, AccessExpiresAt: time.Now().Add(10 * time.Second), RefreshExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	return m
}

func returnsWithin(t *testing.T, d time.Duration, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s did not return within %v", what, d)
	}
}

func TestPlatformCancelBeforeStoreRevokes(t *testing.T) {
	fp := newFakePlatform(t)
	sec := newMemSecrets()
	m := newPlatformManager(sec, t.TempDir(), nil)
	e, _ := startManagerServer(t, m)
	var flowID string
	m.beforeStore = func() {
		if st, out := e.call(t, http.MethodDelete, pathPlatformConnect+"/"+flowID, ""); st != http.StatusNoContent {
			t.Errorf("cancel: %d %s", st, out)
		}
	}
	cs := e.startConnect(t, fp.srv.URL, false)
	flowID = cs.FlowID
	followAuthorize(t, cs.AuthorizeURL)
	p, out := e.waitFlow(t, cs.FlowID)
	if p.Status != ConnectCancelled {
		t.Fatalf("flow: %s", out)
	}
	if info, iout := e.platform(t); info.State != PlatformDisconnected {
		t.Fatalf("platform: %s", iout)
	}
	if sec.len() != 0 {
		t.Fatal("cancelled sign-in stored")
	}
	deadline := time.Now().Add(5 * time.Second)
	for fp.revokedCount() != 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if fp.revokedCount() != 1 {
		t.Fatalf("revoked %d, want 1", fp.revokedCount())
	}
}

func TestPlatformCancelAfterStoreKeepsConnected(t *testing.T) {
	fp := newFakePlatform(t)
	sec := newMemSecrets()
	m := newPlatformManager(sec, t.TempDir(), nil)
	e, _ := startManagerServer(t, m)
	var flowID string
	m.afterStore = func() {
		if st, out := e.call(t, http.MethodDelete, pathPlatformConnect+"/"+flowID, ""); st != http.StatusNoContent {
			t.Errorf("cancel: %d %s", st, out)
		}
	}
	cs := e.startConnect(t, fp.srv.URL, false)
	flowID = cs.FlowID
	followAuthorize(t, cs.AuthorizeURL)
	p, out := e.waitFlow(t, cs.FlowID)
	if p.Status != ConnectDone || p.Platform == nil || p.Platform.State != PlatformConnected {
		t.Fatalf("flow: %s", out)
	}
	if info, iout := e.platform(t); info.State != PlatformConnected {
		t.Fatalf("platform: %s", iout)
	}
	if sec.len() != 1 || fp.revokedCount() != 0 {
		t.Fatalf("secrets %d revoked %d", sec.len(), fp.revokedCount())
	}
}

func TestPlatformConnectSupersedesPending(t *testing.T) {
	fp := newFakePlatform(t)
	sec := newMemSecrets()
	m := newPlatformManager(sec, t.TempDir(), nil)
	e, _ := startManagerServer(t, m)
	reached := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	m.beforeStore = func() {
		first := false
		once.Do(func() { first = true })
		if first {
			close(reached)
			<-release
		}
	}
	a := e.startConnect(t, fp.srv.URL, false)
	go tryAuthorize(a.AuthorizeURL)
	select {
	case <-reached:
	case <-time.After(10 * time.Second):
		t.Fatal("first flow never reached store")
	}
	b := e.startConnect(t, fp.srv.URL, false) // supersedes a
	close(release)
	if p, out := e.waitFlow(t, a.FlowID); p.Status != ConnectCancelled {
		t.Fatalf("first flow: %s", out)
	}
	deadline := time.Now().Add(5 * time.Second)
	for fp.revokedCount() != 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if fp.revokedCount() != 1 || sec.len() != 0 {
		t.Fatalf("first flow: revoked %d secrets %d", fp.revokedCount(), sec.len())
	}
	if info, _ := e.platform(t); info.State != PlatformDisconnected {
		t.Fatalf("state %s after the superseded flow", info.State)
	}
	followAuthorize(t, b.AuthorizeURL)
	if p, out := e.waitFlow(t, b.FlowID); p.Status != ConnectDone {
		t.Fatalf("second flow: %s", out)
	}
	if sec.len() != 1 || fp.revokedCount() != 1 {
		t.Fatalf("after second: secrets %d revoked %d", sec.len(), fp.revokedCount())
	}
}

func TestPlatformReconnectSameURLRevokesPrevious(t *testing.T) {
	fp := newFakePlatform(t)
	sec := newMemSecrets()
	e := startPlatformEngine(t, sec, "")
	connectOK(t, e, fp)
	raw, _ := sec.Get(fp.srv.URL)
	var first platformTokens
	_ = json.Unmarshal([]byte(raw), &first)
	connectOK(t, e, fp)
	revoked := fp.revokedList()
	if len(revoked) != 1 || revoked[0] != first.RefreshToken {
		t.Fatalf("revoked %v, want [%s]", revoked, first.RefreshToken)
	}
	raw, _ = sec.Get(fp.srv.URL)
	var second platformTokens
	_ = json.Unmarshal([]byte(raw), &second)
	if second.RefreshToken == first.RefreshToken || sec.len() != 1 {
		t.Fatal("second sign-in not stored")
	}
	if info, out := e.platform(t); info.State != PlatformConnected {
		t.Fatalf("platform: %s", out)
	}
}

// gateRefresh makes the fake hold refresh answers until the returned
// release is called (also on cleanup).
func gateRefresh(t *testing.T, fp *fakePlatform) (started chan struct{}, release func()) {
	t.Helper()
	gate := make(chan struct{})
	started = make(chan struct{}, 16)
	fp.set(func(f *fakePlatform) { f.refreshGate, f.refreshStarted = gate, started })
	var once sync.Once
	release = func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release)
	return started, release
}

func waitStarted(t *testing.T, started chan struct{}) {
	t.Helper()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("refresh never reached the platform")
	}
}

func TestPlatformInfoNotBlockedByRefresh(t *testing.T) {
	fp := newFakePlatform(t)
	m := newTestManager(t, fp, newMemSecrets())
	e, _ := startManagerServer(t, m)
	started, release := gateRefresh(t, fp)
	res := make(chan error, 1)
	go func() {
		_, _, err := m.accessToken(context.Background())
		res <- err
	}()
	waitStarted(t, started)
	returnsWithin(t, time.Second, "info()", func() {
		if info := m.info(); info.State != PlatformConnected {
			t.Errorf("info %+v", info)
		}
	})
	returnsWithin(t, time.Second, "GET /platform", func() { e.platform(t) })
	release()
	if err := <-res; err != nil {
		t.Fatalf("accessToken: %v", err)
	}
}

func TestPlatformAccessTokenContextCancel(t *testing.T) {
	fp := newFakePlatform(t)
	m := newTestManager(t, fp, newMemSecrets())
	started, _ := gateRefresh(t, fp)
	ctx, cancel := context.WithCancel(context.Background())
	res := make(chan error, 2)
	go func() {
		_, _, err := m.accessToken(ctx)
		res <- err
	}()
	waitStarted(t, started)
	// A second caller queues on the refresh semaphore.
	go func() {
		_, _, err := m.accessToken(ctx)
		res <- err
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	for i := 0; i < 2; i++ {
		select {
		case err := <-res:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("caller %d: %v, want context.Canceled", i, err)
			}
		case <-time.After(time.Second):
			t.Fatal("cancelled accessToken did not return within 1s")
		}
	}
}

// A caller that gives up while its refresh is in flight must not lose the
// rotated refresh token: the server already consumed the old one, so the
// refresh finishes detached and its result is stored.
func TestPlatformCancelledRefreshKeepsRotatedToken(t *testing.T) {
	fp := newFakePlatform(t)
	sec := newMemSecrets()
	m := newTestManager(t, fp, sec)
	started, release := gateRefresh(t, fp)
	ctx, cancel := context.WithCancel(context.Background())
	res := make(chan error, 1)
	go func() {
		_, _, err := m.accessToken(ctx)
		res <- err
	}()
	waitStarted(t, started)
	cancel()
	select {
	case err := <-res:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled caller: %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled accessToken did not return within 1s")
	}
	// The platform answers after the caller left; the answer is kept.
	release()
	deadline := time.Now().Add(5 * time.Second)
	for {
		tokens, err := m.loadTokens(fp.srv.URL)
		if err == nil && tokens.RefreshToken != "refresh-seed" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("rotated refresh token was not stored (err %v)", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	fp.set(func(f *fakePlatform) { f.refreshGate, f.refreshStarted = nil, nil })
	_, tok, err := m.accessToken(context.Background())
	if err != nil || !strings.HasPrefix(tok, "access-") || tok == "access-seed" {
		t.Fatalf("after a cancelled refresh: %q %v (signed out?)", tok, err)
	}
	if info := m.info(); info.State != PlatformConnected {
		t.Fatalf("state %s, want connected", info.State)
	}
	if n := fp.refreshCount(); n != 1 {
		t.Fatalf("refreshes %d, want 1 (the cached token is reused)", n)
	}
}

func TestPlatformConcurrentAccessTokenSingleRefresh(t *testing.T) {
	fp := newFakePlatform(t)
	m := newTestManager(t, fp, newMemSecrets())
	started, release := gateRefresh(t, fp)
	const n = 16
	var wg sync.WaitGroup
	toks := make([]string, n)
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, toks[i], errs[i] = m.accessToken(context.Background())
		}(i)
	}
	waitStarted(t, started)
	time.Sleep(50 * time.Millisecond)
	release()
	wg.Wait()
	for i := range toks {
		if errs[i] != nil || toks[i] != toks[0] || toks[i] == "access-seed" {
			t.Fatalf("caller %d: %q %v", i, toks[i], errs[i])
		}
	}
	if n := fp.refreshCount(); n != 1 {
		t.Fatalf("refreshes %d, want 1", n)
	}
}

func TestPlatformDisconnectDuringRefreshDiscards(t *testing.T) {
	fp := newFakePlatform(t)
	sec := newMemSecrets()
	m := newTestManager(t, fp, sec)
	started, release := gateRefresh(t, fp)
	res := make(chan error, 1)
	go func() {
		_, _, err := m.accessToken(context.Background())
		res <- err
	}()
	waitStarted(t, started)
	returnsWithin(t, 2*time.Second, "disconnect", func() {
		if err := m.disconnect(); err != nil {
			t.Errorf("disconnect: %v", err)
		}
	})
	release()
	if err := <-res; !errors.Is(err, errPlatformNotConnected) {
		t.Fatalf("accessToken: %v, want errPlatformNotConnected", err)
	}
	if sec.len() != 0 {
		t.Fatal("refreshed sign-in stored after disconnect")
	}
	if info := m.info(); info.State != PlatformDisconnected {
		t.Fatalf("info %+v", info)
	}
	// The seed (disconnect) and the discarded rotated token are revoked.
	revoked := fp.revokedList()
	if len(revoked) != 2 || revoked[0] != "refresh-seed" || !strings.HasPrefix(revoked[1], "refresh-") || revoked[1] == "refresh-seed" {
		t.Fatalf("revoked %v", revoked)
	}
}

func TestPlatformSecretHoldsOnlyRefreshToken(t *testing.T) {
	fp := newFakePlatform(t)
	sec := newMemSecrets()
	dir := t.TempDir()
	m := newTestManagerIn(t, fp, sec, dir)
	check := func() {
		t.Helper()
		raw, err := sec.Get(fp.srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if err := json.Unmarshal([]byte(raw), &got); err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || got["refreshToken"] == nil || got["refreshExpiresAt"] == nil || strings.Contains(raw, "access") {
			t.Fatalf("secret %s, want only the refresh token", raw)
		}
	}
	check()
	if _, tok, err := m.accessToken(context.Background()); err != nil || tok == "access-seed" {
		t.Fatalf("refresh: %q %v", tok, err)
	}
	check()

	// The older format (with the access token) still loads; a new manager
	// has no access token in memory and refreshes first.
	raw, _ := sec.Get(fp.srv.URL)
	var cur platformTokens
	_ = json.Unmarshal([]byte(raw), &cur)
	old, _ := json.Marshal(map[string]any{"accessToken": "access-old", "accessExpiresAt": time.Now().Add(time.Hour), "refreshToken": cur.RefreshToken, "refreshExpiresAt": cur.RefreshExpiresAt})
	if err := sec.Set(fp.srv.URL, string(old)); err != nil {
		t.Fatal(err)
	}
	before := fp.refreshCount()
	m2 := newPlatformManager(sec, dir, nil)
	if _, tok, err := m2.accessToken(context.Background()); err != nil || tok == "access-old" || !strings.HasPrefix(tok, "access-") {
		t.Fatalf("after restart: %q %v", tok, err)
	}
	if fp.refreshCount() != before+1 {
		t.Fatal("restarted manager did not refresh")
	}
	check()
}

func TestPlatformExpiredPersistsAcrossManagers(t *testing.T) {
	fp := newFakePlatform(t)
	sec := newMemSecrets()
	dir := t.TempDir()
	m := newTestManagerIn(t, fp, sec, dir)
	fp.set(func(f *fakePlatform) { f.used["refresh-seed"] = true })
	if _, _, err := m.accessToken(context.Background()); !errors.Is(err, errPlatformExpired) {
		t.Fatalf("err %v", err)
	}
	m2 := newPlatformManager(sec, dir, nil)
	if info := m2.info(); info.State != PlatformExpired || info.Email != "dev@astonish.local" {
		t.Fatalf("restarted info %+v", info)
	}
	if _, _, err := m2.accessToken(context.Background()); !errors.Is(err, errPlatformExpired) {
		t.Fatalf("restarted accessToken: %v", err)
	}
	// A new sign-in clears it.
	fp.set(func(f *fakePlatform) { f.access["access-2"], f.refresh["refresh-2"] = true, true })
	if _, err := m2.store(context.Background(), nil, &platformMeta{URL: fp.srv.URL, Email: "dev@astonish.local"}, &client.Tokens{
		AccessToken: "access-2", RefreshToken: "refresh-2", AccessExpiresAt: time.Now().Add(time.Hour), RefreshExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if info := newPlatformManager(sec, dir, nil).info(); info.State != PlatformConnected {
		t.Fatalf("after re-sign-in %+v", info)
	}
}

func TestPlatformReopenFlow(t *testing.T) {
	fp := newFakePlatform(t)
	m := newPlatformManager(newMemSecrets(), t.TempDir(), nil)
	e, opened := startManagerServer(t, m)
	cs := e.startConnect(t, fp.srv.URL, false)
	st, out := e.call(t, http.MethodPost, pathPlatformConnect+"/"+cs.FlowID+pathPlatformConnectOpen, "")
	if st != http.StatusOK || !strings.Contains(out, `"opened":true`) {
		t.Fatalf("reopen: %d %s", st, out)
	}
	e.mu.Lock()
	got := append([]string{}, *opened...)
	e.mu.Unlock()
	if len(got) != 1 || !strings.Contains(got[0], cs.AuthorizeURL) {
		t.Fatalf("opened %v", got)
	}
	if st, out := e.call(t, http.MethodPost, pathPlatformConnect+"/nope"+pathPlatformConnectOpen, ""); st != http.StatusNotFound {
		t.Fatalf("unknown: %d %s", st, out)
	}
	followAuthorize(t, cs.AuthorizeURL)
	if p, out := e.waitFlow(t, cs.FlowID); p.Status != ConnectDone {
		t.Fatalf("flow: %s", out)
	}
	st, out = e.call(t, http.MethodPost, pathPlatformConnect+"/"+cs.FlowID+pathPlatformConnectOpen, "")
	if st != http.StatusConflict || !strings.Contains(out, `"code":"not_pending"`) {
		t.Fatalf("reopen done flow: %d %s", st, out)
	}
}

func TestPlatformWhoAmINotJSONIsNotAstonish(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		code   ConnectError
	}{
		{"html 200", http.StatusOK, "<html>login</html>", ConnectNotAstonish},
		{"405", http.StatusMethodNotAllowed, "", ConnectTooOld},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fp := newFakePlatform(t)
			fp.set(func(f *fakePlatform) { f.whoamiStatus, f.whoamiBody = tc.status, tc.body })
			sec := newMemSecrets()
			e := startPlatformEngine(t, sec, "")
			cs := e.startConnect(t, fp.srv.URL, false)
			followAuthorize(t, cs.AuthorizeURL)
			p, out := e.waitFlow(t, cs.FlowID)
			if p.Status != ConnectFailed || p.Code != tc.code {
				t.Fatalf("flow: %s", out)
			}
			if tc.code == ConnectNotAstonish && !strings.Contains(p.Error, "is not an Astonish platform") {
				t.Fatalf("message: %s", out)
			}
			if sec.len() != 0 || fp.revokedCount() != 1 {
				t.Fatalf("secrets %d revoked %d", sec.len(), fp.revokedCount())
			}
		})
	}
}

// The granted scopes are reported (so the UI can tell when tools are not
// allowed) and never a token; an older sign-in learns them at the next
// refresh.
func TestPlatformScopesRecordedAtSignInAndRefresh(t *testing.T) {
	fp := newFakePlatform(t)
	fp.set(func(f *fakePlatform) { f.scope = "openid offline_access chat chat:tools" })
	sec := newMemSecrets()
	e := startPlatformEngine(t, sec, "")
	cs := e.startConnect(t, fp.srv.URL, false)
	followAuthorize(t, cs.AuthorizeURL)
	if p, out := e.waitFlow(t, cs.FlowID); p.Status != ConnectDone {
		t.Fatalf("flow: %s", out)
	}
	info, out := e.platform(t)
	if !slices.Equal(info.Scopes, []string{"openid", "offline_access", "chat", "chat:tools"}) {
		t.Fatalf("platform scopes: %s", out)
	}
	noToken(t, "platform", out)

	// A sign-in saved without scopes (an older engine) learns them on refresh.
	fp2 := newFakePlatform(t)
	m := newTestManager(t, fp2, newMemSecrets())
	if got := m.info().Scopes; len(got) != 0 {
		t.Fatalf("seeded scopes = %v, want none", got)
	}
	fp2.set(func(f *fakePlatform) { f.scope = "chat" })
	if _, _, err := m.refreshAfterReject(context.Background(), "access-seed"); err != nil {
		t.Fatal(err)
	}
	if got := m.info().Scopes; !slices.Equal(got, []string{"chat"}) {
		t.Fatalf("scopes after refresh = %v, want [chat]", got)
	}

	// A refresh answer without "scope" keeps the recorded scopes.
	fp2.set(func(f *fakePlatform) { f.scope = "" })
	m.mu.Lock()
	cur := m.access
	m.mu.Unlock()
	if _, _, err := m.refreshAfterReject(context.Background(), cur); err != nil {
		t.Fatal(err)
	}
	if got := m.info().Scopes; !slices.Equal(got, []string{"chat"}) {
		t.Fatalf("scopes after a refresh without scope = %v, want [chat] kept", got)
	}
}

// TestConnectRecordsOfferedScopes: the scopes the platform offers the
// desktop client at discovery are stored with the sign-in and reported, so
// the UI can tell "sign in again" from "not offered".
func TestConnectRecordsOfferedScopes(t *testing.T) {
	fp := newFakePlatform(t)
	fp.set(func(f *fakePlatform) {
		f.cliScopes = []string{"chat", "chat:tools", "apps", "bots", "code"}
		f.scope = "openid offline_access chat chat:tools apps bots code"
	})
	sec := newMemSecrets()
	e := startPlatformEngine(t, sec, "")
	cs := e.startConnect(t, fp.srv.URL, false)
	if q := authorizeScope(t, cs.AuthorizeURL); q != "openid offline_access chat chat:tools apps bots code" {
		t.Fatalf("requested scope %q", q)
	}
	followAuthorize(t, cs.AuthorizeURL)
	if p, out := e.waitFlow(t, cs.FlowID); p.Status != ConnectDone {
		t.Fatalf("flow: %s", out)
	}
	info, out := e.platform(t)
	if !slices.Equal(info.OfferedScopes, []string{"chat", "chat:tools", "apps", "bots", "code"}) || !slices.Contains(info.Scopes, "apps") || !slices.Contains(info.Scopes, "bots") || !slices.Contains(info.Scopes, "code") {
		t.Fatalf("platform: %s", out)
	}
	noToken(t, "platform", out)

	// A platform without astonish_cli_scopes records none.
	fp2 := newFakePlatform(t)
	e2 := startPlatformEngine(t, newMemSecrets(), "")
	cs2 := e2.startConnect(t, fp2.srv.URL, false)
	followAuthorize(t, cs2.AuthorizeURL)
	if p, out := e2.waitFlow(t, cs2.FlowID); p.Status != ConnectDone {
		t.Fatalf("flow: %s", out)
	}
	if info, out := e2.platform(t); len(info.OfferedScopes) != 0 || strings.Contains(out, "offeredScopes") {
		t.Fatalf("older platform: %s", out)
	}
}

func authorizeScope(t *testing.T, authorizeURL string) string {
	t.Helper()
	u, err := url.Parse(authorizeURL)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query().Get("scope")
}

// TestPlatformInfoOfferedScopesRoundTrip: OfferedScopes survive
// platform.json, a refresh, and reach PlatformInfo.
func TestPlatformInfoOfferedScopesRoundTrip(t *testing.T) {
	meta := &platformMeta{URL: "https://p.example", Scopes: []string{"chat"}, OfferedScopes: []string{"chat", "apps"}}
	data, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	var back platformMeta
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	info := infoFromMeta(&back, PlatformConnected)
	if !slices.Equal(info.OfferedScopes, []string{"chat", "apps"}) || !slices.Equal(info.Scopes, []string{"chat"}) {
		t.Fatalf("info = %+v", info)
	}
	out, _ := json.Marshal(info)
	if !strings.Contains(string(out), `"offeredScopes":["chat","apps"]`) {
		t.Fatalf("json = %s", out)
	}

	fp := newFakePlatform(t)
	m := newTestManager(t, fp, newMemSecrets())
	m.mu.Lock()
	cur, _ := m.loadMeta()
	cur.OfferedScopes = []string{"chat", "apps"}
	if err := m.saveMeta(cur); err != nil {
		m.mu.Unlock()
		t.Fatal(err)
	}
	m.mu.Unlock()
	fp.set(func(f *fakePlatform) { f.scope = "chat" })
	if _, _, err := m.refreshAfterReject(context.Background(), "access-seed"); err != nil {
		t.Fatal(err)
	}
	if got := m.info().OfferedScopes; !slices.Equal(got, []string{"chat", "apps"}) {
		t.Fatalf("offered after refresh = %v", got)
	}
	if !m.scopeKnownMissing("apps") || m.scopeKnownMissing("chat") {
		t.Fatal("scopeKnownMissing wrong for scopes [chat]")
	}
}

// TestPlatformOfferRefreshedAfterSignIn: a platform that starts offering
// apps after the sign-in (an upgrade, or a sign-in that reached an older
// replica during a rollout) is seen without a new sign-in, so the app says
// "sign in again" instead of "not offered".
func TestPlatformOfferRefreshedAfterSignIn(t *testing.T) {
	old := offerRecheck
	offerRecheck = time.Hour
	t.Cleanup(func() { offerRecheck = old })
	fp := newFakePlatform(t)
	fp.set(func(f *fakePlatform) {
		f.cliScopes = []string{"chat", "chat:tools"}
		f.scope = "openid offline_access chat chat:tools"
	})
	e := startPlatformEngine(t, newMemSecrets(), "")
	cs := e.startConnect(t, fp.srv.URL, false)
	followAuthorize(t, cs.AuthorizeURL)
	if p, out := e.waitFlow(t, cs.FlowID); p.Status != ConnectDone {
		t.Fatalf("flow: %s", out)
	}
	if info, out := e.platform(t); slices.Contains(info.OfferedScopes, "apps") {
		t.Fatalf("before the upgrade: %s", out)
	}
	fp.set(func(f *fakePlatform) { f.cliScopes = []string{"chat", "chat:tools", "apps"} })
	// Within offerRecheck the stored offer is kept (no read per request).
	if info, out := e.platform(t); slices.Contains(info.OfferedScopes, "apps") {
		t.Fatalf("re-read before offerRecheck: %s", out)
	}
	// Give a read started by the calls above time to finish before the
	// recheck interval changes.
	time.Sleep(100 * time.Millisecond)
	offerRecheck = 0
	// The offer is re-read in the background: GET returns the cached info
	// at once, and a later GET sees the new offer.
	var info PlatformInfo
	var out string
	for deadline := time.Now().Add(3 * time.Second); ; {
		info, out = e.platform(t)
		if slices.Contains(info.OfferedScopes, "apps") || time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !slices.Equal(info.OfferedScopes, []string{"chat", "chat:tools", "apps"}) || slices.Contains(info.Scopes, "apps") {
		t.Fatalf("after the upgrade: %s", out)
	}
	// An unreachable platform keeps the stored offer.
	fp.srv.Close()
	e.platform(t)
	time.Sleep(300 * time.Millisecond)
	if info, out := e.platform(t); !slices.Contains(info.OfferedScopes, "apps") {
		t.Fatalf("after a failed read: %s", out)
	}
}
