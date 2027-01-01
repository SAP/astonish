package engine

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/client"
)

// studioRecorder records what reaches the fake platform's /api/studio/
// routes and answers like the real server: 401 for an unknown bearer.
type studioRecorder struct {
	fp *fakePlatform

	mu   sync.Mutex
	reqs []recordedRequest
	// handle answers a request that carried a valid bearer.
	handle http.HandlerFunc
}

type recordedRequest struct {
	method, path, query string
	header              http.Header
	bodyLen             int
}

func newStudio(fp *fakePlatform, handle http.HandlerFunc) *studioRecorder {
	s := &studioRecorder{fp: fp, handle: handle}
	fp.set(func(f *fakePlatform) {
		f.studio = func(w http.ResponseWriter, r *http.Request) {
			var n int
			if r.Method != http.MethodGet {
				b, _ := io.ReadAll(r.Body)
				n = len(b)
			}
			s.mu.Lock()
			s.reqs = append(s.reqs, recordedRequest{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Clone(), n})
			s.mu.Unlock()
			f.mu.Lock()
			ok := f.access[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
			f.mu.Unlock()
			w.Header().Set("Set-Cookie", "leak=1")
			w.Header().Set("X-Secret", "1")
			w.Header().Set("Access-Control-Allow-Origin", "*")
			if !ok {
				w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
				writeError(w, http.StatusUnauthorized, "unauthorized")
				return
			}
			s.handle(w, r)
		}
	})
	return s
}

func (s *studioRecorder) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.reqs)
}

func (s *studioRecorder) last(t *testing.T) recordedRequest {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.reqs) == 0 {
		t.Fatal("no request reached the platform")
	}
	return s.reqs[len(s.reqs)-1]
}

func sessionsHandler(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/studio/sessions" {
		writeJSON(w, http.StatusOK, []map[string]string{{"id": "s1", "title": "Hello"}, {"id": "s2", "title": "World"}})
		return
	}
	http.NotFound(w, r)
}

// invalidateAccess makes the platform reject every access token issued so
// far, while the refresh token stays valid.
func invalidateAccess(fp *fakePlatform) {
	fp.set(func(f *fakePlatform) { f.access = map[string]bool{} })
}

func connectedGateway(t *testing.T, handle http.HandlerFunc) (*platformEngine, *fakePlatform, *studioRecorder) {
	t.Helper()
	fp := newFakePlatform(t)
	e := startPlatformEngine(t, newMemSecrets(), "")
	connectOK(t, e, fp)
	return e, fp, newStudio(fp, handle)
}

func readAll(t *testing.T, resp *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestGatewayForwardsWithBearer(t *testing.T) {
	e, _, st := connectedGateway(t, sessionsHandler)
	resp := e.do(t, http.MethodGet, pathRemote+"sessions?app=x&path=a%2Fb", nil, auth(
		"Cookie", "c=1", "X-Astonish-Team", "research", "Origin", "tauri://localhost",
		"Referer", "tauri://localhost/x", "Accept", "application/json", "Accept-Language", "de"))
	body := readAll(t, resp)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `"s1"`) || !strings.Contains(body, `"s2"`) {
		t.Fatalf("got %d %s", resp.StatusCode, body)
	}
	// The engine's own CORS layer answers the allowed Origin; the platform's
	// "*" must not come through.
	if v := resp.Header.Get("Access-Control-Allow-Origin"); v == "*" {
		t.Fatalf("platform Access-Control-Allow-Origin relayed: %q", v)
	}
	for _, h := range []string{"Set-Cookie", "X-Secret", "WWW-Authenticate"} {
		if v := resp.Header.Get(h); v != "" {
			t.Fatalf("%s relayed: %q", h, v)
		}
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content type %q", ct)
	}
	got := st.last(t)
	if got.path != "/api/studio/sessions" || got.query != "app=x&path=a%2Fb" || got.method != http.MethodGet {
		t.Fatalf("upstream %s %s ? %s", got.method, got.path, got.query)
	}
	bearer := got.header.Get("Authorization")
	if !strings.HasPrefix(bearer, "Bearer access-") || strings.Contains(bearer, testToken) {
		t.Fatalf("upstream Authorization %q", bearer)
	}
	for _, h := range []string{"Cookie", "Origin", "Referer"} {
		if v := got.header.Get(h); v != "" {
			t.Fatalf("%s forwarded: %q", h, v)
		}
	}
	for k, vs := range got.header {
		for _, v := range vs {
			if strings.Contains(v, testToken) {
				t.Fatalf("engine token forwarded in %s", k)
			}
		}
	}
	if got.header.Get("Accept") != "application/json" || got.header.Get("Accept-Language") != "de" {
		t.Fatalf("allowlisted headers missing: %v", got.header)
	}
}

// TestGatewayForwardsTeamHeader: the team switcher's X-Astonish-Team reaches
// the platform (which checks membership); webview credentials still do not.
func TestGatewayForwardsTeamHeader(t *testing.T) {
	e, _, st := connectedGateway(t, sessionsHandler)
	resp := e.do(t, http.MethodGet, pathRemote+"sessions", nil, auth("X-Astonish-Team", "research", "Cookie", "c=1", "Origin", "tauri://localhost"))
	_ = readAll(t, resp)
	got := st.last(t)
	if v := got.header.Get("X-Astonish-Team"); v != "research" {
		t.Fatalf("X-Astonish-Team upstream = %q", v)
	}
	if got.header.Get("Cookie") != "" || got.header.Get("Origin") != "" {
		t.Fatalf("webview headers forwarded: %v", got.header)
	}
}

func TestGatewayStreamsSSEIncrementally(t *testing.T) {
	release := make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	e, _, st := connectedGateway(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		rc := http.NewResponseController(w)
		_, _ = io.WriteString(w, "event: text\ndata: {\"n\":1}\n\n")
		_ = rc.Flush()
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, "event: text\ndata: {\"n\":2}\n\n")
		_ = rc.Flush()
	})
	resp := e.do(t, http.MethodPost, pathRemote+"chat", strings.NewReader(`{"message":"hi"}`), auth("Content-Type", "application/json"))
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("got %d %v", resp.StatusCode, resp.Header)
	}
	lines := make(chan string, 16)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			if strings.HasPrefix(sc.Text(), "data:") {
				lines <- sc.Text()
			}
		}
		close(lines)
	}()
	select {
	case l := <-lines:
		if l != `data: {"n":1}` {
			t.Fatalf("first frame %q", l)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first event not relayed before the second was sent")
	}
	once.Do(func() { close(release) })
	select {
	case l := <-lines:
		if l != `data: {"n":2}` {
			t.Fatalf("second frame %q", l)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second event not relayed")
	}
	if got := st.last(t); got.header.Get("Content-Type") != "application/json" || got.bodyLen != len(`{"message":"hi"}`) {
		t.Fatalf("upstream body/header: %+v", got)
	}
}

func TestGatewayCancelPropagates(t *testing.T) {
	started := make(chan struct{}, 1)
	gone := make(chan struct{}, 1)
	e, _, _ := connectedGateway(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_ = http.NewResponseController(w).Flush()
		started <- struct{}{}
		<-r.Context().Done()
		gone <- struct{}{}
	})
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, e.base+pathRemote+"sessions/s1/stream", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("stream never reached the platform")
	}
	cancel()
	select {
	case <-gone:
	case <-time.After(5 * time.Second):
		t.Fatal("cancelling the webview request did not cancel the platform request")
	}
}

func TestGatewayRejectsBadPaths(t *testing.T) {
	e, _, st := connectedGateway(t, sessionsHandler)
	for _, p := range []string{
		"../platform", "%2e%2e/oauth/token", "%2E%2E/x", "sessions/%2e%2e/x", "a/%2Fb", "a%2fb",
		"a%5cb", "a/./b", "a/../../platform", "a//b", "", "sessions/", ".", "a/..",
	} {
		resp := e.do(t, http.MethodGet, pathRemote+p, nil, auth())
		body := readAll(t, resp)
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, `"code":"bad_path"`) {
			t.Fatalf("%q: got %d %s", p, resp.StatusCode, body)
		}
	}
	if n := st.count(); n != 0 {
		t.Fatalf("%d bad-path requests reached the platform", n)
	}
	// A bare backslash, sent raw (clients would escape it).
	raw := rawRequest(t, e.base, "GET /local/v1/remote/a\\b HTTP/1.1\r\nHost: 127.0.0.1\r\nAuthorization: Bearer "+testToken+"\r\nConnection: close\r\n\r\n")
	if !strings.HasPrefix(raw, "HTTP/1.1 400") || !strings.Contains(raw, "bad_path") {
		t.Fatalf("backslash: %s", raw)
	}
	if n := st.count(); n != 0 {
		t.Fatalf("backslash request reached the platform")
	}
}

// rawRequest sends req as-is and returns the raw answer.
func rawRequest(t *testing.T, base, req string) string {
	t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(base, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(conn, req); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return fmt.Sprintf("%s %s\n%s", resp.Proto, resp.Status, b)
}

func TestGatewayRefreshesOn401AndRetries(t *testing.T) {
	e, fp, st := connectedGateway(t, sessionsHandler)
	invalidateAccess(fp)
	before := fp.refreshCount()
	resp := e.do(t, http.MethodGet, pathRemote+"sessions", nil, auth())
	if body := readAll(t, resp); resp.StatusCode != http.StatusOK || !strings.Contains(body, `"s1"`) {
		t.Fatalf("got %d %s", resp.StatusCode, body)
	}
	if n := fp.refreshCount() - before; n != 1 {
		t.Fatalf("refreshes %d, want 1", n)
	}
	if n := st.count(); n != 2 {
		t.Fatalf("platform saw %d requests, want 2 (rejected + retry)", n)
	}
	if info, _ := e.platform(t); info.State != PlatformConnected {
		t.Fatalf("state %s", info.State)
	}
}

func TestGatewayConcurrent401SingleRefresh(t *testing.T) {
	e, fp, _ := connectedGateway(t, sessionsHandler)
	invalidateAccess(fp)
	before := fp.refreshCount()
	const n = 8
	var wg sync.WaitGroup
	codes := make([]int, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			req, _ := http.NewRequest(http.MethodGet, e.base+pathRemote+"sessions", nil)
			req.Header.Set("Authorization", "Bearer "+testToken)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			codes[i] = resp.StatusCode
		}(i)
	}
	wg.Wait()
	for i, c := range codes {
		if c != http.StatusOK {
			t.Fatalf("request %d: %d", i, c)
		}
	}
	if got := fp.refreshCount() - before; got != 1 {
		t.Fatalf("refreshes %d, want 1", got)
	}
}

func TestGatewayRevokedMarksExpired(t *testing.T) {
	t.Run("refresh rejected", func(t *testing.T) {
		e, fp, st := connectedGateway(t, sessionsHandler)
		fp.set(func(f *fakePlatform) { f.access, f.refresh = map[string]bool{}, map[string]bool{} })
		resp := e.do(t, http.MethodGet, pathRemote+"sessions", nil, auth())
		body := readAll(t, resp)
		if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(body, `"code":"platform_expired"`) {
			t.Fatalf("got %d %s", resp.StatusCode, body)
		}
		if resp.Header.Get("WWW-Authenticate") != "" {
			t.Fatal("WWW-Authenticate relayed")
		}
		if info, _ := e.platform(t); info.State != PlatformExpired {
			t.Fatalf("state %s", info.State)
		}
		n := st.count()
		resp = e.do(t, http.MethodGet, pathRemote+"sessions", nil, auth())
		if body := readAll(t, resp); resp.StatusCode != http.StatusUnauthorized || !strings.Contains(body, "platform_expired") {
			t.Fatalf("second call: %d %s", resp.StatusCode, body)
		}
		if st.count() != n {
			t.Fatal("an expired sign-in still contacted the platform")
		}
	})
	t.Run("refreshed token rejected too", func(t *testing.T) {
		e, fp, st := connectedGateway(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
			writeError(w, http.StatusUnauthorized, "unauthorized")
		})
		resp := e.do(t, http.MethodGet, pathRemote+"sessions", nil, auth())
		body := readAll(t, resp)
		if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(body, `"code":"platform_expired"`) {
			t.Fatalf("got %d %s", resp.StatusCode, body)
		}
		if st.count() != 2 || fp.refreshCount() != 1 {
			t.Fatalf("platform saw %d requests, %d refreshes; want 2 and 1", st.count(), fp.refreshCount())
		}
		if info, _ := e.platform(t); info.State != PlatformExpired {
			t.Fatalf("state %s", info.State)
		}
	})
}

// A 401 that is not a token rejection (no WWW-Authenticate invalid_token) is
// a route-level answer: relayed as is, no refresh, the sign-in stays.
func TestGatewayRouteLevel401KeepsSignIn(t *testing.T) {
	e, fp, st := connectedGateway(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "not allowed here"})
	})
	before := fp.refreshCount()
	for i := 0; i < 3; i++ {
		resp := e.do(t, http.MethodGet, pathRemote+"sessions", nil, auth())
		body := readAll(t, resp)
		if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(body, "not allowed here") || strings.Contains(body, "platform_expired") {
			t.Fatalf("got %d %s", resp.StatusCode, body)
		}
	}
	if n := fp.refreshCount() - before; n != 0 {
		t.Fatalf("refreshes %d, want 0", n)
	}
	if st.count() != 3 {
		t.Fatalf("platform saw %d requests, want 3 (no retries)", st.count())
	}
	if info, _ := e.platform(t); info.State != PlatformConnected {
		t.Fatalf("state %s, want connected", info.State)
	}
}

// markExpired only expires the sign-in whose token was rejected.
func TestGatewayMarkExpiredIgnoresNewerSignIn(t *testing.T) {
	fp := newFakePlatform(t)
	m := newTestManager(t, fp, newMemSecrets())
	m.markExpired("http://other.example", "access-seed")
	if info := m.info(); info.State != PlatformConnected {
		t.Fatalf("other platform's rejection expired this sign-in: %s", info.State)
	}
	// A newer sign-in replaced the token the request was using.
	if _, err := m.store(context.Background(), nil, &platformMeta{URL: fp.srv.URL, Email: "dev@astonish.local"}, &client.Tokens{
		AccessToken: "access-new", RefreshToken: "refresh-new", AccessExpiresAt: time.Now().Add(time.Hour), RefreshExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	m.markExpired(fp.srv.URL, "access-seed")
	if info := m.info(); info.State != PlatformConnected {
		t.Fatalf("a stale rejection expired the new sign-in: %s", info.State)
	}
	m.markExpired(fp.srv.URL, "access-new")
	if info := m.info(); info.State != PlatformExpired {
		t.Fatalf("the current token's rejection did not expire: %s", info.State)
	}
}

// Conditional request headers reach the platform and a 304 is relayed.
func TestGatewayConditionalRequest(t *testing.T) {
	e, _, st := connectedGateway(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"v1"`)
		if r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		writeJSON(w, http.StatusOK, []string{})
	})
	resp := e.do(t, http.MethodGet, pathRemote+"sessions", nil, auth("If-None-Match", `"v1"`))
	_ = readAll(t, resp)
	if resp.StatusCode != http.StatusNotModified || resp.Header.Get("ETag") != `"v1"` {
		t.Fatalf("got %d %v", resp.StatusCode, resp.Header)
	}
	if st.last(t).header.Get("If-None-Match") != `"v1"` {
		t.Fatal("If-None-Match not forwarded")
	}
}

func TestGatewayNotConnected(t *testing.T) {
	e := startPlatformEngine(t, newMemSecrets(), "")
	resp := e.do(t, http.MethodGet, pathRemote+"sessions", nil, auth())
	if body := readAll(t, resp); resp.StatusCode != http.StatusConflict || !strings.Contains(body, `"code":"not_connected"`) {
		t.Fatalf("got %d %s", resp.StatusCode, body)
	}
}

func TestGatewayUpstreamRedirectNotFollowed(t *testing.T) {
	e, fp, st := connectedGateway(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/studio/elsewhere" {
			writeJSON(w, http.StatusOK, map[string]string{"followed": "yes"})
			return
		}
		http.Redirect(w, r, "/api/studio/elsewhere", http.StatusFound)
	})
	_ = fp
	resp := e.do(t, http.MethodGet, pathRemote+"sessions", nil, auth())
	body := readAll(t, resp)
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(body, `"code":"upstream_redirect"`) || resp.Header.Get("Location") != "" {
		t.Fatalf("got %d %s %v", resp.StatusCode, body, resp.Header)
	}
	if st.count() != 1 || st.last(t).path != "/api/studio/sessions" {
		t.Fatal("the redirect was followed")
	}
}

func TestGatewayBodyLimits(t *testing.T) {
	big := bytes.Repeat([]byte("a"), gatewayBufferLimit+1024)

	t.Run("over 10 MB is streamed", func(t *testing.T) {
		e, _, st := connectedGateway(t, func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, map[string]bool{"ok": true}) })
		resp := e.do(t, http.MethodPost, pathRemote+"uploads/b1", bytes.NewReader(big), auth("Content-Type", "application/octet-stream"))
		if body := readAll(t, resp); resp.StatusCode != http.StatusOK {
			t.Fatalf("got %d %s", resp.StatusCode, body)
		}
		if got := st.last(t); got.bodyLen != len(big) {
			t.Fatalf("platform got %d bytes, want %d", got.bodyLen, len(big))
		}
	})
	t.Run("streamed body is not retried", func(t *testing.T) {
		e, fp, st := connectedGateway(t, func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, map[string]bool{"ok": true}) })
		invalidateAccess(fp)
		resp := e.do(t, http.MethodPost, pathRemote+"uploads/b1", bytes.NewReader(big), auth())
		body := readAll(t, resp)
		if resp.StatusCode != http.StatusUnauthorized || st.count() != 1 || !strings.Contains(body, `"code":"retry"`) {
			t.Fatalf("got %d %s, platform saw %d requests; want 401 retry and 1", resp.StatusCode, body, st.count())
		}
		if info, _ := e.platform(t); info.State != PlatformConnected {
			t.Fatalf("state %s after a streamed 401", info.State)
		}
		// The refresh already happened: the next request works.
		resp = e.do(t, http.MethodPost, pathRemote+"uploads/b1", bytes.NewReader(big), auth())
		if _ = readAll(t, resp); resp.StatusCode != http.StatusOK {
			t.Fatalf("after refresh: %d", resp.StatusCode)
		}
	})
	t.Run("over 110 MB is refused", func(t *testing.T) {
		e, _, st := connectedGateway(t, sessionsHandler)
		raw := rawRequest(t, e.base, fmt.Sprintf("POST /local/v1/remote/uploads/b1 HTTP/1.1\r\nHost: 127.0.0.1\r\nAuthorization: Bearer %s\r\nContent-Length: %d\r\nConnection: close\r\n\r\n", testToken, gatewayBodyLimit+1))
		if !strings.HasPrefix(raw, "HTTP/1.1 413") || !strings.Contains(raw, "too_large") {
			t.Fatalf("got %s", raw)
		}
		if st.count() != 0 {
			t.Fatal("oversized body reached the platform")
		}
	})
	t.Run("unknown length over 10 MB is refused", func(t *testing.T) {
		e, _, st := connectedGateway(t, sessionsHandler)
		pr, pw := io.Pipe()
		go func() { _, _ = pw.Write(big); _ = pw.Close() }()
		req, _ := http.NewRequest(http.MethodPost, e.base+pathRemote+"chat", pr)
		req.Header.Set("Authorization", "Bearer "+testToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if body := readAll(t, resp); resp.StatusCode != http.StatusRequestEntityTooLarge || !strings.Contains(body, "too_large") {
			t.Fatalf("got %d %s", resp.StatusCode, body)
		}
		if st.count() != 0 {
			t.Fatal("oversized body reached the platform")
		}
	})
}

// managerAt returns a manager signed in to platformURL with a valid cached
// access token (no network needed until it is used).
func managerAt(t *testing.T, platformURL string) *platformManager {
	t.Helper()
	m := newPlatformManager(newMemSecrets(), t.TempDir(), nil)
	if _, err := m.store(context.Background(), nil, &platformMeta{URL: platformURL, Email: "dev@astonish.local"}, &client.Tokens{
		AccessToken: "access-seed", RefreshToken: "refresh-seed", AccessExpiresAt: time.Now().Add(time.Hour), RefreshExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestGatewayUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	dead := srv.URL
	srv.Close()
	e, _ := startManagerServer(t, managerAt(t, dead))
	resp := e.do(t, http.MethodGet, pathRemote+"sessions", nil, nil)
	if body := readAll(t, resp); resp.StatusCode != http.StatusBadGateway || !strings.Contains(body, `"code":"platform_unreachable"`) || strings.Contains(body, "access-") {
		t.Fatalf("got %d %s", resp.StatusCode, body)
	}
}

func TestGatewayRoutes501WithoutSecrets(t *testing.T) {
	e := startPlatformEngine(t, nil, "")
	for _, p := range []string{"sessions", "../platform"} {
		resp := e.do(t, http.MethodGet, pathRemote+p, nil, auth())
		if body := readAll(t, resp); resp.StatusCode != http.StatusNotImplemented {
			t.Fatalf("%s: got %d %s", p, resp.StatusCode, body)
		}
	}
}

func TestGatewayRequiresEngineToken(t *testing.T) {
	e, _, st := connectedGateway(t, sessionsHandler)
	resp := e.do(t, http.MethodGet, pathRemote+"sessions", nil, map[string]string{"Origin": "tauri://localhost"})
	_ = readAll(t, resp)
	if resp.StatusCode != http.StatusUnauthorized || st.count() != 0 {
		t.Fatalf("no engine token: %d, platform saw %d", resp.StatusCode, st.count())
	}
	resp = e.do(t, http.MethodGet, pathRemote+"sessions", nil, auth("Origin", "https://evil.example"))
	_ = readAll(t, resp)
	if resp.StatusCode != http.StatusForbidden || st.count() != 0 {
		t.Fatalf("foreign origin: %d, platform saw %d", resp.StatusCode, st.count())
	}
}

func TestGatewayLogsNoToken(t *testing.T) {
	var buf syncLog
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	e, fp, _ := connectedGateway(t, sessionsHandler)
	invalidateAccess(fp)
	resp := e.do(t, http.MethodGet, pathRemote+"sessions?secret=q", nil, auth())
	_ = readAll(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("got %d", resp.StatusCode)
	}
	out := buf.String()
	if !strings.Contains(out, "desktop-engine: remote GET /api/studio/sessions -> 200") {
		t.Fatalf("gateway not logged:\n%s", out)
	}
	for _, s := range []string{"access-", "refresh-", testToken, "secret=q"} {
		if strings.Contains(out, s) {
			t.Fatalf("log contains %q:\n%s", s, out)
		}
	}
}

type syncLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncLog) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncLog) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

// connectedAppsGateway connects with the platform granting scope ("" = the
// token answer omits scope, so the sign-in's scopes are unknown).
func connectedAppsGateway(t *testing.T, scope string, handle http.HandlerFunc) (*platformEngine, *fakePlatform, *studioRecorder) {
	t.Helper()
	fp := newFakePlatform(t)
	fp.set(func(f *fakePlatform) { f.scope = scope })
	e := startPlatformEngine(t, newMemSecrets(), "")
	connectOK(t, e, fp)
	return e, fp, newStudio(fp, handle)
}

func appsEcho(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"path": r.URL.Path})
}

func TestGatewayAppsMapping(t *testing.T) {
	e, _, st := connectedAppsGateway(t, "openid offline_access chat chat:tools apps", appsEcho)
	for _, tc := range []struct{ local, want, query string }{
		{pathRemoteApps, "/api/apps", ""},
		{pathRemoteApps + "x/model", "/api/apps/x/model", ""},
		{pathRemoteApps + "demo?team=core", "/api/apps/demo", "team=core"},
		{pathRemoteApps + "state/query", "/api/apps/state/query", ""},
		{pathRemoteApps + "organizer", "/api/apps/organizer", ""},
	} {
		resp := e.do(t, http.MethodGet, tc.local, nil, auth())
		body := readAll(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: %d %s", tc.local, resp.StatusCode, body)
		}
		got := st.last(t)
		if got.path != tc.want || got.query != tc.query {
			t.Fatalf("%s: upstream %s ? %s, want %s ? %s", tc.local, got.path, got.query, tc.want, tc.query)
		}
		if !strings.HasPrefix(got.header.Get("Authorization"), "Bearer access-") {
			t.Fatalf("%s: upstream Authorization %q", tc.local, got.header.Get("Authorization"))
		}
	}
	n := st.count()
	for _, p := range []string{
		"org", "org/x", "ORG", "promote", "promote/x", "../studio/sessions", "%2e%2e/x", "a%2fb", "a//b", "a/..", "x/",
	} {
		resp := e.do(t, http.MethodGet, pathRemoteApps+p, nil, auth())
		body := readAll(t, resp)
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, `"code":"bad_path"`) {
			t.Fatalf("%q: got %d %s", p, resp.StatusCode, body)
		}
	}
	resp := e.do(t, http.MethodPost, pathRemoteApps+"promote", strings.NewReader(`{}`), auth("Content-Type", "application/json"))
	if body := readAll(t, resp); resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "bad_path") {
		t.Fatalf("POST promote: %d %s", resp.StatusCode, body)
	}
	if st.count() != n {
		t.Fatalf("%d refused requests reached the platform", st.count()-n)
	}
	// The studio family is unchanged: its bare prefix is still refused.
	resp = e.do(t, http.MethodGet, pathRemote, nil, auth())
	if body := readAll(t, resp); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bare remote: %d %s", resp.StatusCode, body)
	}
}

func TestGatewayAppsMissingScope(t *testing.T) {
	e, _, st := connectedAppsGateway(t, "openid offline_access chat chat:tools", appsEcho)
	for _, p := range []string{"", "demo", "data"} {
		resp := e.do(t, http.MethodGet, pathRemoteApps+p, nil, auth())
		body := readAll(t, resp)
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, `"code":"missing_scope"`) || !strings.Contains(body, `"scope":"apps"`) {
			t.Fatalf("%q: got %d %s", p, resp.StatusCode, body)
		}
	}
	if n := st.count(); n != 0 {
		t.Fatalf("%d requests reached the platform", n)
	}
	// Chat routes still forward for this sign-in.
	resp := e.do(t, http.MethodGet, pathRemote+"sessions", nil, auth())
	if body := readAll(t, resp); resp.StatusCode != http.StatusOK {
		t.Fatalf("studio: %d %s", resp.StatusCode, body)
	}
}

func TestGatewayAppsUnknownScopesForwards(t *testing.T) {
	e, _, st := connectedAppsGateway(t, "", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope", scope="apps"`)
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "insufficient_scope", "scope": "apps"})
	})
	resp := e.do(t, http.MethodGet, pathRemoteApps, nil, auth())
	body := readAll(t, resp)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, `"code":"missing_scope"`) || !strings.Contains(body, `"scope":"apps"`) {
		t.Fatalf("got %d %s", resp.StatusCode, body)
	}
	if st.count() != 1 || st.last(t).path != "/api/apps" {
		t.Fatalf("upstream requests: %d", st.count())
	}
	// The platform's insufficient_scope becomes missing_scope; the sign-in
	// is not expired.
	if info, out := e.platform(t); info.State != PlatformConnected {
		t.Fatalf("platform after 403: %s", out)
	}
	// The studio family has no scope: its 403s are relayed unchanged.
	resp = e.do(t, http.MethodGet, pathRemote+"sessions", nil, auth())
	body = readAll(t, resp)
	if resp.StatusCode != http.StatusForbidden || strings.Contains(body, "missing_scope") || !strings.Contains(body, "insufficient_scope") {
		t.Fatalf("studio: got %d %s", resp.StatusCode, body)
	}
}

func TestGatewayAppsForwardsTeamHeader(t *testing.T) {
	e, _, st := connectedAppsGateway(t, "chat apps", appsEcho)
	resp := e.do(t, http.MethodGet, pathRemoteApps, nil, auth("X-Astonish-Team", "research", "Cookie", "c=1", "Origin", "tauri://localhost"))
	_ = readAll(t, resp)
	got := st.last(t)
	if got.path != "/api/apps" || got.header.Get("X-Astonish-Team") != "research" {
		t.Fatalf("upstream %s team %q", got.path, got.header.Get("X-Astonish-Team"))
	}
	if got.header.Get("Cookie") != "" || got.header.Get("Origin") != "" {
		t.Fatalf("webview headers forwarded: %v", got.header)
	}
}

func TestGatewayBotsMapping(t *testing.T) {
	e, _, st := connectedAppsGateway(t, "openid offline_access chat chat:tools bots", appsEcho)
	for _, tc := range []struct{ method, local, want, query string }{
		{http.MethodGet, pathRemoteBots, "/api/studio/bots", ""},
		{http.MethodPost, pathRemoteBots, "/api/studio/bots", ""},
		{http.MethodGet, pathRemoteBots + "b1", "/api/studio/bots/b1", ""},
		{http.MethodPost, pathRemoteBots + "b1/pause", "/api/studio/bots/b1/pause", ""},
		{http.MethodGet, pathRemoteBots + "b1/files?path=a%2Fb.txt", "/api/studio/bots/b1/files", "path=a%2Fb.txt"},
		{http.MethodDelete, pathRemoteBots + "b1/routines/r1", "/api/studio/bots/b1/routines/r1", ""},
	} {
		var body io.Reader
		if tc.method == http.MethodPost {
			body = strings.NewReader(`{}`)
		}
		resp := e.do(t, tc.method, tc.local, body, auth("Content-Type", "application/json", "Cookie", "c=1", "X-Astonish-Team", "research"))
		out := readAll(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s %s: %d %s", tc.method, tc.local, resp.StatusCode, out)
		}
		got := st.last(t)
		if got.method != tc.method || got.path != tc.want || got.query != tc.query {
			t.Fatalf("%s: upstream %s %s ? %s, want %s ? %s", tc.local, got.method, got.path, got.query, tc.want, tc.query)
		}
		if !strings.HasPrefix(got.header.Get("Authorization"), "Bearer access-") || got.header.Get("Cookie") != "" || got.header.Get("X-Astonish-Team") != "research" {
			t.Fatalf("%s: upstream headers %v", tc.local, got.header)
		}
	}
	n := st.count()
	// The studio family refuses bots: Bot calls cannot skip the bots scope.
	for _, p := range []string{pathRemote + "bots", pathRemote + "bots/b1", pathRemote + "Bots/b1/files", pathRemoteBots + "../sessions", pathRemoteBots + "%2e%2e/x", pathRemoteBots + "a//b", pathRemoteBots + "b1/"} {
		resp := e.do(t, http.MethodGet, p, nil, auth())
		body := readAll(t, resp)
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, `"code":"bad_path"`) {
			t.Fatalf("%q: got %d %s", p, resp.StatusCode, body)
		}
	}
	if st.count() != n {
		t.Fatalf("%d refused requests reached the platform", st.count()-n)
	}
	// Other studio routes still forward.
	resp := e.do(t, http.MethodGet, pathRemote+"sessions", nil, auth())
	if body := readAll(t, resp); resp.StatusCode != http.StatusOK || st.last(t).path != "/api/studio/sessions" {
		t.Fatalf("studio: %d %s", resp.StatusCode, body)
	}
	resp = e.do(t, http.MethodGet, pathRemote+"botsx", nil, auth())
	if body := readAll(t, resp); resp.StatusCode != http.StatusOK || st.last(t).path != "/api/studio/botsx" {
		t.Fatalf("studio botsx: %d %s", resp.StatusCode, body)
	}
}

func TestGatewayBotsMissingScope(t *testing.T) {
	// Known scopes without bots: answered locally.
	e, _, st := connectedAppsGateway(t, "openid offline_access chat chat:tools apps", appsEcho)
	for _, p := range []string{"", "b1", "b1/files"} {
		resp := e.do(t, http.MethodGet, pathRemoteBots+p, nil, auth())
		body := readAll(t, resp)
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, `"code":"missing_scope"`) || !strings.Contains(body, `"scope":"bots"`) || !strings.Contains(body, "Sign in again to use Bots") {
			t.Fatalf("%q: got %d %s", p, resp.StatusCode, body)
		}
	}
	if n := st.count(); n != 0 {
		t.Fatalf("%d requests reached the platform", n)
	}
	// Apps keeps its own text.
	e2, _, _ := connectedAppsGateway(t, "openid offline_access chat", appsEcho)
	resp := e2.do(t, http.MethodGet, pathRemoteApps, nil, auth())
	if body := readAll(t, resp); resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "Sign in again to use Apps") {
		t.Fatalf("apps text: %d %s", resp.StatusCode, body)
	}

	// Unknown scopes: the platform's insufficient_scope becomes missing_scope.
	e3, _, st3 := connectedAppsGateway(t, "", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope", scope="bots"`)
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "insufficient_scope", "scope": "bots"})
	})
	resp = e3.do(t, http.MethodGet, pathRemoteBots, nil, auth())
	body := readAll(t, resp)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, `"code":"missing_scope"`) || !strings.Contains(body, `"scope":"bots"`) || resp.Header.Get("WWW-Authenticate") != "" {
		t.Fatalf("upstream refusal: %d %s", resp.StatusCode, body)
	}
	if st3.count() != 1 || st3.last(t).path != "/api/studio/bots" {
		t.Fatalf("upstream requests: %d", st3.count())
	}
	if info, out := e3.platform(t); info.State != PlatformConnected {
		t.Fatalf("platform after 403: %s", out)
	}
}

func TestGatewayCodeMapping(t *testing.T) {
	e, _, st := connectedAppsGateway(t, "openid offline_access chat chat:tools code", appsEcho)
	for _, tc := range []struct{ method, local, want, query string }{
		{http.MethodGet, pathRemoteCode + "sessions", "/api/code/sessions", ""},
		{http.MethodPost, pathRemoteCode + "sessions", "/api/code/sessions", ""},
		{http.MethodGet, pathRemoteCode + "sessions/s1", "/api/code/sessions/s1", ""},
		{http.MethodDelete, pathRemoteCode + "sessions/s1", "/api/code/sessions/s1", ""},
		{http.MethodGet, pathRemoteCode + "sessions/s1/files?path=src%2Fmain.go", "/api/code/sessions/s1/files", "path=src%2Fmain.go"},
		{http.MethodGet, pathRemoteCode + "sessions/s1/git/changes", "/api/code/sessions/s1/git/changes", ""},
		{http.MethodGet, pathRemoteCode + "projects", "/api/code/projects", ""},
		{http.MethodPost, pathRemoteCode + "projects/p1/sessions", "/api/code/projects/p1/sessions", ""},
		{http.MethodGet, pathRemoteCode + "github/repos?owner=acme", "/api/code/github/repos", "owner=acme"},
	} {
		var body io.Reader
		if tc.method == http.MethodPost {
			body = strings.NewReader(`{}`)
		}
		resp := e.do(t, tc.method, tc.local, body, auth("Content-Type", "application/json", "Cookie", "c=1", "X-Astonish-Team", "research"))
		out := readAll(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s %s: %d %s", tc.method, tc.local, resp.StatusCode, out)
		}
		got := st.last(t)
		if got.method != tc.method || got.path != tc.want || got.query != tc.query {
			t.Fatalf("%s: upstream %s %s ? %s, want %s ? %s", tc.local, got.method, got.path, got.query, tc.want, tc.query)
		}
		if !strings.HasPrefix(got.header.Get("Authorization"), "Bearer access-") || got.header.Get("Cookie") != "" || got.header.Get("X-Astonish-Team") != "research" {
			t.Fatalf("%s: upstream headers %v", tc.local, got.header)
		}
	}
	n := st.count()
	// The bare prefix (no /api/code root) and anything that could leave
	// /api/code/ are refused locally.
	for _, p := range []string{pathRemoteCode, pathRemoteCode + "../studio/sessions", pathRemoteCode + "%2e%2e/x", pathRemoteCode + "sessions%2Fs1", pathRemoteCode + "sessions%5cs1", pathRemoteCode + "a//b", pathRemoteCode + "sessions/"} {
		resp := e.do(t, http.MethodGet, p, nil, auth())
		body := readAll(t, resp)
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, `"code":"bad_path"`) {
			t.Fatalf("%q: got %d %s", p, resp.StatusCode, body)
		}
	}
	if st.count() != n {
		t.Fatalf("%d refused requests reached the platform", st.count()-n)
	}
}

func TestGatewayCodeMissingScope(t *testing.T) {
	// Known scopes without code: answered locally.
	e, _, st := connectedAppsGateway(t, "openid offline_access chat chat:tools apps bots", appsEcho)
	for _, p := range []string{"sessions", "projects", "sessions/s1/files"} {
		resp := e.do(t, http.MethodGet, pathRemoteCode+p, nil, auth())
		body := readAll(t, resp)
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, `"code":"missing_scope"`) || !strings.Contains(body, `"scope":"code"`) || !strings.Contains(body, "Sign in again to use Code Cloud") {
			t.Fatalf("%q: got %d %s", p, resp.StatusCode, body)
		}
	}
	if n := st.count(); n != 0 {
		t.Fatalf("%d requests reached the platform", n)
	}

	// Unknown scopes: the platform's insufficient_scope becomes missing_scope.
	e2, _, st2 := connectedAppsGateway(t, "", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope", scope="code"`)
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "insufficient_scope", "scope": "code"})
	})
	resp := e2.do(t, http.MethodGet, pathRemoteCode+"sessions", nil, auth())
	body := readAll(t, resp)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, `"code":"missing_scope"`) || !strings.Contains(body, `"scope":"code"`) || resp.Header.Get("WWW-Authenticate") != "" {
		t.Fatalf("upstream refusal: %d %s", resp.StatusCode, body)
	}
	if st2.count() != 1 || st2.last(t).path != "/api/code/sessions" {
		t.Fatalf("upstream requests: %d", st2.count())
	}
	if info, out := e2.platform(t); info.State != PlatformConnected {
		t.Fatalf("platform after 403: %s", out)
	}

	// A route-level 403 that is not insufficient_scope (the credential
	// routes refuse OAuth bearers) is relayed unchanged.
	e3, _, _ := connectedAppsGateway(t, "openid offline_access chat code", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="astonish"`)
		w.Header().Set("Set-Cookie", "leak=1")
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "this route needs a Studio session"})
	})
	resp = e3.do(t, http.MethodPost, pathRemoteCode+"github/oauth/start", strings.NewReader(`{}`), auth("Content-Type", "application/json"))
	body = readAll(t, resp)
	if resp.StatusCode != http.StatusForbidden || strings.Contains(body, "missing_scope") || !strings.Contains(body, "this route needs a Studio session") {
		t.Fatalf("credential route: %d %s", resp.StatusCode, body)
	}
	if resp.Header.Get("WWW-Authenticate") != "" || resp.Header.Get("Set-Cookie") != "" {
		t.Fatalf("credential route headers relayed: %v", resp.Header)
	}
	if info, out := e3.platform(t); info.State != PlatformConnected {
		t.Fatalf("platform after credential 403: %s", out)
	}
}
