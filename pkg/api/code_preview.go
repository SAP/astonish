package api

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// Code Cloud live previews. Every listening user port inside a cloud
// session container is registered on the SubdomainRouter as a token-gated
// host "<container>-<port>-preview.<previewDomain>" (one label under the base
// domain, so a single *.<domain> wildcard certificate and DNS record cover
// every preview). The Studio UI receives a
// short-lived signed URL; opening it on the preview host exchanges the token
// for a host-only HttpOnly cookie, and every later request (including
// WebSocket/HMR upgrades) must carry that cookie. Legacy (non-Code) subdomain
// hosts keep their historical unauthenticated behavior.

const (
	previewCookieName = "astonish_preview"
	// previewEmbedCookieName is the iframe variant: the Preview tab embeds a
	// different site (*.localhost) or host, where browsers neither
	// set nor send SameSite=Lax cookies. A SameSite=None; Secure; Partitioned
	// (CHIPS) cookie is allowed there and stays keyed to the Studio top-level
	// site. *.localhost counts as a secure context, so Secure works on http.
	previewEmbedCookieName = "astonish_preview_embed"
	previewExchangePath    = "/__astonish_preview"
	previewURLTokenTTL     = 10 * time.Minute
	previewCookieTTL       = 12 * time.Hour
)

var (
	previewKeyOnce sync.Once
	previewKey     []byte
)

// previewSigningKey returns the HMAC key for preview tokens. With a shared
// JWT secret (every API replica of a cluster has the same one) the key is
// derived from it, so a link minted by one replica is accepted by another;
// otherwise it is process-random and tokens do not survive a restart, which
// only forces a new exchange.
func previewSigningKey() []byte {
	previewKeyOnce.Do(func() {
		if secret := codePreviewSharedSecret(); secret != "" {
			mac := hmac.New(sha256.New, []byte(secret))
			mac.Write([]byte("astonish code preview token v1"))
			previewKey = mac.Sum(nil)
			return
		}
		previewKey = make([]byte, 32)
		if _, err := rand.Read(previewKey); err != nil {
			panic(fmt.Sprintf("preview key: %v", err))
		}
		slog.Warn("Code Cloud previews use a process-random signing key (no JWT secret): preview links work only on the replica that issued them")
	})
	return previewKey
}

// codePreviewSecret is the platform JWT secret installed at startup
// (SetCodePreviewSecret). It is resolved like the auth layer resolves it:
// storage.auth.jwt_secret first, then ASTONISH_JWT_SECRET.
var codePreviewSecret struct {
	sync.RWMutex
	value string
}

// SetCodePreviewSecret installs the cluster-wide secret preview tokens are
// derived from. Call it before serving; the key is fixed on first use.
func SetCodePreviewSecret(secret string) {
	codePreviewSecret.Lock()
	codePreviewSecret.value = strings.TrimSpace(secret)
	codePreviewSecret.Unlock()
}

// codePreviewSharedSecret is the cluster-wide JWT secret (replaced in tests).
var codePreviewSharedSecret = func() string {
	codePreviewSecret.RLock()
	v := codePreviewSecret.value
	codePreviewSecret.RUnlock()
	if v != "" {
		return v
	}
	return strings.TrimSpace(os.Getenv("ASTONISH_JWT_SECRET"))
}

type previewClaims struct {
	Session string `json:"s"`
	Host    string `json:"h"`
	User    string `json:"u"`
	// Org/Team scope the session for replicas that did not register the
	// preview host (see ResolveCodePreviewTarget).
	Org  string `json:"o,omitempty"`
	Team string `json:"t,omitempty"`
	// Container and Port name the preview target. The host label is a
	// bounded hash (see codePreviewHostname), so a replica that did not
	// register the host rebuilds the route from these signed fields.
	Container string `json:"c,omitempty"`
	Port      int    `json:"p,omitempty"`
	Gen       uint64 `json:"g"`
	Exp       int64  `json:"exp"`
}

// previewGenerations holds a per-session revocation counter. Pause and
// delete bump it, which invalidates every outstanding preview URL token and
// cookie for that session (tokens and cookies are bearer credentials on the
// preview host, where Studio auth cookies are not sent).
var previewGenerations sync.Map // sessionID -> *atomic.Uint64

func previewGeneration(sessionID string) uint64 {
	if v, ok := previewGenerations.Load(sessionID); ok {
		return v.(*atomic.Uint64).Load()
	}
	return 0
}

// observePreviewGeneration raises the local generation to gen.
func observePreviewGeneration(sessionID string, gen uint64) {
	if gen == 0 {
		return
	}
	v, _ := previewGenerations.LoadOrStore(sessionID, new(atomic.Uint64))
	g := v.(*atomic.Uint64)
	for cur := g.Load(); cur < gen && !g.CompareAndSwap(cur, gen); cur = g.Load() {
	}
}

// RevokeCodePreviews invalidates all preview tokens/cookies of a session on
// this replica. Pause also bumps the durable counter on the session row
// (releaseCodePreviews), which the other replicas read.
func RevokeCodePreviews(sessionID string) {
	v, _ := previewGenerations.LoadOrStore(sessionID, new(atomic.Uint64))
	v.(*atomic.Uint64).Add(1)
	codePreviewDurableGens.Delete(sessionID)
}

// previewGenerationBumper is the durable revocation counter (the session's
// sandbox row): *sandbox.SessionRegistry and the team session store.
type previewGenerationBumper interface {
	BumpPreviewGeneration(ctx context.Context, sessionID string) (int64, error)
}

// codePreviewGenerationStore resolves a team's sandbox session store for the
// durable preview generation (replaced in tests). Nil without a platform
// backend (personal mode: one process, the in-memory counter is enough).
var codePreviewGenerationStore = func(ctx context.Context, org, team string) store.SandboxSessionStore {
	if org == "" || team == "" {
		return nil
	}
	provider, ok := getPlatformBackend().(store.SandboxSessionProvider)
	if !ok || provider == nil {
		return nil
	}
	return provider.SandboxSessionsForTeam(ctx, org, team)
}

// codePreviewDurableTTL bounds how long a replica trusts its cached copy of a
// session's durable preview generation: a pause on another replica revokes
// links here within this time.
const codePreviewDurableTTL = 3 * time.Second

type codePreviewDurableGen struct {
	gen    uint64
	exists bool
	at     time.Time
}

var codePreviewDurableGens sync.Map // sessionID -> codePreviewDurableGen

// durablePreviewGeneration returns the session row's preview generation and
// whether the row exists. ok is false when no durable store is available.
func durablePreviewGeneration(ctx context.Context, org, team, sessionID string) (gen uint64, exists, ok bool) {
	if v, hit := codePreviewDurableGens.Load(sessionID); hit {
		if c := v.(codePreviewDurableGen); time.Since(c.at) < codePreviewDurableTTL {
			return c.gen, c.exists, true
		}
	}
	st := codePreviewGenerationStore(ctx, org, team)
	if st == nil {
		return 0, false, false
	}
	rec, err := st.Get(ctx, sessionID)
	if err != nil {
		return 0, false, false
	}
	c := codePreviewDurableGen{exists: rec != nil, at: time.Now()}
	if rec != nil && rec.PreviewGeneration > 0 {
		c.gen = uint64(rec.PreviewGeneration)
	}
	codePreviewDurableGens.Store(sessionID, c)
	return c.gen, c.exists, true
}

// currentPreviewGeneration is the highest of the local and durable counters.
// A durable store that no longer has the session (deleted) revokes it.
func currentPreviewGeneration(ctx context.Context, c previewClaims) (uint64, bool) {
	gen := previewGeneration(c.Session)
	if d, exists, ok := durablePreviewGeneration(ctx, c.Org, c.Team, c.Session); ok {
		if !exists {
			return 0, false
		}
		gen = max(gen, d)
	}
	return gen, true
}

func previewSign(payload []byte) []byte {
	mac := hmac.New(sha256.New, previewSigningKey())
	mac.Write(payload)
	return mac.Sum(nil)
}

// issuePreviewToken signs a token granting access to hostname for sessionID.
func issuePreviewToken(sessionID, hostname, userID string, ttl time.Duration) string {
	return issueScopedPreviewToken(previewClaims{Session: sessionID, Host: hostname, User: userID}, ttl)
}

// issueScopedPreviewToken signs c (session, host, user and tenant scope).
func issueScopedPreviewToken(c previewClaims, ttl time.Duration) string {
	c.Host = strings.ToLower(c.Host)
	c.Gen, _ = currentPreviewGeneration(context.Background(), c)
	c.Exp = time.Now().Add(ttl).Unix()
	payload, _ := json.Marshal(c)
	enc := base64.RawURLEncoding
	return enc.EncodeToString(payload) + "." + enc.EncodeToString(previewSign(payload))
}

// verifyPreviewToken checks signature, exact host binding, expiry and the
// session's revocation generation.
func verifyPreviewToken(tok, hostname string) (string, bool) {
	c, ok := parsePreviewToken(tok, hostname)
	return c.Session, ok
}

func parsePreviewToken(tok, hostname string) (previewClaims, bool) {
	var none previewClaims
	body, sig, found := strings.Cut(tok, ".")
	if !found || body == "" || sig == "" {
		return none, false
	}
	enc := base64.RawURLEncoding
	payload, err := enc.DecodeString(body)
	if err != nil {
		return none, false
	}
	gotSig, err := enc.DecodeString(sig)
	if err != nil || !hmac.Equal(gotSig, previewSign(payload)) {
		return none, false
	}
	var c previewClaims
	if err := json.Unmarshal(payload, &c); err != nil {
		return none, false
	}
	if c.Session == "" || c.Host != strings.ToLower(hostname) || time.Now().Unix() >= c.Exp {
		return none, false
	}
	// The revocation generation is durable on the session row (pause bumps
	// it on whichever replica handled it), cached here for a few seconds,
	// plus this replica's counter. A token minted by another replica may
	// carry a higher one: accept it and catch up. A lower one is refused,
	// and so is a session whose row is gone (deleted).
	current, live := currentPreviewGeneration(context.Background(), c)
	if !live || c.Gen < current {
		return none, false
	}
	observePreviewGeneration(c.Session, c.Gen)
	return c, true
}

// stripHostPort returns the lower-cased host without a port.
func stripHostPort(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.ToLower(strings.Trim(host, "[]"))
}

// previewDomain derives the preview base domain from the Studio request:
// loopback hosts use *.localhost (resolved to loopback by browsers, no DNS
// needed); any other host uses the Studio host itself, so previews are
// "<label>-preview.<host>" and a *.<host> wildcard certificate covers them.
func previewDomain(r *http.Request) string {
	if d := configuredPreviewDomain(); d != "" {
		return d
	}
	host := stripHostPort(r.Host)
	switch host {
	case "", "localhost", "127.0.0.1", "::1":
		return "localhost"
	}
	sharedPreviewDomainWarning.Do(func() {
		slog.Warn("Code Cloud previews share a site with Studio; set "+codePreviewEnvDomain+" to a dedicated domain",
			"component", "code-preview", "studio_host", host, "preview_hosts", "*-preview."+host)
	})
	return host
}

// sharedPreviewDomainWarning logs once when a non-loopback Studio serves
// previews under its own host (same site as Studio).
var sharedPreviewDomainWarning sync.Once

func previewScheme(r *http.Request) string {
	if isSecureRequest(r) {
		return "https"
	}
	return "http"
}

// previewBaseURL builds "<scheme>://<hostname>[:<studioPort>]/".
func previewBaseURL(r *http.Request, hostname string) string {
	u := previewScheme(r) + "://" + hostname
	if _, port, err := net.SplitHostPort(r.Host); err == nil && port != "" {
		u += ":" + port
	}
	return u + "/"
}

// codePreviewEnvDomain names the environment variable that moves previews
// to a dedicated base domain (for example "astonish-preview.example.com").
// Recommended for non-loopback deployments: preview code is untrusted and
// should not share a registrable domain (site) with Studio.
const codePreviewEnvDomain = "ASTONISH_CODE_PREVIEW_DOMAIN"

func configuredPreviewDomain() string {
	return strings.Trim(strings.ToLower(strings.TrimSpace(os.Getenv(codePreviewEnvDomain))), ".")
}

// codePreviewLabelSuffix ends every preview host's first label.
const codePreviewLabelSuffix = "-preview"

// codePreviewLabelRE matches the "<container>-<port>-preview" first label
// minted for Code Cloud previews (container names differ per backend).
var codePreviewLabelRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*-[0-9]{1,5}-preview$`)

// codePreviewLabelHashLen is the number of hex digits of the container hash
// in a preview label. Container names differ per backend and can be long
// (Docker: 50 characters), so the label carries a hash instead of the
// name: "p<16 hex>-<port>-preview" is at most 31 characters, well inside a
// DNS label's 63, for every backend and port.
const codePreviewLabelHashLen = 16

// codePreviewHostname is the preview host of a container port under domain.
func codePreviewHostname(container string, port int, domain string) string {
	sum := sha256.Sum256([]byte(container))
	return fmt.Sprintf("p%s-%d%s.%s", hex.EncodeToString(sum[:])[:codePreviewLabelHashLen], port, codePreviewLabelSuffix, domain)
}

// IsCodePreviewHost reports whether host has the shape of a Code Cloud
// preview host (whether or not it is currently registered): a
// "<container>-<port>-preview" label under the configured preview domain,
// localhost, or a Studio host this process issued previews under.
func IsCodePreviewHost(host string) bool {
	h := stripHostPort(host)
	label, rest, ok := strings.Cut(h, ".")
	if !ok || !codePreviewLabelRE.MatchString(label) {
		return false
	}
	if d := configuredPreviewDomain(); d != "" && rest == d {
		return true
	}
	if rest == "localhost" {
		return true
	}
	// A Studio host is only a preview domain once this process has issued
	// previews under it; a Studio whose own hostname happens to look like
	// "<name>-<n>-preview.<corp>" must stay reachable.
	_, issued := issuedPreviewDomains.Load(rest)
	return issued
}

// issuedPreviewDomains records the preview base domains this process has
// registered hosts under (see registerCodePreview).
var issuedPreviewDomains sync.Map // domain -> struct{}

func writePreviewPage(w http.ResponseWriter, status int, title, msg string) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	fmt.Fprintf(w, `<!doctype html><html><head><meta charset="utf-8"><title>%s</title></head>`+
		`<body style="font-family:system-ui,sans-serif;display:flex;align-items:center;justify-content:center;height:100vh;margin:0;color:#666">`+
		`<div style="text-align:center"><h2>%s</h2><p>%s</p></div></body></html>`,
		html.EscapeString(title), html.EscapeString(title), html.EscapeString(msg))
}

// ServeCodePreviewUnavailable answers requests for a preview host that is
// not (or no longer) registered, e.g. after the session was paused.
func ServeCodePreviewUnavailable(w http.ResponseWriter, _ *http.Request) {
	writePreviewPage(w, http.StatusServiceUnavailable, "Preview not running",
		"This preview is not running. Resume the session in Astonish Code and open it again.")
}

// ServeCodePreviewAccessRequired answers a preview host request that carries
// no valid preview token or cookie for that host.
func ServeCodePreviewAccessRequired(w http.ResponseWriter, _ *http.Request) {
	writePreviewPage(w, http.StatusForbidden, "Preview access required", "Open this preview from Astonish Code.")
}

// ServeCodePreview serves a token-gated Code Cloud preview host.
func ServeCodePreview(w http.ResponseWriter, r *http.Request, t SubdomainTarget) {
	host := stripHostPort(r.Host)
	if r.URL.Path == previewExchangePath {
		// The exchange URL carries a bearer token: never leak it via Referer.
		w.Header().Set("Referrer-Policy", "no-referrer")
		claims, ok := parsePreviewToken(r.URL.Query().Get("t"), host)
		if !ok || claims.Session != t.SessionID {
			writePreviewPage(w, http.StatusForbidden, "Preview link expired",
				"Open this preview from Astonish Code.")
			return
		}
		value := issueScopedPreviewToken(previewClaims{Session: claims.Session, Host: host, User: claims.User, Org: claims.Org, Team: claims.Team,
			Container: claims.Container, Port: claims.Port}, previewCookieTTL)
		http.SetCookie(w, &http.Cookie{
			Name:     previewCookieName,
			Value:    value,
			Path:     "/",
			MaxAge:   int(previewCookieTTL.Seconds()),
			HttpOnly: true,
			Secure:   isSecureRequest(r),
			SameSite: http.SameSiteLaxMode,
		})
		http.SetCookie(w, &http.Cookie{
			Name:        previewEmbedCookieName,
			Value:       value,
			Path:        "/",
			MaxAge:      int(previewCookieTTL.Seconds()),
			HttpOnly:    true,
			Secure:      true,
			SameSite:    http.SameSiteNoneMode,
			Partitioned: true,
		})
		w.Header().Set("Cache-Control", "no-store")
		// No Clear-Site-Data here: Chrome processes "cache" by sweeping the
		// whole HTTP cache, which stalls the iframe (blank) and new tabs for a
		// long time on a full profile. Freshness is handled by the
		// "no-cache" policy codePreviewRevalidate adds to proxied responses.
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if !hasValidPreviewCookie(r, host, t.SessionID) {
		writePreviewPage(w, http.StatusForbidden, "Preview access required", "Open this preview from Astonish Code.")
		return
	}
	stripPreviewCookie(r)
	serveCodePreviewProxy(w, r, t)
}

// serveCodePreviewProxy forwards to the container through the shared chat
// sandbox backend that created the session (its registry knows the session);
// it falls back to the legacy config-built backend when none is available.
func serveCodePreviewProxy(w http.ResponseWriter, r *http.Request, t SubdomainTarget) {
	pool, err := codeSandboxPool(r)
	if err != nil {
		ServeSubdomainProxy(w, r, t.SessionID, t.ContainerPort)
		return
	}
	backend := pool.GetBackend()
	if state, _ := backend.SessionState(r.Context(), t.SessionID); state != sandbox.SessionStateRunning {
		ServeCodePreviewUnavailable(w, r)
		return
	}
	codeTouchActivity(r, t.SessionID)
	dial := func() (net.Conn, error) {
		return dialCodePreviewPort(context.Background(), backend, t.SessionID, t.ContainerPort)
	}
	// The upstream is the session owner's own app, reached over a loopback
	// exec tunnel; forwarding metadata only makes apps that trust loopback
	// (an Astonish daemon in the session, for one) reject the request.
	for _, h := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Real-Ip"} {
		r.Header.Del(h)
	}
	codePreviewRewriteOrigin(r, t.ContainerPort)
	opts := subdomainProxyOptions{noForwarded: true, modifyResponse: codePreviewFraming(stripHostPort(r.Host))}
	serveSubdomainProxyOpts(w, r, t.ContainerPort, dial, codePreviewRevalidate{codePreviewTransport(t.SessionID, t.ContainerPort, dial)}, opts)
}

// codePreviewRewriteOrigin makes the app's own requests same-origin
// upstream. The proxy sends Host 127.0.0.1:<port>, so an app that checks
// Origin (CSRF guards; an Astonish daemon in the session requires a local
// origin) would reject its own pages' requests whose Origin is the preview
// host. Only an Origin/Referer on this exact preview host is rewritten to
// http://127.0.0.1:<port>; other origins pass unchanged, so the app's
// cross-site checks still apply.
func codePreviewRewriteOrigin(r *http.Request, port int) {
	scheme := previewScheme(r)
	self := scheme + "://" + r.Host
	upstream := "http://127.0.0.1:" + strconv.Itoa(port)
	if o := r.Header.Get("Origin"); o != "" && strings.EqualFold(o, self) {
		r.Header.Set("Origin", upstream)
	}
	if ref := r.Header.Get("Referer"); ref != "" {
		if len(ref) >= len(self) && strings.EqualFold(ref[:len(self)], self) && (len(ref) == len(self) || ref[len(self)] == '/' || ref[len(self)] == '?') {
			r.Header.Set("Referer", upstream+ref[len(self):])
		}
	}
}

// codePreviewStudioOrigins records, per preview hostname, the Studio
// origins that embed it in the Preview tab (set when Studio lists ports).
var codePreviewStudioOrigins sync.Map // hostname -> string (space-separated origins)

// codePreviewStudioOriginsFor is the frame-ancestors source list for a
// Studio request: its own origin, plus the other loopback spellings of it.
func codePreviewStudioOriginsFor(r *http.Request) string {
	scheme := previewScheme(r)
	host, port, err := net.SplitHostPort(r.Host)
	if err != nil {
		host, port = r.Host, ""
	}
	withPort := func(h string) string {
		if port == "" {
			return scheme + "://" + h
		}
		return scheme + "://" + net.JoinHostPort(h, port)
	}
	switch strings.ToLower(strings.Trim(host, "[]")) {
	case "localhost", "127.0.0.1", "::1":
		return withPort("localhost") + " " + withPort("127.0.0.1") + " " + withPort("::1")
	}
	return withPort(host)
}

// codePreviewFraming lets the Studio Preview tab embed the app: apps often
// send X-Frame-Options or CSP frame-ancestors (an Astonish daemon sends
// SAMEORIGIN), which makes the browser refuse the cross-origin iframe.
// Their framing rules are replaced by frame-ancestors for the Studio
// origins only, so no other site can frame the preview. Until Studio has
// listed the host (e.g. right after a daemon restart) responses are left
// unchanged.
func codePreviewFraming(hostname string) func(*http.Response) error {
	return func(resp *http.Response) error {
		v, ok := codePreviewStudioOrigins.Load(hostname)
		if !ok {
			return nil
		}
		resp.Header.Del("X-Frame-Options")
		var kept []string
		for _, policy := range resp.Header.Values("Content-Security-Policy") {
			if p := codeCSPWithoutFrameAncestors(policy); p != "" {
				kept = append(kept, p)
			}
		}
		resp.Header.Del("Content-Security-Policy")
		for _, p := range kept {
			resp.Header.Add("Content-Security-Policy", p)
		}
		resp.Header.Add("Content-Security-Policy", "frame-ancestors "+v.(string))
		return nil
	}
}

// codeCSPWithoutFrameAncestors drops frame-ancestors directives from a CSP.
func codeCSPWithoutFrameAncestors(policy string) string {
	var out []string
	for _, d := range strings.Split(policy, ";") {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		if name, _, _ := strings.Cut(d, " "); strings.EqualFold(name, "frame-ancestors") {
			continue
		}
		out = append(out, d)
	}
	return strings.Join(out, "; ")
}

// codePreviewRevalidate makes the browser revalidate preview responses that
// carry no explicit caching policy. Static dev servers (python http.server,
// busybox httpd, …) send only Last-Modified, so browsers apply heuristic
// freshness and keep serving the old page inside the Preview iframe after the
// agent edits a file. "no-cache" still allows 304 revalidation, so unchanged
// files cost one round trip; responses that set Cache-Control (hashed build
// assets, dev servers with their own policy) are left untouched.
type codePreviewRevalidate struct{ next http.RoundTripper }

func (c codePreviewRevalidate) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := c.next.RoundTrip(req)
	if err != nil || resp == nil {
		return resp, err
	}
	if resp.Header.Get("Cache-Control") == "" && resp.Header.Get("Expires") == "" {
		resp.Header.Set("Cache-Control", "no-cache")
	}
	return resp, nil
}

// codePreviewIdleTimeout bounds how long an idle upstream connection (and
// its exec tunnel inside the container) is kept for reuse.
const codePreviewIdleTimeout = 30 * time.Second

type codePreviewTransportKey struct {
	session string
	port    int
}

// codePreviewTransports keeps one Transport per (session, port) so keep-alive
// connections — each backed by an exec tunnel — are pooled, reused and closed
// after codePreviewIdleTimeout instead of leaking with a per-request
// Transport. Pause/delete close them (closeCodePreviewTransports).
var codePreviewTransports sync.Map // codePreviewTransportKey -> *http.Transport

func codePreviewTransport(sessionID string, port int, dial func() (net.Conn, error)) *http.Transport {
	key := codePreviewTransportKey{sessionID, port}
	if v, ok := codePreviewTransports.Load(key); ok {
		return v.(*http.Transport)
	}
	tr := &http.Transport{
		DialContext:         func(context.Context, string, string) (net.Conn, error) { return dial() },
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     codePreviewIdleTimeout,
	}
	actual, loaded := codePreviewTransports.LoadOrStore(key, tr)
	if loaded {
		tr.CloseIdleConnections()
	}
	return actual.(*http.Transport)
}

// closeCodePreviewTransports drops pooled upstream connections of a session
// (all ports, or one port when port > 0).
func closeCodePreviewTransports(sessionID string, port int) {
	codePreviewTransports.Range(func(k, v any) bool {
		key := k.(codePreviewTransportKey)
		if key.session == sessionID && (port <= 0 || key.port == port) {
			codePreviewTransports.Delete(k)
			v.(*http.Transport).CloseIdleConnections()
		}
		return true
	})
}

// releaseCodePreviews unregisters every preview host of a session's
// container, closes pooled upstream connections and revokes all
// outstanding tokens/cookies. Used by pause and delete. On delete the
// revocation counter is dropped too: the hosts are gone and session IDs are
// never reused, so no token can become valid again.
func releaseCodePreviews(sessionID, container string, deleted bool) {
	releaseCodePreviewsDurable(context.Background(), nil, sessionID, container, deleted)
}

// releaseCodePreviewsDurable also bumps the durable counter on the session
// row (gens), so every replica refuses the old tokens and cookies, not only
// this one. Deleted sessions need no bump: their row is gone, which revokes.
func releaseCodePreviewsDurable(ctx context.Context, gens previewGenerationBumper, sessionID, container string, deleted bool) {
	if container != "" {
		GetSubdomainRouter().UnregisterAllForContainer(container)
	}
	closeCodePreviewTransports(sessionID, 0)
	codePreviewDurableGens.Delete(sessionID)
	if deleted {
		previewGenerations.Delete(sessionID)
		return
	}
	RevokeCodePreviews(sessionID)
	if gens != nil {
		if gen, err := gens.BumpPreviewGeneration(ctx, sessionID); err != nil {
			slog.Warn("code preview: durable revocation", "session", sessionID, "error", err)
		} else {
			observePreviewGeneration(sessionID, uint64(gen))
		}
	}
}

// dialCodePreviewPort opens a byte stream to 127.0.0.1:port inside the
// session. Managed sessions use the backend's trusted relay; otherwise an
// exec tunnel is used that prefers socat and falls back to bash /dev/tcp so
// previews work in images without socat. Tunnel stderr is discarded so
// diagnostics never corrupt the proxied stream.
func dialCodePreviewPort(ctx context.Context, backend sandbox.Backend, sessionID string, port int) (net.Conn, error) {
	if trusted, ok := backend.(sandbox.SessionPortDialer); ok {
		conn, err := trusted.DialSessionPortTrusted(ctx, sessionID, port)
		if err == nil {
			return conn, nil
		}
		if !errors.Is(err, sandbox.ErrComputeContainmentUnsupported) {
			return nil, fmt.Errorf("dial preview port %d: %w", port, err)
		}
	}
	stream, err := backend.ExecStreaming(ctx, sessionID, sandbox.ExecStreamSpec{
		Command: []string{"sh", "-c", codePreviewTunnelScript(port)},
	})
	if err != nil {
		return nil, fmt.Errorf("dial preview port %d: %w", port, err)
	}
	return sandbox.NewExecStreamConn(stream, sessionID, port), nil
}

func codePreviewTunnelScript(port int) string {
	return fmt.Sprintf("if command -v socat >/dev/null 2>&1; then exec socat STDIO TCP:127.0.0.1:%[1]d 2>/dev/null; "+
		"else exec bash -c 'exec 3<>/dev/tcp/127.0.0.1/%[1]d || exit 1; cat <&3 & cat >&3; wait' 2>/dev/null; fi", port)
}

// hasValidPreviewCookie accepts either the top-level (Lax) or the embed
// (None/Partitioned) cookie when it is bound to this host and session.
func hasValidPreviewCookie(r *http.Request, host, sessionID string) bool {
	for _, c := range r.Cookies() {
		if c.Name != previewCookieName && c.Name != previewEmbedCookieName {
			continue
		}
		if sid, ok := verifyPreviewToken(c.Value, host); ok && sid == sessionID {
			return true
		}
	}
	return false
}

// stripPreviewCookie removes the preview cookies before forwarding so the
// container app never sees the access token.
func stripPreviewCookie(r *http.Request) {
	cookies := r.Cookies()
	r.Header.Del("Cookie")
	var kept []string
	for _, c := range cookies {
		if c.Name != previewCookieName && c.Name != previewEmbedCookieName {
			kept = append(kept, c.Name+"="+c.Value)
		}
	}
	if len(kept) > 0 {
		r.Header.Set("Cookie", strings.Join(kept, "; "))
	}
}

// parseListeningPorts extracts LISTEN (state 0A) local ports from the
// concatenated contents of /proc/net/tcp and /proc/net/tcp6, deduplicated
// and sorted.
func parseListeningPorts(raw string) []int {
	seen := map[int]bool{}
	sc := bufio.NewScanner(strings.NewReader(raw))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 4 || f[3] != "0A" {
			continue
		}
		i := strings.LastIndex(f[1], ":")
		if i < 0 {
			continue
		}
		p, err := strconv.ParseUint(f[1][i+1:], 16, 16)
		if err != nil || p == 0 {
			continue
		}
		seen[int(p)] = true
	}
	out := make([]int, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Ints(out)
	return out
}

// codeCloudReservedPort reports ports used by in-container infrastructure
// (SSH, VNC/KasmVNC, noVNC, CDP, file service) or privileged ports, which
// are never offered as previews. Port 80 is allowed.
func codeCloudReservedPort(p int) bool {
	switch {
	case p == 80:
		return false
	case p < 1024:
		return true
	case p >= 5900 && p <= 5999:
		return true
	}
	switch p {
	case 6080, 6901, 9222, 9223, 9394:
		return true
	}
	return false
}

// codeUserPorts returns the user-facing listening ports from raw proc data.
func codeUserPorts(raw string) []int {
	var out []int
	for _, p := range parseListeningPorts(raw) {
		if !codeCloudReservedPort(p) {
			out = append(out, p)
		}
	}
	return out
}

// CodePreviewPort is one detected preview in the ports response.
type CodePreviewPort struct {
	Port       int    `json:"port"`
	URL        string `json:"url"`
	PreviewURL string `json:"previewUrl"`
}

// registerCodePreview records the exposed port and registers the
// token-gated host, returning the API view.
func registerCodePreview(r *http.Request, container, sessionID string, port int) CodePreviewPort {
	domain := previewDomain(r)
	issuedPreviewDomains.Store(domain, struct{}{})
	hostname := codePreviewHostname(container, port, domain)
	router := GetSubdomainRouter()
	// Registry writes only when the route is new: polling must stay
	// side-effect free once a port is known.
	if t, ok := router.LookupTarget(hostname); !ok || !t.RequireToken || t.SessionID != sessionID || t.ContainerPort != port {
		if reg, err := sandboxSessionRegistryForRequest(r); err == nil && reg != nil {
			if _, err := reg.ExposePort(container, port); err != nil {
				slog.Warn("code preview expose port", "container", container, "port", port, "error", err)
			}
			// Code previews are token-gated: retire any untokened alias an
			// older version left for this container (see
			// retireLegacyCodePreviewRoutes).
			retireLegacyCodePreviewRoutes(reg, container)
		}
		router.RegisterTokenHost(hostname, container, sessionID, port)
	}
	codePreviewStudioOrigins.Store(hostname, codePreviewStudioOriginsFor(r))
	base := previewBaseURL(r, hostname)
	claims := previewClaims{Session: sessionID, Host: hostname, User: effectiveUserID(r), Container: container, Port: port}
	if tc := store.TenantContextFrom(r.Context()); tc != nil {
		claims.Org, claims.Team = tc.OrgSlug, tc.TeamSlug
	}
	tok := issueScopedPreviewToken(claims, previewURLTokenTTL)
	return CodePreviewPort{Port: port, URL: base, PreviewURL: base + strings.TrimPrefix(previewExchangePath, "/") + "?t=" + tok}
}

// retireLegacyCodePreviewRoutes removes what older versions left for a Code
// session's container: they registered previews as untokened
// "<container>-<port>.<base>" hosts and persisted the base domain, which the
// legacy sandbox listing re-registers (without the preview token check)
// after a restart. Code previews are token-gated only, so both go: the
// stored base domain and every untokened route of the container.
func retireLegacyCodePreviewRoutes(reg *sandbox.SessionRegistry, container string) {
	if reg != nil && reg.GetBaseDomain(container) != "" {
		if err := reg.SetBaseDomain(container, ""); err != nil {
			slog.Warn("code preview: clear legacy base domain", "container", container, "error", err)
		}
	}
	if n := GetSubdomainRouter().UnregisterUntokenedForContainer(container); n > 0 {
		slog.Info("code preview: retired legacy untokened routes", "container", container, "routes", n)
	}
}

// pruneCodePreviews unregisters preview hosts of the container whose port is
// no longer listening, closing their pooled upstream connections.
func pruneCodePreviews(r *http.Request, container, sessionID string, listening []int) {
	keep := make(map[int]bool, len(listening))
	for _, p := range listening {
		keep[p] = true
	}
	router := GetSubdomainRouter()
	for port, host := range router.ListForContainer(container) {
		if keep[port] {
			continue
		}
		if t, ok := router.LookupTarget(host); !ok || !t.RequireToken {
			continue // legacy (non-Code) routes are not managed here
		}
		router.UnregisterHost(host)
		codePreviewStudioOrigins.Delete(host)
		closeCodePreviewTransports(sessionID, port)
		if reg, err := sandboxSessionRegistryForRequest(r); err == nil && reg != nil {
			if _, err := reg.UnexposePort(container, port); err != nil {
				slog.Warn("code preview unexpose port", "container", container, "port", port, "error", err)
			}
		}
	}
}

// ResolveCodePreviewTarget serves preview hosts this replica did not
// register. Behind a load balancer the Preview link (minted by the replica
// that listed the ports) may reach another API replica; the signed token or
// cookie names the session and its tenant, and the host names the container
// and port, so the route is rebuilt and registered here. Nothing unsigned is
// trusted.
func ResolveCodePreviewTarget(r *http.Request) (SubdomainTarget, bool) {
	host := stripHostPort(r.Host)
	if !IsCodePreviewHost(host) {
		return SubdomainTarget{}, false
	}
	var claims previewClaims
	ok := false
	if r.URL.Path == previewExchangePath {
		claims, ok = parsePreviewToken(r.URL.Query().Get("t"), host)
	}
	if !ok {
		for _, c := range r.Cookies() {
			if c.Name != previewCookieName && c.Name != previewEmbedCookieName {
				continue
			}
			if claims, ok = parsePreviewToken(c.Value, host); ok {
				break
			}
		}
	}
	if !ok {
		return SubdomainTarget{}, false
	}
	// The token is bound to this exact host; the target it names must be the
	// one the host was minted for.
	container, port := claims.Container, claims.Port
	_, domain, _ := strings.Cut(host, ".")
	if container == "" || port < 1 || port > 65535 || codePreviewHostname(container, port, domain) != host {
		return SubdomainTarget{}, false
	}
	if claims.Org != "" || claims.Team != "" {
		if pool, err := codeSandboxPoolCtx(r.Context()); err == nil {
			pool.SetSessionScope(claims.Session, claims.Org, claims.Team)
		}
	}
	GetSubdomainRouter().RegisterTokenHost(host, container, claims.Session, port)
	return SubdomainTarget{ContainerName: container, SessionID: claims.Session, ContainerPort: port, RequireToken: true}, true
}
