// Command fakeplatform is a tiny Astonish platform for the desktop connect
// smoke: OAuth discovery, authorize (302 to the loopback redirect, checking
// client_id, the redirect and S256), token (PKCE, refresh rotation, replay
// answers invalid_grant), revoke and GET /api/studio/whoami. For the
// gateway smoke (P4b) it also serves, with a valid bearer only (otherwise
// 401 with WWW-Authenticate like the real server):
//
//   - GET /api/studio/sessions: the chats (seeded s1 "Hello", s2 "World");
//   - GET/DELETE /api/studio/sessions/{id}, .../status, .../stop and
//     .../stream (replay plus live follow of a running turn; 404 when idle);
//   - POST /api/studio/chat: with a message, a turn on a detached runner
//     (session, text "pong: <message>", done; "wait" waits for stop; "tool"
//     runs a write_file tool call that, like the real agent, is refused with
//     authorization_denied unless the token holds chat:tools); an empty
//     message answers three SSE frames 300 ms apart (P4b);
//   - P5b: the "report" message writes /tmp/report.md (tool_call,
//     tool_result, artifact, report_marker, a text with an astonish-report
//     fence) and the session detail lists it with isReport; GET
//     /api/studio/artifacts/content, /artifacts and /artifacts/pdf serve it;
//   - P5b: model-status and PATCH model (a pin), the provider and model
//     lists (/api/studio/providers/...), and the "net" message's network
//     denial with network-denials and approve / approve-broader / deny
//     (GET /debug/grants lists what was granted or denied);
//   - P5b teams: X-Astonish-Team selects the team (default or research;
//     another answers 403 "user is not a member of this team"); chats are
//     per team (t1 "Team chat" is in research); GET /api/studio/teams;
//   - P5c: the Apps API under /api/apps (apps.go), for tokens holding the
//     apps scope;
//   - P5d: the Bots API under /api/studio/bots and the Bot computer view
//     under /api/browser/vnc (bots.go), for tokens holding the bots scope;
//   - P6a: the Code Cloud API under /api/code (code.go), for tokens
//     holding the code scope;
//   - token answers carry the granted "scope" (the requested scopes it
//     offers to the CLI client: openid, offline_access, chat, chat:tools,
//     apps, bots, code). With FAKE_PLATFORM_NO_APPS=1 it neither advertises
//     nor grants apps (a platform without Apps for the desktop), and with
//     FAKE_PLATFORM_NO_BOTS=1 / FAKE_PLATFORM_NO_CODE=1 the same for bots /
//     code;
//   - every Studio answer carries Set-Cookie and X-Secret, which the
//     gateway must not pass back.
//
// Debug routes: GET /debug/revoked lists the revoked tokens, GET
// /debug/last-request shows the last /api/studio, /api/apps, /api/code or /api/browser/vnc request as received
// (method, path, query, headers) and POST /debug/revoke-all forgets every
// access and refresh token (a server-side sign-out). It prints {"port":N}
// on stdout once it listens on 127.0.0.1.
//
//	go run ./tests/desktopsmoke/fakeplatform [-no-whoami] [-email you@x]
package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

type state struct {
	mu      sync.Mutex
	seq     int
	codes   map[string]string
	refresh map[string]bool
	used    map[string]bool
	access  map[string]bool
	// scopes per code, access token and refresh token (granted = requested
	// minus anything this platform does not offer).
	scopes  map[string]string
	revoked []string
	last    map[string]any
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// offersApps is false with FAKE_PLATFORM_NO_APPS=1: apps is then neither
// advertised in astonish_cli_scopes nor granted.
var offersApps = os.Getenv("FAKE_PLATFORM_NO_APPS") != "1"

// offersBots is false with FAKE_PLATFORM_NO_BOTS=1: bots is then neither
// advertised in astonish_cli_scopes nor granted.
var offersBots = os.Getenv("FAKE_PLATFORM_NO_BOTS") != "1"

// offersCode is false with FAKE_PLATFORM_NO_CODE=1: code is then neither
// advertised in astonish_cli_scopes nor granted.
var offersCode = os.Getenv("FAKE_PLATFORM_NO_CODE") != "1"

// cliScopes are the scopes advertised to the CLI client.
func cliScopes() []string {
	out := []string{"chat", "chat:tools"}
	if offersApps {
		out = append(out, "apps")
	}
	if offersBots {
		out = append(out, "bots")
	}
	if offersCode {
		out = append(out, "code")
	}
	return out
}

// grantScopes keeps the requested scopes this platform offers, like the
// real first-party CLI client (chat, chat:tools, apps, bots and code plus the protocol
// scopes; tool:execute is refused, as on the real server).
func grantScopes(requested string) string {
	var out []string
	for _, s := range strings.Fields(requested) {
		switch s {
		case "openid", "offline_access", "chat", "chat:tools":
			out = append(out, s)
		case "apps":
			if offersApps {
				out = append(out, s)
			}
		case "bots":
			if offersBots {
				out = append(out, s)
			}
		case "code":
			if offersCode {
				out = append(out, s)
			}
		}
	}
	return strings.Join(out, " ")
}

func hasScope(scopes, want string) bool {
	for _, s := range strings.Fields(scopes) {
		if s == want {
			return true
		}
	}
	return false
}

func main() {
	noWhoAmI := flag.Bool("no-whoami", false, "serve no /api/studio/whoami (an older server)")
	email := flag.String("email", "dev@astonish.local", "the signed-in user's email")
	flag.Parse()

	st := &state{codes: map[string]string{}, refresh: map[string]bool{}, used: map[string]bool{}, access: map[string]bool{}, scopes: map[string]string{}}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	base := fmt.Sprintf("http://127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"issuer": base, "authorization_endpoint": base + "/oauth/authorize",
			"token_endpoint": base + "/oauth/token", "revocation_endpoint": base + "/oauth/revoke",
			"code_challenge_methods_supported": []string{"S256"},
			"astonish_cli_scopes":              cliScopes(),
		})
	})
	mux.HandleFunc("GET /oauth/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		redirect, err := url.Parse(q.Get("redirect_uri"))
		if q.Get("client_id") != "astonish-cli" || err != nil || redirect.Scheme != "http" ||
			redirect.Hostname() != "127.0.0.1" || redirect.Path != "/oauth/callback" ||
			q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
			http.Error(w, "bad authorize request", http.StatusBadRequest)
			return
		}
		st.mu.Lock()
		st.seq++
		code := fmt.Sprintf("code-%d", st.seq)
		st.codes[code] = q.Get("code_challenge")
		st.scopes[code] = grantScopes(q.Get("scope"))
		st.mu.Unlock()
		redirect.RawQuery = url.Values{"code": {code}, "state": {q.Get("state")}}.Encode()
		// Test fake: redirect_uri is checked above to be a 127.0.0.1 loopback callback.
		// #nosec G710 -- loopback-only redirect in a test fake.
		http.Redirect(w, r, redirect.String(), http.StatusFound)
	})
	mux.HandleFunc("POST /oauth/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		st.mu.Lock()
		defer st.mu.Unlock()
		bad := func() {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": "invalid grant"})
		}
		var scope string
		switch r.Form.Get("grant_type") {
		case "authorization_code":
			ch, ok := st.codes[r.Form.Get("code")]
			delete(st.codes, r.Form.Get("code"))
			scope = st.scopes[r.Form.Get("code")]
			sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
			if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != ch {
				bad()
				return
			}
		case "refresh_token":
			rt := r.Form.Get("refresh_token")
			if st.used[rt] || !st.refresh[rt] {
				bad()
				return
			}
			delete(st.refresh, rt)
			st.used[rt] = true
			scope = st.scopes[rt]
		default:
			bad()
			return
		}
		st.seq++
		at, rt := fmt.Sprintf("fake-access-%d", st.seq), fmt.Sprintf("fake-refresh-%d", st.seq)
		st.access[at], st.refresh[rt] = true, true
		st.scopes[at], st.scopes[rt] = scope, scope
		writeJSON(w, http.StatusOK, map[string]any{"access_token": at, "refresh_token": rt, "expires_in": 900, "token_type": "Bearer", "scope": scope})
	})
	mux.HandleFunc("POST /oauth/revoke", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		st.mu.Lock()
		st.revoked = append(st.revoked, r.Form.Get("token"))
		delete(st.refresh, r.Form.Get("token"))
		st.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /debug/revoked", func(w http.ResponseWriter, _ *http.Request) {
		st.mu.Lock()
		list := append([]string{}, st.revoked...)
		st.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"revoked": list})
	})
	mux.HandleFunc("GET /debug/last-request", func(w http.ResponseWriter, _ *http.Request) {
		st.mu.Lock()
		last := st.last
		st.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"last": last})
	})
	mux.HandleFunc("POST /debug/revoke-all", func(w http.ResponseWriter, _ *http.Request) {
		st.mu.Lock()
		st.access, st.refresh = map[string]bool{}, map[string]bool{}
		st.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})
	// studio records the request and checks the bearer.
	studio := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			st.mu.Lock()
			st.last = map[string]any{"method": r.Method, "path": r.URL.Path, "query": r.URL.RawQuery, "headers": r.Header.Clone(), "team": teamOf(r)}
			ok := st.access[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
			st.mu.Unlock()
			w.Header().Set("Set-Cookie", "leak=1")
			w.Header().Set("X-Secret", "1")
			if !ok {
				w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
				return
			}
			// Like OAuthStudioBearerMiddleware: a team header names a team
			// the user must belong to.
			if !isMemberTeam(teamOf(r)) {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "user is not a member of this team"})
				return
			}
			h(w, r)
		}
	}
	chats := newChatStore()
	registerChatRoutes(mux, chats, studio)
	registerExtrasRoutes(mux, chats, studio)
	extras := newExtrasState()
	chats.onNet = extras.recordDenial
	registerModelRoutes(mux, extras, studio)
	registerAppRoutes(mux, newAppStore(), studio, func(r *http.Request) bool {
		st.mu.Lock()
		defer st.mu.Unlock()
		return hasScope(st.scopes[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")], "apps")
	})
	registerBotRoutes(mux, newBotStore(), studio, func(r *http.Request) bool {
		st.mu.Lock()
		defer st.mu.Unlock()
		return hasScope(st.scopes[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")], "bots")
	})
	registerCodeRoutes(mux, newCodeStore(), studio, func(r *http.Request) bool {
		st.mu.Lock()
		defer st.mu.Unlock()
		return hasScope(st.scopes[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")], "code")
	})
	mux.HandleFunc("POST /api/studio/chat", studio(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			SessionID string `json:"sessionId"`
			Message   string `json:"message"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req)
		if req.Message != "" {
			st.mu.Lock()
			tools := hasScope(st.scopes[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")], "chat:tools")
			st.mu.Unlock()
			chats.handleChatTurn(w, r, req.SessionID, req.Message, tools)
			return
		}
		// An empty message: the P4b gateway smoke's three timed frames.
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		rc := http.NewResponseController(w)
		for i := 1; i <= 3; i++ {
			if i > 1 {
				select {
				case <-time.After(300 * time.Millisecond):
				case <-r.Context().Done():
					return
				}
			}
			fmt.Fprintf(w, "event: text\ndata: {\"n\":%d}\n\n", i)
			_ = rc.Flush()
		}
	}))
	if !*noWhoAmI {
		mux.HandleFunc("GET /api/studio/whoami", func(w http.ResponseWriter, r *http.Request) {
			st.mu.Lock()
			ok := st.access[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
			st.mu.Unlock()
			if !ok {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"user":   map[string]string{"id": "u1", "email": *email, "displayName": "Dev Admin"},
				"org":    "acme",
				"team":   "core",
				"server": map[string]any{"version": "fake-1.0", "desktopApi": 1},
			})
		})
	}
	fmt.Printf("{\"port\":%d}\n", ln.Addr().(*net.TCPAddr).Port)
	srv := &http.Server{Handler: withPreview(mux), ReadHeaderTimeout: 5 * time.Second}
	if err := srv.Serve(ln); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
