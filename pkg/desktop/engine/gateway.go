package engine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"time"
)

// Platform gateway (Desktop P4b). The webview cannot reach the platform
// itself (its CSP allows only loopback, and tokens never reach JavaScript),
// so the engine forwards each gateway family's local prefix to its platform
// prefix with the stored sign-in's access token:
//
//	/local/v1/remote/<path>      -> <platform>/api/studio/<path>
//	/local/v1/remote-apps/<path> -> <platform>/api/apps/<path> (P5c; needs the
//	                                sign-in's apps scope, org/promote refused)
//	/local/v1/remote-bots/<path> -> <platform>/api/studio/bots/<path> (P5d;
//	                                needs the bots scope; the studio family
//	                                refuses "bots" so Bot calls cannot skip it)
//	/local/v1/remote-code/<path> -> <platform>/api/code/<path> (P6a; needs
//	                                the code scope; the platform refuses its
//	                                credential routes to OAuth bearers, and
//	                                that 403 is relayed unchanged)
//
// The forwarder is hand-written rather than httputil.ReverseProxy so that
// exactly the allowlisted headers cross in each direction and every chunk of
// a streamed (SSE) answer is flushed as it arrives.
const (
	pathRemote           = "/local/v1/remote/"
	pathRemoteApps       = "/local/v1/remote-apps/"
	pathRemoteBots       = "/local/v1/remote-bots/"
	pathRemoteCode       = "/local/v1/remote-code/"
	botsPrefix           = "/api/studio/bots/"
	studioPrefix         = "/api/studio/"
	appsPrefix           = "/api/apps/"
	codePrefix           = "/api/code/"
	gatewayBufferLimit   = 10 << 20  // bodies up to this size are buffered (retry on 401)
	gatewayBodyLimit     = 110 << 20 // larger bodies are refused
	gatewayHeaderTimeout = 30 * time.Second
	gatewayCopyBuffer    = 32 << 10
)

// GatewayError is the code of a gateway error answer.
type GatewayError string

const (
	GatewayNotConnected GatewayError = "not_connected"
	GatewayExpired      GatewayError = "platform_expired"
	GatewayUnreachable  GatewayError = "platform_unreachable"
	GatewayBadPath      GatewayError = "bad_path"
	GatewayTooLarge     GatewayError = "too_large"
	GatewayRedirect     GatewayError = "upstream_redirect"
	// GatewayMissingScope: the stored sign-in is known to lack the scope the
	// family needs (an older sign-in, or a platform that does not offer it).
	// The engine answers locally without calling the platform.
	GatewayMissingScope GatewayError = "missing_scope"
	// GatewayRetry: the platform rejected the token of a streamed (large)
	// request whose body cannot be resent. The token was refreshed; sending
	// the request again works.
	GatewayRetry GatewayError = "retry"
)

// gatewayRequestHeaders are the only request headers copied to the platform.
// The engine token (Authorization), Cookie, Origin and Referer are never
// forwarded. X-Astonish-Team (the team switcher, P5b) is: the platform
// honours it only for a team the signed-in user is a member of
// (OAuthStudioBearerMiddleware), otherwise the token's team applies.
var gatewayRequestHeaders = []string{
	"Accept", "Content-Type", "Last-Event-ID", "Accept-Language", "X-Astonish-Team",
	// Conditional requests, so the relayed ETag / Last-Modified can give 304s.
	"If-None-Match", "If-Modified-Since",
}

// gatewayResponseHeaders are the only response headers copied back.
// Set-Cookie and WWW-Authenticate in particular never reach the webview.
var gatewayResponseHeaders = []string{
	"Content-Type", "Content-Length", "Content-Disposition", "Cache-Control",
	"Last-Modified", "ETag", "X-Accel-Buffering",
}

var gatewayMethods = map[string]bool{
	http.MethodGet: true, http.MethodPost: true, http.MethodPut: true,
	http.MethodPatch: true, http.MethodDelete: true,
}

func newGatewayClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = gatewayHeaderTimeout
	return &http.Client{
		Transport: tr,
		// Never follow redirects: a redirect would carry the bearer to an
		// arbitrary place. 3xx answers become upstream_redirect.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func writeGatewayError(w http.ResponseWriter, status int, code GatewayError, msg string) {
	writeJSON(w, status, map[string]string{"error": msg, "code": string(code)})
}

// gatewayFamily is one local prefix the gateway forwards to one platform
// prefix.
type gatewayFamily struct {
	// local is the engine path prefix (with a trailing slash).
	local string
	// upstream is the platform path prefix (with a trailing slash).
	upstream string
	// scope, when set, is the OAuth scope the sign-in must hold. A sign-in
	// whose scopes are known and lack it is answered locally (missing_scope).
	scope string
	// allowEmpty maps the bare local prefix to the upstream prefix without
	// its trailing slash (/local/v1/remote-apps/ -> /api/apps, the list).
	allowEmpty bool
	// refusedFirst are first path segments that are never forwarded.
	refusedFirst []string
	// missingText is the message of the family's missing_scope answer.
	missingText string
}

// gatewayFamilies are the gateway path families. No local prefix is a
// prefix of another ("/local/v1/remote-apps/", "/local/v1/remote-bots/" and
// "/local/v1/remote-code/" do not start with "/local/v1/remote/"), so at
// most one matches.
var gatewayFamilies = []gatewayFamily{
	{local: pathRemoteApps, upstream: appsPrefix, scope: "apps", allowEmpty: true, refusedFirst: []string{"org", "promote"}, missingText: "Sign in again to use Apps"},
	{local: pathRemoteBots, upstream: botsPrefix, scope: "bots", allowEmpty: true, missingText: "Sign in again to use Bots"},
	// No allowEmpty: /api/code has no root route, so the bare prefix is
	// bad_path.
	{local: pathRemoteCode, upstream: codePrefix, scope: "code", missingText: "Sign in again to use Code Cloud"},
	// The studio family refuses "bots": /api/studio/bots needs the bots
	// scope, so Bot calls go through /local/v1/remote-bots/ only.
	{local: pathRemote, upstream: studioPrefix, refusedFirst: []string{"bots"}},
}

// familyOf returns the family whose local prefix starts p.
func familyOf(p string) (gatewayFamily, bool) {
	for _, f := range gatewayFamilies {
		if strings.HasPrefix(p, f.local) {
			return f, true
		}
	}
	return gatewayFamily{}, false
}

// gatewayPath maps the request path to the platform path of its family. It
// works on the escaped path, so encoded separators and dots are seen, and
// refuses anything that could leave the family's platform prefix.
func gatewayPath(r *http.Request) (string, gatewayFamily, bool) {
	esc := r.URL.EscapedPath()
	fam, ok := familyOf(esc)
	if !ok {
		return "", gatewayFamily{}, false
	}
	rest := esc[len(fam.local):]
	if rest == "" {
		if fam.allowEmpty {
			return strings.TrimSuffix(fam.upstream, "/"), fam, true
		}
		return "", fam, false
	}
	if strings.Contains(rest, `\`) {
		return "", fam, false
	}
	lower := strings.ToLower(rest)
	for _, bad := range []string{"%2f", "%5c", "%2e"} {
		if strings.Contains(lower, bad) {
			return "", fam, false
		}
	}
	segs := strings.Split(rest, "/")
	for _, seg := range segs {
		if seg == "" || seg == "." || seg == ".." {
			return "", fam, false
		}
	}
	for _, refused := range fam.refusedFirst {
		// Case-insensitive on purpose: stricter than the platform, which
		// matches exactly; app slugs are lowercase (apps.Slugify), so no
		// real app is refused by this.
		if strings.EqualFold(segs[0], refused) {
			return "", fam, false
		}
	}
	return fam.upstream + rest, fam, true
}

// isRemotePath reports whether r targets the gateway. The engine routes these
// before the mux, which would otherwise redirect unclean paths instead of
// refusing them. Both forms are checked: Path is decoded, so an encoded
// separator such as /local/v1/remote%2F.. only shows the prefix in one of
// them, and either way the request must reach gatewayPath to be refused.
//
// Bodies: up to gatewayBufferLimit they are buffered (a token rejection can
// be retried). A larger body with a declared Content-Length, up to
// gatewayBodyLimit, is streamed and not retried. A body without a
// Content-Length (chunked) is buffered, so it is limited to
// gatewayBufferLimit.
//
// tokenRejected reports whether a 401 means the platform refused the access
// token, which the server signals with WWW-Authenticate: Bearer
// error="invalid_token" (OAuthStudioBearerMiddleware). Any other 401 is a
// route-level answer and is relayed unchanged: it must not refresh or
// expire the sign-in.
func tokenRejected(resp *http.Response) bool {
	if resp.StatusCode != http.StatusUnauthorized {
		return false
	}
	for _, v := range resp.Header.Values("WWW-Authenticate") {
		if strings.Contains(strings.ToLower(v), `error="invalid_token"`) {
			return true
		}
	}
	return false
}

// scopeRefused reports whether resp is the platform's 403 insufficient_scope
// for scope (WWW-Authenticate: Bearer error="insufficient_scope",
// scope="<scope>", set by OAuthStudioBearerMiddleware).
func scopeRefused(resp *http.Response, scope string) bool {
	if resp.StatusCode != http.StatusForbidden {
		return false
	}
	for _, v := range resp.Header.Values("WWW-Authenticate") {
		lower := strings.ToLower(v)
		if strings.Contains(lower, "insufficient_scope") && strings.Contains(v, `scope="`+scope+`"`) {
			return true
		}
	}
	return false
}

// writeMissingScope answers 403 missing_scope: the sign-in lacks the
// family's scope.
func writeMissingScope(w http.ResponseWriter, fam gatewayFamily) {
	msg := fam.missingText
	if msg == "" {
		msg = "Sign in again to use this section"
	}
	writeJSON(w, http.StatusForbidden, map[string]string{
		"error": msg,
		"code":  string(GatewayMissingScope),
		"scope": fam.scope,
	})
}

func isRemotePath(r *http.Request) bool {
	_, decoded := familyOf(r.URL.Path)
	_, escaped := familyOf(r.URL.EscapedPath())
	return decoded || escaped
}

func (s *server) handleRemote(w http.ResponseWriter, r *http.Request) {
	if !gatewayMethods[r.Method] {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	target, fam, ok := gatewayPath(r)
	if !ok {
		writeGatewayError(w, http.StatusBadRequest, GatewayBadPath, "this platform path is not allowed")
		return
	}
	m := s.platform
	if fam.scope != "" && m.scopeKnownMissing(fam.scope) {
		writeMissingScope(w, fam)
		return
	}
	ctx := r.Context()

	if r.ContentLength > gatewayBodyLimit {
		writeGatewayError(w, http.StatusRequestEntityTooLarge, GatewayTooLarge, "the request body is too large")
		return
	}
	body := http.MaxBytesReader(w, r.Body, gatewayBodyLimit)
	var buffered []byte
	streamed := r.ContentLength > gatewayBufferLimit
	if !streamed {
		b, err := io.ReadAll(io.LimitReader(body, gatewayBufferLimit+1))
		if err != nil {
			var tooBig *http.MaxBytesError
			switch {
			case ctx.Err() != nil:
			case errors.As(err, &tooBig):
				writeGatewayError(w, http.StatusRequestEntityTooLarge, GatewayTooLarge, "the request body is too large")
			default:
				writeError(w, http.StatusBadRequest, "could not read the request body")
			}
			return
		}
		if len(b) > gatewayBufferLimit {
			writeGatewayError(w, http.StatusRequestEntityTooLarge, GatewayTooLarge, "the request body is too large")
			return
		}
		buffered = b
	}

	platformURL, token, err := m.accessToken(ctx)
	if err != nil {
		s.gatewayTokenError(w, r, target, err)
		return
	}

	send := func(platformURL, token string) (*http.Response, error) {
		u := platformURL + target
		if r.URL.RawQuery != "" {
			u += "?" + r.URL.RawQuery
		}
		var rd io.Reader
		if streamed {
			rd = body
		} else if len(buffered) > 0 {
			rd = bytes.NewReader(buffered)
		}
		out, err := http.NewRequestWithContext(ctx, r.Method, u, rd)
		if err != nil {
			return nil, err
		}
		for _, h := range gatewayRequestHeaders {
			if v := r.Header.Values(h); len(v) > 0 {
				out.Header[http.CanonicalHeaderKey(h)] = append([]string(nil), v...)
			}
		}
		if streamed {
			out.ContentLength = r.ContentLength
		}
		out.Header.Set("Authorization", "Bearer "+token)
		out.Header.Set("X-Requested-With", "XMLHttpRequest")
		return m.gatewayClient.Do(out)
	}

	resp, err := send(platformURL, token)
	if err == nil && tokenRejected(resp) {
		resp.Body.Close()
		resp = nil
		var rerr error
		platformURL, token, rerr = m.refreshAfterReject(ctx, token)
		if rerr != nil {
			s.gatewayTokenError(w, r, target, rerr)
			return
		}
		if streamed {
			// The body is gone; the next request uses the new token.
			s.logRemote(r, target, http.StatusUnauthorized)
			writeGatewayError(w, http.StatusUnauthorized, GatewayRetry, "the platform sign-in was refreshed; send the request again")
			return
		}
		resp, err = send(platformURL, token)
		if err == nil && tokenRejected(resp) {
			resp.Body.Close()
			m.markExpired(platformURL, token)
			s.logRemote(r, target, http.StatusUnauthorized)
			writeGatewayError(w, http.StatusUnauthorized, GatewayExpired, errPlatformExpired.Error())
			return
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		log.Printf("desktop-engine: remote %s %s: platform unreachable", r.Method, target)
		writeGatewayError(w, http.StatusBadGateway, GatewayUnreachable, "could not reach "+hostOf(platformURL))
		return
	}
	defer resp.Body.Close()
	if fam.scope != "" && scopeRefused(resp, fam.scope) {
		// The platform says the token lacks this family's scope: answer
		// like the local check so the UI asks for a new sign-in. The
		// sign-in itself stays valid (not marked expired).
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, gatewayBufferLimit))
		s.logRemote(r, target, http.StatusForbidden)
		writeMissingScope(w, fam)
		return
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 && resp.StatusCode != http.StatusNotModified {
		s.logRemote(r, target, resp.StatusCode)
		writeGatewayError(w, http.StatusBadGateway, GatewayRedirect, "the platform answered with a redirect")
		return
	}
	// Log before relaying: the status is known, and a client that has read
	// the whole body must already find the line.
	s.logRemote(r, target, resp.StatusCode)
	s.relay(w, resp)
}

// gatewayTokenError answers a failed accessToken / refreshAfterReject.
func (s *server) gatewayTokenError(w http.ResponseWriter, r *http.Request, target string, err error) {
	switch {
	case errors.Is(err, errPlatformNotConnected):
		writeGatewayError(w, http.StatusConflict, GatewayNotConnected, err.Error())
	case errors.Is(err, errPlatformExpired):
		s.logRemote(r, target, http.StatusUnauthorized)
		writeGatewayError(w, http.StatusUnauthorized, GatewayExpired, err.Error())
	case r.Context().Err() != nil || errors.Is(err, context.Canceled):
		return
	default:
		log.Printf("desktop-engine: remote %s %s: sign-in refresh failed", r.Method, target)
		writeGatewayError(w, http.StatusBadGateway, GatewayUnreachable, "could not refresh the platform sign-in")
	}
}

// relay copies the allowlisted headers and the body, flushing every chunk.
func (s *server) relay(w http.ResponseWriter, resp *http.Response) {
	for _, h := range gatewayResponseHeaders {
		if v := resp.Header.Values(h); len(v) > 0 {
			w.Header()[http.CanonicalHeaderKey(h)] = append([]string(nil), v...)
		}
	}
	w.WriteHeader(resp.StatusCode)
	rc := http.NewResponseController(w)
	_ = rc.Flush()
	buf := make([]byte, gatewayCopyBuffer)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			_ = rc.Flush()
		}
		if err != nil {
			return
		}
	}
}

func (s *server) logRemote(r *http.Request, target string, status int) {
	log.Printf("desktop-engine: remote %s %s -> %d", r.Method, target, status)
}
