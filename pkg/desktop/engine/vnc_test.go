package engine

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// vncUpstreamRecorder records what reaches the fake platform's
// /api/browser/vnc/ routes.
type vncUpstreamRecorder struct {
	mu   sync.Mutex
	reqs []recordedRequest
}

func (v *vncUpstreamRecorder) add(r *http.Request) {
	v.mu.Lock()
	v.reqs = append(v.reqs, recordedRequest{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, header: r.Header.Clone()})
	v.mu.Unlock()
}

func (v *vncUpstreamRecorder) count() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.reqs)
}

func (v *vncUpstreamRecorder) last(t *testing.T) recordedRequest {
	t.Helper()
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.reqs) == 0 {
		t.Fatal("no request reached the platform's VNC route")
	}
	return v.reqs[len(v.reqs)-1]
}

// connectedVNC connects with scope and serves a fake KasmVNC page and a
// websockify echo at /api/browser/vnc/s1/ for a valid bearer.
func connectedVNC(t *testing.T, scope string) (*platformEngine, *fakePlatform, *vncUpstreamRecorder) {
	t.Helper()
	fp := newFakePlatform(t)
	fp.set(func(f *fakePlatform) { f.scope = scope })
	e := startPlatformEngine(t, newMemSecrets(), "")
	connectOK(t, e, fp)
	rec := &vncUpstreamRecorder{}
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	fp.set(func(f *fakePlatform) {
		f.vnc = func(w http.ResponseWriter, r *http.Request) {
			rec.add(r)
			f.mu.Lock()
			ok := f.access[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
			f.mu.Unlock()
			w.Header().Set("Set-Cookie", "astonish_vnc_team=x; Path=/")
			w.Header().Set("X-Frame-Options", "DENY")
			w.Header().Set("Content-Security-Policy", "frame-ancestors 'self'")
			if !ok {
				w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
				writeError(w, http.StatusUnauthorized, "unauthorized")
				return
			}
			switch r.URL.Path {
			case "/api/browser/vnc/s1/websockify":
				c, err := up.Upgrade(w, r, nil)
				if err != nil {
					return
				}
				defer c.Close()
				for {
					mt, msg, err := c.ReadMessage()
					if err != nil {
						return
					}
					if err := c.WriteMessage(mt, append([]byte("echo:"), msg...)); err != nil {
						return
					}
				}
			case "/api/browser/vnc/s1/", "/api/browser/vnc/s1/app/ui.js":
				w.Header().Set("Content-Type", "text/html")
				_, _ = io.WriteString(w, "<html>fake vnc "+r.URL.Path+"</html>")
			case "/api/browser/vnc/s1/redirect":
				http.Redirect(w, r, "https://elsewhere.example/", http.StatusFound)
			default:
				http.NotFound(w, r)
			}
		}
	})
	return e, fp, rec
}

const botsScope = "openid offline_access chat chat:tools bots"

func issueTicket(t *testing.T, e *platformEngine, session string, extra ...string) (int, string) {
	t.Helper()
	return issueScopedTicket(t, e, session, "", extra...)
}

// issueScopedTicket asks for a viewer ticket with scope ("" omits it).
func issueScopedTicket(t *testing.T, e *platformEngine, session, scope string, extra ...string) (int, string) {
	t.Helper()
	req := map[string]string{"sessionId": session}
	if scope != "" {
		req["scope"] = scope
	}
	body, _ := json.Marshal(req)
	resp := e.do(t, http.MethodPost, pathVNCTickets, strings.NewReader(string(body)), auth(append([]string{"Content-Type", "application/json"}, extra...)...))
	return resp.StatusCode, readAll(t, resp)
}

func ticketPath(t *testing.T, e *platformEngine, session string, extra ...string) string {
	t.Helper()
	st, out := issueTicket(t, e, session, extra...)
	if st != http.StatusOK {
		t.Fatalf("issue ticket: %d %s", st, out)
	}
	var got struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got.Path, pathVNC) || !strings.HasSuffix(got.Path, "/") || len(got.Path) != len(pathVNC)+vncTicketLen+1 {
		t.Fatalf("ticket path %q", got.Path)
	}
	return got.Path
}

func TestVNCTicketIssueAndProxy(t *testing.T) {
	var buf syncLog
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	e, _, rec := connectedVNC(t, botsScope)
	p := ticketPath(t, e, "s1", "X-Astonish-Team", "research")
	ticket := strings.TrimSuffix(strings.TrimPrefix(p, pathVNC), "/")

	// The iframe sends no engine token, a cookie, its own Referer and a
	// ?team / ?token the engine must not pass on.
	resp := e.do(t, http.MethodGet, p+"?team=other&token=x&path=websockify", nil, map[string]string{
		"Cookie": "c=1", "Referer": "tauri://localhost/bots", "Origin": "tauri://localhost",
	})
	body := readAll(t, resp)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "fake vnc /api/browser/vnc/s1/") {
		t.Fatalf("page: %d %s", resp.StatusCode, body)
	}
	for _, h := range []string{"Set-Cookie", "X-Frame-Options", "WWW-Authenticate"} {
		if v := resp.Header.Get(h); v != "" {
			t.Fatalf("%s relayed: %q", h, v)
		}
	}
	csp := resp.Header.Get("Content-Security-Policy")
	if !strings.HasPrefix(csp, "frame-ancestors ") || !strings.Contains(csp, "tauri://localhost") || strings.Contains(csp, "'self'") {
		t.Fatalf("CSP %q", csp)
	}
	got := rec.last(t)
	if got.path != "/api/browser/vnc/s1/" || got.query != "path=websockify" {
		t.Fatalf("upstream %s ? %s", got.path, got.query)
	}
	if !strings.HasPrefix(got.header.Get("Authorization"), "Bearer access-") {
		t.Fatalf("upstream Authorization %q", got.header.Get("Authorization"))
	}
	if got.header.Get("X-Astonish-Team") != "research" {
		t.Fatalf("upstream team %q", got.header.Get("X-Astonish-Team"))
	}
	if got.header.Get("Cookie") != "" || got.header.Get("Referer") != "" {
		t.Fatalf("iframe headers forwarded: %v", got.header)
	}
	if o := got.header.Get("Origin"); !strings.HasPrefix(o, "http://127.0.0.1:") || o == "tauri://localhost" {
		t.Fatalf("upstream Origin %q", o)
	}
	for k, vs := range got.header {
		for _, v := range vs {
			if strings.Contains(v, testToken) || strings.Contains(v, ticket) {
				t.Fatalf("engine token or ticket forwarded in %s", k)
			}
		}
	}

	// Assets below the viewer prefix.
	resp = e.do(t, http.MethodGet, p+"app/ui.js", nil, nil)
	if body := readAll(t, resp); resp.StatusCode != http.StatusOK || !strings.Contains(body, "ui.js") {
		t.Fatalf("asset: %d %s", resp.StatusCode, body)
	}
	// Paths that would leave the session's prefix are refused locally.
	n := rec.count()
	for _, bad := range []string{"..", "../s2/", "%2e%2e/s2/", "a%2fb", "a//b"} {
		resp = e.do(t, http.MethodGet, p+bad, nil, nil)
		if body := readAll(t, resp); resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%q: %d %s", bad, resp.StatusCode, body)
		}
	}
	if rec.count() != n {
		t.Fatalf("%d refused viewer requests reached the platform", rec.count()-n)
	}
	// An upstream redirect is not followed.
	resp = e.do(t, http.MethodGet, p+"redirect", nil, nil)
	if body := readAll(t, resp); resp.StatusCode != http.StatusBadGateway || !strings.Contains(body, "upstream_redirect") || resp.Header.Get("Location") != "" {
		t.Fatalf("redirect: %d %s", resp.StatusCode, body)
	}

	out := buf.String()
	if strings.Contains(out, ticket) || strings.Contains(out, ticket[:12]) {
		t.Fatalf("log contains the ticket:\n%s", out)
	}
	if !strings.Contains(out, ticket[:vncLogPrefix]) {
		t.Fatalf("log lacks the ticket prefix:\n%s", out)
	}
	for _, s := range []string{"access-", "refresh-", testToken} {
		if strings.Contains(out, s) {
			t.Fatalf("log contains %q", s)
		}
	}
}

func TestVNCTicketWebSocket(t *testing.T) {
	e, _, rec := connectedVNC(t, botsScope)
	p := ticketPath(t, e, "s1")
	wsURL := "ws" + strings.TrimPrefix(e.base, "http") + p + "websockify"
	hdr := http.Header{}
	hdr.Set("Origin", e.base) // the engine's own origin (the viewer page)
	hdr.Set("Cookie", "c=1")
	d := websocket.Dialer{HandshakeTimeout: 5 * time.Second}
	c, resp, err := d.Dial(wsURL, hdr)
	if err != nil {
		st := 0
		if resp != nil {
			st = resp.StatusCode
		}
		t.Fatalf("dial: %v (%d)", err, st)
	}
	defer c.Close()
	if resp.Header.Get("Set-Cookie") != "" {
		t.Fatalf("Set-Cookie relayed on the upgrade")
	}
	if err := c.WriteMessage(websocket.BinaryMessage, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, msg, err := c.ReadMessage()
	if err != nil || string(msg) != "echo:hello" {
		t.Fatalf("echo: %q %v", msg, err)
	}
	got := rec.last(t)
	if got.path != "/api/browser/vnc/s1/websockify" || got.header.Get("Cookie") != "" || !strings.HasPrefix(got.header.Get("Authorization"), "Bearer access-") {
		t.Fatalf("upstream upgrade: %s %v", got.path, got.header)
	}

	// A foreign Origin is refused before the ticket is looked at.
	hdr.Set("Origin", "https://evil.example")
	if _, resp, err := d.Dial(wsURL, hdr); err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("foreign origin: %v %v", err, resp)
	}
}

func TestVNCTicketRules(t *testing.T) {
	e, fp, rec := connectedVNC(t, botsScope)

	// The issue route needs the engine token; the ticket route does not.
	resp := e.do(t, http.MethodPost, pathVNCTickets, strings.NewReader(`{"sessionId":"s1"}`), map[string]string{"Content-Type": "application/json"})
	if _ = readAll(t, resp); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("issue without token: %d", resp.StatusCode)
	}
	p := ticketPath(t, e, "s1")
	resp = e.do(t, http.MethodGet, p, nil, nil)
	if _ = readAll(t, resp); resp.StatusCode != http.StatusOK {
		t.Fatalf("ticket without token: %d", resp.StatusCode)
	}
	// Still a loopback Host only.
	resp = e.do(t, http.MethodGet, p, nil, map[string]string{"Host": "evil.example"})
	if _ = readAll(t, resp); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("foreign host: %d", resp.StatusCode)
	}
	// A foreign Origin is refused.
	resp = e.do(t, http.MethodGet, p, nil, map[string]string{"Origin": "https://evil.example"})
	if _ = readAll(t, resp); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("foreign origin: %d", resp.StatusCode)
	}
	// Only GET (and HEAD).
	resp = e.do(t, http.MethodPost, p, strings.NewReader("x"), nil)
	if _ = readAll(t, resp); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST: %d", resp.StatusCode)
	}

	// Unknown tickets.
	n := rec.count()
	for _, bad := range []string{pathVNC + strings.Repeat("0", vncTicketLen) + "/", pathVNC + "short/", pathVNC} {
		resp = e.do(t, http.MethodGet, bad, nil, nil)
		if body := readAll(t, resp); resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%q: %d %s", bad, resp.StatusCode, body)
		}
	}
	// A path that is not exactly the prefix still needs the token.
	resp = e.do(t, http.MethodGet, "/local/v1/vncx/"+strings.Repeat("0", vncTicketLen)+"/", nil, nil)
	if _ = readAll(t, resp); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("vncx without token: %d", resp.StatusCode)
	}
	if rec.count() != n {
		t.Fatal("an unknown ticket reached the platform")
	}

	// Bad session ids.
	for _, bad := range []string{"", "a/b", "../x", "a b", strings.Repeat("a", 129)} {
		if st, out := issueTicket(t, e, bad); st != http.StatusBadRequest {
			t.Fatalf("session %q: %d %s", bad, st, out)
		}
	}
	if st, out := issueTicket(t, e, "s1", "X-Astonish-Team", "bad team"); st != http.StatusBadRequest {
		t.Fatalf("bad team: %d %s", st, out)
	}

	// Expiry: idle and maximum age.
	oldIdle, oldMax := vncTicketIdle, vncTicketMax
	t.Cleanup(func() { vncTicketIdle, vncTicketMax = oldIdle, oldMax })
	vncTicketIdle = 50 * time.Millisecond
	p2 := ticketPath(t, e, "s1")
	time.Sleep(120 * time.Millisecond)
	resp = e.do(t, http.MethodGet, p2, nil, nil)
	if _ = readAll(t, resp); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("idle-expired ticket: %d", resp.StatusCode)
	}
	vncTicketIdle, vncTicketMax = oldIdle, 50*time.Millisecond
	p3 := ticketPath(t, e, "s1")
	time.Sleep(120 * time.Millisecond)
	resp = e.do(t, http.MethodGet, p3, nil, nil)
	if _ = readAll(t, resp); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("max-age-expired ticket: %d", resp.StatusCode)
	}
	vncTicketMax = oldMax

	// Disconnect drops every ticket; issuing then answers 409.
	p4 := ticketPath(t, e, "s1")
	if st, out := e.call(t, http.MethodPost, pathPlatformDisconnect, ""); st != http.StatusOK {
		t.Fatalf("disconnect: %d %s", st, out)
	}
	resp = e.do(t, http.MethodGet, p4, nil, nil)
	if _ = readAll(t, resp); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("ticket after disconnect: %d", resp.StatusCode)
	}
	if st, out := issueTicket(t, e, "s1"); st != http.StatusConflict || !strings.Contains(out, "not_connected") {
		t.Fatalf("issue while disconnected: %d %s", st, out)
	}

	// A new sign-in drops the tickets of the previous one.
	connectOK(t, e, fp)
	p5 := ticketPath(t, e, "s1")
	connectOK(t, e, fp)
	resp = e.do(t, http.MethodGet, p5, nil, nil)
	if _ = readAll(t, resp); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("ticket after a new sign-in: %d", resp.StatusCode)
	}

	// A sign-in known to lack bots: 403 missing_scope, no ticket.
	fp.set(func(f *fakePlatform) { f.scope = "openid offline_access chat chat:tools apps" })
	connectOK(t, e, fp)
	if st, out := issueTicket(t, e, "s1"); st != http.StatusForbidden || !strings.Contains(out, `"code":"missing_scope"`) || !strings.Contains(out, `"scope":"bots"`) {
		t.Fatalf("issue without bots: %d %s", st, out)
	}
}

func TestVNCTicketStoreCap(t *testing.T) {
	v := newVNCTickets()
	first, err := v.issue(ticketVNC, "s0", "https://p.example", "")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Millisecond)
	second, err := v.issue(ticketVNC, "s0", "https://p.example", "")
	if err != nil {
		t.Fatal(err)
	}
	firstCtx := v.tickets[first].ctx
	secondCtx := v.tickets[second].ctx
	time.Sleep(time.Millisecond)
	// The oldest ticket was used most recently: the second is the least
	// recently used one and goes first.
	if _, ok := v.lookup(ticketVNC, first); !ok {
		t.Fatal("first ticket unknown")
	}
	time.Sleep(time.Millisecond)
	for i := 0; i < vncTicketCap-2; i++ {
		if _, err := v.issue(ticketVNC, "s1", "https://p.example", ""); err != nil {
			t.Fatal(err)
		}
	}
	if v.count() != vncTicketCap {
		t.Fatalf("count %d", v.count())
	}
	if _, err := v.issue(ticketVNC, "s1", "https://p.example", ""); err != nil {
		t.Fatal(err)
	}
	if v.count() != vncTicketCap {
		t.Fatalf("count %d", v.count())
	}
	if _, ok := v.lookup(ticketVNC, second); ok {
		t.Fatal("the least recently used ticket was not evicted")
	}
	if secondCtx.Err() == nil {
		t.Fatal("the evicted ticket's connections were not closed")
	}
	if _, ok := v.lookup(ticketVNC, first); !ok || firstCtx.Err() != nil {
		t.Fatal("a recently used ticket was evicted")
	}
	// A ticket in use (an open tunnel) is evicted only after idle ones.
	_, release, ok := v.acquire(ticketVNC, first)
	if !ok {
		t.Fatal("acquire")
	}
	for i := 0; i < vncTicketCap; i++ {
		if _, err := v.issue(ticketVNC, "s2", "https://p.example", ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := v.lookup(ticketVNC, first); !ok {
		t.Fatal("a ticket in use was evicted before idle ones")
	}
	release()
	v.clear()
	if v.count() != 0 || firstCtx.Err() == nil {
		t.Fatal("clear kept a ticket or its connections")
	}
	if redactTicketPath(pathVNC+first+"/x") != pathVNC+first[:vncLogPrefix]+"…/x" {
		t.Fatalf("redact %q", redactTicketPath(pathVNC+first+"/x"))
	}
	if got := redactTicketPath(pathCodeTerminal + first); got != pathCodeTerminal+first[:vncLogPrefix]+"…" {
		t.Fatalf("redact terminal %q", got)
	}
	if got := redactTicketPath("/local/v1/health"); got != "/local/v1/health" {
		t.Fatalf("redact other %q", got)
	}
}

// dialVNC opens the viewer WebSocket of ticket path p and checks one echo.
func dialVNC(t *testing.T, e *platformEngine, p string) *websocket.Conn {
	t.Helper()
	hdr := http.Header{}
	hdr.Set("Origin", e.base)
	d := websocket.Dialer{HandshakeTimeout: 5 * time.Second}
	c, _, err := d.Dial("ws"+strings.TrimPrefix(e.base, "http")+p+"websockify", hdr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if err := c.WriteMessage(websocket.BinaryMessage, []byte("hi")); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, msg, err := c.ReadMessage(); err != nil || string(msg) != "echo:hi" {
		t.Fatalf("echo: %q %v", msg, err)
	}
	return c
}

// tunnelClosed asserts that the open viewer WebSocket c ends within 2s.
func tunnelClosed(t *testing.T, c *websocket.Conn, what string) {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	start := time.Now()
	_, _, err := c.ReadMessage()
	if err == nil {
		t.Fatalf("%s: the tunnel is still open", what)
	}
	var ne interface{ Timeout() bool }
	if errors.As(err, &ne) && ne.Timeout() {
		t.Fatalf("%s: the tunnel stayed open for %v", what, time.Since(start))
	}
}

// TestVNCTunnelClosedOnDisconnect: an open viewer tunnel ends when the
// sign-in changes (disconnect or a new sign-in) and at the ticket's maximum
// lifetime, not only its ticket.
func TestVNCTunnelClosedOnDisconnect(t *testing.T) {
	e, fp, _ := connectedVNC(t, botsScope)

	c := dialVNC(t, e, ticketPath(t, e, "s1"))
	if st, out := e.call(t, http.MethodPost, pathPlatformDisconnect, ""); st != http.StatusOK {
		t.Fatalf("disconnect: %d %s", st, out)
	}
	tunnelClosed(t, c, "disconnect")

	// A new sign-in closes the tunnels of the previous one.
	connectOK(t, e, fp)
	c = dialVNC(t, e, ticketPath(t, e, "s1"))
	connectOK(t, e, fp)
	tunnelClosed(t, c, "new sign-in")

	// The maximum lifetime applies to an open tunnel too.
	oldMax := vncTicketMax
	t.Cleanup(func() { vncTicketMax = oldMax })
	vncTicketMax = 700 * time.Millisecond
	c = dialVNC(t, e, ticketPath(t, e, "s1"))
	tunnelClosed(t, c, "max lifetime")
}

// An open tunnel keeps its ticket from going idle.
func TestVNCTunnelKeepsTicketActive(t *testing.T) {
	e, _, _ := connectedVNC(t, botsScope)
	oldIdle := vncTicketIdle
	t.Cleanup(func() { vncTicketIdle = oldIdle })
	vncTicketIdle = 100 * time.Millisecond
	p := ticketPath(t, e, "s1")
	c := dialVNC(t, e, p)
	time.Sleep(300 * time.Millisecond)
	// Another request with the same ticket (a page asset) still works.
	resp := e.do(t, http.MethodGet, p, nil, nil)
	if _ = readAll(t, resp); resp.StatusCode != http.StatusOK {
		t.Fatalf("ticket with an open tunnel expired: %d", resp.StatusCode)
	}
	if err := c.WriteMessage(websocket.BinaryMessage, []byte("again")); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, msg, err := c.ReadMessage(); err != nil || string(msg) != "echo:again" {
		t.Fatalf("echo after idle: %q %v", msg, err)
	}
}

const codeScope = "openid offline_access chat chat:tools code"

// TestVNCTicketScope: a viewer ticket names the scope it is for. "bots" is
// the default, "code" opens a Code Cloud session's computer, anything else
// is refused; a sign-in known to lack the scope is answered locally.
func TestVNCTicketScope(t *testing.T) {
	e, fp, rec := connectedVNC(t, codeScope)
	// code is held: a code-scoped ticket opens the viewer.
	st, out := issueScopedTicket(t, e, "s1", "code")
	if st != http.StatusOK {
		t.Fatalf("code ticket: %d %s", st, out)
	}
	var got struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil || !strings.HasPrefix(got.Path, pathVNC) {
		t.Fatalf("code ticket path: %s", out)
	}
	resp := e.do(t, http.MethodGet, got.Path, nil, nil)
	if body := readAll(t, resp); resp.StatusCode != http.StatusOK || !strings.Contains(body, "fake vnc /api/browser/vnc/s1/") {
		t.Fatalf("code viewer: %d %s", resp.StatusCode, body)
	}
	if rec.last(t).path != "/api/browser/vnc/s1/" {
		t.Fatalf("upstream %s", rec.last(t).path)
	}
	// The default scope is bots, which this sign-in lacks.
	if st, out := issueTicket(t, e, "s1"); st != http.StatusForbidden || !strings.Contains(out, `"scope":"bots"`) || !strings.Contains(out, "Sign in again to use Bots") {
		t.Fatalf("default (bots) ticket without bots: %d %s", st, out)
	}
	if st, out := issueScopedTicket(t, e, "s1", "bots"); st != http.StatusForbidden || !strings.Contains(out, `"code":"missing_scope"`) {
		t.Fatalf("bots ticket without bots: %d %s", st, out)
	}
	for _, bad := range []string{"apps", "chat", "CODE", "code "} {
		if st, out := issueScopedTicket(t, e, "s1", bad); st != http.StatusBadRequest {
			t.Fatalf("scope %q: %d %s", bad, st, out)
		}
	}
	// A sign-in with bots but not code: code is refused locally, bots works.
	fp.set(func(f *fakePlatform) { f.scope = botsScope })
	connectOK(t, e, fp)
	if st, out := issueScopedTicket(t, e, "s1", "code"); st != http.StatusForbidden || !strings.Contains(out, `"code":"missing_scope"`) || !strings.Contains(out, `"scope":"code"`) || !strings.Contains(out, "Sign in again to use Code Cloud") {
		t.Fatalf("code ticket without code: %d %s", st, out)
	}
	if st, out := issueTicket(t, e, "s1"); st != http.StatusOK {
		t.Fatalf("default ticket with bots: %d %s", st, out)
	}
}
