package engine

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
)

// Code Cloud terminal (Desktop P6b). The Code tab's Terminal for a Cloud
// session is a WebSocket. A browser WebSocket cannot send the engine token
// or the platform bearer, so the webview asks for a ticket first:
//
//	POST /local/v1/code-terminal-tickets {sessionId} (engine token) -> {path: "/local/v1/code-terminal/<ticket>"}
//	GET  /local/v1/code-terminal/<ticket>             (ticket only; WebSocket upgrade)
//	     -> <platform>/api/code/sessions/<sessionId>/terminal with the bearer
//
// The ticket lives in the VNC ticket store (vnc.go) with kind
// ticketTerminal: 256-bit, bound to one session, one platform and the
// team, and single-use: the first WebSocket upgrade consumes it and any
// later connection with it gets 404. An unused ticket expires after
// terminalTicketUnused (60 s); the tunnel it opened lives until the maximum
// lifetime or a sign-in change (which drops every ticket, closing the
// tunnel). Terminal tickets have their own cap (terminalTicketCap), so they
// never evict viewer tickets. A terminal ticket never opens a viewer and a
// viewer ticket never opens a terminal. The webview asks for a new ticket
// for every (re)connect.
//
// The upstream request carries no Origin: the platform's terminal accepts
// Origin-less clients (a CLI) and refuses foreign ones.
const (
	pathCodeTerminalTickets = "/local/v1/code-terminal-tickets"
	pathCodeTerminal        = "/local/v1/code-terminal/"
)

var errTerminalRedirect = errors.New("upstream redirect")

// isCodeTerminalPath reports whether r targets the ticketed terminal
// route. Both the decoded and the escaped path are checked, like isVNCPath.
func isCodeTerminalPath(r *http.Request) bool {
	return strings.HasPrefix(r.URL.Path, pathCodeTerminal) || strings.HasPrefix(r.URL.EscapedPath(), pathCodeTerminal)
}

// withCodeTerminal sends every /local/v1/code-terminal/ request to
// handleCodeTerminal before the mux.
func (s *server) withCodeTerminal(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isCodeTerminalPath(r) {
			s.needPlatform(s.handleCodeTerminal)(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// handleCodeTerminalTicket issues a terminal ticket for a Code Cloud
// session (engine token). The platform's terminal route checks that the
// session is the caller's.
func (s *server) handleCodeTerminalTicket(w http.ResponseWriter, r *http.Request) {
	var body struct {
		SessionID string `json:"sessionId"`
	}
	if !decodeJSONBody(w, r, 4<<10, &body) {
		return
	}
	t, ok := s.issueTicket(w, r, ticketTerminal, "code", body.SessionID)
	if !ok {
		return
	}
	log.Printf("desktop-engine: code terminal ticket %s… issued", shortTicket(t))
	writeJSON(w, http.StatusOK, map[string]string{"path": pathCodeTerminal + t})
}

// handleCodeTerminal proxies a ticketed terminal WebSocket to the
// platform's terminal route of the ticket's session.
func (s *server) handleCodeTerminal(w http.ResponseWriter, r *http.Request) {
	t, ok := strings.CutPrefix(r.URL.EscapedPath(), pathCodeTerminal)
	if !ok || !vncTicketRe.MatchString(t) {
		// Also an extra path after the ticket.
		writeError(w, http.StatusNotFound, "terminal not found")
		return
	}
	// Checked before the ticket is acquired: a request that cannot open a
	// tunnel does not consume the single-use ticket. An unknown, used or
	// expired ticket still answers 404.
	if r.Method != http.MethodGet || !isWebSocketUpgrade(r) {
		if !s.vnc.usable(ticketTerminal, t) {
			writeError(w, http.StatusNotFound, "terminal not found")
			return
		}
		writeError(w, http.StatusMethodNotAllowed, "only a WebSocket upgrade is allowed")
		return
	}
	tk, release, ok := s.vnc.acquire(ticketTerminal, t)
	if !ok {
		log.Printf("desktop-engine: code terminal ticket %s… unknown, used or expired", shortTicket(t))
		writeError(w, http.StatusNotFound, "terminal not found")
		return
	}
	defer release()
	// The tunnel lives only as long as both the client and the ticket.
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stop := context.AfterFunc(tk.ctx, cancel)
	defer stop()
	r = r.WithContext(ctx)
	m := s.platform
	target := codePrefix + "sessions/" + url.PathEscape(tk.sessionID) + "/terminal"
	platformURL, token, err := m.accessToken(r.Context())
	if err != nil {
		s.gatewayTokenError(w, r, target, err)
		return
	}
	if platformURL != tk.platformURL {
		writeError(w, http.StatusNotFound, "terminal not found")
		return
	}
	up, err := url.Parse(platformURL)
	if err != nil {
		writeGatewayError(w, http.StatusBadGateway, GatewayUnreachable, "could not reach "+hostOf(platformURL))
		return
	}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			out := pr.Out
			out.URL = &url.URL{Scheme: up.Scheme, Host: up.Host, Path: mustUnescape(target), RawPath: target}
			out.Host = up.Host
			for _, h := range []string{"Cookie", "Authorization", "Referer", "X-Astonish-Team", "Origin"} {
				out.Header.Del(h)
			}
			out.Header.Set("Authorization", "Bearer "+token)
			if tk.team != "" {
				out.Header.Set("X-Astonish-Team", tk.team)
			}
		},
		Transport: m.gatewayClient.Transport,
		ModifyResponse: func(resp *http.Response) error {
			if resp.StatusCode >= 300 && resp.StatusCode < 400 && resp.StatusCode != http.StatusNotModified {
				return errTerminalRedirect
			}
			if tokenRejected(resp) {
				go func() { _, _, _ = m.refreshAfterReject(context.Background(), token) }()
			}
			resp.Header.Del("Set-Cookie")
			resp.Header.Del("WWW-Authenticate")
			return nil
		},
		ErrorHandler: func(rw http.ResponseWriter, req *http.Request, err error) {
			if req.Context().Err() != nil {
				return
			}
			if errors.Is(err, errTerminalRedirect) {
				writeGatewayError(rw, http.StatusBadGateway, GatewayRedirect, "the platform answered with a redirect")
				return
			}
			log.Printf("desktop-engine: code terminal %s… %s: platform unreachable", shortTicket(t), target)
			writeGatewayError(rw, http.StatusBadGateway, GatewayUnreachable, "could not reach "+hostOf(platformURL))
		},
	}
	proxy.ServeHTTP(w, r)
}

// isWebSocketUpgrade reports whether r asks for a WebSocket upgrade.
func isWebSocketUpgrade(r *http.Request) bool {
	return headerHasToken(r.Header, "Connection", "upgrade") && strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
}

func headerHasToken(h http.Header, name, token string) bool {
	for _, v := range h.Values(name) {
		for _, part := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}
