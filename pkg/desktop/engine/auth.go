package engine

import (
	"crypto/subtle"
	"net"
	"net/http"
	"strings"
)

// DefaultOrigins are the origins Tauri v2 uses for the bundled frontend on
// macOS/Linux (tauri://localhost) and Windows (http(s)://tauri.localhost).
var DefaultOrigins = []string{
	"tauri://localhost",
	"http://tauri.localhost",
	"https://tauri.localhost",
}

// corsMethods are the methods the webview may call cross-origin. Every
// method used by a route in routes() must be listed, or the browser's
// preflight blocks it in the packaged app (curl and tests without an Origin
// would not notice).
const corsMethods = "GET, POST, PUT, PATCH, DELETE"

// corsAllowHeaders are the request headers the webview may send. Studio chat's
// teamFetch adds X-Requested-With and X-Astonish-Team to every call; SSE
// re-attach may send Last-Event-ID.
const corsAllowHeaders = "Authorization, Content-Type, X-Requested-With, X-Astonish-Team, Last-Event-ID, Accept"

// requireLocalClient guards every engine route. A request must:
//   - carry a loopback Host header (DNS-rebinding guard),
//   - come from an allowed Origin when an Origin header is present,
//   - present the per-launch bearer token (or ?token= on the WebSocket routes
//     — the spike and session terminals — since browsers cannot set headers
//     on WebSocket upgrades).
func requireLocalClient(token string, allowedOrigins []string, next http.Handler) http.Handler {
	allowed := make(map[string]bool, len(allowedOrigins))
	for _, o := range allowedOrigins {
		allowed[strings.TrimRight(o, "/")] = true
	}
	want := []byte(token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isLoopbackHost(r.Host) {
			writeError(w, http.StatusForbidden, "forbidden host")
			return
		}
		origin := r.Header.Get("Origin")
		// The Bot computer viewer (vnc.go) is loaded by an <iframe>, which
		// cannot send the bearer: its 256-bit ticket in the path is the
		// credential, checked by handleVNC. Exactly the /local/v1/vnc/
		// prefix is exempt. Its Origin must be absent, an app origin, or
		// the engine's own origin (the viewer page's KasmVNC WebSocket
		// sends it).
		if isVNCPath(r) {
			if origin != "" && !allowed[origin] && origin != "http://"+r.Host {
				writeError(w, http.StatusForbidden, "forbidden origin")
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		// The Code Cloud terminal tunnel (code_terminal.go) is a browser
		// WebSocket, which cannot send the bearer either: its ticket is the
		// credential, checked by handleCodeTerminal. Exactly the
		// /local/v1/code-terminal/ prefix is exempt; its Origin must be
		// absent or an app origin.
		if isCodeTerminalPath(r) {
			if origin != "" && !allowed[origin] {
				writeError(w, http.StatusForbidden, "forbidden origin")
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		if origin != "" {
			if !allowed[origin] {
				writeError(w, http.StatusForbidden, "forbidden origin")
				return
			}
			h := w.Header()
			h.Set("Access-Control-Allow-Origin", origin)
			h.Set("Vary", "Origin")
		}
		if r.Method == http.MethodOptions {
			if origin == "" {
				writeError(w, http.StatusForbidden, "forbidden origin")
				return
			}
			h := w.Header()
			// X-Requested-With and X-Astonish-Team: Studio chat's teamFetch sends
			// them on every call (P5b); the gateway forwards only the team.
			h.Set("Access-Control-Allow-Headers", corsAllowHeaders)
			h.Set("Access-Control-Allow-Methods", corsMethods)
			h.Set("Access-Control-Max-Age", "600")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		// The app preview sandbox document is loaded by an <iframe>, which
		// cannot send the bearer; it is the same static document for everyone
		// and holds no data (apps get their data by postMessage from the page).
		if r.URL.Path == pathAppSandbox && r.Method == http.MethodGet {
			next.ServeHTTP(w, r)
			return
		}
		got := bearerToken(r)
		if got == "" && tokenQueryAllowed(r.URL.Path) {
			got = r.URL.Query().Get("token")
		}
		if got == "" || subtle.ConstantTimeCompare([]byte(got), want) != 1 {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func bearerToken(r *http.Request) string {
	v := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(v) > len(prefix) && strings.EqualFold(v[:len(prefix)], prefix) {
		return strings.TrimSpace(v[len(prefix):])
	}
	return ""
}

func isLoopbackHost(hostport string) bool {
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		host = hostport
	}
	host = strings.Trim(host, "[]")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// tokenQueryAllowed reports whether path is a WebSocket route that may carry
// the token as ?token= (browsers cannot set headers on WebSocket upgrades):
// the spike and a session terminal (/local/v1/repositories/{rid}/sessions/{sid}/terminal).
func tokenQueryAllowed(path string) bool {
	if path == pathSpikeWS {
		return true
	}
	rest, ok := strings.CutPrefix(path, pathRepositories+"/")
	if !ok {
		return false
	}
	parts := strings.Split(rest, "/")
	return len(parts) == 4 && parts[0] != "" && parts[1] == "sessions" && parts[2] != "" && parts[3] == "terminal"
}
