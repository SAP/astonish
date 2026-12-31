package main

// Fake Studio artifact routes for the desktop chat smoke (P5b): the content,
// the download and the PDF export of a file a chat's turn wrote; and the
// teams the user may switch to.

import (
	"net/http"
	"path"
)

// file finds the content of path written by session's turns.
func (cs *chatStore) file(session, p string) (string, bool) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	c := cs.chats[session]
	if c == nil || c.files == nil {
		return "", false
	}
	body, ok := c.files[p]
	return body, ok
}

// registerExtrasRoutes adds the artifact routes; studio wraps each with the
// bearer check and request recording.
func registerExtrasRoutes(mux *http.ServeMux, cs *chatStore, studio func(http.HandlerFunc) http.HandlerFunc) {
	lookup := func(w http.ResponseWriter, r *http.Request) (string, string, bool) {
		q := r.URL.Query()
		body, ok := cs.file(q.Get("session"), q.Get("path"))
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "artifact not found"})
		}
		return q.Get("path"), body, ok
	}
	mux.HandleFunc("GET /api/studio/teams", studio(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"teams": fakeTeams, "current": teamOf(r)})
	}))
	mux.HandleFunc("GET /api/studio/artifacts/content", studio(func(w http.ResponseWriter, r *http.Request) {
		if _, body, ok := lookup(w, r); ok {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte(body))
		}
	}))
	mux.HandleFunc("GET /api/studio/artifacts", studio(func(w http.ResponseWriter, r *http.Request) {
		if p, body, ok := lookup(w, r); ok {
			w.Header().Set("Content-Type", "text/markdown")
			w.Header().Set("Content-Disposition", `attachment; filename="`+path.Base(p)+`"`)
			_, _ = w.Write([]byte(body))
		}
	}))
	mux.HandleFunc("GET /api/studio/artifacts/pdf", studio(func(w http.ResponseWriter, r *http.Request) {
		if _, _, ok := lookup(w, r); ok {
			w.Header().Set("Content-Type", "application/pdf")
			_, _ = w.Write([]byte("%PDF-1.4 fake\n"))
		}
	}))
}
