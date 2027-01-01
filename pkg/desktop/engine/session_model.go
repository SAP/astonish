package engine

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"

	"github.com/SAP/astonish/pkg/desktop/sessionhost"
)

// sessionModel is the model a session uses (or will use) for Mode. Modes
// holds the session's per-mode pins (a mode without one uses normal's).
type sessionModel struct {
	Provider   string                              `json:"provider"`
	Model      string                              `json:"model"`
	Configured bool                                `json:"configured"`
	Mode       string                              `json:"mode,omitempty"`
	Modes      map[string]sessionhost.ModelPinInfo `json:"modes,omitempty"`
}

// ensureChild returns our child for sid, resuming a stored session when
// needed. It writes the error response and returns nil on failure.
func (s *server) ensureChild(w http.ResponseWriter, r *http.Request, repo Repository, sid string) *child {
	if c := s.repoChild(repo, sid); c != nil {
		return c
	}
	if s.sessions.get(sid) != nil {
		writeError(w, http.StatusNotFound, ErrSessionNotFound.Error())
		return nil
	}
	if s.store != nil && !s.sessions.startingNow(sid) && s.store.Locked(sid) {
		writeReadOnly(w)
		return nil
	}
	c, err := s.sessions.start(r.Context(), repo, sid)
	if err != nil {
		switch {
		case errors.Is(err, ErrSessionNotFound):
			writeError(w, http.StatusNotFound, err.Error())
		case errors.Is(err, errSessionLocked):
			if c = s.repoChild(repo, sid); c != nil {
				return c
			}
			writeReadOnly(w)
		default:
			if r.Context().Err() == nil {
				writeError(w, http.StatusBadGateway, err.Error())
			}
		}
		return nil
	}
	return c
}

// childInfo reads the child's /session/v1/info.
func (c *child) childInfo(r *http.Request) (sessionModel, error) {
	req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, "http://session/session/v1/info", nil)
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.client.Do(req)
	if err != nil {
		return sessionModel{}, err
	}
	defer resp.Body.Close()
	var m sessionModel
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&m); err != nil {
		return sessionModel{}, err
	}
	return m, nil
}

func (s *server) defaultModel() sessionModel {
	sum, err := LoadConfigSummary(s.configBase)
	if err != nil {
		return sessionModel{}
	}
	return sessionModel{Provider: sum.DefaultProvider, Model: sum.DefaultModel, Configured: sum.Configured}
}

// handleGetSessionModel reports the session's model for ?mode= (the active
// mode when omitted). A running child first makes that mode active; without
// a child the configured default is reported (a new session starts on it).
func (s *server) handleGetSessionModel(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.repository(w, r)
	if !ok {
		return
	}
	sid := r.PathValue("sid")
	mode := strings.TrimSpace(r.URL.Query().Get("mode"))
	s.sessions.waitRestart(r.Context(), sid)
	if c := s.repoChild(repo, sid); c != nil {
		if mode != "" {
			if code, msg, err := c.post(r.Context(), "model/mode", map[string]string{"mode": mode}); err == nil && code == http.StatusBadRequest {
				writeError(w, http.StatusBadRequest, msg)
				return
			}
		}
		if m, err := c.childInfo(r); err == nil && m.Configured {
			writeJSON(w, http.StatusOK, m)
			return
		}
	}
	m := s.defaultModel()
	m.Mode = mode
	writeJSON(w, http.StatusOK, m)
}

// handleSetSessionModel switches the model of one session for one mode
// (normal when omitted). It starts or resumes the session's child when
// needed; the configured default model is never changed here.
func (s *server) handleSetSessionModel(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.repository(w, r)
	if !ok {
		return
	}
	sid := r.PathValue("sid")
	var req struct {
		Mode     string `json:"mode,omitempty"`
		Provider string `json:"provider"`
		Model    string `json:"model"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxSettingsBody)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	req.Mode = strings.TrimSpace(req.Mode)
	req.Provider, req.Model = strings.TrimSpace(req.Provider), strings.TrimSpace(req.Model)
	if req.Provider == "" || req.Model == "" {
		writeError(w, http.StatusBadRequest, "provider and model are required")
		return
	}
	s.sessions.waitRestart(r.Context(), sid)
	c := s.ensureChild(w, r, repo, sid)
	if c == nil {
		return
	}
	code, msg, err := c.post(r.Context(), "model", req)
	switch {
	case err != nil:
		writeError(w, http.StatusBadGateway, "session is not responding")
	case code == http.StatusOK:
		if m, err := c.childInfo(r); err == nil {
			writeJSON(w, http.StatusOK, m)
			return
		}
		writeJSON(w, http.StatusOK, sessionModel{Provider: req.Provider, Model: req.Model, Configured: true, Mode: req.Mode})
	case code == http.StatusConflict && msg == "busy":
		writeError(w, http.StatusConflict, "busy")
	case code == http.StatusBadRequest:
		writeError(w, http.StatusBadRequest, msg)
	default:
		log.Printf("desktop-engine: session %s cannot switch models (%d %s)", sid, code, msg)
		writeError(w, http.StatusConflict, "model switching is not available")
	}
}

func (s *server) handleSessionPermissions(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.repository(w, r)
	if !ok {
		return
	}
	s.sessions.waitRestart(r.Context(), r.PathValue("sid"))
	c := s.ensureChild(w, r, repo, r.PathValue("sid"))
	if c == nil {
		return
	}
	c.serve(w, r, "permissions")
}
