package api

import (
	"errors"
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
	resp, status, err := sessionBrowserStatus(r, id)
	if err != nil {
		respondError(w, status, err.Error())
		return
	}
	respondJSON(w, status, resp)
}

// errSessionBrowserNotFound answers a missing or foreign session (404).
var errSessionBrowserNotFound = errors.New("container not found")

// sessionBrowserStatus is the browser status of the session (or container)
// id, authorized against the caller's tenant-scoped registry. It returns the
// HTTP status to answer with; a missing or foreign session is 404. It never
// starts or touches the browser. SessionBrowserStatusHandler and
// BotBrowserStatusHandler share it.
func sessionBrowserStatus(r *http.Request, id string) (SessionBrowserStatusResponse, int, error) {
	reg, err := sandboxSessionRegistryForRequest(r)
	if err != nil {
		return SessionBrowserStatusResponse{}, http.StatusNotFound, errSessionBrowserNotFound
	}
	sessionID := sessionIDForProxyContainer(r, id)
	if sessionID == "" {
		return SessionBrowserStatusResponse{}, http.StatusNotFound, errSessionBrowserNotFound
	}
	if sess, ok := lookupSandboxSession(reg, sessionID); !ok || sess == nil || !sandboxSessionVisible(r, reg, sess.SessionID) {
		return SessionBrowserStatusResponse{}, http.StatusNotFound, errSessionBrowserNotFound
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
	return resp, http.StatusOK, nil
}
