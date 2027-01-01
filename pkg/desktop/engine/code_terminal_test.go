package engine

import (
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// terminalUpstream records the upgrade requests reaching the fake
// platform's /api/code/sessions/{id}/terminal route.
type terminalUpstream struct {
	mu   sync.Mutex
	reqs []recordedRequest
}

func (u *terminalUpstream) count() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.reqs)
}

func (u *terminalUpstream) last(t *testing.T) recordedRequest {
	t.Helper()
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.reqs) == 0 {
		t.Fatal("no request reached the platform's terminal route")
	}
	return u.reqs[len(u.reqs)-1]
}

// connectedCodeTerminal connects with scope, serves a gorilla echo (it
// prefixes "echo:") at /api/code/sessions/s1/terminal for a valid bearer,
// and a VNC page at /api/browser/vnc/ (connectedVNC).
func connectedCodeTerminal(t *testing.T, scope string) (*platformEngine, *fakePlatform, *terminalUpstream) {
	t.Helper()
	e, fp, _ := connectedVNC(t, scope)
	rec := &terminalUpstream{}
	// Like the platform: Origin-less clients are accepted, others refused.
	up := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return r.Header.Get("Origin") == "" }}
	fp.set(func(f *fakePlatform) {
		f.studio = func(w http.ResponseWriter, r *http.Request) {
			rec.mu.Lock()
			rec.reqs = append(rec.reqs, recordedRequest{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, header: r.Header.Clone()})
			rec.mu.Unlock()
			f.mu.Lock()
			ok := f.access[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
			f.mu.Unlock()
			w.Header().Set("Set-Cookie", "leak=1")
			if !ok {
				w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
				writeError(w, http.StatusUnauthorized, "unauthorized")
				return
			}
			switch r.URL.Path {
			case "/api/code/sessions/s1/terminal":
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
			case "/api/code/sessions/s1/redirect/terminal", "/api/code/sessions/redir/terminal":
				http.Redirect(w, r, "https://elsewhere.example/", http.StatusFound)
			default:
				http.NotFound(w, r)
			}
		}
	})
	return e, fp, rec
}

func issueTerminalTicket(t *testing.T, e *platformEngine, session string, extra ...string) (int, string) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"sessionId": session})
	resp := e.do(t, http.MethodPost, pathCodeTerminalTickets, strings.NewReader(string(body)), auth(append([]string{"Content-Type", "application/json"}, extra...)...))
	return resp.StatusCode, readAll(t, resp)
}

func terminalTicketPath(t *testing.T, e *platformEngine, session string, extra ...string) string {
	t.Helper()
	st, out := issueTerminalTicket(t, e, session, extra...)
	if st != http.StatusOK {
		t.Fatalf("issue terminal ticket: %d %s", st, out)
	}
	var got struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got.Path, pathCodeTerminal) || len(got.Path) != len(pathCodeTerminal)+vncTicketLen {
		t.Fatalf("terminal ticket path %q", got.Path)
	}
	return got.Path
}

// dialTerminal opens the terminal tunnel p with origin and checks one echo.
func dialTerminal(t *testing.T, e *platformEngine, p, origin string) *websocket.Conn {
	t.Helper()
	hdr := http.Header{}
	if origin != "" {
		hdr.Set("Origin", origin)
	}
	hdr.Set("Cookie", "c=1")
	d := websocket.Dialer{HandshakeTimeout: 5 * time.Second}
	c, resp, err := d.Dial("ws"+strings.TrimPrefix(e.base, "http")+p, hdr)
	if err != nil {
		st := 0
		if resp != nil {
			st = resp.StatusCode
		}
		t.Fatalf("dial terminal: %v (%d)", err, st)
	}
	t.Cleanup(func() { _ = c.Close() })
	if resp.Header.Get("Set-Cookie") != "" {
		t.Fatal("Set-Cookie relayed on the terminal upgrade")
	}
	if err := c.WriteMessage(websocket.BinaryMessage, []byte("ls\n")); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, msg, err := c.ReadMessage(); err != nil || string(msg) != "echo:ls\n" {
		t.Fatalf("terminal echo: %q %v", msg, err)
	}
	return c
}

func TestCodeTerminalTicketAndTunnel(t *testing.T) {
	var buf syncLog
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	e, _, rec := connectedCodeTerminal(t, codeScope)
	p := terminalTicketPath(t, e, "s1", "X-Astonish-Team", "research")
	ticket := strings.TrimPrefix(p, pathCodeTerminal)

	// The webview sends an app Origin and (here) a cookie; neither crosses.
	dialTerminal(t, e, p, "tauri://localhost")
	got := rec.last(t)
	if got.path != "/api/code/sessions/s1/terminal" || got.query != "" {
		t.Fatalf("upstream %s ? %s", got.path, got.query)
	}
	if !strings.HasPrefix(got.header.Get("Authorization"), "Bearer access-") {
		t.Fatalf("upstream Authorization %q", got.header.Get("Authorization"))
	}
	if got.header.Get("X-Astonish-Team") != "research" {
		t.Fatalf("upstream team %q", got.header.Get("X-Astonish-Team"))
	}
	if got.header.Get("Origin") != "" || got.header.Get("Cookie") != "" || got.header.Get("Referer") != "" {
		t.Fatalf("webview headers forwarded: %v", got.header)
	}
	for k, vs := range got.header {
		for _, v := range vs {
			if strings.Contains(v, testToken) || strings.Contains(v, ticket) {
				t.Fatalf("engine token or ticket forwarded in %s", k)
			}
		}
	}
	// An Origin-less client (no webview) works too (with a new ticket: a
	// terminal ticket is single-use).
	dialTerminal(t, e, terminalTicketPath(t, e, "s1"), "")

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

func TestCodeTerminalRules(t *testing.T) {
	e, fp, rec := connectedCodeTerminal(t, "openid offline_access chat chat:tools bots code")
	wsBase := "ws" + strings.TrimPrefix(e.base, "http")
	d := websocket.Dialer{HandshakeTimeout: 5 * time.Second}
	dialStatus := func(path, origin string) int {
		t.Helper()
		hdr := http.Header{}
		if origin != "" {
			hdr.Set("Origin", origin)
		}
		c, resp, err := d.Dial(wsBase+path, hdr)
		if err == nil {
			_ = c.Close()
			return http.StatusSwitchingProtocols
		}
		if resp == nil {
			t.Fatalf("dial %s: %v", path, err)
		}
		return resp.StatusCode
	}

	// The issue route needs the engine token.
	resp := e.do(t, http.MethodPost, pathCodeTerminalTickets, strings.NewReader(`{"sessionId":"s1"}`), map[string]string{"Content-Type": "application/json"})
	if _ = readAll(t, resp); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("issue without token: %d", resp.StatusCode)
	}
	p := terminalTicketPath(t, e, "s1")
	ticket := strings.TrimPrefix(p, pathCodeTerminal)

	n := rec.count()
	// Unknown tickets and extra path after the ticket.
	zeros := strings.Repeat("0", vncTicketLen)
	for _, bad := range []string{pathCodeTerminal + zeros, pathCodeTerminal + "short", pathCodeTerminal, p + "/", p + "/x"} {
		if st := dialStatus(bad, ""); st != http.StatusNotFound {
			t.Fatalf("%q: %d", bad, st)
		}
	}
	// Wrong kind, both directions: a terminal ticket is no viewer ticket
	// and a viewer ticket is no terminal ticket.
	resp = e.do(t, http.MethodGet, pathVNC+ticket+"/", nil, nil)
	if _ = readAll(t, resp); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("terminal ticket on the viewer: %d", resp.StatusCode)
	}
	vpath := ticketPath(t, e, "s1")
	vticket := strings.TrimSuffix(strings.TrimPrefix(vpath, pathVNC), "/")
	if st := dialStatus(pathCodeTerminal+vticket, ""); st != http.StatusNotFound {
		t.Fatalf("viewer ticket on the terminal: %d", st)
	}
	// Not a WebSocket upgrade.
	for _, m := range []string{http.MethodGet, http.MethodPost, http.MethodHead} {
		resp = e.do(t, m, p, nil, nil)
		if _ = readAll(t, resp); resp.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("%s without upgrade: %d", m, resp.StatusCode)
		}
	}
	// A foreign Origin is refused; so is a foreign Host.
	if st := dialStatus(p, "https://evil.example"); st != http.StatusForbidden {
		t.Fatalf("foreign origin: %d", st)
	}
	if st := dialStatus(p, e.base); st != http.StatusForbidden {
		t.Fatalf("engine origin on the terminal: %d", st)
	}
	resp = e.do(t, http.MethodGet, p, nil, map[string]string{"Host": "evil.example"})
	if _ = readAll(t, resp); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("foreign host: %d", resp.StatusCode)
	}
	// A path that is not exactly the prefix still needs the token.
	resp = e.do(t, http.MethodGet, "/local/v1/code-terminalx/"+zeros, nil, nil)
	if _ = readAll(t, resp); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("code-terminalx without token: %d", resp.StatusCode)
	}
	if rec.count() != n {
		t.Fatalf("%d refused terminal requests reached the platform", rec.count()-n)
	}
	// An upstream redirect is not followed.
	rp := terminalTicketPath(t, e, "redir")
	if st := dialStatus(rp, ""); st != http.StatusBadGateway {
		t.Fatalf("redirect: %d", st)
	}

	// Bad session ids and team.
	for _, bad := range []string{"", "a/b", "../x", "a b", strings.Repeat("a", 129)} {
		if st, out := issueTerminalTicket(t, e, bad); st != http.StatusBadRequest {
			t.Fatalf("session %q: %d %s", bad, st, out)
		}
	}
	if st, out := issueTerminalTicket(t, e, "s1", "X-Astonish-Team", "bad team"); st != http.StatusBadRequest {
		t.Fatalf("bad team: %d %s", st, out)
	}

	// A sign-in change closes an open tunnel within 2s and drops the ticket.
	c := dialTerminal(t, e, p, "tauri://localhost")
	connectOK(t, e, fp)
	tunnelClosed(t, c, "new sign-in")
	if st := dialStatus(p, ""); st != http.StatusNotFound {
		t.Fatalf("ticket after a new sign-in: %d", st)
	}
	c = dialTerminal(t, e, terminalTicketPath(t, e, "s1"), "")
	if st, out := e.call(t, http.MethodPost, pathPlatformDisconnect, ""); st != http.StatusOK {
		t.Fatalf("disconnect: %d %s", st, out)
	}
	tunnelClosed(t, c, "disconnect")
	// Disconnected: 409.
	if st, out := issueTerminalTicket(t, e, "s1"); st != http.StatusConflict || !strings.Contains(out, "not_connected") {
		t.Fatalf("issue while disconnected: %d %s", st, out)
	}

	// A sign-in known to lack code: 403 missing_scope, no ticket.
	fp.set(func(f *fakePlatform) { f.scope = botsScope })
	connectOK(t, e, fp)
	if st, out := issueTerminalTicket(t, e, "s1"); st != http.StatusForbidden || !strings.Contains(out, `"code":"missing_scope"`) || !strings.Contains(out, `"scope":"code"`) || !strings.Contains(out, "Sign in again to use Code Cloud") {
		t.Fatalf("issue without code: %d %s", st, out)
	}
}

// The maximum lifetime applies to an open terminal tunnel too.
func TestCodeTerminalMaxLifetime(t *testing.T) {
	e, _, _ := connectedCodeTerminal(t, codeScope)
	oldMax := vncTicketMax
	t.Cleanup(func() { vncTicketMax = oldMax })
	vncTicketMax = 700 * time.Millisecond
	c := dialTerminal(t, e, terminalTicketPath(t, e, "s1"), "")
	tunnelClosed(t, c, "max lifetime")
}

// Extra cleanups registered on the server run on every sign-in change.
func TestSignInChangedRunsCleanups(t *testing.T) {
	s := &server{vnc: newVNCTickets()}
	tk, err := s.vnc.issue(ticketTerminal, "s1", "https://p.example", "")
	if err != nil {
		t.Fatal(err)
	}
	ran := 0
	s.signInCleanups = append(s.signInCleanups, func() { ran++ })
	s.signInChanged()
	if ran != 1 || s.vnc.count() != 0 {
		t.Fatalf("cleanups ran %d times, %d tickets left", ran, s.vnc.count())
	}
	if _, ok := s.vnc.lookup(ticketTerminal, tk); ok {
		t.Fatal("ticket survived the sign-in change")
	}
}

// terminalDialStatus dials the terminal tunnel path and returns the HTTP
// status (101 when it connected; the connection is closed then).
func terminalDialStatus(t *testing.T, e *platformEngine, path string) int {
	t.Helper()
	d := websocket.Dialer{HandshakeTimeout: 5 * time.Second}
	c, resp, err := d.Dial("ws"+strings.TrimPrefix(e.base, "http")+path, nil)
	if err == nil {
		_ = c.Close()
		return http.StatusSwitchingProtocols
	}
	if resp == nil {
		t.Fatalf("dial %s: %v", path, err)
	}
	return resp.StatusCode
}

// A terminal ticket opens one tunnel: a second connection with it gets 404
// and never reaches the platform, while the first tunnel keeps working.
// When that tunnel ends the ticket stays refused.
func TestCodeTerminalTicketSingleUse(t *testing.T) {
	e, _, rec := connectedCodeTerminal(t, codeScope)
	p := terminalTicketPath(t, e, "s1")
	// A request that cannot open a tunnel does not consume the ticket.
	resp := e.do(t, http.MethodGet, p, nil, nil)
	if _ = readAll(t, resp); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET without upgrade: %d", resp.StatusCode)
	}
	c := dialTerminal(t, e, p, "tauri://localhost")
	n := rec.count()
	for i := 0; i < 2; i++ {
		if st := terminalDialStatus(t, e, p); st != http.StatusNotFound {
			t.Fatalf("reused terminal ticket: %d", st)
		}
	}
	if rec.count() != n {
		t.Fatal("a reused terminal ticket reached the platform")
	}
	if err := c.WriteMessage(websocket.BinaryMessage, []byte("pwd\n")); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, msg, err := c.ReadMessage(); err != nil || string(msg) != "echo:pwd\n" {
		t.Fatalf("first tunnel after a reuse: %q %v", msg, err)
	}
	_ = c.Close()
	if st := terminalDialStatus(t, e, p); st != http.StatusNotFound {
		t.Fatalf("ticket after its tunnel ended: %d", st)
	}
	// A plain request with a used ticket is 404 too (not 405).
	resp = e.do(t, http.MethodGet, p, nil, nil)
	if _ = readAll(t, resp); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET with a used ticket: %d", resp.StatusCode)
	}
}

// An unused terminal ticket expires after terminalTicketUnused.
func TestCodeTerminalTicketUnusedExpires(t *testing.T) {
	e, _, rec := connectedCodeTerminal(t, codeScope)
	old := terminalTicketUnused
	t.Cleanup(func() { terminalTicketUnused = old })
	terminalTicketUnused = 150 * time.Millisecond
	p := terminalTicketPath(t, e, "s1")
	time.Sleep(400 * time.Millisecond)
	n := rec.count()
	if st := terminalDialStatus(t, e, p); st != http.StatusNotFound {
		t.Fatalf("unused terminal ticket past its TTL: %d", st)
	}
	if rec.count() != n {
		t.Fatal("an expired terminal ticket reached the platform")
	}
	// A fresh ticket used within the TTL keeps its tunnel past the TTL.
	c := dialTerminal(t, e, terminalTicketPath(t, e, "s1"), "")
	time.Sleep(400 * time.Millisecond)
	if err := c.WriteMessage(websocket.BinaryMessage, []byte("late\n")); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, msg, err := c.ReadMessage(); err != nil || string(msg) != "echo:late\n" {
		t.Fatalf("tunnel past the unused TTL: %q %v", msg, err)
	}
}

// Terminal tickets have their own cap: issuing past it evicts the oldest
// terminal ticket, never a viewer ticket; a consumed ticket with an open
// tunnel goes only after every unused one, and evicting it closes the
// tunnel.
func TestTicketCapsPerKind(t *testing.T) {
	v := newVNCTickets()
	var viewers []string
	for i := 0; i < vncTicketCap; i++ {
		tk, err := v.issue(ticketVNC, "s0", "https://p.example", "")
		if err != nil {
			t.Fatal(err)
		}
		viewers = append(viewers, tk)
	}
	var terms []string
	for i := 0; i < terminalTicketCap; i++ {
		tk, err := v.issue(ticketTerminal, "s1", "https://p.example", "")
		if err != nil {
			t.Fatal(err)
		}
		terms = append(terms, tk)
		time.Sleep(time.Millisecond)
	}
	if v.count() != vncTicketCap+terminalTicketCap {
		t.Fatalf("count %d", v.count())
	}
	// The oldest terminal ticket holds an open tunnel (consumed, in use).
	open, release, ok := v.acquire(ticketTerminal, terms[0])
	if !ok {
		t.Fatal("acquire terminal")
	}
	if _, _, ok := v.acquire(ticketTerminal, terms[0]); ok {
		t.Fatal("a terminal ticket was acquired twice")
	}
	if _, err := v.issue(ticketTerminal, "s1", "https://p.example", ""); err != nil {
		t.Fatal(err)
	}
	if v.count() != vncTicketCap+terminalTicketCap {
		t.Fatalf("count after terminal churn %d", v.count())
	}
	// The oldest unused terminal ticket went; the open tunnel stayed.
	if _, ok := v.tickets[terms[1]]; ok {
		t.Fatal("the oldest unused terminal ticket was not evicted")
	}
	if _, ok := v.tickets[terms[0]]; !ok || open.ctx.Err() != nil {
		t.Fatal("an open terminal tunnel was evicted before unused tickets")
	}
	// Churn far past the terminal cap: no viewer ticket is evicted, and the
	// open tunnel outlives every unused ticket.
	for i := 0; i < 3*terminalTicketCap; i++ {
		if _, err := v.issue(ticketTerminal, "s1", "https://p.example", ""); err != nil {
			t.Fatal(err)
		}
	}
	for _, vt := range viewers {
		if _, ok := v.lookup(ticketVNC, vt); !ok {
			t.Fatal("terminal churn evicted a viewer ticket")
		}
	}
	if v.count() != vncTicketCap+terminalTicketCap {
		t.Fatalf("count after churn %d", v.count())
	}
	if _, ok := v.tickets[terms[0]]; !ok || open.ctx.Err() != nil {
		t.Fatal("terminal churn closed an open tunnel while unused tickets remained")
	}
	// Every terminal ticket holds a tunnel: the next issue evicts the least
	// recently used tunnel (the oldest) and cancels its context.
	var releases []func()
	for k, tk := range v.tickets {
		if tk.kind == ticketTerminal && !tk.consumed {
			time.Sleep(time.Millisecond)
			_, rel, ok := v.acquire(ticketTerminal, k)
			if !ok {
				t.Fatal("acquire")
			}
			releases = append(releases, rel)
		}
	}
	if _, err := v.issue(ticketTerminal, "s1", "https://p.example", ""); err != nil {
		t.Fatal(err)
	}
	if _, ok := v.tickets[terms[0]]; ok || open.ctx.Err() == nil {
		t.Fatal("the least recently used open tunnel was not evicted and closed")
	}
	release() // after eviction: must not drop another entry
	if v.count() != vncTicketCap+terminalTicketCap {
		t.Fatalf("count after late release %d", v.count())
	}
	for _, rel := range releases {
		rel()
	}
	// Viewer tickets are not single-use.
	for i := 0; i < 3; i++ {
		if _, ok := v.lookup(ticketVNC, viewers[0]); !ok {
			t.Fatalf("viewer ticket use %d refused", i+1)
		}
	}
	// Viewer churn never evicts a terminal ticket either.
	before := map[string]bool{}
	for k, tk := range v.tickets {
		if tk.kind == ticketTerminal {
			before[k] = true
		}
	}
	for i := 0; i < vncTicketCap; i++ {
		if _, err := v.issue(ticketVNC, "s0", "https://p.example", ""); err != nil {
			t.Fatal(err)
		}
	}
	for k := range before {
		if _, ok := v.tickets[k]; !ok {
			t.Fatal("viewer churn evicted a terminal ticket")
		}
	}
}

// A consumed terminal ticket is never acquired again, outlives the unused
// TTL while its tunnel is open, and is dropped when the tunnel ends.
func TestTerminalTicketDroppedAfterUse(t *testing.T) {
	old := terminalTicketUnused
	t.Cleanup(func() { terminalTicketUnused = old })
	terminalTicketUnused = 100 * time.Millisecond
	v := newVNCTickets()
	tk, err := v.issue(ticketTerminal, "s1", "https://p.example", "")
	if err != nil {
		t.Fatal(err)
	}
	b, release, ok := v.acquire(ticketTerminal, tk)
	if !ok {
		t.Fatal("acquire")
	}
	time.Sleep(250 * time.Millisecond)
	if _, _, ok := v.acquire(ticketTerminal, tk); ok || v.usable(ticketTerminal, tk) {
		t.Fatal("a consumed ticket was acquired again")
	}
	v.mu.Lock()
	v.sweepLocked(time.Now())
	n := len(v.tickets)
	v.mu.Unlock()
	if n != 1 || b.ctx.Err() != nil {
		t.Fatal("an open tunnel's ticket was dropped")
	}
	release()
	if v.count() != 0 || b.ctx.Err() == nil {
		t.Fatalf("consumed ticket kept after its tunnel ended: %d", v.count())
	}
}
