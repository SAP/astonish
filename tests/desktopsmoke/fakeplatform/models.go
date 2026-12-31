package main

// Fake model picker and network approval routes for the desktop chat smoke
// (P5b): a chat's model status and pin, the provider and model lists (the
// /api/studio aliases), and the network denials of a turn's sandbox with
// approve, approve-broader and deny (recorded for /debug/grants).

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
)

type extrasState struct {
	mu      sync.Mutex
	pins    map[string][2]string
	denials map[string][]map[string]any
	grants  []string
}

func newExtrasState() *extrasState {
	return &extrasState{pins: map[string][2]string{}, denials: map[string][]map[string]any{}}
}

// netDenial is the denial the "net" message reports.
func netDenial() map[string]any {
	return map[string]any{"chunk_id": "ch1", "host": "example.com", "port": 443, "broader_pattern": "*.example.com"}
}

// recordDenial stores the denial of a "net" turn on session.
func (x *extrasState) recordDenial(session string) {
	x.mu.Lock()
	x.denials[session] = []map[string]any{netDenial()}
	x.mu.Unlock()
}

func (x *extrasState) status(id string) map[string]any {
	x.mu.Lock()
	pin := x.pins[id]
	x.mu.Unlock()
	effective := "fake-1"
	if pin[1] != "" {
		effective = pin[1]
	}
	return map[string]any{
		"pinnedProvider": pin[0], "pinnedModel": pin[1],
		"effectiveProvider": "fake", "effectiveModel": effective,
		"credentialsAvailable": true, "availableProviders": []string{"fake"},
	}
}

func registerModelRoutes(mux *http.ServeMux, x *extrasState, studio func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /api/studio/sessions/{id}/model-status", studio(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, x.status(r.PathValue("id")))
	}))
	mux.HandleFunc("PATCH /api/studio/sessions/{id}/model", studio(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Provider, Model string }
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body"})
			return
		}
		x.mu.Lock()
		x.pins[r.PathValue("id")] = [2]string{req.Provider, req.Model}
		x.mu.Unlock()
		writeJSON(w, http.StatusOK, x.status(r.PathValue("id")))
	}))
	mux.HandleFunc("GET /api/studio/providers/effective", studio(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"providers": map[string]any{"fake": map[string]string{"type": "openai"}}})
	}))
	mux.HandleFunc("GET /api/studio/providers/{p}/models-metadata", studio(func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("p") != "fake" {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "provider not found"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"provider": "fake", "models": []map[string]string{
			{"id": "fake-1", "name": "fake-1"}, {"id": "fake-2", "name": "fake-2"},
		}})
	}))
	mux.HandleFunc("GET /api/studio/sessions/{id}/network-denials", studio(func(w http.ResponseWriter, r *http.Request) {
		x.mu.Lock()
		d := append([]map[string]any{}, x.denials[r.PathValue("id")]...)
		x.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"denials": d, "sandbox_name": "sb1"})
	}))
	grant := func(kind string) http.HandlerFunc {
		return studio(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				ChunkID string `json:"chunk_id"`
				Host    string `json:"host"`
				Port    int    `json:"port"`
			}
			_ = json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req)
			entry := kind + ":" + req.ChunkID
			if kind == "broader" {
				entry = fmt.Sprintf("broader:%s:%d", req.Host, req.Port)
			}
			x.mu.Lock()
			x.grants = append(x.grants, entry)
			delete(x.denials, r.PathValue("id"))
			x.mu.Unlock()
			writeJSON(w, http.StatusOK, map[string]any{})
		})
	}
	mux.HandleFunc("POST /api/studio/sessions/{id}/network-grants/approve", grant("approve"))
	mux.HandleFunc("POST /api/studio/sessions/{id}/network-grants/approve-broader", grant("broader"))
	mux.HandleFunc("POST /api/studio/sessions/{id}/network-grants/deny", grant("deny"))
	mux.HandleFunc("GET /debug/grants", func(w http.ResponseWriter, _ *http.Request) {
		x.mu.Lock()
		g := append([]string{}, x.grants...)
		x.mu.Unlock()
		writeJSON(w, http.StatusOK, g)
	})
}
