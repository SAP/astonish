package engine

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// previewUpstream is a fake Code Cloud preview host plus the platform's
// /api/code/sessions/s1/ports route.
type previewUpstream struct {
	mu        sync.Mutex
	gen       int // the valid cookie is "ck-<gen>"
	exchanges int
	reqs      []recordedRequest
	// ports, when set, replaces the ports answer's entries.
	ports []map[string]any
	// portsCalls counts reads of the ports route.
	portsCalls int
}

func (u *previewUpstream) last(t *testing.T) recordedRequest {
	t.Helper()
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.reqs) == 0 {
		t.Fatal("no request reached the preview host")
	}
	return u.reqs[len(u.reqs)-1]
}

func (u *previewUpstream) reqCount() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.reqs)
}

func (u *previewUpstream) counts() (exchanges, ports int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.exchanges, u.portsCalls
}

const testPreviewLabel = "p0123456789abcdef-5173-preview"

// connectedPreview connects with scope and serves the ports route and the
// preview host on the fake platform.
func connectedPreview(t *testing.T, scope string) (*platformEngine, *fakePlatform, *previewUpstream) {
	t.Helper()
	e, fp, _ := connectedVNC(t, scope)
	u := &previewUpstream{gen: 1}
	_, pport, _ := net.SplitHostPort(strings.TrimPrefix(fp.srv.URL, "http://"))
	previewHost := testPreviewLabel + ".localhost:" + pport
	up := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool {
		return r.Header.Get("Origin") == "http://"+r.Host
	}}
	fp.set(func(f *fakePlatform) {
		f.studio = func(w http.ResponseWriter, r *http.Request) {
			f.mu.Lock()
			ok := f.access[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
			f.mu.Unlock()
			if !ok {
				w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
				writeError(w, http.StatusUnauthorized, "unauthorized")
				return
			}
			if r.URL.Path != "/api/code/sessions/s1/ports" {
				http.NotFound(w, r)
				return
			}
			u.mu.Lock()
			u.portsCalls++
			ports := u.ports
			u.mu.Unlock()
			if ports == nil {
				ports = []map[string]any{{"port": 5173, "url": "http://localhost:5173", "previewUrl": "http://" + previewHost + "/__astonish_preview?t=tok"}}
			}
			writeJSON(w, http.StatusOK, map[string]any{"status": "running", "ports": ports})
		}
		f.preview = func(w http.ResponseWriter, r *http.Request) {
			u.mu.Lock()
			u.reqs = append(u.reqs, recordedRequest{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, header: r.Header.Clone()})
			valid := fmt.Sprintf("ck-%d", u.gen)
			if r.URL.Path == "/__astonish_preview" {
				u.exchanges++
			}
			u.mu.Unlock()
			if r.Host != previewHost {
				http.Error(w, "wrong host "+r.Host, http.StatusMisdirectedRequest)
				return
			}
			if r.URL.Path == "/__astonish_preview" {
				if r.URL.Query().Get("t") != "tok" {
					previewForbidden(w, "Preview link expired")
					return
				}
				http.SetCookie(w, &http.Cookie{Name: "astonish_preview", Value: valid, Path: "/"})
				http.SetCookie(w, &http.Cookie{Name: "astonish_preview_embed", Value: valid, Path: "/"})
				http.Redirect(w, r, "/", http.StatusFound)
				return
			}
			c, err := r.Cookie("astonish_preview")
			if err != nil || c.Value != valid {
				previewForbidden(w, "Preview access required")
				return
			}
			switch r.URL.Path {
			case "/":
				w.Header().Set("X-Frame-Options", "DENY")
				w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'self'")
				w.Header().Add("Set-Cookie", "astonish_preview=leak; Path=/")
				w.Header().Add("Set-Cookie", "app_session=1; Path=/; Domain="+testPreviewLabel+".localhost; HttpOnly")
				_, _ = io.WriteString(w, "<h1>fake preview</h1>")
			case "/asset.js":
				_, _ = io.WriteString(w, "console.log(1)")
			case "/go":
				http.Redirect(w, r, "http://"+previewHost+"/next?x=1", http.StatusFound)
			case "/away":
				http.Redirect(w, r, "https://elsewhere.example/", http.StatusFound)
			case "/hmr":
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
					if err := c.WriteMessage(mt, append([]byte("hmr:"), msg...)); err != nil {
						return
					}
				}
			default:
				http.NotFound(w, r)
			}
		}
	})
	return e, fp, u
}

func previewForbidden(w http.ResponseWriter, title string) {
	w.Header().Set("Content-Type", "text/html")
	w.WriteHeader(http.StatusForbidden)
	_, _ = io.WriteString(w, "<h2>"+title+"</h2>")
}

func openPreview(t *testing.T, e *platformEngine, session string, port int, extra ...string) (int, string) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"sessionId": session, "port": port})
	resp := e.do(t, http.MethodPost, pathCodePreviews, strings.NewReader(string(body)), auth(append([]string{"Content-Type", "application/json"}, extra...)...))
	return resp.StatusCode, readAll(t, resp)
}

// previewAnswer is the POST /local/v1/code-previews answer.
type previewAnswer struct {
	URL    string `json:"url"`
	Origin string `json:"origin"`
	Port   int    `json:"port"`
}

// previewEntryRe is what the web side accepts as the entry URL.
var previewEntryRe = regexp.MustCompile(`^http://127\.0\.0\.1:\d+/__astonish/enter\?k=[0-9a-f]{64}$`)

func openPreviewAnswer(t *testing.T, e *platformEngine, session string, port int, extra ...string) previewAnswer {
	t.Helper()
	st, out := openPreview(t, e, session, port, extra...)
	if st != http.StatusOK {
		t.Fatalf("open preview: %d %s", st, out)
	}
	var got previewAnswer
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	origin := fmt.Sprintf("http://127.0.0.1:%d", got.Port)
	if got.Port == 0 || got.Origin != origin || !previewEntryRe.MatchString(got.URL) || !strings.HasPrefix(got.URL, origin+"/") {
		t.Fatalf("preview answer %s", out)
	}
	return got
}

// previewURL opens the preview of port on s1 and returns its local root
// (http://127.0.0.1:<lp>/).
func previewURL(t *testing.T, e *platformEngine, port int, extra ...string) string {
	t.Helper()
	return openPreviewAnswer(t, e, "s1", port, extra...).Origin + "/"
}

// noRedirect is a client that never follows redirects.
var noRedirect = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// previewGet sends a GET as the preview's own document would
// (Sec-Fetch-Site: same-origin) unless hdr sets Sec-Fetch-Site (an empty
// value omits it).
func previewGet(t *testing.T, u string, hdr map[string]string) (*http.Response, string) {
	t.Helper()
	return previewDo(t, http.MethodGet, u, hdr)
}

func previewDo(t *testing.T, method, u string, hdr map[string]string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, u, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, set := hdr["Sec-Fetch-Site"]; !set {
		req.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	for k, v := range hdr {
		if v == "" {
			continue
		}
		if k == "Host" {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	resp, err := noRedirect.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", u, err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return resp, string(b)
}

func TestCodePreviewServesAtRoot(t *testing.T) {
	var buf syncLog
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	e, _, u := connectedPreview(t, codeScope)
	base := previewURL(t, e, 5173)
	local := strings.TrimSuffix(base, "/")

	// The page at / with the client's own (forged) preview cookie and an
	// app cookie; only the app cookie and the engine's cookie go upstream.
	resp, body := previewGet(t, base, map[string]string{
		"Cookie":          "astonish_preview=forged; astonish_preview_embed=x; mine=1",
		"Authorization":   "Bearer nope",
		"X-Astonish-Team": "other",
		"Origin":          local,
		"Referer":         local + "/page?q=1",
	})
	if resp.StatusCode != http.StatusOK || body != "<h1>fake preview</h1>" {
		t.Fatalf("page: %d %q", resp.StatusCode, body)
	}
	got := u.last(t)
	if got.path != "/" {
		t.Fatalf("upstream path %q", got.path)
	}
	ck := got.header.Get("Cookie")
	if !strings.Contains(ck, "astonish_preview=ck-1") || strings.Contains(ck, "forged") || strings.Contains(ck, "astonish_preview_embed") || !strings.Contains(ck, "mine=1") {
		t.Fatalf("upstream Cookie %q", ck)
	}
	if got.header.Get("Authorization") != "" || got.header.Get("X-Astonish-Team") != "" {
		t.Fatalf("credentials forwarded: %v", got.header)
	}
	if o := got.header.Get("Origin"); !strings.HasPrefix(o, "http://"+testPreviewLabel+".localhost:") {
		t.Fatalf("upstream Origin %q", o)
	}
	if ref := got.header.Get("Referer"); !strings.HasPrefix(ref, "http://"+testPreviewLabel+".localhost:") || !strings.HasSuffix(ref, "/page?q=1") {
		t.Fatalf("upstream Referer %q", ref)
	}
	for _, sc := range resp.Header.Values("Set-Cookie") {
		if strings.HasPrefix(sc, "astonish_preview") {
			t.Fatalf("preview Set-Cookie reached the client: %q", sc)
		}
	}
	if sc := resp.Header.Values("Set-Cookie"); len(sc) != 1 || !strings.HasPrefix(sc[0], "app_session=1") || strings.Contains(strings.ToLower(sc[0]), "domain") {
		t.Fatalf("app Set-Cookie %q", sc)
	}
	if resp.Header.Get("X-Frame-Options") != "" {
		t.Fatal("X-Frame-Options relayed")
	}
	csp := resp.Header.Values("Content-Security-Policy")
	joined := strings.Join(csp, " | ")
	if strings.Contains(joined, "frame-ancestors 'self'") || !strings.Contains(joined, "default-src 'self'") || !strings.Contains(joined, "frame-ancestors tauri://localhost") {
		t.Fatalf("CSP %q", csp)
	}

	// An asset at its absolute path.
	resp, body = previewGet(t, base+"asset.js", nil)
	if resp.StatusCode != http.StatusOK || body != "console.log(1)" {
		t.Fatalf("asset: %d %q", resp.StatusCode, body)
	}
	// A redirect to the preview host is rewritten to the local base; a
	// foreign one is relayed as is and never followed.
	resp, _ = previewGet(t, base+"go", nil)
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != local+"/next?x=1" {
		t.Fatalf("redirect: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	resp, _ = previewGet(t, base+"away", nil)
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "https://elsewhere.example/" {
		t.Fatalf("foreign redirect: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}

	// The app's WebSocket (live reload), with the local Origin rewritten.
	d := websocket.Dialer{HandshakeTimeout: 5 * time.Second}
	c, wresp, err := d.Dial("ws"+strings.TrimPrefix(local, "http")+"/hmr", http.Header{"Origin": {local}})
	if err != nil {
		st := 0
		if wresp != nil {
			st = wresp.StatusCode
		}
		t.Fatalf("dial hmr: %v (%d)", err, st)
	}
	defer c.Close()
	if err := c.WriteMessage(websocket.TextMessage, []byte("ping")); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, msg, err := c.ReadMessage(); err != nil || string(msg) != "hmr:ping" {
		t.Fatalf("hmr echo %q %v", msg, err)
	}

	// Reuse: the same session and port answer the same listener without a
	// new exchange.
	ex, _ := u.counts()
	if again := previewURL(t, e, 5173); again != base {
		t.Fatalf("reuse: %s then %s", base, again)
	}
	if ex2, _ := u.counts(); ex2 != ex || ex != 1 {
		t.Fatalf("exchanges %d then %d", ex, ex2)
	}

	out := buf.String()
	for _, s := range []string{"ck-1", "t=tok", "access-", "refresh-", testToken, "forged"} {
		if strings.Contains(out, s) {
			t.Fatalf("log contains %q:\n%s", s, out)
		}
	}
}

func TestCodePreviewRules(t *testing.T) {
	e, fp, u := connectedPreview(t, codeScope)
	base := previewURL(t, e, 5173)
	_, lport, _ := net.SplitHostPort(strings.TrimSuffix(strings.TrimPrefix(base, "http://"), "/"))

	// The route needs the engine token.
	resp := e.do(t, http.MethodPost, pathCodePreviews, strings.NewReader(`{"sessionId":"s1","port":5173}`), map[string]string{"Content-Type": "application/json"})
	if _ = readAll(t, resp); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("without token: %d", resp.StatusCode)
	}
	// Bad requests.
	for _, tc := range []struct {
		session string
		port    int
	}{{"", 5173}, {"a/b", 5173}, {"../x", 5173}, {"s1", 0}, {"s1", 65536}, {"s1", -1}} {
		if st, out := openPreview(t, e, tc.session, tc.port); st != http.StatusBadRequest {
			t.Fatalf("%q %d: %d %s", tc.session, tc.port, st, out)
		}
	}
	// An unknown port: 404.
	if st, out := openPreview(t, e, "s1", 3000); st != http.StatusNotFound || !strings.Contains(out, "that app is not running") {
		t.Fatalf("unknown port: %d %s", st, out)
	}
	// A foreign Host on the listener: 403, and localhost:<lp> works.
	n := u.reqCount()
	for _, h := range []string{"evil.example", "evil.example:" + lport, "127.0.0.1:1", "localhost"} {
		if resp, _ := previewGet(t, base, map[string]string{"Host": h}); resp.StatusCode != http.StatusForbidden {
			t.Fatalf("host %q: %d", h, resp.StatusCode)
		}
	}
	if u.reqCount() != n {
		t.Fatal("a refused Host reached the preview")
	}
	if resp, body := previewGet(t, base, map[string]string{"Host": "localhost:" + lport}); resp.StatusCode != http.StatusOK || body != "<h1>fake preview</h1>" {
		t.Fatalf("localhost host: %d %q", resp.StatusCode, body)
	}

	// Re-exchange: the platform forgets the cookie; the next GET reads the
	// ports again, exchanges once and succeeds.
	ex, pc := u.counts()
	u.mu.Lock()
	u.gen = 2
	u.mu.Unlock()
	if resp, body := previewGet(t, base+"asset.js", nil); resp.StatusCode != http.StatusOK || body != "console.log(1)" {
		t.Fatalf("after re-exchange: %d %q", resp.StatusCode, body)
	}
	if ex2, pc2 := u.counts(); ex2 != ex+1 || pc2 != pc+1 {
		t.Fatalf("re-exchange: exchanges %d->%d ports %d->%d", ex, ex2, pc, pc2)
	}
	if ck := u.last(t).header.Get("Cookie"); !strings.Contains(ck, "astonish_preview=ck-2") {
		t.Fatalf("cookie after re-exchange %q", ck)
	}

	// Invalid preview addresses: 502.
	for _, bad := range []string{
		"https://elsewhere.example/__astonish_preview?t=tok",
		"http://pxyz-5173-preview.localhost/__astonish_preview?t=tok",
		"http://" + testPreviewLabel + ".localhost/other?t=tok",
		"http://" + testPreviewLabel + ".localhost/__astonish_preview",
		"http://user@" + testPreviewLabel + ".localhost/__astonish_preview?t=tok",
		"ftp://" + testPreviewLabel + ".localhost/__astonish_preview?t=tok",
		"http://" + testPreviewLabel + "/__astonish_preview?t=tok",
	} {
		u.mu.Lock()
		u.ports = []map[string]any{{"port": 4000, "url": "", "previewUrl": bad}}
		u.mu.Unlock()
		if st, out := openPreview(t, e, "s1", 4000); st != http.StatusBadGateway || !strings.Contains(out, "unexpected preview address") {
			t.Fatalf("%q: %d %s", bad, st, out)
		}
	}
	// A failed exchange: 502.
	_, pport, _ := net.SplitHostPort(strings.TrimPrefix(fp.srv.URL, "http://"))
	u.mu.Lock()
	u.ports = []map[string]any{{"port": 4000, "url": "", "previewUrl": "http://" + testPreviewLabel + ".localhost:" + pport + "/__astonish_preview?t=wrong"}}
	u.mu.Unlock()
	if st, out := openPreview(t, e, "s1", 4000); st != http.StatusBadGateway || !strings.Contains(out, "could not open the preview") {
		t.Fatalf("failed exchange: %d %s", st, out)
	}

	// The cap: the least recently used listener is closed.
	oldMax := previewMax
	t.Cleanup(func() { previewMax = oldMax })
	previewMax = 2
	good := func(p int) map[string]any {
		return map[string]any{"port": p, "url": "", "previewUrl": "http://" + testPreviewLabel + ".localhost:" + pport + "/__astonish_preview?t=tok"}
	}
	u.mu.Lock()
	u.gen = 1
	u.ports = []map[string]any{good(5173), good(6000), good(6001)}
	u.mu.Unlock()
	b6000 := previewURL(t, e, 6000)
	time.Sleep(10 * time.Millisecond)
	previewURL(t, e, 5173) // touches 5173: 6000 is now the oldest
	time.Sleep(10 * time.Millisecond)
	b6001 := previewURL(t, e, 6001)
	if _, err := noRedirect.Get(b6000); err == nil {
		t.Fatal("the least recently used listener still answers")
	}
	if resp, _ := previewGet(t, base, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("recent listener: %d", resp.StatusCode)
	}

	// A sign-in change closes every listener (and an open WebSocket).
	d := websocket.Dialer{HandshakeTimeout: 5 * time.Second}
	local := strings.TrimSuffix(base, "/")
	c, _, err := d.Dial("ws"+strings.TrimPrefix(local, "http")+"/hmr", http.Header{"Origin": {local}})
	if err != nil {
		t.Fatal(err)
	}
	connectOK(t, e, fp)
	tunnelClosed(t, c, "new sign-in")
	for _, b := range []string{base, b6001} {
		if _, err := noRedirect.Get(b); err == nil {
			t.Fatalf("%s still answers after a new sign-in", b)
		}
	}
	// Disconnected: 409.
	previewURL(t, e, 5173)
	if st, out := e.call(t, http.MethodPost, pathPlatformDisconnect, ""); st != http.StatusOK {
		t.Fatalf("disconnect: %d %s", st, out)
	}
	if st, out := openPreview(t, e, "s1", 5173); st != http.StatusConflict || !strings.Contains(out, "not_connected") {
		t.Fatalf("disconnected: %d %s", st, out)
	}
	// A sign-in known to lack code: 403 missing_scope.
	fp.set(func(f *fakePlatform) { f.scope = botsScope })
	connectOK(t, e, fp)
	if st, out := openPreview(t, e, "s1", 5173); st != http.StatusForbidden || !strings.Contains(out, `"code":"missing_scope"`) || !strings.Contains(out, `"scope":"code"`) {
		t.Fatalf("without code: %d %s", st, out)
	}
}

// An idle listener closes; an open WebSocket keeps it alive.
func TestCodePreviewIdleClose(t *testing.T) {
	oldIdle, oldEvery := previewIdle, previewReapEvery
	t.Cleanup(func() { previewIdle, previewReapEvery = oldIdle, oldEvery })
	previewIdle, previewReapEvery = 300*time.Millisecond, 50*time.Millisecond
	e, _, _ := connectedPreview(t, codeScope)
	base := previewURL(t, e, 5173)
	local := strings.TrimSuffix(base, "/")
	d := websocket.Dialer{HandshakeTimeout: 5 * time.Second}
	c, _, err := d.Dial("ws"+strings.TrimPrefix(local, "http")+"/hmr", http.Header{"Origin": {local}})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(700 * time.Millisecond)
	if resp, _ := previewGet(t, base, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("listener with an open WebSocket: %d", resp.StatusCode)
	}
	_ = c.Close()
	// Polling would keep it active: wait, then check.
	time.Sleep(1200 * time.Millisecond)
	if _, err := noRedirect.Get(base); err == nil {
		t.Fatal("idle listener still answers")
	}
}

func TestValidPreviewURL(t *testing.T) {
	ok := "https://" + testPreviewLabel + ".preview.example.com/__astonish_preview?t=x"
	if _, good := validPreviewURL(ok, "https://astonish.example.com"); !good {
		t.Fatal("valid https address refused")
	}
	if _, good := validPreviewURL("http://"+testPreviewLabel+".example.com/__astonish_preview?t=x", "https://astonish.example.com"); good {
		t.Fatal("http preview accepted for an https platform")
	}
	if got := stripFrameAncestors("default-src 'self'; frame-ancestors 'none'; img-src *"); got != "default-src 'self'; img-src *" {
		t.Fatalf("strip: %q", got)
	}
	if got, keep := previewSetCookie("a=1; Domain=.x.example; Path=/; Secure"); !keep || got != "a=1; Path=/; Secure" {
		t.Fatalf("set-cookie: %q %v", got, keep)
	}
	if _, keep := previewSetCookie("astonish_preview_embed=1; Path=/"); keep {
		t.Fatal("preview cookie kept")
	}
	// A refusal reason names at most the host label, never the token.
	for _, bad := range []string{
		"https://evil.example/__astonish_preview?t=secret-tok",
		"https://" + testPreviewLabel + ".example.com/other?t=secret-tok",
		"https://user:pw@" + testPreviewLabel + ".example.com/__astonish_preview?t=secret-tok",
		"https://%zz/__astonish_preview?t=secret-tok",
	} {
		u, reason := checkPreviewURL(bad, "https://astonish.example.com")
		if u != nil || reason == "" || strings.Contains(reason, "secret-tok") || strings.Contains(reason, "example") || strings.Contains(reason, "pw") {
			t.Fatalf("%q: %v %q", bad, u, reason)
		}
	}
}

func TestCodePreviewGate(t *testing.T) {
	var buf syncLog
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	e, _, u := connectedPreview(t, codeScope)
	ans := openPreviewAnswer(t, e, "s1", 5173)
	base := ans.Origin + "/"
	key := strings.TrimPrefix(ans.URL, ans.Origin+previewEnterPath+"?k=")
	_, lport, _ := net.SplitHostPort(strings.TrimPrefix(ans.Origin, "http://"))

	refused := func(name, method, target string, hdr map[string]string) {
		t.Helper()
		n := u.reqCount()
		resp, body := previewDo(t, method, target, hdr)
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "Open this preview from Astonish") {
			t.Fatalf("%s: %d %q", name, resp.StatusCode, body)
		}
		if u.reqCount() != n {
			t.Fatalf("%s reached the preview host", name)
		}
	}
	allowed := func(name string, hdr map[string]string) {
		t.Helper()
		resp, body := previewGet(t, base, hdr)
		if resp.StatusCode != http.StatusOK || body != "<h1>fake preview</h1>" {
			t.Fatalf("%s: %d %q", name, resp.StatusCode, body)
		}
	}
	refused("cross-site GET", http.MethodGet, base, map[string]string{"Sec-Fetch-Site": "cross-site"})
	refused("cross-site POST", http.MethodPost, base+"api", map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"})
	refused("same-site (another loopback port)", http.MethodGet, base, map[string]string{"Sec-Fetch-Site": "same-site", "Origin": "http://127.0.0.1:1"})
	refused("missing Sec-Fetch-Site", http.MethodGet, base, map[string]string{"Sec-Fetch-Site": ""})
	refused("unknown Sec-Fetch-Site", http.MethodGet, base, map[string]string{"Sec-Fetch-Site": "bogus"})
	refused("same-origin with a foreign Origin", http.MethodPost, base+"api", map[string]string{"Origin": "https://evil.example"})
	refused("same-origin with a null Origin", http.MethodPost, base+"api", map[string]string{"Origin": "null"})
	allowed("Sec-Fetch-Site none", map[string]string{"Sec-Fetch-Site": "none"})
	allowed("same-origin", nil)
	allowed("same-origin with the local Origin", map[string]string{"Origin": ans.Origin})
	allowed("same-origin with the localhost Origin", map[string]string{"Host": "localhost:" + lport, "Origin": "http://localhost:" + lport})

	// WebSockets: only the listener's own Origin.
	wsURL := "ws" + strings.TrimPrefix(ans.Origin, "http") + "/hmr"
	d := websocket.Dialer{HandshakeTimeout: 5 * time.Second}
	for _, hdr := range []http.Header{
		{"Origin": {"https://evil.example"}},
		{"Origin": {"http://127.0.0.1:1"}},
		{"Origin": {"null"}},
		{"Sec-Fetch-Site": {"same-origin"}}, // no Origin
		{},
	} {
		n := u.reqCount()
		c, resp, err := d.Dial(wsURL, hdr)
		if err == nil {
			_ = c.Close()
			t.Fatalf("WebSocket with %v accepted", hdr)
		}
		if resp == nil || resp.StatusCode != http.StatusForbidden {
			t.Fatalf("WebSocket with %v: %v %v", hdr, resp, err)
		}
		if u.reqCount() != n {
			t.Fatalf("a refused WebSocket (%v) reached the preview host", hdr)
		}
	}
	c, _, err := d.Dial(wsURL, http.Header{"Origin": {ans.Origin}})
	if err != nil {
		t.Fatalf("WebSocket with the local Origin: %v", err)
	}
	_ = c.Close()

	// The entry route: answered by the engine itself.
	n := u.reqCount()
	resp, body := previewGet(t, ans.URL, map[string]string{"Sec-Fetch-Site": "cross-site"})
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "<script>"+previewEnterScript+"</script>") {
		t.Fatalf("entry: %d %q", resp.StatusCode, body)
	}
	if strings.Contains(body, key) {
		t.Fatal("the entry page echoes the key")
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("entry Content-Type %q", ct)
	}
	if resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("entry headers %v", resp.Header)
	}
	csp := resp.Header.Get("Content-Security-Policy")
	if !strings.HasPrefix(csp, "default-src 'none'; script-src "+previewEnterHash+"; frame-ancestors ") ||
		!strings.Contains(csp, "tauri://localhost") || len(resp.Header.Values("Content-Security-Policy")) != 1 {
		t.Fatalf("entry CSP %q", csp)
	}
	sum := sha256.Sum256([]byte("location.replace('/')"))
	if want := "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"; previewEnterHash != want {
		t.Fatalf("entry script hash %q, want %q", previewEnterHash, want)
	}
	for _, bad := range []string{
		ans.Origin + previewEnterPath,
		ans.Origin + previewEnterPath + "?k=",
		ans.Origin + previewEnterPath + "?k=" + strings.Repeat("0", 64),
		ans.Origin + previewEnterPath + "?k=" + key[:63],
		ans.Origin + previewEnterPath + "?k=" + strings.ToUpper(key),
	} {
		if resp, _ := previewGet(t, bad, nil); resp.StatusCode != http.StatusForbidden {
			t.Fatalf("entry %q: %d", strings.TrimPrefix(bad, ans.Origin), resp.StatusCode)
		}
	}
	if resp, _ := previewDo(t, http.MethodPost, ans.URL, nil); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("entry POST: %d", resp.StatusCode)
	}
	if u.reqCount() != n {
		t.Fatal("the entry route reached the preview host")
	}
	u.mu.Lock()
	for _, r := range u.reqs {
		if strings.HasPrefix(r.path, "/__astonish/") {
			u.mu.Unlock()
			t.Fatalf("upstream saw %q", r.path)
		}
	}
	u.mu.Unlock()

	// A reused listener answers the same key; another session another one.
	if again := openPreviewAnswer(t, e, "s1", 5173); again.URL != ans.URL {
		t.Fatalf("reuse: %s then %s", ans.URL, again.URL)
	}
	if strings.Contains(buf.String(), key) {
		t.Fatalf("log contains the entry key:\n%s", buf.String())
	}
}

// Each listener keeps its own upstream cookies, whatever the shared
// browser 127.0.0.1 jar sends.
func TestCodePreviewCookieIsolation(t *testing.T) {
	e, fp, _ := connectedVNC(t, codeScope)
	_, pport, _ := net.SplitHostPort(strings.TrimPrefix(fp.srv.URL, "http://"))
	labels := map[string]string{"s1": "p1111111111111111-5173-preview", "s2": "p2222222222222222-5173-preview"}
	var mu sync.Mutex
	seen := map[string][]string{} // label -> Cookie headers of /whoami
	fp.set(func(f *fakePlatform) {
		f.studio = func(w http.ResponseWriter, r *http.Request) {
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/code/sessions/"), "/ports")
			label, ok := labels[id]
			if !ok {
				http.NotFound(w, r)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"status": "running", "ports": []map[string]any{{
				"port": 5173, "url": "", "previewUrl": "http://" + label + ".localhost:" + pport + "/__astonish_preview?t=tok",
			}}})
		}
		f.preview = func(w http.ResponseWriter, r *http.Request) {
			label, _, _ := strings.Cut(r.Host, ".")
			if r.URL.Path == "/__astonish_preview" {
				http.SetCookie(w, &http.Cookie{Name: "astonish_preview", Value: "ck-" + label, Path: "/"})
				http.Redirect(w, r, "/", http.StatusFound)
				return
			}
			if c, err := r.Cookie("astonish_preview"); err != nil || c.Value != "ck-"+label {
				previewForbidden(w, "Preview access required")
				return
			}
			switch r.URL.Path {
			case "/login":
				http.SetCookie(w, &http.Cookie{Name: "sid", Value: "sid-" + label, Path: "/", HttpOnly: true})
				w.Header().Add("Set-Cookie", "astonish_preview_embed=leak; Path=/")
				_, _ = io.WriteString(w, "ok")
			case "/whoami":
				mu.Lock()
				seen[label] = append(seen[label], r.Header.Get("Cookie"))
				mu.Unlock()
				_, _ = io.WriteString(w, "ok")
			default:
				http.NotFound(w, r)
			}
		}
	})
	a := openPreviewAnswer(t, e, "s1", 5173)
	b := openPreviewAnswer(t, e, "s2", 5173)
	if a.Port == b.Port || a.URL == b.URL {
		t.Fatalf("two sessions share a listener: %v %v", a, b)
	}
	for _, p := range []previewAnswer{a, b} {
		resp, _ := previewGet(t, p.Origin+"/login", nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("login: %d", resp.StatusCode)
		}
		// Still relayed (no Domain) for JS-readable cookies.
		if sc := resp.Header.Values("Set-Cookie"); len(sc) != 1 || !strings.HasPrefix(sc[0], "sid=sid-") {
			t.Fatalf("login Set-Cookie %q", sc)
		}
	}
	whoami := func(p previewAnswer, cookie string) string {
		t.Helper()
		mu.Lock()
		label := labels["s1"]
		if p == b {
			label = labels["s2"]
		}
		n := len(seen[label])
		mu.Unlock()
		hdr := map[string]string{}
		if cookie != "" {
			hdr["Cookie"] = cookie
		}
		if resp, _ := previewGet(t, p.Origin+"/whoami", hdr); resp.StatusCode != http.StatusOK {
			t.Fatalf("whoami: %d", resp.StatusCode)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(seen[label]) != n+1 {
			t.Fatal("whoami not seen upstream")
		}
		return seen[label][n]
	}
	// The browser's shared jar sends the other preview's sid: each listener
	// sends its own.
	if ck := whoami(a, "sid=sid-"+labels["s2"]+"; theme=dark"); ck != "sid=sid-"+labels["s1"]+"; theme=dark; astonish_preview=ck-"+labels["s1"] {
		t.Fatalf("s1 upstream Cookie %q", ck)
	}
	if ck := whoami(b, "sid=sid-"+labels["s1"]); ck != "sid=sid-"+labels["s2"]+"; astonish_preview=ck-"+labels["s2"] {
		t.Fatalf("s2 upstream Cookie %q", ck)
	}
	// WebKit blocked the cookie: the jar replays it.
	if ck := whoami(a, ""); ck != "sid=sid-"+labels["s1"]+"; astonish_preview=ck-"+labels["s1"] {
		t.Fatalf("s1 upstream Cookie without a client cookie %q", ck)
	}
	// A client's own preview cookies never go upstream, and the preview's
	// astonish_preview_embed never reached the jar.
	if ck := whoami(b, "astonish_preview=forged; astonish_preview_embed=x"); ck != "sid=sid-"+labels["s2"]+"; astonish_preview=ck-"+labels["s2"] {
		t.Fatalf("s2 upstream Cookie with forged preview cookies %q", ck)
	}
}

// The engine's frame-ancestors is set on HTML documents only.
func TestCodePreviewCSPOnHTMLOnly(t *testing.T) {
	e, _, _ := connectedPreview(t, codeScope)
	base := previewURL(t, e, 5173)
	resp, _ := previewGet(t, base+"asset.js", nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Security-Policy") != "" || resp.Header.Get("X-Frame-Options") != "" {
		t.Fatalf("asset: %d %v", resp.StatusCode, resp.Header)
	}
	resp, _ = previewGet(t, base, nil)
	if !strings.Contains(strings.Join(resp.Header.Values("Content-Security-Policy"), " | "), "frame-ancestors tauri://localhost") {
		t.Fatalf("page CSP %v", resp.Header.Values("Content-Security-Policy"))
	}
	for _, tc := range []struct {
		ct   string
		html bool
	}{{"text/html", true}, {"text/html; charset=utf-8", true}, {"TEXT/HTML", true}, {"application/xhtml+xml", true}, {"", true},
		{"text/javascript", false}, {"image/png", false}, {"application/json", false}, {"text/css", false}} {
		if got := previewDocument(tc.ct); got != tc.html {
			t.Fatalf("previewDocument(%q) = %v", tc.ct, got)
		}
	}
}
