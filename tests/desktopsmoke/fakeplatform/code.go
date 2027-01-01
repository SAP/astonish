package main

// Fake Code Cloud API for the desktop code smoke (P6a). Every route needs a
// valid bearer that holds the code scope (403 insufficient_scope with
// WWW-Authenticate otherwise, like OAuthStudioBearerMiddleware's /api/code
// family) and follows the team header. Sessions are kept in memory per
// team; shapes follow web/src/api/code.ts:
//
//   - GET /api/code/sessions lists them; POST creates one (status running);
//   - GET and DELETE /api/code/sessions/{id} (DELETE answers 204);
//   - GET .../files?path= ({path, entries:[README.md]}), GET
//     .../files/content?path=README.md ("hello");
//   - GET .../git ({linked:false, message}), GET .../git/changes
//     ({repo:false, changes:[]});
//   - GET /api/code/projects ([p1 "astonish", ready, currentEnv 1]); POST
//     /api/code/projects/p1/sessions creates a session in p1;
//   - P6b: GET /api/code/sessions/{id}/terminal is a WebSocket echo that,
//     like the platform's terminal, refuses a client sending an Origin (the
//     engine's tunnel sends none); GET and POST .../browser answer
//     {state:"running", view_available:true,
//     proxy_url:"/api/browser/vnc/<id>/"}, and the fake VNC route
//     (bots.go) accepts a code token too (vncAllowsCode);
//   - P6b preview: GET /api/code/sessions/{id}/ports lists one port, 5173,
//     whose previewUrl is http://p<16 hex>-5173-preview.localhost:<fake
//     port>/__astonish_preview?t=<token>; the fake's handler routes that
//     Host (servePreview): the exchange sets astonish_preview and
//     astonish_preview_embed and answers 302 to /; with the cookie, / is
//     <h1>fake preview</h1> (with X-Frame-Options DENY, a frame-ancestors
//     CSP and an app cookie), /asset.js is an asset, /whoami answers
//     whether app_session came back and /hmr a WebSocket
//     echo; anything without the cookie is 403 "Preview access required";
//   - the credential routes (POST /api/code/github/oauth/start, PUT
//     /api/code/projects/{id}/secrets (declarations) and PUT
//     /api/code/projects/{id}/secrets/{name}/value) refuse OAuth bearers
//     with 403 {"error":"this route needs a Studio session"} (no
//     insufficient_scope: the scope does not help).

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

type fakeCodeSession struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Status    string `json:"status"`
	CreatedAt string `json:"createdAt"`
	UpdatedAt string `json:"updatedAt"`
	IsRunning bool   `json:"isRunning"`
	ProjectID string `json:"projectId,omitempty"`
	Branch    string `json:"branch,omitempty"`
	team      string
}

type codeStore struct {
	mu       sync.Mutex
	seq      int
	sessions map[string]*fakeCodeSession
}

func newCodeStore() *codeStore { return &codeStore{sessions: map[string]*fakeCodeSession{}} }

// fakeCodeProject is the one project every team sees.
func fakeCodeProject(sessions []string) map[string]any {
	return map[string]any{
		"id": "p1", "slug": "astonish", "name": "astonish",
		"repoOwner": "acme", "repoName": "astonish",
		"repoUrl": "https://github.com/acme/astonish", "cloneUrl": "https://github.com/acme/astonish.git",
		"defaultBranch": "main", "private": true, "currentEnv": 1, "status": "ready",
		"steps": []any{}, "sessions": sessions,
	}
}

// registerCodeRoutes adds the Code Cloud API. studio wraps each with the
// bearer check and request recording; hasCode reports whether the request's
// token holds the code scope.
func registerCodeRoutes(mux *http.ServeMux, s *codeStore, studio func(http.HandlerFunc) http.HandlerFunc, hasCode func(*http.Request) bool) {
	// The fake VNC route (bots.go) lets a code token open a Code Cloud
	// session's computer, like the platform's VNC session gate.
	vncAllowsCode = hasCode
	previewStore = s
	code := func(h http.HandlerFunc) http.HandlerFunc {
		return studio(func(w http.ResponseWriter, r *http.Request) {
			if !hasCode(r) {
				w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope", scope="code"`)
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "insufficient_scope", "scope": "code"})
				return
			}
			h(w, r)
		})
	}
	now := func() string { return time.Now().UTC().Format(time.RFC3339) }
	// withSession resolves {id} for the team and runs h with mu held.
	withSession := func(h func(w http.ResponseWriter, r *http.Request, cs *fakeCodeSession)) http.HandlerFunc {
		return code(func(w http.ResponseWriter, r *http.Request) {
			s.mu.Lock()
			defer s.mu.Unlock()
			cs := s.sessions[r.PathValue("id")]
			if cs == nil || cs.team != teamOf(r) {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": "session not found"})
				return
			}
			h(w, r, cs)
		})
	}
	create := func(w http.ResponseWriter, r *http.Request, project string) {
		var req struct {
			Title  string `json:"title"`
			Branch string `json:"branch"`
		}
		if err := decodeBody(r, &req); err != nil && !errors.Is(err, io.EOF) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body"})
			return
		}
		// Like the platform: a project session's branch must exist on
		// GitHub; the fake knows only feature/x (besides main).
		if project != "" && req.Branch != "" && req.Branch != "main" && req.Branch != "feature/x" {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "Branch not found on GitHub"})
			return
		}
		if req.Branch == "main" {
			req.Branch = ""
		}
		s.mu.Lock()
		s.seq++
		title := req.Title
		if title == "" {
			title = fmt.Sprintf("Session %d", s.seq)
		}
		cs := &fakeCodeSession{
			ID: fmt.Sprintf("code-%d", s.seq), Title: title, Status: "running", IsRunning: true,
			CreatedAt: now(), UpdatedAt: now(), ProjectID: project, Branch: req.Branch, team: teamOf(r),
		}
		s.sessions[cs.ID] = cs
		out := *cs
		s.mu.Unlock()
		writeJSON(w, http.StatusCreated, out)
	}

	mux.HandleFunc("GET /api/code/sessions", code(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		list := []fakeCodeSession{}
		for _, cs := range s.sessions {
			if cs.team == teamOf(r) {
				list = append(list, *cs)
			}
		}
		s.mu.Unlock()
		sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
		writeJSON(w, http.StatusOK, list)
	}))
	mux.HandleFunc("POST /api/code/sessions", code(func(w http.ResponseWriter, r *http.Request) {
		create(w, r, "")
	}))
	mux.HandleFunc("GET /api/code/sessions/{id}", withSession(func(w http.ResponseWriter, _ *http.Request, cs *fakeCodeSession) {
		writeJSON(w, http.StatusOK, *cs)
	}))
	mux.HandleFunc("DELETE /api/code/sessions/{id}", withSession(func(w http.ResponseWriter, _ *http.Request, cs *fakeCodeSession) {
		delete(s.sessions, cs.ID)
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("GET /api/code/sessions/{id}/files", withSession(func(w http.ResponseWriter, r *http.Request, _ *fakeCodeSession) {
		dir := r.URL.Query().Get("path")
		entries := []map[string]any{}
		if dir == "" {
			entries = append(entries, map[string]any{"name": "README.md", "path": "README.md", "dir": false, "size": 5})
		}
		writeJSON(w, http.StatusOK, map[string]any{"path": dir, "entries": entries})
	}))
	mux.HandleFunc("GET /api/code/sessions/{id}/files/content", withSession(func(w http.ResponseWriter, r *http.Request, _ *fakeCodeSession) {
		if r.URL.Query().Get("path") != "README.md" {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "file not found"})
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "hello")
	}))
	mux.HandleFunc("GET /api/code/sessions/{id}/git", withSession(func(w http.ResponseWriter, _ *http.Request, cs *fakeCodeSession) {
		if cs.Branch != "" {
			writeJSON(w, http.StatusOK, map[string]any{"linked": true, "branch": cs.Branch, "ahead": 0, "behind": 0, "dirty": 0, "tracking": true})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"linked": false, "ahead": 0, "behind": 0, "dirty": 0, "tracking": false, "message": "not a git repository"})
	}))
	mux.HandleFunc("GET /api/code/sessions/{id}/git/changes", withSession(func(w http.ResponseWriter, _ *http.Request, _ *fakeCodeSession) {
		writeJSON(w, http.StatusOK, map[string]any{"repo": false, "changes": []any{}, "files": []any{}})
	}))
	mux.HandleFunc("GET /api/code/projects", code(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		ids := []string{}
		for _, cs := range s.sessions {
			if cs.team == teamOf(r) && cs.ProjectID == "p1" {
				ids = append(ids, cs.ID)
			}
		}
		s.mu.Unlock()
		sort.Strings(ids)
		writeJSON(w, http.StatusOK, []any{fakeCodeProject(ids)})
	}))
	mux.HandleFunc("POST /api/code/projects/{pid}/sessions", code(func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("pid") != "p1" {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "project not found"})
			return
		}
		create(w, r, "p1")
	}))
	// P6b: the session's terminal (a WebSocket echo) and browser status.
	// The session is looked up without holding mu for the whole tunnel.
	sessionOf := func(r *http.Request) *fakeCodeSession {
		s.mu.Lock()
		defer s.mu.Unlock()
		cs := s.sessions[r.PathValue("id")]
		if cs == nil || cs.team != teamOf(r) {
			return nil
		}
		return cs
	}
	// Like the platform's terminal: Origin-less clients only (a browser
	// page on another origin is refused).
	up := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return r.Header.Get("Origin") == "" }}
	mux.HandleFunc("GET /api/code/sessions/{id}/terminal", code(func(w http.ResponseWriter, r *http.Request) {
		if sessionOf(r) == nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "session not found"})
			return
		}
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		for {
			mt, msg, err := c.ReadMessage()
			if err != nil {
				return
			}
			if err := c.WriteMessage(mt, msg); err != nil {
				return
			}
		}
	}))
	mux.HandleFunc("GET /api/code/sessions/{id}/ports", withSession(func(w http.ResponseWriter, r *http.Request, cs *fakeCodeSession) {
		_, port, _ := net.SplitHostPort(r.Host)
		writeJSON(w, http.StatusOK, map[string]any{"status": "running", "ports": []map[string]any{{
			"port": 5173, "url": "http://localhost:5173",
			"previewUrl": "http://" + previewLabel(cs.ID, 5173) + ".localhost:" + port + "/__astonish_preview?t=" + previewToken(cs.ID),
		}}})
	}))
	browser := withSession(func(w http.ResponseWriter, _ *http.Request, cs *fakeCodeSession) {
		writeJSON(w, http.StatusOK, map[string]any{"state": "running", "view_available": true, "proxy_url": "/api/browser/vnc/" + cs.ID + "/"})
	})
	mux.HandleFunc("GET /api/code/sessions/{id}/browser", browser)
	mux.HandleFunc("POST /api/code/sessions/{id}/browser", browser)
	// Credential routes: browser-only, the scope does not help.
	browserOnly := code(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "this route needs a Studio session"})
	})
	mux.HandleFunc("POST /api/code/github/oauth/start", browserOnly)
	mux.HandleFunc("PUT /api/code/projects/{pid}/secrets", browserOnly)
	mux.HandleFunc("PUT /api/code/projects/{pid}/secrets/{name}/value", browserOnly)
}

// previewStore is the code store the fake preview host checks exchange
// tokens against.
var previewStore *codeStore

func knownPreviewSessions() []string {
	if previewStore == nil {
		return nil
	}
	previewStore.mu.Lock()
	defer previewStore.mu.Unlock()
	ids := make([]string, 0, len(previewStore.sessions))
	for id := range previewStore.sessions {
		ids = append(ids, id)
	}
	return ids
}

// Fake Code Cloud preview host (P6b), modelled on pkg/api/code_preview.go:
// a request whose Host's first label is p<16 hex>-<port>-preview is a
// preview request.
var fakePreviewHostRe = regexp.MustCompile(`^p[0-9a-f]{16}-[0-9]{1,5}-preview$`)

// previewLabel is the preview host's first label for a session's port.
func previewLabel(session string, port int) string {
	sum := sha256.Sum256([]byte(session))
	return fmt.Sprintf("p%s-%d-preview", hex.EncodeToString(sum[:8]), port)
}

// previewToken is the exchange token of a session (fixed per session).
func previewToken(session string) string {
	sum := sha256.Sum256([]byte("token:" + session))
	return hex.EncodeToString(sum[:16])
}

// previewCookieValue is the cookie the exchange sets for a host.
func previewCookieValue(host string) string {
	sum := sha256.Sum256([]byte("cookie:" + host))
	return hex.EncodeToString(sum[:16])
}

// isPreviewHost reports whether r is for a preview host.
func isPreviewHost(r *http.Request) bool {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	label, _, _ := strings.Cut(strings.ToLower(host), ".")
	return fakePreviewHostRe.MatchString(label)
}

// withPreview routes preview-host requests to servePreview.
func withPreview(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isPreviewHost(r) {
			servePreview(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

var previewUpgrader = websocket.Upgrader{CheckOrigin: func(r *http.Request) bool {
	// Like a dev server: only its own origin.
	o := r.Header.Get("Origin")
	return o == "" || strings.EqualFold(o, "http://"+r.Host) || strings.EqualFold(o, "https://"+r.Host)
}}

func previewPage(w http.ResponseWriter, status int, title string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	fmt.Fprintf(w, "<!doctype html><html><body><h2>%s</h2></body></html>", title)
}

func servePreview(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(host)
	if r.URL.Path == "/__astonish_preview" {
		ok := false
		for _, id := range knownPreviewSessions() {
			if strings.HasPrefix(host, previewLabel(id, 5173)+".") && r.URL.Query().Get("t") == previewToken(id) {
				ok = true
			}
		}
		if !ok {
			previewPage(w, http.StatusForbidden, "Preview link expired")
			return
		}
		v := previewCookieValue(host)
		http.SetCookie(w, &http.Cookie{Name: "astonish_preview", Value: v, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode})
		http.SetCookie(w, &http.Cookie{Name: "astonish_preview_embed", Value: v, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteNoneMode})
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	c, err := r.Cookie("astonish_preview")
	if err != nil || c.Value != previewCookieValue(host) {
		previewPage(w, http.StatusForbidden, "Preview access required")
		return
	}
	switch r.URL.Path {
	case "/":
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'self'")
		w.Header().Add("Set-Cookie", "app_session=1; Path=/; Domain="+host)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<!doctype html><html><head><script src="/asset.js"></script></head><body><h1>fake preview</h1></body></html>`)
	case "/asset.js":
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = io.WriteString(w, "console.log('fake preview asset')")
	case "/whoami":
		// Whether the app's own cookie came back (the engine's per-listener
		// jar replays it when the client sends none).
		w.Header().Set("Content-Type", "text/plain")
		if c, err := r.Cookie("app_session"); err == nil {
			_, _ = io.WriteString(w, "app_session="+c.Value)
		} else {
			_, _ = io.WriteString(w, "no app_session")
		}
	case "/hmr":
		conn, err := previewUpgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			mt, msg, err := conn.ReadMessage()
			if err != nil {
				return
			}
			if err := conn.WriteMessage(mt, msg); err != nil {
				return
			}
		}
	default:
		http.NotFound(w, r)
	}
}
