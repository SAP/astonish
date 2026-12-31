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
//	POST /local/v1/vnc-tickets {sessionId}   (engine token) -> {path: "/local/v1/vnc/<ticket>/"}
//	GET  /local/v1/vnc/<ticket>/<rest>        (ticket only; HTTP and WebSocket)
//	     -> <platform>/api/browser/vnc/<sessionId>/<rest> with the bearer
//
// The 256-bit ticket is the credential of the second route. It is bound to
// one session and one platform, expires after vncTicketIdle without use and
// vncTicketMax after it was issued, and every ticket is dropped when the
// sign-in changes (a new sign-in or a disconnect). Only the first 6
// characters of a ticket are ever logged.
const (
	pathVNCTickets = "/local/v1/vnc-tickets"
	pathVNC        = "/local/v1/vnc/"
	vncUpstream    = "/api/browser/vnc/"
	vncTicketCap   = 64
	vncTicketLen   = 64 // hex characters (32 random bytes)
	vncLogPrefix   = 6
)

// vncTicketIdle and vncTicketMax bound a ticket's life (tests shorten them).
var (
	vncTicketIdle = 30 * time.Minute
	vncTicketMax  = 12 * time.Hour
)

var (
	vncSessionRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	vncTeamRe    = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	vncTicketRe  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

type vncTicket struct {
	sessionID   string
	platformURL string
	team        string
	created     time.Time
	lastUsed    time.Time
}

// vncTickets is the in-memory ticket store.
type vncTickets struct {
	mu      sync.Mutex
	tickets map[string]*vncTicket
}

func newVNCTickets() *vncTickets {
	return &vncTickets{tickets: map[string]*vncTicket{}}
}

// issue returns a new ticket for sessionID at platformURL. Past vncTicketCap
// tickets the oldest is evicted.
func (v *vncTickets) issue(sessionID, platformURL, team string) (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	t := hex.EncodeToString(b[:])
	now := time.Now()
	v.mu.Lock()
	defer v.mu.Unlock()
	v.sweepLocked(now)
	for len(v.tickets) >= vncTicketCap {
		var oldest string
		var at time.Time
		for k, tk := range v.tickets {
			if oldest == "" || tk.created.Before(at) {
				oldest, at = k, tk.created
			}
		}
		delete(v.tickets, oldest)
	}
	v.tickets[t] = &vncTicket{sessionID: sessionID, platformURL: platformURL, team: team, created: now, lastUsed: now}
	return t, nil
}

// lookup returns the ticket's binding and records the use; an unknown or
// expired ticket returns false (and an expired one is deleted).
func (v *vncTickets) lookup(t string) (vncTicket, bool) {
	now := time.Now()
	v.mu.Lock()
	defer v.mu.Unlock()
	tk := v.tickets[t]
	if tk == nil {
		return vncTicket{}, false
	}
	if vncTicketExpired(tk, now) {
		delete(v.tickets, t)
		return vncTicket{}, false
	}
	tk.lastUsed = now
	return *tk, true
}

func vncTicketExpired(tk *vncTicket, now time.Time) bool {
	return now.Sub(tk.lastUsed) > vncTicketIdle || now.Sub(tk.created) > vncTicketMax
}

func (v *vncTickets) sweepLocked(now time.Time) {
	for k, tk := range v.tickets {
		if vncTicketExpired(tk, now) {
			delete(v.tickets, k)
		}
	}
}

// clear drops every ticket (the sign-in changed).
func (v *vncTickets) clear() {
	v.mu.Lock()
	v.tickets = map[string]*vncTicket{}
	v.mu.Unlock()
}

func (v *vncTickets) count() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.tickets)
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

// redactVNCPath replaces a ticket in a /local/v1/vnc/ path by its first 6
// characters (for the request log).
func redactVNCPath(p string) string {
	rest, ok := strings.CutPrefix(p, pathVNC)
	if !ok {
		return p
	}
	t, tail, _ := strings.Cut(rest, "/")
	return pathVNC + shortTicket(t) + "…/" + tail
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

// handleVNCTicket issues a viewer ticket for a Bot session (engine token).
func (s *server) handleVNCTicket(w http.ResponseWriter, r *http.Request) {
	var body struct {
		SessionID string `json:"sessionId"`
	}
	if !decodeJSONBody(w, r, 4<<10, &body) {
		return
	}
	if !vncSessionRe.MatchString(body.SessionID) {
		writeError(w, http.StatusBadRequest, "invalid sessionId")
		return
	}
	team := r.Header.Get("X-Astonish-Team")
	if team != "" && !vncTeamRe.MatchString(team) {
		writeError(w, http.StatusBadRequest, "invalid team")
		return
	}
	m := s.platform
	info := m.info()
	switch info.State {
	case PlatformConnected:
	case PlatformExpired:
		writeGatewayError(w, http.StatusUnauthorized, GatewayExpired, errPlatformExpired.Error())
		return
	default:
		writeGatewayError(w, http.StatusConflict, GatewayNotConnected, errPlatformNotConnected.Error())
		return
	}
	if m.scopeKnownMissing("bots") {
		writeMissingScope(w, botsFamily())
		return
	}
	t, err := s.vnc.issue(body.SessionID, info.URL, team)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not create a viewer ticket")
		return
	}
	log.Printf("desktop-engine: vnc ticket %s… issued", shortTicket(t))
	writeJSON(w, http.StatusOK, map[string]string{"path": pathVNC + t + "/"})
}

// botsFamily returns the remote-bots gateway family (for its missing_scope
// answer).
func botsFamily() gatewayFamily {
	for _, f := range gatewayFamilies {
		if f.scope == "bots" {
			return f
		}
	}
	return gatewayFamily{scope: "bots"}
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
	tk, ok := s.vnc.lookup(t)
	if !ok {
		log.Printf("desktop-engine: vnc ticket %s… unknown or expired", shortTicket(t))
		writeError(w, http.StatusNotFound, "viewer not found")
		return
	}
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

func mustUnescape(p string) string {
	if u, err := url.PathUnescape(p); err == nil {
		return u
	}
	return p
}
