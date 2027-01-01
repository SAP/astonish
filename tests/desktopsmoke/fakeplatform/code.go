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
//   - the credential routes (POST /api/code/github/oauth/start, PUT
//     /api/code/projects/{id}/secrets (declarations) and PUT
//     /api/code/projects/{id}/secrets/{name}/value) refuse OAuth bearers
//     with 403 {"error":"this route needs a Studio session"} (no
//     insufficient_scope: the scope does not help).

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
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
			Title string `json:"title"`
		}
		if err := decodeBody(r, &req); err != nil && !errors.Is(err, io.EOF) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body"})
			return
		}
		s.mu.Lock()
		s.seq++
		title := req.Title
		if title == "" {
			title = fmt.Sprintf("Session %d", s.seq)
		}
		cs := &fakeCodeSession{
			ID: fmt.Sprintf("code-%d", s.seq), Title: title, Status: "running", IsRunning: true,
			CreatedAt: now(), UpdatedAt: now(), ProjectID: project, team: teamOf(r),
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
	mux.HandleFunc("GET /api/code/sessions/{id}/git", withSession(func(w http.ResponseWriter, _ *http.Request, _ *fakeCodeSession) {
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
