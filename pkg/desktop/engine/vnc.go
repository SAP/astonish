package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Bot computer view (Desktop P5d). The Bots section's Computer pane shows the
// Bot's live browser (KasmVNC) in an <iframe>. An iframe cannot send the
// engine token or the platform bearer, so the webview asks for a ticket
// first:
//
//	POST /local/v1/vnc-tickets {sessionId, scope?} (engine token) -> {path: "/local/v1/vnc/<ticket>/"}
//	GET  /local/v1/vnc/<ticket>/<rest>        (ticket only; HTTP and WebSocket)
//	     -> <platform>/api/browser/vnc/<sessionId>/<rest> with the bearer
//
// The 256-bit ticket is the credential of the second route. It is bound to
// one session and one platform, expires after vncTicketIdle without use and
// vncTicketMax after it was issued, and every ticket is dropped when the
// sign-in changes (a new sign-in or a disconnect). Dropping a ticket (sign-in
// change, expiry, eviction) also closes the viewer connections opened with
// it, and an open connection never outlives vncTicketMax: each ticket owns a
// context that every proxied request derives from. Only the first 6
// characters of a ticket are ever logged.
//
// The optional scope names the sign-in scope the viewer is for: "bots" (the
// default, a Bot's computer) or "code" (a Code Cloud session's computer,
// P6b). The platform's VNC gate decides which sessions each scope may open;
// the engine only answers missing_scope locally when the sign-in is known
// to lack it.
//
// The same store also holds the Code Cloud terminal tickets
// (code_terminal.go). Every ticket has a kind, and a ticket is only valid
// on the route of its kind.
const (
	pathVNCTickets = "/local/v1/vnc-tickets"
	pathVNC        = "/local/v1/vnc/"
	vncUpstream    = "/api/browser/vnc/"
	vncTicketCap   = 64 // viewer tickets
	// terminalTicketCap bounds the terminal tickets (unused ones and open
	// tunnels) separately, so terminal churn never evicts a viewer ticket.
	terminalTicketCap = 16
	vncTicketLen      = 64 // hex characters (32 random bytes)
	vncLogPrefix      = 6
)

// vncTicketIdle and vncTicketMax bound a ticket's life; terminalTicketUnused
// is how long a terminal ticket may wait for its (single) use (tests shorten
// them).
var (
	vncTicketIdle        = 30 * time.Minute
	vncTicketMax         = 12 * time.Hour
	terminalTicketUnused = time.Minute
)

var (
	vncSessionRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	vncTeamRe    = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	vncTicketRe  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// ticketKind is the route a ticket is valid for.
type ticketKind string

const (
	// ticketVNC tickets open /local/v1/vnc/<ticket>/ (a computer view).
	ticketVNC ticketKind = "vnc"
	// ticketTerminal tickets open /local/v1/code-terminal/<ticket> (a Code
	// Cloud terminal). They are single-use: the first acquire consumes the
	// ticket; an unused one expires after terminalTicketUnused, a consumed
	// one is dropped when its tunnel ends.
	ticketTerminal ticketKind = "terminal"
)

type vncTicket struct {
	kind        ticketKind
	sessionID   string
	platformURL string
	team        string
	created     time.Time
	lastUsed    time.Time
	// active counts the requests (in particular open WebSocket tunnels)
	// using the ticket now; an active ticket is not idle.
	active int
	// consumed: a single-use (terminal) ticket was acquired once; it opens
	// nothing more and lives only as long as that tunnel.
	consumed bool
	// ctx is done when the ticket is dropped or reaches vncTicketMax;
	// every request proxied with the ticket ends then.
	ctx    context.Context
	cancel context.CancelFunc
}

// vncTickets is the in-memory ticket store.
type vncTickets struct {
	mu      sync.Mutex
	tickets map[string]*vncTicket
}

func newVNCTickets() *vncTickets {
	return &vncTickets{tickets: map[string]*vncTicket{}}
}

// singleUse reports whether tickets of kind open a single connection.
func (k ticketKind) singleUse() bool { return k == ticketTerminal }

// ticketCap is the number of tickets of kind the store keeps.
func ticketCap(kind ticketKind) int {
	if kind == ticketTerminal {
		return terminalTicketCap
	}
	return vncTicketCap
}

// issue returns a new ticket of kind for sessionID at platformURL. Past
// ticketCap(kind) tickets of that kind the least recently used one of the
// same kind is evicted (an idle or unused one before one in use), which
// closes its open connections; tickets of the other kind are never evicted.
func (v *vncTickets) issue(kind ticketKind, sessionID, platformURL, team string) (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	t := hex.EncodeToString(b[:])
	now := time.Now()
	v.mu.Lock()
	defer v.mu.Unlock()
	v.sweepLocked(now)
	for v.countKindLocked(kind) >= ticketCap(kind) {
		var lru string
		for k, tk := range v.tickets {
			if tk.kind != kind {
				continue
			}
			if lru == "" || vncEvictBefore(tk, v.tickets[lru]) {
				lru = k
			}
		}
		// Dropping cancels the ticket's context: an evicted open tunnel is
		// closed, not leaked.
		v.dropLocked(lru)
	}
	ctx, cancel := context.WithDeadline(context.Background(), now.Add(vncTicketMax))
	v.tickets[t] = &vncTicket{kind: kind, sessionID: sessionID, platformURL: platformURL, team: team, created: now, lastUsed: now, ctx: ctx, cancel: cancel}
	return t, nil
}

// vncEvictBefore orders eviction candidates: idle before in use, then least
// recently used first.
func vncEvictBefore(a, b *vncTicket) bool {
	if (a.active == 0) != (b.active == 0) {
		return a.active == 0
	}
	return a.lastUsed.Before(b.lastUsed)
}

// acquire returns the binding of ticket t of kind for one request and
// records the use; an unknown or expired ticket, or one of another kind,
// returns false (and an expired one is dropped). A single-use (terminal)
// ticket is consumed: a second acquire returns false. release must be
// called when the request (or its tunnel) ends; the ticket counts as used
// until then, and a consumed ticket is dropped then.
func (v *vncTickets) acquire(kind ticketKind, t string) (tk vncTicket, release func(), ok bool) {
	now := time.Now()
	v.mu.Lock()
	defer v.mu.Unlock()
	p := v.tickets[t]
	if p == nil || p.kind != kind || p.consumed {
		return vncTicket{}, nil, false
	}
	if vncTicketExpired(p, now) {
		v.dropLocked(t)
		return vncTicket{}, nil, false
	}
	p.lastUsed = now
	p.active++
	if kind.singleUse() {
		p.consumed = true
	}
	var once sync.Once
	release = func() {
		once.Do(func() {
			v.mu.Lock()
			p.active--
			p.lastUsed = time.Now()
			// A consumed ticket's only use ended: drop it, if it is still
			// this entry (eviction or clear may have dropped it already).
			if p.consumed && p.active == 0 && v.tickets[t] == p {
				v.dropLocked(t)
			}
			v.mu.Unlock()
		})
	}
	return *p, release, true
}

// usable reports whether acquire(kind, t) would succeed now, without
// recording a use or consuming a single-use ticket.
func (v *vncTickets) usable(kind ticketKind, t string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	p := v.tickets[t]
	return p != nil && p.kind == kind && !p.consumed && !vncTicketExpired(p, time.Now())
}

// lookup is acquire for a use that ends at once.
func (v *vncTickets) lookup(kind ticketKind, t string) (vncTicket, bool) {
	tk, release, ok := v.acquire(kind, t)
	if ok {
		release()
	}
	return tk, ok
}

// vncTicketExpired: past vncTicketMax, or idle (no request in progress) for
// longer than vncTicketIdle. A single-use ticket expires terminalTicketUnused
// after issue if unused; a consumed one when its tunnel has ended.
func vncTicketExpired(tk *vncTicket, now time.Time) bool {
	if now.Sub(tk.created) > vncTicketMax || (tk.ctx != nil && tk.ctx.Err() != nil) {
		return true
	}
	if tk.kind.singleUse() {
		if !tk.consumed {
			return now.Sub(tk.created) > terminalTicketUnused
		}
		return tk.active == 0
	}
	return tk.active == 0 && now.Sub(tk.lastUsed) > vncTicketIdle
}

func (v *vncTickets) sweepLocked(now time.Time) {
	for k, tk := range v.tickets {
		if vncTicketExpired(tk, now) {
			v.dropLocked(k)
		}
	}
}

// dropLocked deletes ticket t and closes its viewer connections.
func (v *vncTickets) dropLocked(t string) {
	if tk := v.tickets[t]; tk != nil && tk.cancel != nil {
		tk.cancel()
	}
	delete(v.tickets, t)
}

// clear drops every ticket and closes every open viewer connection (the
// sign-in changed: a new sign-in or a disconnect).
func (v *vncTickets) clear() {
	v.mu.Lock()
	for k := range v.tickets {
		v.dropLocked(k)
	}
	v.mu.Unlock()
}

func (v *vncTickets) count() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.tickets)
}

func (v *vncTickets) countKindLocked(kind ticketKind) int {
	n := 0
	for _, tk := range v.tickets {
		if tk.kind == kind {
			n++
		}
	}
	return n
}

// shortTicket is the loggable prefix of a ticket.
func shortTicket(t string) string {
	if len(t) > vncLogPrefix {
		return t[:vncLogPrefix]
	}
	return t
}

// isVNCPath reports whether r targets the ticketed viewer route. Both the
// decoded and the escaped path are checked, so an encoded separator cannot
// hide the prefix from one of them.
func isVNCPath(r *http.Request) bool {
	return strings.HasPrefix(r.URL.Path, pathVNC) || strings.HasPrefix(r.URL.EscapedPath(), pathVNC)
}

// ticketPathPrefixes are the routes whose first segment after the prefix
// is a ticket.
var ticketPathPrefixes = []string{pathVNC, pathCodeTerminal}

// redactTicketPath replaces a ticket in a /local/v1/vnc/ or
// /local/v1/code-terminal/ path by its first 6 characters (for the request
// log).
func redactTicketPath(p string) string {
	for _, prefix := range ticketPathPrefixes {
		rest, ok := strings.CutPrefix(p, prefix)
		if !ok {
			continue
		}
		t, tail, hasSlash := strings.Cut(rest, "/")
		out := prefix + shortTicket(t) + "…"
		if hasSlash {
			out += "/" + tail
		}
		return out
	}
	return p
}

// withVNC sends every /local/v1/vnc/ request to handleVNC before the mux
// (which would redirect unclean paths to other routes).
func (s *server) withVNC(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isVNCPath(r) {
			s.needPlatform(s.handleVNC)(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// handleVNCTicket issues a viewer ticket for a Bot session (scope "bots",
// the default) or a Code Cloud session (scope "code"), with the engine
// token. The engine does not check what the session is (it has no Bot or
// Code store): the platform's VNC route is the authority. Its session gate
// refuses an OAuth bearer for any session that is not the caller's own Bot
// (with bots) or own Code Cloud session (with code), so a ticket for
// another session only ever proxies that refusal.
func (s *server) handleVNCTicket(w http.ResponseWriter, r *http.Request) {
	var body struct {
		SessionID string `json:"sessionId"`
		Scope     string `json:"scope"`
	}
	if !decodeJSONBody(w, r, 4<<10, &body) {
		return
	}
	scope := body.Scope
	switch scope {
	case "":
		scope = "bots"
	case "bots", "code":
	default:
		writeError(w, http.StatusBadRequest, "scope must be bots or code")
		return
	}
	t, ok := s.issueTicket(w, r, ticketVNC, scope, body.SessionID)
	if !ok {
		return
	}
	log.Printf("desktop-engine: vnc ticket %s… issued (%s)", shortTicket(t), scope)
	writeJSON(w, http.StatusOK, map[string]string{"path": pathVNC + t + "/"})
}

// issueTicket validates a ticket request (session id, team header,
// platform state, scope) and issues a ticket of kind. On failure it has
// answered the request and returns false.
func (s *server) issueTicket(w http.ResponseWriter, r *http.Request, kind ticketKind, scope, sessionID string) (string, bool) {
	info, team, ok := s.checkPlatformRequest(w, r, scope, sessionID)
	if !ok {
		return "", false
	}
	t, err := s.vnc.issue(kind, sessionID, info.URL, team)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not create a ticket")
		return "", false
	}
	return t, true
}

// checkPlatformRequest validates a per-session platform request (ticket or
// preview): the session id, the team header, the platform state and the
// scope. On failure it has answered the request and returns false.
func (s *server) checkPlatformRequest(w http.ResponseWriter, r *http.Request, scope, sessionID string) (PlatformInfo, string, bool) {
	if !vncSessionRe.MatchString(sessionID) {
		writeError(w, http.StatusBadRequest, "invalid sessionId")
		return PlatformInfo{}, "", false
	}
	team := r.Header.Get("X-Astonish-Team")
	if team != "" && !vncTeamRe.MatchString(team) {
		writeError(w, http.StatusBadRequest, "invalid team")
		return PlatformInfo{}, "", false
	}
	m := s.platform
	info := m.info()
	switch info.State {
	case PlatformConnected:
	case PlatformExpired:
		writeGatewayError(w, http.StatusUnauthorized, GatewayExpired, errPlatformExpired.Error())
		return PlatformInfo{}, "", false
	default:
		writeGatewayError(w, http.StatusConflict, GatewayNotConnected, errPlatformNotConnected.Error())
		return PlatformInfo{}, "", false
	}
	if m.scopeKnownMissing(scope) {
		writeMissingScope(w, familyByScope(scope))
		return PlatformInfo{}, "", false
	}
	return info, team, true
}

// familyByScope returns the gateway family that needs scope (for its
// missing_scope answer).
func familyByScope(scope string) gatewayFamily {
	for _, f := range gatewayFamilies {
		if f.scope == scope {
			return f
		}
	}
	return gatewayFamily{scope: scope}
}

// vncRest validates the path after the ticket: it must stay below the
// session's viewer prefix on the platform. A trailing slash is allowed
// (the viewer root and directories); empty, "." and ".." segments, encoded
// separators and dots, and backslashes are not.
func vncRest(rest string) bool {
	if rest == "" {
		return true
	}
	if strings.Contains(rest, `\`) {
		return false
	}
	lower := strings.ToLower(rest)
	for _, bad := range []string{"%2f", "%5c", "%2e"} {
		if strings.Contains(lower, bad) {
			return false
		}
	}
	segs := strings.Split(strings.TrimSuffix(rest, "/"), "/")
	for _, seg := range segs {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// vncQuery keeps the viewer's query without the team and token parameters
// (the ticket carries the team; no token travels in a URL).
func vncQuery(raw string) string {
	if raw == "" {
		return ""
	}
	q, err := url.ParseQuery(raw)
	if err != nil {
		return ""
	}
	q.Del("team")
	q.Del("token")
	return q.Encode()
}

// frameAncestors is the engine's CSP for the proxied viewer: only the app
// may frame it.
func (s *server) frameAncestors() string {
	parts := []string{"frame-ancestors"}
	for _, o := range s.origins {
		parts = append(parts, strings.TrimRight(o, "/"))
	}
	if len(parts) == 1 {
		parts = append(parts, "'none'")
	}
	return strings.Join(parts, " ")
}

// handleVNC proxies a ticketed viewer request (HTTP or WebSocket) to the
// platform's VNC route for the ticket's session.
func (s *server) handleVNC(w http.ResponseWriter, r *http.Request) {
	esc := r.URL.EscapedPath()
	rest, ok := strings.CutPrefix(esc, pathVNC)
	if !ok {
		http.NotFound(w, r)
		return
	}
	t, tail, hasSlash := strings.Cut(rest, "/")
	if !vncTicketRe.MatchString(t) {
		writeError(w, http.StatusNotFound, "viewer not found")
		return
	}
	tk, release, ok := s.vnc.acquire(ticketVNC, t)
	if !ok {
		log.Printf("desktop-engine: vnc ticket %s… unknown or expired", shortTicket(t))
		writeError(w, http.StatusNotFound, "viewer not found")
		return
	}
	defer release()
	// The proxied request (and an upgraded WebSocket tunnel, which
	// ReverseProxy closes when the outbound request's context ends) lives
	// only as long as both the client connection and the ticket.
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stop := context.AfterFunc(tk.ctx, cancel)
	defer stop()
	r = r.WithContext(ctx)
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !hasSlash || !vncRest(tail) {
		writeGatewayError(w, http.StatusBadRequest, GatewayBadPath, "this viewer path is not allowed")
		return
	}
	m := s.platform
	target := vncUpstream + url.PathEscape(tk.sessionID) + "/" + tail
	platformURL, token, err := m.accessToken(r.Context())
	if err != nil {
		s.gatewayTokenError(w, r, target, err)
		return
	}
	if platformURL != tk.platformURL {
		// The sign-in moved to another platform since the ticket was issued.
		writeError(w, http.StatusNotFound, "viewer not found")
		return
	}
	up, err := url.Parse(platformURL)
	if err != nil {
		writeGatewayError(w, http.StatusBadGateway, GatewayUnreachable, "could not reach "+hostOf(platformURL))
		return
	}
	query := vncQuery(r.URL.RawQuery)
	ancestors := s.frameAncestors()
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			out := pr.Out
			out.URL = &url.URL{Scheme: up.Scheme, Host: up.Host, Path: mustUnescape(target), RawPath: target, RawQuery: query}
			out.Host = up.Host
			// Nothing of the iframe's own credentials crosses.
			out.Header.Del("Cookie")
			out.Header.Del("Authorization")
			out.Header.Del("Referer")
			out.Header.Del("X-Astonish-Team")
			out.Header.Set("Authorization", "Bearer "+token)
			if tk.team != "" {
				out.Header.Set("X-Astonish-Team", tk.team)
			}
			// KasmVNC needs an Origin on the WebSocket; the platform's own.
			out.Header.Set("Origin", platformURL)
		},
		Transport: m.gatewayClient.Transport,
		ModifyResponse: func(resp *http.Response) error {
			if resp.StatusCode >= 300 && resp.StatusCode < 400 && resp.StatusCode != http.StatusNotModified {
				return errVNCRedirect
			}
			if tokenRejected(resp) {
				// Refresh for the next request; this one is answered as is.
				go func() { _, _, _ = m.refreshAfterReject(context.Background(), token) }()
			}
			h := resp.Header
			for _, k := range []string{"Set-Cookie", "X-Frame-Options", "Content-Security-Policy", "Content-Security-Policy-Report-Only", "WWW-Authenticate", "Access-Control-Allow-Origin", "Access-Control-Allow-Credentials"} {
				h.Del(k)
			}
			h.Set("Content-Security-Policy", ancestors)
			return nil
		},
		ErrorHandler: func(rw http.ResponseWriter, req *http.Request, err error) {
			if req.Context().Err() != nil {
				return
			}
			if errors.Is(err, errVNCRedirect) {
				writeGatewayError(rw, http.StatusBadGateway, GatewayRedirect, "the platform answered with a redirect")
				return
			}
			log.Printf("desktop-engine: vnc %s… %s: platform unreachable", shortTicket(t), target)
			writeGatewayError(rw, http.StatusBadGateway, GatewayUnreachable, "could not reach "+hostOf(platformURL))
		},
	}
	proxy.ServeHTTP(w, r)
}

var errVNCRedirect = errors.New("upstream redirect")

// mustUnescape returns p path-unescaped, or p itself when it is not a valid
// escape sequence; it never panics (the "must" is only that it always
// returns a path).
func mustUnescape(p string) string {
	if u, err := url.PathUnescape(p); err == nil {
		return u
	}
	return p
}
