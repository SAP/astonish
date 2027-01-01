package main

// Fake Bots API and Bot computer view for the desktop bots smoke (P5d).
// Every route needs a valid bearer that holds the bots scope (403
// insufficient_scope with WWW-Authenticate otherwise, like
// OAuthStudioBearerMiddleware's /api/studio/bots and /api/browser/vnc
// families) and follows the team header. Bots are kept in memory per team:
//
//   - GET /api/studio/bots lists them; POST creates one ({bot, session});
//   - GET and DELETE /api/studio/bots/{id}; POST .../pause and .../resume;
//   - GET .../files?path= ({path, entries:[{name, path, dir, size}]}),
//     POST .../files/upload?name= (saved under uploads/), GET
//     .../files/content?path=;
//   - GET .../routines ([]), DELETE .../routines/{rid};
//   - GET .../team ({run:null, history:[], proposals:[], events:[]});
//   - GET and POST .../browser ({state:"running", view_available:true,
//     proxy_url:"/api/browser/vnc/<sessionId>/"});
//   - the VNC routes accept a token holding bots or (P6b, a Code Cloud
//     session's computer) code;
//   - GET /api/browser/vnc/{sid}/ answers "<html>fake vnc</html>" with
//     X-Frame-Options: DENY and a Set-Cookie (the engine must drop both);
//     /api/browser/vnc/{sid}/websockify is a WebSocket echo.

import (
	"fmt"
	"io"
	"net/http"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

type fakeBot struct {
	ID          string `json:"id"`
	OwnerID     string `json:"ownerId"`
	Name        string `json:"name"`
	Description string `json:"description"`
	SessionID   string `json:"sessionId"`
	PackID      string `json:"packId"`
	Status      string `json:"status"`
	Avatar      string `json:"avatar"`
	Pinned      bool   `json:"pinned"`
	CreatedAt   string `json:"createdAt"`
	UpdatedAt   string `json:"updatedAt"`
	Scope       string `json:"scope"`
	team        string
	files       map[string][]byte
}

type botStore struct {
	mu   sync.Mutex
	seq  int
	bots map[string]*fakeBot
}

func newBotStore() *botStore { return &botStore{bots: map[string]*fakeBot{}} }

// get returns the Bot of the request's team. Callers hold mu.
func (s *botStore) get(r *http.Request) *fakeBot {
	b := s.bots[r.PathValue("id")]
	if b == nil || b.team != teamOf(r) {
		return nil
	}
	return b
}

// vncAllowsCode, set by registerCodeRoutes, reports whether the request's
// token holds the code scope; the VNC routes accept it as well as bots.
var vncAllowsCode = func(*http.Request) bool { return false }

// registerBotRoutes adds the Bots API and the VNC routes. studio wraps each
// with the bearer check and request recording; hasBots reports whether the
// request's token holds the bots scope.
func registerBotRoutes(mux *http.ServeMux, s *botStore, studio func(http.HandlerFunc) http.HandlerFunc, hasBots func(*http.Request) bool) {
	bots := func(h http.HandlerFunc) http.HandlerFunc {
		return studio(func(w http.ResponseWriter, r *http.Request) {
			if !hasBots(r) {
				w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope", scope="bots"`)
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "insufficient_scope", "scope": "bots"})
				return
			}
			h(w, r)
		})
	}
	now := func() string { return time.Now().UTC().Format(time.RFC3339) }
	notFound := func(w http.ResponseWriter) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "bot not found"})
	}
	// withBot resolves {id} for the team and runs h with mu held.
	withBot := func(h func(w http.ResponseWriter, r *http.Request, b *fakeBot)) http.HandlerFunc {
		return bots(func(w http.ResponseWriter, r *http.Request) {
			s.mu.Lock()
			defer s.mu.Unlock()
			b := s.get(r)
			if b == nil {
				notFound(w)
				return
			}
			h(w, r, b)
		})
	}

	mux.HandleFunc("GET /api/studio/bots", bots(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		list := []fakeBot{}
		for _, b := range s.bots {
			if b.team == teamOf(r) {
				list = append(list, *b)
			}
		}
		s.mu.Unlock()
		sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
		writeJSON(w, http.StatusOK, list)
	}))
	mux.HandleFunc("POST /api/studio/bots", bots(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name    string `json:"name"`
			Message string `json:"message"`
			Scope   string `json:"scope"`
		}
		if err := decodeBody(r, &req); err != nil || strings.TrimSpace(req.Name) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name is required"})
			return
		}
		scope := req.Scope
		if scope == "" {
			scope = "personal"
		}
		s.mu.Lock()
		s.seq++
		b := &fakeBot{
			ID: fmt.Sprintf("bot-%d", s.seq), OwnerID: "u1", Name: req.Name, SessionID: fmt.Sprintf("bot-session-%d", s.seq),
			PackID: "bot", Status: "active", CreatedAt: now(), UpdatedAt: now(), Scope: scope, team: teamOf(r), files: map[string][]byte{},
		}
		s.bots[b.ID] = b
		out := *b
		s.mu.Unlock()
		writeJSON(w, http.StatusCreated, map[string]any{"bot": out, "session": out.SessionID})
	}))
	mux.HandleFunc("GET /api/studio/bots/{id}", withBot(func(w http.ResponseWriter, _ *http.Request, b *fakeBot) {
		writeJSON(w, http.StatusOK, *b)
	}))
	mux.HandleFunc("DELETE /api/studio/bots/{id}", withBot(func(w http.ResponseWriter, _ *http.Request, b *fakeBot) {
		delete(s.bots, b.ID)
		writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
	}))
	for action, status := range map[string]string{"pause": "paused", "resume": "active"} {
		mux.HandleFunc("POST /api/studio/bots/{id}/"+action, withBot(func(w http.ResponseWriter, _ *http.Request, b *fakeBot) {
			b.Status, b.UpdatedAt = status, now()
			writeJSON(w, http.StatusOK, *b)
		}))
	}
	mux.HandleFunc("GET /api/studio/bots/{id}/files", withBot(func(w http.ResponseWriter, r *http.Request, b *fakeBot) {
		dir := strings.Trim(r.URL.Query().Get("path"), "/")
		seen := map[string]map[string]any{}
		for p, data := range b.files {
			rel := p
			if dir != "" {
				var ok bool
				if rel, ok = strings.CutPrefix(p, dir+"/"); !ok {
					continue
				}
			}
			name, _, isDir := strings.Cut(rel, "/")
			full := name
			if dir != "" {
				full = dir + "/" + name
			}
			if isDir {
				seen[name] = map[string]any{"name": name, "path": full, "dir": true, "size": 0}
			} else {
				seen[name] = map[string]any{"name": name, "path": full, "dir": false, "size": len(data)}
			}
		}
		names := make([]string, 0, len(seen))
		for n := range seen {
			names = append(names, n)
		}
		sort.Strings(names)
		entries := []map[string]any{}
		for _, n := range names {
			entries = append(entries, seen[n])
		}
		writeJSON(w, http.StatusOK, map[string]any{"path": dir, "entries": entries})
	}))
	mux.HandleFunc("POST /api/studio/bots/{id}/files/upload", withBot(func(w http.ResponseWriter, r *http.Request, b *fakeBot) {
		name := path.Base(r.URL.Query().Get("name"))
		if name == "" || name == "." || name == "/" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name is required"})
			return
		}
		data, err := io.ReadAll(io.LimitReader(r.Body, 10<<20))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "could not read the file"})
			return
		}
		rel := "uploads/" + name
		b.files[rel] = data
		writeJSON(w, http.StatusOK, map[string]any{"name": name, "path": "/workspace/" + rel, "relPath": rel, "size": len(data)})
	}))
	mux.HandleFunc("GET /api/studio/bots/{id}/files/content", withBot(func(w http.ResponseWriter, r *http.Request, b *fakeBot) {
		data, ok := b.files[strings.Trim(r.URL.Query().Get("path"), "/")]
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "file not found"})
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write(data)
	}))
	mux.HandleFunc("GET /api/studio/bots/{id}/routines", withBot(func(w http.ResponseWriter, _ *http.Request, _ *fakeBot) {
		writeJSON(w, http.StatusOK, []any{})
	}))
	mux.HandleFunc("DELETE /api/studio/bots/{id}/routines/{rid}", withBot(func(w http.ResponseWriter, _ *http.Request, _ *fakeBot) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
	}))
	mux.HandleFunc("GET /api/studio/bots/{id}/team", withBot(func(w http.ResponseWriter, _ *http.Request, _ *fakeBot) {
		writeJSON(w, http.StatusOK, map[string]any{"run": nil, "history": []any{}, "proposals": []any{}, "events": []any{}})
	}))
	browser := withBot(func(w http.ResponseWriter, _ *http.Request, b *fakeBot) {
		writeJSON(w, http.StatusOK, map[string]any{"state": "running", "view_available": true, "proxy_url": "/api/browser/vnc/" + b.SessionID + "/"})
	})
	mux.HandleFunc("GET /api/studio/bots/{id}/browser", browser)
	mux.HandleFunc("POST /api/studio/bots/{id}/browser", browser)

	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	// The VNC view: a bots or a code token (a Bot's or a Code Cloud
	// session's computer).
	vnc := func(h http.HandlerFunc) http.HandlerFunc {
		return studio(func(w http.ResponseWriter, r *http.Request) {
			if !hasBots(r) && !vncAllowsCode(r) {
				w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope", scope="bots"`)
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "insufficient_scope", "scope": "bots"})
				return
			}
			h(w, r)
		})
	}
	mux.HandleFunc("GET /api/browser/vnc/{sid}/{rest...}", vnc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Set-Cookie", "astonish_vnc_team="+teamOf(r)+"; Path=/api/browser/vnc/")
		w.Header().Set("X-Frame-Options", "DENY")
		switch r.PathValue("rest") {
		case "":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, "<html>fake vnc</html>")
		case "websockify":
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
		default:
			http.NotFound(w, r)
		}
	}))
}
