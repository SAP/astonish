package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"time"
)

// authFlowStatus is the state of a provider device-code sign-in.
type authFlowStatus string

const (
	authPending   authFlowStatus = "pending"
	authDone      authFlowStatus = "done"
	authFailed    authFlowStatus = "failed"
	authExpired   authFlowStatus = "expired"
	authCancelled authFlowStatus = "cancelled"
)

const (
	defaultDeviceExpiry = 15 * time.Minute
	authFlowKeep        = 15 * time.Minute
	maxAuthError        = 500
)

type authFlow struct {
	id       string
	name     string
	cancel   context.CancelFunc
	status   authFlowStatus
	err      string
	finished time.Time
}

// authFlows tracks in-flight device-code sign-ins.
type authFlows struct {
	mu    sync.Mutex
	flows map[string]*authFlow
	// names reserves provider names with a pending flow.
	names map[string]string
}

func newAuthFlows() *authFlows {
	return &authFlows{flows: map[string]*authFlow{}, names: map[string]string{}}
}

// sweep drops flows that ended long ago. Callers hold mu.
func (a *authFlows) sweep(now time.Time) {
	for id, f := range a.flows {
		if f.status != authPending && now.Sub(f.finished) > authFlowKeep {
			delete(a.flows, id)
		}
	}
}

// finish records the final status of f once. A completed save always wins:
// when a cancel raced with SaveProvider, the provider exists, so the flow
// reports done instead of cancelled.
func (a *authFlows) finish(f *authFlow, st authFlowStatus, msg string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if f.status != authPending && (st != authDone || f.status != authCancelled) {
		return
	}
	f.status, f.err, f.finished = st, msg, time.Now()
	if a.names[f.name] == f.id {
		delete(a.names, f.name)
	}
}

// reserved reports whether a pending sign-in holds the provider name.
func (a *authFlows) reserved(name string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, ok := a.names[name]
	return ok
}

func newFlowID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func tailString(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "…" + s[len(s)-n:]
}

// classifyAuthError maps a wait error to a final status.
func classifyAuthError(ctx context.Context, err error) (authFlowStatus, string) {
	if errors.Is(ctx.Err(), context.Canceled) {
		return authCancelled, ""
	}
	msg := err.Error()
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) || strings.Contains(msg, "expired_token") {
		return authExpired, "The code expired. Try again."
	}
	return authFailed, tailString(msg, maxAuthError)
}

func (s *server) handleStartProviderAuth(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Kind     DeviceAuthKind `json:"kind"`
		Name     string         `json:"name"`
		ClientID string         `json:"clientId"`
	}
	if !decodeJSONBody(w, r, maxSettingsBody, &body) {
		return
	}
	typeID := body.Kind.providerType()
	if typeID == "" {
		writeError(w, http.StatusBadRequest, "unknown sign-in kind")
		return
	}
	if !ValidProviderName(body.Name) {
		writeError(w, http.StatusBadRequest, "Use 1–64 letters, digits, spaces, dots, dashes or underscores for the name")
		return
	}
	if s.providerEntry(r.Context(), body.Name) != nil {
		writeError(w, http.StatusConflict, ErrProviderExists.Error())
		return
	}
	a := s.authFlows
	a.mu.Lock()
	a.sweep(time.Now())
	if _, busy := a.names[body.Name]; busy {
		a.mu.Unlock()
		writeError(w, http.StatusConflict, ErrProviderExists.Error())
		return
	}
	a.mu.Unlock()

	startCtx, cancelStart := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancelStart()
	p, err := s.settings.StartDeviceAuth(startCtx, body.Kind, body.ClientID)
	if err != nil {
		writeError(w, http.StatusBadGateway, tailString(err.Error(), maxAuthError))
		return
	}
	u, perr := url.Parse(p.VerificationURL)
	if perr != nil || u.Scheme != "https" || u.Host == "" {
		writeError(w, http.StatusBadGateway, "the sign-in service returned an invalid verification URL")
		return
	}
	opened := p.BrowserOpened
	if !opened {
		open := s.opener
		if open == nil {
			open = startDetached
		}
		prog := "open"
		if runtime.GOOS != "darwin" {
			prog = "xdg-open"
		}
		opened = open(prog, []string{u.String()}, LoginEnv(r.Context())) == nil
	}
	expires := time.Duration(p.ExpiresIn) * time.Second
	if expires <= 0 {
		expires = defaultDeviceExpiry
	}
	ctx, cancel := context.WithTimeout(context.Background(), expires)
	f := &authFlow{id: newFlowID(), name: body.Name, cancel: cancel, status: authPending}
	a.mu.Lock()
	if _, busy := a.names[body.Name]; busy {
		a.mu.Unlock()
		cancel()
		writeError(w, http.StatusConflict, ErrProviderExists.Error())
		return
	}
	a.flows[f.id] = f
	a.names[body.Name] = f.id
	a.mu.Unlock()

	go func() {
		defer cancel()
		fields, err := s.settings.WaitDeviceAuth(ctx, body.Kind, p)
		if err != nil {
			st, msg := classifyAuthError(ctx, err)
			a.finish(f, st, msg)
			return
		}
		if ctx.Err() != nil {
			a.finish(f, authCancelled, "")
			return
		}
		if err := s.settings.SaveProvider(context.Background(), body.Name, typeID, fields, true); err != nil {
			log.Printf("desktop-engine: save signed-in provider: %v", err)
			a.finish(f, authFailed, tailString(err.Error(), maxAuthError))
			return
		}
		s.bumpConfig()
		a.finish(f, authDone, "")
	}()

	writeJSON(w, http.StatusCreated, map[string]any{
		"flowId": f.id, "userCode": p.UserCode, "verificationUrl": u.String(),
		"expiresIn": int(expires / time.Second), "opened": opened,
	})
}

func (s *server) handleProviderAuthStatus(w http.ResponseWriter, r *http.Request) {
	a := s.authFlows
	a.mu.Lock()
	f := a.flows[r.PathValue("id")]
	var resp map[string]any
	if f != nil {
		resp = map[string]any{"status": f.status}
		if f.err != "" {
			resp["error"] = f.err
		}
		if f.status == authDone {
			resp["provider"] = f.name
		}
	}
	a.mu.Unlock()
	if f == nil {
		writeError(w, http.StatusNotFound, "sign-in not found")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *server) handleCancelProviderAuth(w http.ResponseWriter, r *http.Request) {
	a := s.authFlows
	a.mu.Lock()
	f := a.flows[r.PathValue("id")]
	a.mu.Unlock()
	if f == nil {
		writeError(w, http.StatusNotFound, "sign-in not found")
		return
	}
	a.finish(f, authCancelled, "")
	f.cancel()
	w.WriteHeader(http.StatusNoContent)
}
