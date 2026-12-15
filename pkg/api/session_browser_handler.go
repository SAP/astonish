package api

import (
	"fmt"
	"net/http"
	"time"

	"github.com/gorilla/mux"
)

// sessionBrowserStateUnavailable reports that the session has no
// session-owned browser (no controller yet or no session service support).
const sessionBrowserStateUnavailable = "unavailable"

// SessionBrowserStatusResponse is the payload of GET /api/sessions/{id}/browser.
// It is the single source a chat browser indicator reads to know whether the
// session's browser can be viewed right now.
type SessionBrowserStatusResponse struct {
	State              string  `json:"state"`
	ViewAvailable      bool    `json:"view_available"`
	LastUsedAt         *string `json:"last_used_at"`
	IdleTimeoutSeconds int     `json:"idle_timeout_seconds"`
	ProxyURL           string  `json:"proxy_url"`
}

// SessionBrowserStatusHandler reports the session-owned browser state.
//
// Route: GET /api/sessions/{id}/browser
//
// The session is authorized against the caller's tenant-scoped registry; a
// missing or foreign session is 404. Reading status never starts or touches
// the browser.
func SessionBrowserStatusHandler(w http.ResponseWriter, r *http.Request) {
	id := mux.Vars(r)["id"]
	if id == "" {
		respondError(w, http.StatusBadRequest, "session id is required")
		return
	}
	reg, err := sandboxSessionRegistryForRequest(r)
	if err != nil {
		respondError(w, http.StatusNotFound, "container not found")
		return
	}
	sessionID := sessionIDForProxyContainer(r, id)
	if sessionID == "" {
		respondError(w, http.StatusNotFound, "container not found")
		return
	}
	if authorizeSandboxSession(w, r, reg, sessionID) == nil {
		return
	}
	resp := SessionBrowserStatusResponse{
		State:    sessionBrowserStateUnavailable,
		ProxyURL: fmt.Sprintf("/api/browser/vnc/%s/", sessionID),
	}
	if sb := sessionBrowserForRequest(r, sessionID); sb != nil {
		st := sb.Status()
		resp.State = string(st.State)
		resp.ViewAvailable = st.ViewAvailable
		resp.IdleTimeoutSeconds = int(st.IdleTimeout / time.Second)
		if !st.LastUsedAt.IsZero() {
			ts := st.LastUsedAt.UTC().Format(time.RFC3339)
			resp.LastUsedAt = &ts
		}
	}
	respondJSON(w, http.StatusOK, resp)
}
