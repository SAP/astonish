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
	"strings"
	"sync"
	"testing"
	"time"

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
}

func newFakePlatform(t *testing.T) *fakePlatform {
	t.Helper()
	f := &fakePlatform{t: t, desktop: 1, accessTTL: 900, codes: map[string]string{}, refresh: map[string]bool{}, used: map[string]bool{}, access: map[string]bool{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		off := f.noDiscov
		f.mu.Unlock()
		if off {
			http.NotFound(w, nil)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"issuer": f.srv.URL, "authorization_endpoint": f.srv.URL + "/oauth/authorize", "token_endpoint": f.srv.URL + "/oauth/token"})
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
		defer f.mu.Unlock()
		bad := func() {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": "invalid grant"})
		}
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
		default:
			bad()
			return
		}
		f.seq++
		at, rt := fmt.Sprintf("access-%d", f.seq), fmt.Sprintf("refresh-%d", f.seq)
		f.access[at], f.refresh[rt] = true, true
		writeJSON(w, http.StatusOK, map[string]any{"access_token": at, "refresh_token": rt, "expires_in": f.accessTTL, "token_type": "Bearer"})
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
		f.mu.Unlock()
		if off {
			http.NotFound(w, r)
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
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakePlatform) revokedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.revoked)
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
	if err := json.Unmarshal([]byte(raw), &tok); err != nil || !strings.HasPrefix(tok.AccessToken, "access-") || !strings.HasPrefix(tok.RefreshToken, "refresh-") {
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
	if _, err := m.store(&platformMeta{URL: fp.srv.URL, Email: "dev@astonish.local"}, &platformTokens{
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
	if tok.RefreshToken == "refresh-seed" || tok.AccessToken != toks[0] {
		t.Fatal("rotated pair not stored")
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
