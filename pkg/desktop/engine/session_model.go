package engine

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
)

// sessionModel is the model a session uses (or will use).
type sessionModel struct {
	Provider   string `json:"provider"`
	Model      string `json:"model"`
	Configured bool   `json:"configured"`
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

func (s *server) handleGetSessionModel(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.repository(w, r)
	if !ok {
		return
	}
	s.sessions.waitRestart(r.Context(), r.PathValue("sid"))
	if c := s.repoChild(repo, r.PathValue("sid")); c != nil {
		if m, err := c.childInfo(r); err == nil && m.Configured {
			writeJSON(w, http.StatusOK, m)
			return
		}
	}
	writeJSON(w, http.StatusOK, s.defaultModel())
}

// handleSetSessionModel switches a session's model. A running child switches
// in place (and persists the default, as the TUI's /model does); without a
// usable child the default is saved and an idle child is restarted with it.
func (s *server) handleSetSessionModel(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.repository(w, r)
	if !ok {
		return
	}
	sid := r.PathValue("sid")
	var req struct {
		Provider string `json:"provider"`
		Model    string `json:"model"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxSettingsBody)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	req.Provider, req.Model = strings.TrimSpace(req.Provider), strings.TrimSpace(req.Model)
	if req.Provider == "" || req.Model == "" {
		writeError(w, http.StatusBadRequest, "provider and model are required")
		return
	}
	s.sessions.waitRestart(r.Context(), sid)
	if s.repoChild(repo, sid) == nil && s.store != nil && !s.sessions.startingNow(sid) && s.store.Locked(sid) {
		writeReadOnly(w)
		return
	}
	if c := s.repoChild(repo, sid); c != nil {
		code, msg, err := c.post(r.Context(), "model", req)
		switch {
		case err != nil:
			writeError(w, http.StatusBadGateway, "session is not responding")
			return
		case code == http.StatusOK:
			// The child persisted the default; other idle children pick it up.
			s.bumpConfigExcept(c)
			if m, err := c.childInfo(r); err == nil {
				writeJSON(w, http.StatusOK, m)
				return
			}
			writeJSON(w, http.StatusOK, sessionModel{Provider: req.Provider, Model: req.Model, Configured: true})
			return
		case code == http.StatusConflict && msg == "busy":
			writeError(w, http.StatusConflict, "busy")
			return
		case code == http.StatusBadRequest:
			writeError(w, http.StatusBadRequest, msg)
			return
		}
		// 409 unavailable / 501: fall through to saving the default; the
		// child restarts with it before its next turn.
		log.Printf("desktop-engine: session %s cannot switch models in place (%d %s); saving the default", sid, code, msg)
	}
	if s.settings == nil {
		writeError(w, http.StatusNotImplemented, "settings are not available")
		return
	}
	if err := s.settings.SetDefault(r.Context(), req.Provider, req.Model); err != nil {
		if errors.Is(err, ErrProviderNotFound) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeSettingsError(w, err)
		return
	}
	s.bumpConfig()
	writeJSON(w, http.StatusOK, s.defaultModel())
}

// bumpConfigExcept bumps the config generation but keeps c current: c already
// runs with the new settings it just wrote.
func (s *server) bumpConfigExcept(c *child) {
	s.bumpConfig()
	gen := s.sessions.gen.Load()
	c.mu.Lock()
	c.gen = gen
	c.mu.Unlock()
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
