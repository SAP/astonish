package api

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/store"
)

const testPreviewHost = "astonish-session-abc-8765-preview.localhost"

func TestCodePreviewTokenRoundTrip(t *testing.T) {
	tok := issuePreviewToken("sess-1", testPreviewHost, "user-1", time.Minute)
	sid, ok := verifyPreviewToken(tok, testPreviewHost)
	if !ok || sid != "sess-1" {
		t.Fatalf("verify = (%q, %v), want (sess-1, true)", sid, ok)
	}
	if _, ok := verifyPreviewToken(tok+"x", testPreviewHost); ok {
		t.Fatal("tampered signature accepted")
	}
	if _, ok := verifyPreviewToken("garbage", testPreviewHost); ok {
		t.Fatal("garbage token accepted")
	}
}

func TestCodePreviewTokenWrongHostRejected(t *testing.T) {
	tok := issuePreviewToken("sess-1", testPreviewHost, "", time.Minute)
	if _, ok := verifyPreviewToken(tok, "astonish-session-abc-9999.localhost"); ok {
		t.Fatal("token accepted for a different host")
	}
}

func TestCodePreviewTokenExpired(t *testing.T) {
	tok := issuePreviewToken("sess-1", testPreviewHost, "", -time.Second)
	if _, ok := verifyPreviewToken(tok, testPreviewHost); ok {
		t.Fatal("expired token accepted")
	}
}

func previewTarget(session string) SubdomainTarget {
	return SubdomainTarget{ContainerName: "astonish-session-abc", SessionID: session, ContainerPort: 8765, RequireToken: true}
}

func TestServeCodePreviewExchangeSetsCookieAndRedirects(t *testing.T) {
	tok := issuePreviewToken("sess-1", testPreviewHost, "", time.Minute)
	req := httptest.NewRequest(http.MethodGet, "http://"+testPreviewHost+":9393"+previewExchangePath+"?t="+tok, nil)
	rr := httptest.NewRecorder()
	ServeCodePreview(rr, req, previewTarget("sess-1"))
	if rr.Code != http.StatusFound || rr.Header().Get("Location") != "/" {
		t.Fatalf("got %d Location=%q, want 302 /", rr.Code, rr.Header().Get("Location"))
	}
	// Clear-Site-Data makes Chrome sweep its entire HTTP cache, leaving the
	// preview blank for a long time; the exchange must never send it.
	if got := rr.Header().Get("Clear-Site-Data"); got != "" {
		t.Fatalf("Clear-Site-Data = %q, want none", got)
	}
	cookies := rr.Result().Cookies()
	if len(cookies) != 2 || cookies[0].Name != previewCookieName || cookies[1].Name != previewEmbedCookieName {
		t.Fatalf("cookies = %+v", cookies)
	}
	c := cookies[0]
	if !c.HttpOnly || c.Domain != "" || c.Path != "/" || c.SameSite != http.SameSiteLaxMode {
		t.Fatalf("cookie attributes = %+v", c)
	}
	if sid, ok := verifyPreviewToken(c.Value, testPreviewHost); !ok || sid != "sess-1" {
		t.Fatal("cookie does not carry a valid host-bound token")
	}
	// The iframe (cross-site to Studio) needs a SameSite=None; Secure;
	// Partitioned cookie — browsers drop Lax cookies in third-party frames.
	e := cookies[1]
	if !e.HttpOnly || e.Domain != "" || !e.Secure || !e.Partitioned || e.SameSite != http.SameSiteNoneMode {
		t.Fatalf("embed cookie attributes = %+v", e)
	}
	if !strings.Contains(rr.Header().Values("Set-Cookie")[1], "Partitioned") {
		t.Fatalf("Set-Cookie lacks Partitioned: %q", rr.Header().Values("Set-Cookie")[1])
	}

	// A token for another session must not be exchanged on this host.
	other := issuePreviewToken("sess-2", testPreviewHost, "", time.Minute)
	req = httptest.NewRequest(http.MethodGet, "http://"+testPreviewHost+previewExchangePath+"?t="+other, nil)
	rr = httptest.NewRecorder()
	ServeCodePreview(rr, req, previewTarget("sess-1"))
	if rr.Code != http.StatusForbidden {
		t.Fatalf("foreign token exchange = %d, want 403", rr.Code)
	}
}

func TestServeCodePreviewAcceptsEmbedCookie(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "http://"+testPreviewHost+"/", nil)
	req.AddCookie(&http.Cookie{Name: previewEmbedCookieName, Value: issuePreviewToken("sess-1", testPreviewHost, "", time.Hour)})
	req.AddCookie(&http.Cookie{Name: "app", Value: "keep"})
	if !hasValidPreviewCookie(req, testPreviewHost, "sess-1") {
		t.Fatal("embed cookie rejected")
	}
	if hasValidPreviewCookie(req, testPreviewHost, "sess-2") {
		t.Fatal("embed cookie accepted for another session")
	}
	stripPreviewCookie(req)
	if got := req.Header.Get("Cookie"); got != "app=keep" {
		t.Fatalf("forwarded Cookie = %q, want only app cookie", got)
	}
}

func TestServeCodePreviewRejectsMissingCookie(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "http://"+testPreviewHost+"/", nil)
	rr := httptest.NewRecorder()
	ServeCodePreview(rr, req, previewTarget("sess-1"))
	if rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "Open this preview from Astonish Code") {
		t.Fatalf("got %d %q, want 403 with guidance", rr.Code, rr.Body.String())
	}
}

func TestServeCodePreviewRejectsOtherSessionCookie(t *testing.T) {
	tests := []struct {
		name, cookie string
	}{
		{"other session", issuePreviewToken("sess-2", testPreviewHost, "", time.Hour)},
		{"other host", issuePreviewToken("sess-1", "astonish-session-zzz-8765.localhost", "", time.Hour)},
		{"expired", issuePreviewToken("sess-1", testPreviewHost, "", -time.Second)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://"+testPreviewHost+"/", nil)
			req.AddCookie(&http.Cookie{Name: previewCookieName, Value: tc.cookie})
			rr := httptest.NewRecorder()
			ServeCodePreview(rr, req, previewTarget("sess-1"))
			if rr.Code != http.StatusForbidden {
				t.Fatalf("got %d, want 403", rr.Code)
			}
		})
	}
}

func TestCodePreviewStripsCookie(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Cookie", "a=1; "+previewCookieName+"=secret; b=2")
	stripPreviewCookie(req)
	if got := req.Header.Get("Cookie"); got != "a=1; b=2" {
		t.Fatalf("Cookie = %q", got)
	}
}

func TestLegacySubdomainHostUnchanged(t *testing.T) {
	sr := GetSubdomainRouter()
	legacy := "legacy-ctr-3000.example.com"
	sr.RegisterHost(legacy, "legacy-ctr", "legacy-sess", 3000)
	defer sr.UnregisterHost(legacy)
	tgt, ok := sr.LookupTarget(legacy + ":9393")
	if !ok || tgt.RequireToken || tgt.SessionID != "legacy-sess" || tgt.ContainerPort != 3000 {
		t.Fatalf("legacy LookupTarget = %+v, %v", tgt, ok)
	}
	if cn, sid, port, ok := sr.Lookup(legacy); !ok || cn != "legacy-ctr" || sid != "legacy-sess" || port != 3000 {
		t.Fatalf("legacy Lookup changed: %q %q %d %v", cn, sid, port, ok)
	}

	sr.RegisterTokenHost(testPreviewHost, "astonish-session-abc", "sess-1", 8765)
	defer sr.UnregisterHost(testPreviewHost)
	tgt, ok = sr.LookupTarget(testPreviewHost + ":9393")
	if !ok || !tgt.RequireToken || tgt.SessionID != "sess-1" {
		t.Fatalf("token LookupTarget = %+v, %v", tgt, ok)
	}
	if n := sr.UnregisterAllForContainer("astonish-session-abc"); n != 1 {
		t.Fatalf("UnregisterAllForContainer = %d", n)
	}
	if _, ok := sr.LookupTarget(testPreviewHost); ok {
		t.Fatal("token host still registered")
	}
	if !IsCodePreviewHost(testPreviewHost+":9393") || IsCodePreviewHost(legacy) {
		t.Fatal("IsCodePreviewHost misclassifies hosts")
	}
}

func TestCodePortsParseProcNetTCP(t *testing.T) {
	header := "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"
	tests := []struct {
		name string
		raw  string
		want []int
	}{
		{"empty", "", []int{}},
		{"v4 listen", header + "   0: 00000000:223D 00000000:0000 0A 00000000:00000000 00:00000000 00000000 0 0 1 1\n", []int{8765}},
		{"v6 listen", header + "   0: 00000000000000000000000000000000:0BB8 00000000000000000000000000000000:0000 0A 0 0 0 0 0 0\n", []int{3000}},
		{"non-listen ignored", header + "   1: 0100007F:1F90 0100007F:D431 01 0 0 0 0 0 0\n", []int{}},
		{"dedupe v4+v6 and sort", header +
			"   0: 00000000:1F90 00000000:0000 0A 0 0 0 0 0 0\n" +
			"   1: 00000000:0BB8 00000000:0000 0A 0 0 0 0 0 0\n" +
			"   0: 00000000000000000000000000000000:1F90 00000000000000000000000000000000:0000 0A 0 0 0 0 0 0\n", []int{3000, 8080}},
		{"reserved filtered", header +
			"   0: 00000000:0016 00000000:0000 0A 0 0 0 0 0 0\n" + // 22
			"   1: 00000000:170C 00000000:0000 0A 0 0 0 0 0 0\n" + // 5900
			"   2: 00000000:1AF5 00000000:0000 0A 0 0 0 0 0 0\n" + // 6901
			"   3: 00000000:240E 00000000:0000 0A 0 0 0 0 0 0\n" + // 9230 (user port)
			"   4: 00000000:2406 00000000:0000 0A 0 0 0 0 0 0\n" + // 9222
			"   5: 00000000:2407 00000000:0000 0A 0 0 0 0 0 0\n" + // 9223
			"   6: 00000000:0050 00000000:0000 0A 0 0 0 0 0 0\n" + // 80
			"   7: 00000000:01BB 00000000:0000 0A 0 0 0 0 0 0\n", // 443
			[]int{80, 9230}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := codeUserPorts(tc.raw)
			if got == nil {
				got = []int{}
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("codeUserPorts = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCodePreviewDomainAndURL(t *testing.T) {
	tests := []struct {
		host, proto, wantDomain, wantURL string
	}{
		{"localhost:9393", "", "localhost", "http://h.localhost:9393/"},
		{"127.0.0.1:9393", "", "localhost", "http://h.localhost:9393/"},
		{"[::1]:9393", "", "localhost", "http://h.localhost:9393/"},
		{"studio.example.com", "https", "studio.example.com", "https://h.studio.example.com/"},
	}
	for _, tc := range tests {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Host = tc.host
		if tc.proto != "" {
			req.Header.Set("X-Forwarded-Proto", tc.proto)
		}
		d := previewDomain(req)
		if d != tc.wantDomain {
			t.Errorf("%s: domain = %q, want %q", tc.host, d, tc.wantDomain)
		}
		if got := previewBaseURL(req, "h."+d); got != tc.wantURL {
			t.Errorf("%s: url = %q, want %q", tc.host, got, tc.wantURL)
		}
	}
}

func TestCSPFrameSrcIncludesPreview(t *testing.T) {
	handler := CSPMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	for _, tc := range []struct {
		host, want string
	}{
		{"localhost:9393", "frame-src 'self' http://*.localhost:* https://*.localhost:*;"},
		{"studio.example.com:8443", "https://*.studio.example.com:8443"},
	} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Host = tc.host
		req.Header.Set("X-Forwarded-Proto", "https")
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		csp := rr.Header().Get("Content-Security-Policy")
		if !strings.Contains(csp, tc.want) {
			t.Fatalf("%s: CSP %q missing %q", tc.host, csp, tc.want)
		}
		if !strings.Contains(csp, "default-src 'self'; ") || !strings.Contains(csp, "object-src 'none'") {
			t.Fatalf("CSP lost other directives: %q", csp)
		}
	}
}

type codeStaticRoundTripper map[string]string

func (h codeStaticRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody, Request: req}
	for k, v := range h {
		resp.Header.Set(k, v)
	}
	return resp, nil
}

func TestCodePreviewRevalidatesUncachedResponses(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "http://x/index.html", nil)
	// A plain static server (python http.server) sends only Last-Modified:
	// without a policy the iframe would keep a heuristically fresh stale page.
	resp, err := codePreviewRevalidate{codeStaticRoundTripper{"Last-Modified": "Tue, 15 Dec 2026 10:00:00 GMT"}}.RoundTrip(req)
	if err != nil || resp.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("Cache-Control = %q, %v; want no-cache", resp.Header.Get("Cache-Control"), err)
	}
	// An explicit upstream policy (hashed build assets) is preserved.
	resp, _ = codePreviewRevalidate{codeStaticRoundTripper{"Cache-Control": "public, max-age=31536000, immutable"}}.RoundTrip(req)
	if got := resp.Header.Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Fatalf("explicit policy overwritten: %q", got)
	}
}

// An app that trusts loopback and forbids framing (an Astonish daemon run
// inside the session sends X-Frame-Options: SAMEORIGIN and rejects
// X-Forwarded-*) must still render in the Studio Preview iframe.
func TestCodePreviewProxyEmbedsAppThatForbidsFraming(t *testing.T) {
	var gotHeaders http.Header
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeaders = r.Header.Clone()
		if r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("X-Forwarded-Host") != "" || r.Header.Get("Forwarded") != "" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; object-src 'none'")
		_, _ = w.Write([]byte("app page"))
	}))
	defer app.Close()
	addr := strings.TrimPrefix(app.URL, "http://")
	dial := func() (net.Conn, error) { return net.Dial("tcp", addr) }

	studio := httptest.NewRequest(http.MethodGet, "http://localhost:9393/api/code/sessions/s/ports", nil)
	host := "astonish-session-frame-9393.localhost"
	codePreviewStudioOrigins.Store(host, codePreviewStudioOriginsFor(studio))
	defer codePreviewStudioOrigins.Delete(host)

	req := httptest.NewRequest(http.MethodGet, "http://"+host+":9393/", nil)
	req.Header.Set("X-Forwarded-For", "10.0.0.1")
	for _, h := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Real-Ip"} {
		req.Header.Del(h)
	}
	rr := httptest.NewRecorder()
	serveSubdomainProxyOpts(rr, req, 9393, dial, nil, subdomainProxyOptions{noForwarded: true, modifyResponse: codePreviewFraming(host)})
	if rr.Code != http.StatusOK || rr.Body.String() != "app page" {
		t.Fatalf("got %d %q; upstream saw %v", rr.Code, rr.Body.String(), gotHeaders)
	}
	if rr.Header().Get("X-Frame-Options") != "" {
		t.Fatalf("X-Frame-Options kept: %q", rr.Header().Get("X-Frame-Options"))
	}
	csp := strings.Join(rr.Header().Values("Content-Security-Policy"), " | ")
	if strings.Contains(csp, "'none'; object") || strings.Contains(csp, "frame-ancestors 'none'") {
		t.Fatalf("app frame-ancestors kept: %q", csp)
	}
	if !strings.Contains(csp, "default-src 'self'; object-src 'none'") || !strings.Contains(csp, "frame-ancestors http://localhost:9393 http://127.0.0.1:9393 http://[::1]:9393") {
		t.Fatalf("CSP = %q", csp)
	}

	// A host Studio never listed keeps the app's own framing rules.
	rr = httptest.NewRecorder()
	serveSubdomainProxyOpts(rr, httptest.NewRequest(http.MethodGet, "http://other-1.localhost/", nil), 1, dial, nil, subdomainProxyOptions{noForwarded: true, modifyResponse: codePreviewFraming("other-1.localhost")})
	if rr.Header().Get("X-Frame-Options") != "SAMEORIGIN" {
		t.Fatalf("unlisted host lost X-Frame-Options: %v", rr.Header())
	}
}

// The app's own pages send Origin = the preview host; the proxy sends Host
// 127.0.0.1:<port>, so that Origin is rewritten to match (an Astonish daemon
// in the session rejects non-local origins). Foreign origins are untouched.
func TestCodePreviewRewritesOwnOriginOnly(t *testing.T) {
	host := "astonish-session-abc-9393.localhost:9393"
	cases := []struct{ origin, referer, wantOrigin, wantReferer string }{
		{"http://" + host, "http://" + host + "/#/settings?x=1", "http://127.0.0.1:9393", "http://127.0.0.1:9393/#/settings?x=1"},
		{"http://evil.example", "http://evil.example/page", "http://evil.example", "http://evil.example/page"},
		{"http://" + host + ".evil.example", "http://" + host + ".evil.example/", "http://" + host + ".evil.example", "http://" + host + ".evil.example/"},
		{"", "", "", ""},
	}
	for _, tc := range cases {
		r := httptest.NewRequest(http.MethodPost, "http://"+host+"/api/x", nil)
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		if tc.referer != "" {
			r.Header.Set("Referer", tc.referer)
		}
		codePreviewRewriteOrigin(r, 9393)
		if got := r.Header.Get("Origin"); got != tc.wantOrigin {
			t.Errorf("origin %q -> %q, want %q", tc.origin, got, tc.wantOrigin)
		}
		if got := r.Header.Get("Referer"); got != tc.wantReferer {
			t.Errorf("referer %q -> %q, want %q", tc.referer, got, tc.wantReferer)
		}
	}
}

// Behind a load balancer the preview host may reach an API replica that did
// not list the ports: the signed token (shared key) rebuilds the route.
func TestResolveCodePreviewTargetFromToken(t *testing.T) {
	const container = "astn-b0b0d730-edb1-4636-981-3f9a2c1d0e4b"
	host := codePreviewHostname(container, 8080, "localhost")
	tok := issueScopedPreviewToken(previewClaims{Session: "sess-x", Host: host, User: "u", Org: "default", Team: "general", Container: container, Port: 8080}, time.Minute)
	t.Cleanup(func() { GetSubdomainRouter().UnregisterHost(host) })

	req := httptest.NewRequest(http.MethodGet, "http://"+host+":9494"+previewExchangePath+"?t="+tok, nil)
	target, ok := ResolveCodePreviewTarget(req)
	if !ok || target.SessionID != "sess-x" || target.ContainerPort != 8080 || target.ContainerName != container || !target.RequireToken {
		t.Fatalf("target %+v %v", target, ok)
	}
	if got, ok := GetSubdomainRouter().LookupTarget(host); !ok || got.SessionID != "sess-x" {
		t.Fatalf("route not registered: %+v %v", got, ok)
	}

	// Cookie on a later request works too; unsigned or foreign tokens do not.
	req = httptest.NewRequest(http.MethodGet, "http://"+host+":9494/", nil)
	req.AddCookie(&http.Cookie{Name: previewCookieName, Value: issueScopedPreviewToken(previewClaims{Session: "sess-x", Host: host, Container: container, Port: 8080}, time.Minute)})
	if _, ok := ResolveCodePreviewTarget(req); !ok {
		t.Fatal("cookie not accepted")
	}
	for _, bad := range []string{
		"garbage",
		issuePreviewToken("sess-x", "other-8080-preview.localhost", "", time.Minute),
		// Signed for this host but without a target (old token), or naming a
		// target the host was not minted for.
		issueScopedPreviewToken(previewClaims{Session: "sess-x", Host: host}, time.Minute),
		issueScopedPreviewToken(previewClaims{Session: "sess-x", Host: host, Container: "astn-other", Port: 8080}, time.Minute),
		issueScopedPreviewToken(previewClaims{Session: "sess-x", Host: host, Container: container, Port: 9090}, time.Minute),
	} {
		req = httptest.NewRequest(http.MethodGet, "http://"+host+":9494"+previewExchangePath+"?t="+bad, nil)
		if _, ok := ResolveCodePreviewTarget(req); ok {
			t.Fatalf("accepted %q", bad)
		}
	}
	if _, ok := ResolveCodePreviewTarget(httptest.NewRequest(http.MethodGet, "http://studio.example.com/", nil)); ok {
		t.Fatal("non-preview host resolved")
	}
}

// Preview labels stay valid DNS labels (at most 63 characters) for every
// backend's container naming and every port, and differ per container/port.
func TestCodePreviewHostnameLabelBounded(t *testing.T) {
	docker := "astonish-session-" + strings.Repeat("a", 20) + "-0123456789ab" // the Docker shape: 50 characters
	k8s := "astn-sess-95e79f3d-005f-4367-9523-2abad66d5ccc-e7cb6899ab2f"
	seen := map[string]bool{}
	for _, c := range []string{docker, k8s, "short"} {
		for _, port := range []int{1, 80, 5173, 65535} {
			h := codePreviewHostname(c, port, "studio.example.com")
			label, rest, _ := strings.Cut(h, ".")
			if len(label) > 63 || rest != "studio.example.com" || !codePreviewLabelRE.MatchString(label) || !IsCodePreviewHost(strings.Replace(h, "studio.example.com", "localhost", 1)) {
				t.Errorf("%s:%d -> %q (label %d chars)", c, port, h, len(label))
			}
			if seen[h] {
				t.Errorf("collision %q", h)
			}
			seen[h] = true
		}
	}
	if len(docker) != 50 {
		t.Fatalf("docker shape %d", len(docker))
	}
}

// Old versions left untokened "<container>-<port>.<base>" aliases and a
// stored base domain; registering a Code preview retires both, and the
// legacy listing does not restore them.
func TestRetireLegacyCodePreviewRoutes(t *testing.T) {
	router := GetSubdomainRouter()
	const container = "astonish-session-legacy-0123456789ab"
	legacy := SubdomainHostname(container, 5173, "studio.example.com")
	token := codePreviewHostname(container, 5173, "studio.example.com")
	router.RegisterHost(legacy, container, "sess-legacy", 5173)
	router.RegisterTokenHost(token, container, "sess-legacy", 5173)
	t.Cleanup(func() { router.UnregisterAllForContainer(container) })

	retireLegacyCodePreviewRoutes(nil, container)
	if _, ok := router.LookupTarget(legacy); ok {
		t.Fatal("legacy untokened alias still routed")
	}
	if got, ok := router.LookupTarget(token); !ok || !got.RequireToken {
		t.Fatalf("token-gated preview removed: %+v %v", got, ok)
	}
}

// A higher generation from another replica is accepted and adopted, so
// older tokens are refused afterwards.
func TestPreviewGenerationCatchesUp(t *testing.T) {
	sid := "sess-gen-" + time.Now().Format("150405.000")
	old := issuePreviewToken(sid, testPreviewHost, "", time.Minute)
	RevokeCodePreviews(sid)
	newer := issuePreviewToken(sid, testPreviewHost, "", time.Minute)
	previewGenerations.Delete(sid) // the other replica never saw the pause
	if _, ok := verifyPreviewToken(newer, testPreviewHost); !ok {
		t.Fatal("higher generation refused")
	}
	if _, ok := verifyPreviewToken(old, testPreviewHost); ok {
		t.Fatal("older generation accepted after catching up")
	}
}

// previewGenStore is the durable sandbox-session row shared by "replicas".
type previewGenStore struct {
	store.SandboxSessionStore
	mu   sync.Mutex
	gens map[string]int64
}

func (s *previewGenStore) Get(_ context.Context, id string) (*store.SandboxSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g, ok := s.gens[id]
	if !ok {
		return nil, nil
	}
	return &store.SandboxSession{SessionID: id, PreviewGeneration: g}, nil
}
func (s *previewGenStore) BumpPreviewGeneration(_ context.Context, id string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gens[id]++
	return s.gens[id], nil
}

// A pause handled by one replica revokes preview links on every replica: the
// durable counter on the session row is bumped, and another replica (which
// never saw the pause locally) refuses the old cookie once its short cache
// expires. A deleted session (row gone) is refused too.
func TestPreviewRevocationAcrossReplicas(t *testing.T) {
	sid := "sess-durable-" + time.Now().Format("150405.000000000")
	st := &previewGenStore{gens: map[string]int64{sid: 0}}
	prev := codePreviewGenerationStore
	codePreviewGenerationStore = func(context.Context, string, string) store.SandboxSessionStore { return st }
	t.Cleanup(func() { codePreviewGenerationStore = prev })
	claims := previewClaims{Session: sid, Host: testPreviewHost, Org: "o", Team: "t"}
	old := issueScopedPreviewToken(claims, time.Minute)
	if _, ok := verifyPreviewToken(old, testPreviewHost); !ok {
		t.Fatal("fresh token refused")
	}
	// Replica A pauses.
	releaseCodePreviewsDurable(context.Background(), st, sid, "", false)
	// Replica B: no local revocation, stale cache entry expired.
	previewGenerations.Delete(sid)
	codePreviewDurableGens.Delete(sid)
	if _, ok := verifyPreviewToken(old, testPreviewHost); ok {
		t.Fatal("old cookie accepted on another replica after pause")
	}
	fresh := issueScopedPreviewToken(claims, time.Minute)
	if _, ok := verifyPreviewToken(fresh, testPreviewHost); !ok {
		t.Fatal("token issued after the pause refused")
	}
	st.mu.Lock()
	delete(st.gens, sid)
	st.mu.Unlock()
	codePreviewDurableGens.Delete(sid)
	if _, ok := verifyPreviewToken(fresh, testPreviewHost); ok {
		t.Fatal("token for a deleted session accepted")
	}
}

// A token bound to session A's host is not accepted for session B's host.
func TestPreviewTokenBoundToItsSessionHost(t *testing.T) {
	a := issuePreviewToken("sess-a", "cname-a-3000.localhost", "", time.Minute)
	if _, ok := verifyPreviewToken(a, "cname-b-3000.localhost"); ok {
		t.Fatal("token for session A accepted on session B's host")
	}
}
