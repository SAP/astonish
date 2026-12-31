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
// so the engine forwards /local/v1/remote/<path> to
// <platform>/api/studio/<path> with the stored sign-in's access token.
//
// The forwarder is hand-written rather than httputil.ReverseProxy so that
// exactly the allowlisted headers cross in each direction and every chunk of
// a streamed (SSE) answer is flushed as it arrives.
const (
	pathRemote           = "/local/v1/remote/"
	studioPrefix         = "/api/studio/"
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

// gatewayPath maps the request path to the platform path under
// /api/studio/. It works on the escaped path, so encoded separators and
// dots are seen, and refuses anything that could leave /api/studio/.
func gatewayPath(r *http.Request) (string, bool) {
	esc := r.URL.EscapedPath()
	if !strings.HasPrefix(esc, pathRemote) {
		return "", false
	}
	rest := esc[len(pathRemote):]
	if rest == "" || strings.Contains(rest, `\`) {
		return "", false
	}
	lower := strings.ToLower(rest)
	for _, bad := range []string{"%2f", "%5c", "%2e"} {
		if strings.Contains(lower, bad) {
			return "", false
		}
	}
	for _, seg := range strings.Split(rest, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", false
		}
	}
	return studioPrefix + rest, true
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

func isRemotePath(r *http.Request) bool {
	return strings.HasPrefix(r.URL.Path, pathRemote) || strings.HasPrefix(r.URL.EscapedPath(), pathRemote)
}

func (s *server) handleRemote(w http.ResponseWriter, r *http.Request) {
	if !gatewayMethods[r.Method] {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	target, ok := gatewayPath(r)
	if !ok {
		writeGatewayError(w, http.StatusBadRequest, GatewayBadPath, "this platform path is not allowed")
		return
	}
	m := s.platform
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
	if resp.StatusCode >= 300 && resp.StatusCode < 400 && resp.StatusCode != http.StatusNotModified {
		s.logRemote(r, target, resp.StatusCode)
		writeGatewayError(w, http.StatusBadGateway, GatewayRedirect, "the platform answered with a redirect")
		return
	}
	s.relay(w, resp)
	s.logRemote(r, target, resp.StatusCode)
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
