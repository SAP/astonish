package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Code Cloud preview (Desktop P6b). The platform serves a session's app port
// on its own preview host (p<hash>-<port>-preview.<domain>), opened by a
// token exchange that sets the astonish_preview cookie on that host
// (pkg/api/code_preview.go). The webview cannot hold that cookie (macOS
// WebKit blocks third-party iframe cookies) and must never see it, so the
// engine serves every preview on its own loopback address:
//
//	POST /local/v1/code-previews {sessionId, port} (engine token)
//	     -> {url: "http://127.0.0.1:<lp>/__astonish/enter?k=<key>", origin: "http://127.0.0.1:<lp>", port: <lp>}
//	http://127.0.0.1:<lp>/...  (no engine token; loopback Host; request gate below)
//	     -> https://p<hash>-<port>-preview.<domain>/... with the engine's preview cookie
//
// The engine reads the preview address from the platform's
// /api/code/sessions/<id>/ports itself (it never trusts a URL sent by the
// webview), does the exchange and keeps the cookie. The app runs at the
// root of the local address, so absolute paths, its own cookies and its
// WebSockets (live reload) work. A listener binds 127.0.0.1 only, accepts
// only its own loopback Host, closes after previewIdle without activity,
// on every sign-in change and on engine shutdown; at most previewMax are
// open (the least recently used is closed).
//
// # Request gate
//
// Threat: the listener attaches the engine's preview cookie to whatever
// reaches it, so any web page open in any of the user's browsers could
// send cross-site requests (form POSTs, <img>, fetch no-cors, top-level
// navigations, WebSockets) to http://127.0.0.1:<lp>/ and act on the
// session's app as the user. A Host check alone does not stop that (the
// browser sends the right Host).
//
// A cookie gate (set a local cookie at entry, require it afterwards) cannot
// work here: the pane's iframe is itself cross-site from the app's document
// (tauri://localhost) and macOS WebKit blocks third-party cookies, so the
// iframe would never send it back. Instead the gate relies on Fetch
// Metadata, which browsers set themselves and a web page cannot forge or
// suppress. After the Host allowlist, a request passes only if one of:
//
//  1. It is a WebSocket upgrade whose Origin is exactly the listener's own
//     origin (http://127.0.0.1:<lp> or http://localhost:<lp>). Any other or
//     missing Origin is refused (a page elsewhere sends its own Origin).
//  2. It is not an upgrade and Sec-Fetch-Site is "same-origin" (the
//     preview's own documents and their subresources), or "none" (a
//     navigation the user typed, bookmarked or reloaded; a web page cannot
//     produce it); an Origin header, when present, must be the listener's.
//     Note another 127.0.0.1 port is "same-site", not "same-origin", and is
//     refused.
//  3. It is GET /__astonish/enter?k=<key> with the listener's 256-bit
//     random key (constant-time compare). The engine answers it itself
//     (never proxied) with a tiny no-store page whose hash-pinned inline
//     script does location.replace('/'): that navigation is initiated by
//     the now same-origin document, so it carries Sec-Fetch-Site:
//     same-origin and passes rule 2. The key is only handed to the webview
//     (POST /local/v1/code-previews, engine token) and is never logged.
//
// Everything else (cross-site, same-site, missing Sec-Fetch-Site without
// the entry) is refused with 403 "Open this preview from Astonish": the
// gate fails closed. Residual risk: a non-browser local process (e.g. of
// another OS user on the machine) can forge any header and reach the
// listener, the same exposure as any local dev server on 127.0.0.1.
//
// # Cookies
//
// Every preview listener is a distinct origin but shares the browser's
// 127.0.0.1 cookie jar with every other preview (cookies ignore ports),
// and WKWebView likely blocks the app's own cookies in the third-party
// iframe anyway. So each listener keeps a server-side cookie jar
// (net/http/cookiejar, keyed to the upstream preview origin): upstream
// Set-Cookie headers are stored in it (and still relayed, Domain
// stripped, so JS-readable cookies keep working where the browser allows
// them) and replayed upstream, overriding a same-named cookie the client
// sent. The jar is dropped with the listener. Residual: cookies the app's
// JS reads or writes through document.cookie still live in the browser's
// shared 127.0.0.1 jar.
const (
	pathCodePreviews       = "/local/v1/code-previews"
	previewCookie          = "astonish_preview"
	previewExchange        = "/__astonish_preview"
	previewBodyPeekLimit   = 64 << 10
	previewHeaderTimeout   = 30 * time.Second
	previewReadHeaderLimit = 10 * time.Second
	// previewEnterPath is the engine-answered entry route of a listener.
	previewEnterPath = "/__astonish/enter"
	// previewEnterScript is the entry page's only script (its hash pins it
	// in the page's CSP).
	previewEnterScript = "location.replace('/')"
	previewRefused     = "Open this preview from Astonish"
)

var (
	// previewMax, previewIdle and previewReapEvery are variables for tests.
	previewMax       = 16
	previewIdle      = 15 * time.Minute
	previewReapEvery = time.Minute

	previewHostRe = regexp.MustCompile(`^p[0-9a-f]{16}-[0-9]{1,5}-preview$`)

	errPreviewRetry = errors.New("preview access re-exchanged")

	previewEnterPage = "<!doctype html><html><head><meta charset=\"utf-8\"><title>Preview</title><script>" +
		previewEnterScript + "</script></head><body></body></html>"
	previewEnterHash = func() string {
		sum := sha256.Sum256([]byte(previewEnterScript))
		return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	}()
)

// previewKey identifies one preview listener.
type previewKey struct {
	platformURL, team, sessionID string
	port                         int
}

// previewListener serves one preview on 127.0.0.1:<localPort>.
type previewListener struct {
	key       previewKey
	localPort int
	ln        net.Listener
	srv       *http.Server
	ctx       context.Context
	cancel    context.CancelFunc
	transport *http.Transport
	// entryKey is the 64-hex key of the entry route (never logged).
	entryKey string
	// jar holds the app's cookies for the upstream origin (jarURL).
	jar    http.CookieJar
	jarURL *url.URL

	mu sync.Mutex
	// target is the preview host's origin (scheme://host[:port]).
	target *url.URL
	cookie string
	// lastActive and inflight drive the idle close; an open WebSocket is
	// an in-flight request for as long as it lasts.
	lastActive time.Time
	inflight   int
	closed     bool
}

// previewManager owns the preview listeners.
type previewManager struct {
	s *server

	mu        sync.Mutex
	listeners map[previewKey]*previewListener
	// exchangeMu serialises re-exchanges.
	exchangeMu sync.Mutex
}

func newPreviewManager(s *server) *previewManager {
	return &previewManager{s: s, listeners: map[previewKey]*previewListener{}}
}

// previewError is a preview request failure answered to the webview.
type previewError struct {
	status int
	code   GatewayError
	msg    string
	scope  string
}

func (e *previewError) Error() string { return e.msg }

func writePreviewError(w http.ResponseWriter, err error) {
	var pe *previewError
	if !errors.As(err, &pe) {
		writeGatewayError(w, http.StatusBadGateway, GatewayUnreachable, "could not open the preview")
		return
	}
	switch {
	case pe.scope != "":
		writeMissingScope(w, familyByScope(pe.scope))
	case pe.code != "":
		writeGatewayError(w, pe.status, pe.code, pe.msg)
	default:
		writeError(w, pe.status, pe.msg)
	}
}

// handleCodePreview opens (or reuses) the loopback listener of a Code Cloud
// session's app port (engine token).
func (s *server) handleCodePreview(w http.ResponseWriter, r *http.Request) {
	var body struct {
		SessionID string `json:"sessionId"`
		Port      int    `json:"port"`
	}
	if !decodeJSONBody(w, r, 4<<10, &body) {
		return
	}
	if !vncSessionRe.MatchString(body.SessionID) {
		writeError(w, http.StatusBadRequest, "invalid sessionId")
		return
	}
	if body.Port < 1 || body.Port > 65535 {
		writeError(w, http.StatusBadRequest, "invalid port")
		return
	}
	info, team, ok := s.checkPlatformRequest(w, r, "code", body.SessionID)
	if !ok {
		return
	}
	key := previewKey{platformURL: info.URL, team: team, sessionID: body.SessionID, port: body.Port}
	pl, err := s.previews.open(r.Context(), key)
	if err != nil {
		writePreviewError(w, err)
		return
	}
	origin := fmt.Sprintf("http://127.0.0.1:%d", pl.localPort)
	writeJSON(w, http.StatusOK, map[string]any{
		"url":    origin + previewEnterPath + "?k=" + pl.entryKey,
		"origin": origin,
		"port":   pl.localPort,
	})
}

// previewPortsAnswer is the platform's GET /api/code/sessions/{id}/ports
// (web/src/api/code.ts CodePortsResponse).
type previewPortsAnswer struct {
	Status string `json:"status"`
	Ports  []struct {
		Port       int    `json:"port"`
		URL        string `json:"url"`
		PreviewURL string `json:"previewUrl"`
	} `json:"ports"`
}

// previewAddress reads the session's ports from the platform (bearer and
// team; one refresh after a rejected token) and returns the validated
// exchange URL of port.
func (s *server) previewAddress(ctx context.Context, key previewKey) (*url.URL, error) {
	m := s.platform
	platformURL, token, err := m.accessToken(ctx)
	if err != nil {
		switch {
		case errors.Is(err, errPlatformNotConnected):
			return nil, &previewError{status: http.StatusConflict, code: GatewayNotConnected, msg: err.Error()}
		case errors.Is(err, errPlatformExpired):
			return nil, &previewError{status: http.StatusUnauthorized, code: GatewayExpired, msg: err.Error()}
		}
		return nil, &previewError{status: http.StatusBadGateway, code: GatewayUnreachable, msg: "could not refresh the platform sign-in"}
	}
	if platformURL != key.platformURL {
		return nil, &previewError{status: http.StatusConflict, code: GatewayNotConnected, msg: "the platform sign-in changed"}
	}
	target := platformURL + codePrefix + "sessions/" + url.PathEscape(key.sessionID) + "/ports"
	var resp *http.Response
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return nil, &previewError{status: http.StatusBadGateway, code: GatewayUnreachable, msg: "could not reach " + hostOf(platformURL)}
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json")
		if key.team != "" {
			req.Header.Set("X-Astonish-Team", key.team)
		}
		resp, err = m.gatewayClient.Do(req)
		if err != nil {
			return nil, &previewError{status: http.StatusBadGateway, code: GatewayUnreachable, msg: "could not reach " + hostOf(platformURL)}
		}
		if attempt == 0 && tokenRejected(resp) {
			_ = resp.Body.Close()
			var rerr error
			if _, token, rerr = m.refreshAfterReject(ctx, token); rerr != nil {
				return nil, &previewError{status: http.StatusUnauthorized, code: GatewayExpired, msg: errPlatformExpired.Error()}
			}
			continue
		}
		break
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusOK:
	case scopeRefused(resp, "code"):
		return nil, &previewError{status: http.StatusForbidden, scope: "code"}
	case resp.StatusCode == http.StatusNotFound:
		return nil, &previewError{status: http.StatusNotFound, msg: "session not found"}
	case resp.StatusCode == http.StatusUnauthorized:
		return nil, &previewError{status: http.StatusUnauthorized, code: GatewayExpired, msg: errPlatformExpired.Error()}
	default:
		log.Printf("desktop-engine: code preview ports for a session -> %d", resp.StatusCode)
		return nil, &previewError{status: http.StatusBadGateway, msg: "could not read the session's ports"}
	}
	var ans previewPortsAnswer
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&ans); err != nil {
		return nil, &previewError{status: http.StatusBadGateway, msg: "could not read the session's ports"}
	}
	for _, p := range ans.Ports {
		if p.Port != key.port {
			continue
		}
		u, reason := checkPreviewURL(p.PreviewURL, platformURL)
		if u == nil {
			log.Printf("desktop-engine: code preview address refused (port %d): %s", key.port, reason)
			return nil, &previewError{status: http.StatusBadGateway, msg: "unexpected preview address"}
		}
		return u, nil
	}
	return nil, &previewError{status: http.StatusNotFound, msg: "that app is not running"}
}

// validPreviewURL checks a platform-supplied exchange URL: https (or http
// when the platform is http), a p<16 hex>-<port>-preview first host label,
// no user info, the exchange path and a t query.
func validPreviewURL(raw, platformURL string) (*url.URL, bool) {
	u, _ := checkPreviewURL(raw, platformURL)
	return u, u != nil
}

var previewLabelSafeRe = regexp.MustCompile(`^[a-z0-9-]{1,63}$`)

// checkPreviewURL is validPreviewURL with the refusal reason, which names
// at most the host's first label (never the token or the full URL).
func checkPreviewURL(raw, platformURL string) (*url.URL, string) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, "unparsable address"
	}
	if u.User != nil {
		return nil, "user info"
	}
	if u.Opaque != "" || u.Fragment != "" {
		return nil, "opaque or fragment"
	}
	pu, err := url.Parse(platformURL)
	if err != nil {
		return nil, "unparsable platform address"
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && pu.Scheme == "http":
	default:
		return nil, "scheme not allowed"
	}
	host := strings.ToLower(u.Hostname())
	label, rest, ok := strings.Cut(host, ".")
	if !ok || rest == "" || !previewHostRe.MatchString(label) {
		if previewLabelSafeRe.MatchString(label) {
			return nil, "host label " + strconv.Quote(label)
		}
		return nil, "host label invalid"
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return nil, "invalid port"
		}
	}
	if u.Path != previewExchange {
		return nil, "not the exchange path"
	}
	if u.Query().Get("t") == "" {
		return nil, "no token"
	}
	return u, ""
}

// previewTransport builds the listener's transport: the preview host is
// dialled at its own address, except a *.localhost host, which is dialled
// at the platform's host:port (a local platform); TLS uses the preview
// host as ServerName. Redirects are never followed (a Transport does not
// follow them; the proxy relays them).
func (s *server) previewTransport(target *url.URL, platformURL string) *http.Transport {
	var tr *http.Transport
	if gt, ok := s.platform.gatewayClient.Transport.(*http.Transport); ok {
		tr = gt.Clone()
	} else {
		tr = http.DefaultTransport.(*http.Transport).Clone()
	}
	tr.ResponseHeaderTimeout = previewHeaderTimeout
	// HTTP/1.1 only: the app's WebSockets are plain upgrades.
	tr.ForceAttemptHTTP2 = false
	tr.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	if tr.TLSClientConfig == nil {
		tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	tr.TLSClientConfig.NextProtos = nil
	tr.TLSClientConfig.ServerName = target.Hostname()
	var platformAddr string
	if pu, err := url.Parse(platformURL); err == nil {
		port := pu.Port()
		if port == "" {
			port = "443"
			if pu.Scheme == "http" {
				port = "80"
			}
		}
		platformAddr = net.JoinHostPort(pu.Hostname(), port)
	}
	d := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	tr.Proxy = nil
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err == nil && strings.HasSuffix(strings.ToLower(host), ".localhost") && platformAddr != "" {
			addr = platformAddr
		}
		return d.DialContext(ctx, network, addr)
	}
	return tr
}

// exchangePreview opens the preview with its exchange URL and returns the
// preview cookie (never logged, never sent to the client).
func exchangePreview(ctx context.Context, tr http.RoundTripper, exchange *url.URL) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, previewHeaderTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, exchange.String(), nil)
	if err != nil {
		return "", err
	}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, previewBodyPeekLimit))
	if resp.StatusCode != http.StatusFound {
		return "", fmt.Errorf("preview exchange answered %d", resp.StatusCode)
	}
	for _, c := range resp.Cookies() {
		if c.Name == previewCookie && c.Value != "" {
			return c.Value, nil
		}
	}
	return "", errors.New("preview exchange set no cookie")
}

var errPreviewExchange = &previewError{status: http.StatusBadGateway, msg: "could not open the preview"}

// open returns the live listener of key, or creates one after reading the
// preview address and exchanging its token.
func (pm *previewManager) open(ctx context.Context, key previewKey) (*previewListener, error) {
	if pl := pm.live(key); pl != nil {
		return pl, nil
	}
	exchange, err := pm.s.previewAddress(ctx, key)
	if err != nil {
		return nil, err
	}
	target := &url.URL{Scheme: exchange.Scheme, Host: exchange.Host}
	tr := pm.s.previewTransport(target, key.platformURL)
	cookie, err := exchangePreview(ctx, tr, exchange)
	if err != nil {
		tr.CloseIdleConnections()
		log.Printf("desktop-engine: code preview exchange failed (port %d): %s", key.port, redactPreviewErr(err))
		return nil, errPreviewExchange
	}
	pm.mu.Lock()
	defer pm.mu.Unlock()
	if pl := pm.listeners[key]; pl != nil && !pl.isClosed() {
		// A concurrent request created it meanwhile.
		tr.CloseIdleConnections()
		pl.touch()
		return pl, nil
	}
	if len(pm.listeners) >= previewMax {
		pm.evictLocked()
	}
	pl, err := pm.startLocked(key, target, cookie, tr)
	if err != nil {
		tr.CloseIdleConnections()
		return nil, &previewError{status: http.StatusInternalServerError, msg: "could not start the preview listener"}
	}
	return pl, nil
}

// redactPreviewErr keeps an error message free of the exchange URL (its
// query is a token).
func redactPreviewErr(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Op + ": " + ue.Err.Error()
	}
	return err.Error()
}

// live returns the open listener of key (touched), or nil.
func (pm *previewManager) live(key previewKey) *previewListener {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	pl := pm.listeners[key]
	if pl == nil || pl.isClosed() {
		return nil
	}
	pl.touch()
	return pl
}

// evictLocked closes the least recently used listener.
func (pm *previewManager) evictLocked() {
	var oldest *previewListener
	for _, pl := range pm.listeners {
		if oldest == nil || pl.lastUsed().Before(oldest.lastUsed()) {
			oldest = pl
		}
	}
	if oldest != nil {
		delete(pm.listeners, oldest.key)
		oldest.close()
		log.Printf("desktop-engine: code preview :%d closed (least recently used)", oldest.localPort)
	}
}

// startLocked binds 127.0.0.1:0 and serves the preview (pm.mu held).
func (pm *previewManager) startLocked(key previewKey, target *url.URL, cookie string, tr *http.Transport) (*previewListener, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	var kb [32]byte
	if _, err := rand.Read(kb[:]); err != nil {
		_ = ln.Close()
		return nil, err
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		_ = ln.Close()
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	pl := &previewListener{
		key:        key,
		localPort:  ln.Addr().(*net.TCPAddr).Port,
		ln:         ln,
		ctx:        ctx,
		cancel:     cancel,
		transport:  tr,
		entryKey:   hex.EncodeToString(kb[:]),
		jar:        jar,
		jarURL:     &url.URL{Scheme: target.Scheme, Host: target.Host, Path: "/"},
		target:     target,
		cookie:     cookie,
		lastActive: time.Now(),
	}
	pl.srv = &http.Server{
		Handler:           http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { pm.serve(pl, w, r) }),
		ReadHeaderTimeout: previewReadHeaderLimit,
		// Every request (and an upgraded WebSocket, which ReverseProxy
		// closes when the outbound context ends) ends with the listener.
		BaseContext: func(net.Listener) context.Context { return ctx },
		ErrorLog:    log.New(io.Discard, "", 0),
	}
	pm.listeners[key] = pl
	go func() { _ = pl.srv.Serve(ln) }()
	go pm.reap(pl)
	log.Printf("desktop-engine: code preview opened on 127.0.0.1:%d (app port %d)", pl.localPort, key.port)
	return pl, nil
}

// reap closes pl once it has been idle (no request in flight, no open
// WebSocket) for previewIdle.
func (pm *previewManager) reap(pl *previewListener) {
	t := time.NewTicker(previewReapEvery)
	defer t.Stop()
	for {
		select {
		case <-pl.ctx.Done():
			return
		case now := <-t.C:
			pl.mu.Lock()
			idle := pl.inflight == 0 && now.Sub(pl.lastActive) >= previewIdle
			pl.mu.Unlock()
			if idle {
				pm.remove(pl)
				log.Printf("desktop-engine: code preview :%d closed (idle)", pl.localPort)
				return
			}
		}
	}
}

// remove closes pl and forgets it.
func (pm *previewManager) remove(pl *previewListener) {
	pm.mu.Lock()
	if pm.listeners[pl.key] == pl {
		delete(pm.listeners, pl.key)
	}
	pm.mu.Unlock()
	pl.close()
}

// closeAll closes every preview listener (sign-in change, shutdown).
func (pm *previewManager) closeAll() {
	pm.mu.Lock()
	all := make([]*previewListener, 0, len(pm.listeners))
	for _, pl := range pm.listeners {
		all = append(all, pl)
	}
	pm.listeners = map[previewKey]*previewListener{}
	pm.mu.Unlock()
	for _, pl := range all {
		pl.close()
	}
	if len(all) > 0 {
		log.Printf("desktop-engine: %d code preview(s) closed", len(all))
	}
}

func (pl *previewListener) close() {
	pl.mu.Lock()
	if pl.closed {
		pl.mu.Unlock()
		return
	}
	pl.closed = true
	pl.mu.Unlock()
	pl.cancel()
	_ = pl.srv.Close()
	pl.transport.CloseIdleConnections()
}

func (pl *previewListener) isClosed() bool {
	pl.mu.Lock()
	defer pl.mu.Unlock()
	return pl.closed
}

func (pl *previewListener) touch() {
	pl.mu.Lock()
	pl.lastActive = time.Now()
	pl.mu.Unlock()
}

func (pl *previewListener) lastUsed() time.Time {
	pl.mu.Lock()
	defer pl.mu.Unlock()
	return pl.lastActive
}

// begin marks a request in flight; the returned func ends it.
func (pl *previewListener) begin() func() {
	pl.mu.Lock()
	pl.inflight++
	pl.lastActive = time.Now()
	pl.mu.Unlock()
	return func() {
		pl.mu.Lock()
		pl.inflight--
		pl.lastActive = time.Now()
		pl.mu.Unlock()
	}
}

// upstream returns the current preview origin and cookie.
func (pl *previewListener) upstream() (*url.URL, string) {
	pl.mu.Lock()
	defer pl.mu.Unlock()
	return pl.target, pl.cookie
}

// previewLocalHost reports whether host is this listener's own loopback
// Host (127.0.0.1:<lp> or localhost:<lp>).
func previewLocalHost(host string, lp int) bool {
	h := strings.ToLower(host)
	p := strconv.Itoa(lp)
	return h == "127.0.0.1:"+p || h == "localhost:"+p
}

// serve handles one request on a preview listener.
func (pm *previewManager) serve(pl *previewListener, w http.ResponseWriter, r *http.Request) {
	if !previewLocalHost(r.Host, pl.localPort) {
		writeError(w, http.StatusForbidden, "forbidden host")
		return
	}
	if pl.isClosed() {
		writeError(w, http.StatusServiceUnavailable, "the preview is closed")
		return
	}
	if r.URL.Path == previewEnterPath {
		pm.serveEnter(pl, w, r)
		return
	}
	if !pl.allowed(r) {
		previewRefuse(w)
		return
	}
	end := pl.begin()
	defer end()
	pm.proxy(pl, w, r, false)
}

// ownOrigin reports whether o is exactly the listener's own origin.
func (pl *previewListener) ownOrigin(o string) bool {
	p := strconv.Itoa(pl.localPort)
	return o == "http://127.0.0.1:"+p || o == "http://localhost:"+p
}

// previewUpgrade reports whether r asks for a protocol upgrade (any
// Upgrade header or an upgrade token in Connection: fail closed).
func previewUpgrade(r *http.Request) bool {
	if r.Header.Get("Upgrade") != "" {
		return true
	}
	for _, v := range r.Header.Values("Connection") {
		for _, tok := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(tok), "upgrade") {
				return true
			}
		}
	}
	return false
}

// allowed is the request gate (see the package comment above): a
// WebSocket needs the listener's own Origin; any other request needs
// Sec-Fetch-Site same-origin or none (and, with an Origin, the
// listener's own).
func (pl *previewListener) allowed(r *http.Request) bool {
	origin, hasOrigin := r.Header["Origin"]
	if previewUpgrade(r) {
		return hasOrigin && len(origin) == 1 && pl.ownOrigin(origin[0])
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-origin", "none":
	default:
		return false
	}
	if hasOrigin && (len(origin) != 1 || !pl.ownOrigin(origin[0])) {
		return false
	}
	return true
}

func previewRefuse(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusForbidden)
	_, _ = io.WriteString(w, previewRefused+"\n")
}

// serveEnter answers the entry route itself: with the listener's key, a
// page that navigates to / (a same-origin navigation); otherwise 403. The
// key is never logged.
func (pm *previewManager) serveEnter(pl *previewListener, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	k := r.URL.Query().Get("k")
	if k == "" || subtle.ConstantTimeCompare([]byte(k), []byte(pl.entryKey)) != 1 {
		previewRefuse(w)
		return
	}
	pl.touch()
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; script-src "+previewEnterHash+"; "+pm.s.frameAncestors())
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, previewEnterPage)
}

// proxy forwards r to the preview host. A 403 of the platform's preview
// gate ("Preview access required" / "Preview link expired") re-exchanges
// the token once; a GET or HEAD is then retried once.
func (pm *previewManager) proxy(pl *previewListener, w http.ResponseWriter, r *http.Request, retried bool) {
	local := "http://" + strings.ToLower(r.Host)
	target, cookie := pl.upstream()
	origin := target.Scheme + "://" + target.Host
	ancestors := pm.s.frameAncestors()
	retryable := !retried && (r.Method == http.MethodGet || r.Method == http.MethodHead)
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			out := pr.Out
			out.URL.Scheme = target.Scheme
			out.URL.Host = target.Host
			out.Host = target.Host
			out.Header.Del("Authorization")
			out.Header.Del("X-Astonish-Team")
			setPreviewCookie(out, cookie, pl.jarCookies(out.URL.EscapedPath()))
			if o := out.Header.Get("Origin"); o != "" && strings.EqualFold(o, local) {
				out.Header.Set("Origin", origin)
			}
			if ref := out.Header.Get("Referer"); ref != "" {
				if strings.EqualFold(ref, local) || strings.HasPrefix(strings.ToLower(ref), local+"/") {
					out.Header.Set("Referer", origin+ref[len(local):])
				}
			}
		},
		Transport: pl.transport,
		ModifyResponse: func(resp *http.Response) error {
			if resp.StatusCode == http.StatusForbidden && previewGateAnswer(resp) {
				if err := pm.reexchange(pl, cookie); err != nil {
					log.Printf("desktop-engine: code preview :%d re-exchange failed: %s", pl.localPort, redactPreviewErr(err))
				} else if retryable {
					return errPreviewRetry
				}
			}
			pl.storeCookies(resp)
			rewritePreviewResponse(resp, target, local, ancestors)
			return nil
		},
		ErrorHandler: func(rw http.ResponseWriter, req *http.Request, err error) {
			if errors.Is(err, errPreviewRetry) {
				pm.proxy(pl, rw, r, true)
				return
			}
			if req.Context().Err() != nil {
				return
			}
			log.Printf("desktop-engine: code preview :%d %s: preview unreachable", pl.localPort, r.Method)
			writeError(rw, http.StatusBadGateway, "could not reach the preview")
		},
	}
	rp.ServeHTTP(w, r)
}

// jarCookies returns the listener jar's cookies for path on the upstream
// origin.
func (pl *previewListener) jarCookies(path string) []*http.Cookie {
	u := *pl.jarURL
	if path != "" {
		u.Path = ""
		u.RawPath = ""
		if p, err := url.PathUnescape(path); err == nil {
			u.Path = p
		}
	}
	if u.Path == "" {
		u.Path = "/"
	}
	return pl.jar.Cookies(&u)
}

// storeCookies keeps an upstream response's cookies (but the preview's
// own astonish_preview*) in the listener jar, for the response's request
// URL on the upstream origin.
func (pl *previewListener) storeCookies(resp *http.Response) {
	cs := resp.Cookies()
	if len(cs) == 0 {
		return
	}
	kept := cs[:0]
	for _, c := range cs {
		if strings.HasPrefix(c.Name, previewCookie) {
			continue
		}
		kept = append(kept, c)
	}
	if len(kept) == 0 {
		return
	}
	u := *pl.jarURL
	if resp.Request != nil && resp.Request.URL != nil {
		u.Path = resp.Request.URL.Path
	}
	pl.jar.SetCookies(&u, kept)
}

// setPreviewCookie builds the upstream Cookie header: the client's
// cookies but its astonish_preview* ones, each one the jar holds replaced
// by the jar's value, then the jar's cookies the client did not send, then
// the engine's preview cookie.
func setPreviewCookie(out *http.Request, cookie string, jar []*http.Cookie) {
	cookies := out.Cookies()
	out.Header.Del("Cookie")
	held := make(map[string]string, len(jar))
	order := make([]string, 0, len(jar))
	for _, c := range jar {
		if strings.HasPrefix(c.Name, previewCookie) {
			continue
		}
		if _, dup := held[c.Name]; !dup {
			order = append(order, c.Name)
			held[c.Name] = c.Value
		}
	}
	sent := map[string]bool{}
	kept := make([]string, 0, len(cookies)+len(order)+1)
	for _, c := range cookies {
		if strings.HasPrefix(c.Name, previewCookie) {
			continue
		}
		if v, ok := held[c.Name]; ok {
			if sent[c.Name] {
				continue
			}
			sent[c.Name] = true
			kept = append(kept, c.Name+"="+v)
			continue
		}
		kept = append(kept, c.Name+"="+c.Value)
	}
	for _, n := range order {
		if !sent[n] {
			kept = append(kept, n+"="+held[n])
		}
	}
	kept = append(kept, previewCookie+"="+cookie)
	out.Header.Set("Cookie", strings.Join(kept, "; "))
}

// previewGateAnswer reports whether a 403 is the platform's preview gate
// (its body names "Preview access required" or "Preview link expired").
// The peeked body is put back.
func previewGateAnswer(resp *http.Response) bool {
	if ce := resp.Header.Get("Content-Encoding"); ce != "" && !strings.EqualFold(ce, "identity") {
		return false
	}
	buf, err := io.ReadAll(io.LimitReader(resp.Body, previewBodyPeekLimit))
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(buf), resp.Body), resp.Body}
	if err != nil {
		return false
	}
	return bytes.Contains(buf, []byte("Preview access required")) || bytes.Contains(buf, []byte("Preview link expired"))
}

// reexchange reads the preview address again and exchanges a fresh token,
// unless another request already replaced the cookie used.
func (pm *previewManager) reexchange(pl *previewListener, used string) error {
	pm.exchangeMu.Lock()
	defer pm.exchangeMu.Unlock()
	if _, cur := pl.upstream(); cur != used {
		return nil
	}
	ctx, cancel := context.WithTimeout(pl.ctx, 2*previewHeaderTimeout)
	defer cancel()
	exchange, err := pm.s.previewAddress(ctx, pl.key)
	if err != nil {
		return err
	}
	target := &url.URL{Scheme: exchange.Scheme, Host: exchange.Host}
	cur, _ := pl.upstream()
	if !strings.EqualFold(target.Host, cur.Host) || target.Scheme != cur.Scheme {
		// The transport's TLS ServerName is the old host.
		return errors.New("the preview address changed")
	}
	cookie, err := exchangePreview(ctx, pl.transport, exchange)
	if err != nil {
		return err
	}
	pl.mu.Lock()
	pl.cookie = cookie
	pl.mu.Unlock()
	log.Printf("desktop-engine: code preview :%d re-exchanged", pl.localPort)
	return nil
}

// rewritePreviewResponse drops the preview cookies and X-Frame-Options,
// lets only the app frame an HTML document (the app's frame-ancestors is
// replaced by the engine's; other responses and a 101 keep their CSP) and
// rewrites a preview-host Location to the local base.
func rewritePreviewResponse(resp *http.Response, target *url.URL, local, ancestors string) {
	h := resp.Header
	if sc := h.Values("Set-Cookie"); len(sc) > 0 {
		h.Del("Set-Cookie")
		for _, v := range sc {
			if nv, ok := previewSetCookie(v); ok {
				h.Add("Set-Cookie", nv)
			}
		}
	}
	h.Del("X-Frame-Options")
	if resp.StatusCode != http.StatusSwitchingProtocols && previewDocument(h.Get("Content-Type")) {
		for _, k := range []string{"Content-Security-Policy", "Content-Security-Policy-Report-Only"} {
			vals := h.Values(k)
			if len(vals) == 0 {
				continue
			}
			h.Del(k)
			for _, v := range vals {
				if nv := stripFrameAncestors(v); nv != "" {
					h.Add(k, nv)
				}
			}
		}
		h.Add("Content-Security-Policy", ancestors)
	}
	if loc := h.Get("Location"); loc != "" {
		if u, err := url.Parse(loc); err == nil && u.IsAbs() && strings.EqualFold(u.Host, target.Host) &&
			(u.Scheme == target.Scheme || u.Scheme == "http" || u.Scheme == "https") {
			rel := u.EscapedPath()
			if rel == "" {
				rel = "/"
			}
			if u.RawQuery != "" {
				rel += "?" + u.RawQuery
			}
			if u.Fragment != "" {
				rel += "#" + u.EscapedFragment()
			}
			h.Set("Location", local+rel)
		}
	}
}

// previewDocument reports whether a Content-Type is an HTML document
// (text/html or XHTML; a missing type counts, since the browser sniffs it).
func previewDocument(ct string) bool {
	mt, _, _ := strings.Cut(ct, ";")
	switch strings.ToLower(strings.TrimSpace(mt)) {
	case "", "text/html", "application/xhtml+xml":
		return true
	}
	return false
}

// previewSetCookie drops an astonish_preview* cookie and removes the
// Domain attribute of any other.
func previewSetCookie(v string) (string, bool) {
	parts := strings.Split(v, ";")
	name, _, _ := strings.Cut(strings.TrimSpace(parts[0]), "=")
	if strings.HasPrefix(strings.TrimSpace(name), previewCookie) {
		return "", false
	}
	kept := []string{strings.TrimSpace(parts[0])}
	for _, p := range parts[1:] {
		attr, _, _ := strings.Cut(strings.TrimSpace(p), "=")
		if strings.EqualFold(strings.TrimSpace(attr), "domain") {
			continue
		}
		kept = append(kept, strings.TrimSpace(p))
	}
	return strings.Join(kept, "; "), true
}

// stripFrameAncestors removes the frame-ancestors directive of a CSP.
func stripFrameAncestors(csp string) string {
	var kept []string
	for _, d := range strings.Split(csp, ";") {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		name, _, _ := strings.Cut(d, " ")
		if strings.EqualFold(name, "frame-ancestors") {
			continue
		}
		kept = append(kept, d)
	}
	return strings.Join(kept, "; ")
}
