package main

// Fake Apps API for the desktop apps smoke (P5c). Every route needs a valid
// bearer that holds the apps scope (403 insufficient_scope otherwise, like
// OAuthStudioBearerMiddleware's /api/apps branch) and follows the team
// header. Apps are kept in memory per team and scope (personal / team):
//
//   - GET /api/apps lists both scopes of the team;
//   - GET, PUT and DELETE /api/apps/{name} (personal first, then team;
//     DELETE honours ?scope=);
//   - PATCH /api/apps/{name}/model pins a provider and model;
//   - POST /api/apps/data echoes {sourceId, echo: args};
//   - POST /api/apps/state/exec records the params of an INSERT;
//     POST /api/apps/state/query returns the recorded rows;
//   - POST /api/apps/publish (personal -> team), POST /api/apps/fork
//     (team -> personal);
//   - GET /api/apps/org and POST /api/apps/promote answer 403 "this route
//     needs a Studio session" (the engine must never forward them).

import (
	"encoding/json"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

type fakeApp struct {
	Name           string `json:"name"`
	Description    string `json:"description"`
	Code           string `json:"code"`
	Version        int    `json:"version"`
	CreatedAt      string `json:"createdAt"`
	UpdatedAt      string `json:"updatedAt"`
	PinnedProvider string `json:"-"`
	PinnedModel    string `json:"-"`
}

type appStore struct {
	mu sync.Mutex
	// apps[team][scope][name]
	apps map[string]map[string]map[string]*fakeApp
	// rows[team][app] are the recorded state rows.
	rows map[string]map[string][][]any
}

func newAppStore() *appStore {
	return &appStore{apps: map[string]map[string]map[string]*fakeApp{}, rows: map[string]map[string][][]any{}}
}

// scopeMap returns the apps of team and scope, creating it. Callers hold mu.
func (s *appStore) scopeMap(team, scope string) map[string]*fakeApp {
	if s.apps[team] == nil {
		s.apps[team] = map[string]map[string]*fakeApp{}
	}
	if s.apps[team][scope] == nil {
		s.apps[team][scope] = map[string]*fakeApp{}
	}
	return s.apps[team][scope]
}

// find returns the app personal-first, then team. Callers hold mu.
func (s *appStore) find(team, name string) (*fakeApp, string) {
	for _, scope := range []string{"personal", "team"} {
		if a := s.scopeMap(team, scope)[name]; a != nil {
			return a, scope
		}
	}
	return nil, ""
}

func decodeBody(r *http.Request, v any) error {
	return json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(v)
}

// registerAppRoutes adds the Apps API. studio wraps each with the bearer
// check and request recording; hasApps reports whether the request's token
// holds the apps scope.
func registerAppRoutes(mux *http.ServeMux, s *appStore, studio func(http.HandlerFunc) http.HandlerFunc, hasApps func(*http.Request) bool) {
	apps := func(h http.HandlerFunc) http.HandlerFunc {
		return studio(func(w http.ResponseWriter, r *http.Request) {
			if !hasApps(r) {
				w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope", scope="apps"`)
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "insufficient_scope", "scope": "apps"})
				return
			}
			h(w, r)
		})
	}
	now := func() string { return time.Now().UTC().Format(time.RFC3339) }
	needsSession := func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "this route needs a Studio session"})
	}
	mux.HandleFunc("GET /api/apps/org", apps(needsSession))
	mux.HandleFunc("DELETE /api/apps/org/{name}", apps(needsSession))
	mux.HandleFunc("POST /api/apps/promote", apps(needsSession))

	mux.HandleFunc("GET /api/apps", apps(func(w http.ResponseWriter, r *http.Request) {
		team := teamOf(r)
		s.mu.Lock()
		items := []map[string]any{}
		for _, scope := range []string{"personal", "team"} {
			names := []string{}
			for n := range s.scopeMap(team, scope) {
				names = append(names, n)
			}
			sort.Strings(names)
			for _, n := range names {
				a := s.scopeMap(team, scope)[n]
				items = append(items, map[string]any{
					"slug": a.Name, "name": a.Name, "description": a.Description,
					"version": a.Version, "updatedAt": a.UpdatedAt, "scope": scope,
				})
			}
		}
		s.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"apps": items})
	}))
	mux.HandleFunc("GET /api/apps/{name}", apps(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		a, _ := s.find(teamOf(r), r.PathValue("name"))
		var body map[string]any
		if a != nil {
			model := a.PinnedModel
			if model == "" {
				model = "fake-1"
			}
			body = map[string]any{"app": *a, "pinnedProvider": a.PinnedProvider, "pinnedModel": a.PinnedModel, "effectiveProvider": "fake", "effectiveModel": model}
		}
		s.mu.Unlock()
		if body == nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "app not found"})
			return
		}
		writeJSON(w, http.StatusOK, body)
	}))
	mux.HandleFunc("PUT /api/apps/{name}", apps(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Description string `json:"description"`
			Code        string `json:"code"`
			Version     int    `json:"version"`
		}
		if err := decodeBody(r, &req); err != nil || req.Code == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "code is required"})
			return
		}
		name := r.PathValue("name")
		s.mu.Lock()
		m := s.scopeMap(teamOf(r), "personal")
		created := now()
		if old := m[name]; old != nil {
			created = old.CreatedAt
		}
		m[name] = &fakeApp{Name: name, Description: req.Description, Code: req.Code, Version: req.Version, CreatedAt: created, UpdatedAt: now()}
		s.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "path": name, "name": name})
	}))
	mux.HandleFunc("DELETE /api/apps/{name}", apps(func(w http.ResponseWriter, r *http.Request) {
		team, name, scope := teamOf(r), r.PathValue("name"), r.URL.Query().Get("scope")
		s.mu.Lock()
		if scope == "" {
			_, scope = s.find(team, name)
		}
		ok := false
		if scope != "" && s.scopeMap(team, scope)[name] != nil {
			delete(s.scopeMap(team, scope), name)
			ok = true
		}
		s.mu.Unlock()
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "app not found"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	}))
	mux.HandleFunc("PATCH /api/apps/{name}/model", apps(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Provider string `json:"provider"`
			Model    string `json:"model"`
		}
		_ = decodeBody(r, &req)
		s.mu.Lock()
		a, _ := s.find(teamOf(r), r.PathValue("name"))
		if a != nil {
			a.PinnedProvider, a.PinnedModel = req.Provider, req.Model
		}
		s.mu.Unlock()
		if a == nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "app not found"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"pinnedProvider": req.Provider, "pinnedModel": req.Model, "effectiveProvider": "fake", "effectiveModel": req.Model})
	}))
	mux.HandleFunc("POST /api/apps/data", apps(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			SourceID  string         `json:"sourceId"`
			Args      map[string]any `json:"args"`
			RequestID string         `json:"requestId"`
		}
		_ = decodeBody(r, &req)
		writeJSON(w, http.StatusOK, map[string]any{"requestId": req.RequestID, "data": map[string]any{"sourceId": req.SourceID, "echo": req.Args}})
	}))
	mux.HandleFunc("POST /api/apps/state/exec", apps(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			AppName   string `json:"appName"`
			SQL       string `json:"sql"`
			Params    []any  `json:"params"`
			RequestID string `json:"requestId"`
		}
		_ = decodeBody(r, &req)
		team := teamOf(r)
		affected := 0
		if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(req.SQL)), "INSERT") {
			s.mu.Lock()
			if s.rows[team] == nil {
				s.rows[team] = map[string][][]any{}
			}
			s.rows[team][req.AppName] = append(s.rows[team][req.AppName], req.Params)
			s.mu.Unlock()
			affected = 1
		}
		writeJSON(w, http.StatusOK, map[string]any{"requestId": req.RequestID, "data": map[string]any{"rowsAffected": affected}})
	}))
	mux.HandleFunc("POST /api/apps/state/query", apps(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			AppName   string `json:"appName"`
			RequestID string `json:"requestId"`
		}
		_ = decodeBody(r, &req)
		s.mu.Lock()
		rows := append([][]any{}, s.rows[teamOf(r)][req.AppName]...)
		s.mu.Unlock()
		out := []map[string]any{}
		for _, p := range rows {
			row := map[string]any{}
			if len(p) > 0 {
				row["k"] = p[0]
			}
			if len(p) > 1 {
				row["v"] = p[1]
			}
			out = append(out, row)
		}
		writeJSON(w, http.StatusOK, map[string]any{"requestId": req.RequestID, "data": out})
	}))
	// move copies team/from/slug to team/to (publish, fork).
	move := func(from, to string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Slug string `json:"slug"`
			}
			_ = decodeBody(r, &req)
			team := teamOf(r)
			s.mu.Lock()
			src := s.scopeMap(team, from)[req.Slug]
			exists := s.scopeMap(team, to)[req.Slug] != nil
			if src != nil && !exists {
				cp := *src
				cp.UpdatedAt = now()
				s.scopeMap(team, to)[req.Slug] = &cp
			}
			s.mu.Unlock()
			switch {
			case src == nil:
				writeJSON(w, http.StatusNotFound, map[string]string{"error": "app not found"})
			case exists:
				writeJSON(w, http.StatusConflict, map[string]string{"error": "an app with this name already exists"})
			default:
				writeJSON(w, http.StatusOK, map[string]string{"slug": req.Slug})
			}
		}
	}
	mux.HandleFunc("POST /api/apps/publish", apps(move("personal", "team")))
	mux.HandleFunc("POST /api/apps/fork", apps(move("team", "personal")))
}
