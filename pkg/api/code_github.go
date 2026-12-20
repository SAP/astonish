package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/mux"

	"github.com/SAP/astonish/pkg/githubclient"
	"github.com/SAP/astonish/pkg/store"
)

// codeGitHubCredential is the personal credential holding the user's GitHub
// OAuth token for Code Cloud. It is an internal (daemon-only) credential: the
// credential API, agent tools and placeholder substitution never expose it,
// so the token never leaves the daemon.
const codeGitHubCredential = store.InternalCredentialPrefix + "code-cloud-github"

// codeGitHubLegacyCredential is where earlier builds stored the token as an
// ordinary (user/agent readable) credential. It is deleted, never migrated:
// a token stored there must be treated as exposed.
const codeGitHubLegacyCredential = "code-cloud-github"

const codeGitHubNotConfigured = "GitHub isn't configured on this Astonish server — set ASTONISH_GITHUB_CLIENT_ID to your GitHub Enterprise OAuth App"

// codeGitHubConfig resolves the GitHub endpoints; tests override it.
var codeGitHubConfig = githubclient.ConfigFromEnv

// errCodeGitHubNotConnected is returned when no token is stored.
var errCodeGitHubNotConnected = errors.New("Connect GitHub first")

// codeGitHubNotConnectedStatus is returned when the caller has no usable
// GitHub token. Not 401: Studio treats 401 as its own session expiring.
const codeGitHubNotConnectedStatus = http.StatusPreconditionRequired

type codeGitHubPending struct {
	deviceCode string
	interval   time.Duration
	expires    time.Time
	next       time.Time
}

var codeGitHubDevices = struct {
	sync.Mutex
	m map[string]*codeGitHubPending
}{m: map[string]*codeGitHubPending{}}

// codeGitHubCredStore returns the caller's personal credential store. Only
// outside platform mode (single-user file store) does it fall back to the
// default store; in platform mode a missing personal store means no store,
// so one user's token can never land in a store shared by the team.
func codeGitHubCredStore(r *http.Request) store.CredentialStore {
	if cs := effectivePersonalCredentialStore(r); cs != nil {
		return cs
	}
	if isPlatformMode(r) {
		return nil
	}
	return effectiveTeamCredentialStore(r)
}

// codeGitHubToken returns the caller's stored GitHub token.
func codeGitHubToken(r *http.Request) (string, error) {
	cs := codeGitHubCredStore(r)
	if cs == nil {
		return "", errCodeGitHubNotConnected
	}
	if cs.Get(r.Context(), codeGitHubLegacyCredential) != nil {
		if err := cs.Remove(r.Context(), codeGitHubLegacyCredential); err != nil {
			slog.Warn("code github: remove legacy credential", "error", err)
		} else {
			slog.Warn("code github: removed legacy GitHub credential that was readable by users and agents; reconnect GitHub and revoke the old token")
		}
	}
	return CodeGitHubTokenFrom(r.Context(), cs)
}

// CodeGitHubTokenFrom reads the Code Cloud GitHub token from a user's
// personal credential store (background jobs such as the refresh loop).
func CodeGitHubTokenFrom(ctx context.Context, cs store.CredentialStore) (string, error) {
	if cs == nil {
		return "", errCodeGitHubNotConnected
	}
	cred := cs.Get(ctx, codeGitHubCredential)
	if cred == nil || cred.Token == "" {
		return "", errCodeGitHubNotConnected
	}
	return cred.Token, nil
}

func codeGitHubClearToken(ctx context.Context, cs store.CredentialStore) {
	if cs == nil {
		return
	}
	// Logged so a lost sign-in can be traced (GitHub revoked it, user
	// disconnected, …); the token itself is never logged.
	slog.Info("code github: clearing stored sign-in")
	for _, name := range []string{codeGitHubCredential, codeGitHubLegacyCredential} {
		if cs.Get(ctx, name) == nil {
			continue
		}
		if err := cs.Remove(ctx, name); err != nil {
			slog.Warn("code github: remove credential", "error", err)
		}
	}
}

// CodeGitHubStatusHandler reports whether a GitHub host is connected
// (?host=, default: the server's default host). configured reports whether
// the OAuth device flow is available (default host only); a personal access
// token can always be used.
func CodeGitHubStatusHandler(w http.ResponseWriter, r *http.Request) {
	host, err := codeRequestGitHost(r.URL.Query().Get("host"))
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	isDefault := codeIsDefaultGitHost(host)
	cfg := codeGitHostConfig(host)
	out := map[string]any{
		"configured": isDefault && cfg.Configured(), "connected": false,
		"host": host, "label": codeGitHostLabel(host), "default": isDefault,
	}
	tok, err := codeGitHubTokenFn(r, host)
	if err != nil || tok == "" {
		respondJSON(w, http.StatusOK, out)
		return
	}
	if cred := codeGitHubCredStore(r).Get(r.Context(), codeGitHubCredName(host)); cred != nil && cred.Scope == codeGitHubKindPAT {
		out["kind"] = codeGitHubKindPAT
	} else {
		out["kind"] = codeGitHubKindOAuth
	}
	u, err := cfg.WithToken(tok).User(r.Context())
	switch {
	case errors.Is(err, githubclient.ErrUnauthorized):
		slog.Warn("code github: GitHub rejected the stored token (revoked or expired)", "host", host)
		codeGitHubClearHost(r.Context(), codeGitHubCredStore(r), host)
	case err != nil:
		out["error"] = codeGitHostLabel(host) + " is unreachable"
		slog.Warn("code github: status", "host", host, "error", err)
	default:
		out["connected"] = true
		out["login"] = u.Login
		out["avatarUrl"] = u.AvatarURL
	}
	respondJSON(w, http.StatusOK, out)
}

// CodeGitHubDeviceStartHandler starts the device flow. Only the user code
// and verification URL are returned; the device code stays server-side.
func CodeGitHubDeviceStartHandler(w http.ResponseWriter, r *http.Request) {
	cfg := codeGitHubConfig()
	if !cfg.Configured() {
		respondError(w, http.StatusPreconditionFailed, codeGitHubNotConfigured)
		return
	}
	if codeGitHubCredStore(r) == nil {
		respondError(w, http.StatusServiceUnavailable, "credential store unavailable")
		return
	}
	dc, err := cfg.StartDevice(r.Context())
	if err != nil {
		slog.Warn("code github: device start", "error", err)
		respondError(w, http.StatusBadGateway, "could not start GitHub sign-in")
		return
	}
	now := time.Now()
	interval := time.Duration(dc.Interval) * time.Second
	expiresIn := dc.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = 900
	}
	codeGitHubDevices.Lock()
	codeGitHubDevices.m[effectiveUserID(r)] = &codeGitHubPending{
		deviceCode: dc.DeviceCode,
		interval:   interval,
		expires:    now.Add(time.Duration(expiresIn) * time.Second),
		next:       now.Add(interval),
	}
	codeGitHubDevices.Unlock()
	respondJSON(w, http.StatusOK, map[string]any{
		"userCode":        dc.UserCode,
		"verificationUri": dc.VerificationURI,
		"expiresIn":       expiresIn,
		"interval":        dc.Interval,
	})
}

// CodeGitHubDevicePollHandler performs one paced token poll.
func CodeGitHubDevicePollHandler(w http.ResponseWriter, r *http.Request) {
	uid := effectiveUserID(r)
	codeGitHubDevices.Lock()
	p := codeGitHubDevices.m[uid]
	codeGitHubDevices.Unlock()
	if p == nil {
		respondError(w, http.StatusConflict, "no GitHub sign-in in progress")
		return
	}
	now := time.Now()
	drop := func() {
		codeGitHubDevices.Lock()
		if codeGitHubDevices.m[uid] == p {
			delete(codeGitHubDevices.m, uid)
		}
		codeGitHubDevices.Unlock()
	}
	if now.After(p.expires) {
		drop()
		respondJSON(w, http.StatusOK, map[string]string{"status": "expired"})
		return
	}
	codeGitHubDevices.Lock()
	early := now.Before(p.next)
	if !early {
		p.next = now.Add(p.interval)
	}
	codeGitHubDevices.Unlock()
	if early {
		respondJSON(w, http.StatusOK, map[string]string{"status": "pending"})
		return
	}
	cfg := codeGitHubConfig()
	tok, res, err := cfg.PollDevice(r.Context(), p.deviceCode)
	if res == githubclient.PollFailed {
		// Terminal GitHub error: end the flow so the user can start over.
		drop()
		msg := "GitHub sign-in failed"
		var apiErr *githubclient.APIError
		if errors.As(err, &apiErr) && apiErr.Message != "" {
			msg = apiErr.Message
		}
		slog.Warn("code github: device poll failed", "error", msg)
		respondJSON(w, http.StatusOK, map[string]string{"status": "failed", "error": msg})
		return
	}
	if err != nil {
		slog.Warn("code github: device poll", "error", err)
		respondError(w, http.StatusBadGateway, "GitHub sign-in failed")
		return
	}
	switch res {
	case githubclient.PollOK:
		// The device code is spent once GitHub issues a token: whatever
		// happens next, the pending flow must end so the user can retry.
		cs := codeGitHubCredStore(r)
		if cs == nil {
			drop()
			respondError(w, http.StatusServiceUnavailable, "credential store unavailable")
			return
		}
		login := ""
		if u, err := cfg.WithToken(tok).User(r.Context()); err == nil {
			login = u.Login
		}
		host := codeDefaultGitHost()
		cred := &store.Credential{Type: store.CredBearer, Token: tok, AuthURL: host, TokenURL: cfg.APIURL, Username: login, Scope: codeGitHubKindOAuth}
		if err := cs.Set(r.Context(), codeGitHubCredential, cred); err != nil {
			drop()
			slog.Warn("code github: save credential", "error", err)
			respondError(w, http.StatusInternalServerError, "could not save GitHub connection")
			return
		}
		drop()
		out := map[string]string{"status": "connected"}
		if login != "" {
			out["login"] = login
		}
		respondJSON(w, http.StatusOK, out)
	case githubclient.PollSlowDown:
		codeGitHubDevices.Lock()
		p.interval += 5 * time.Second
		p.next = now.Add(p.interval)
		codeGitHubDevices.Unlock()
		respondJSON(w, http.StatusOK, map[string]string{"status": "pending"})
	case githubclient.PollExpired:
		drop()
		respondJSON(w, http.StatusOK, map[string]string{"status": "expired"})
	case githubclient.PollDenied:
		drop()
		respondJSON(w, http.StatusOK, map[string]string{"status": "denied"})
	default:
		respondJSON(w, http.StatusOK, map[string]string{"status": "pending"})
	}
}

// CodeGitHubDisconnectHandler removes the stored connection of ?host=
// (default: the server's default host).
func CodeGitHubDisconnectHandler(w http.ResponseWriter, r *http.Request) {
	host, err := codeRequestGitHost(r.URL.Query().Get("host"))
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	codeGitHubClearHost(r.Context(), codeGitHubCredStore(r), host)
	w.WriteHeader(http.StatusNoContent)
}

// codeGitHubClearHost removes the connection of host.
func codeGitHubClearHost(ctx context.Context, cs store.CredentialStore, host string) {
	if codeIsDefaultGitHost(host) {
		codeGitHubClearToken(ctx, cs)
		return
	}
	if cs == nil || cs.Get(ctx, codeGitHubCredName(host)) == nil {
		return
	}
	slog.Info("code github: clearing stored sign-in", "host", host)
	if err := cs.Remove(ctx, codeGitHubCredName(host)); err != nil {
		slog.Warn("code github: remove credential", "error", err)
	}
}

// CodeGitHubOwnersHandler lists accounts the user can publish under on
// ?host= (default: the server's default host).
func CodeGitHubOwnersHandler(w http.ResponseWriter, r *http.Request) {
	host, err := codeRequestGitHost(r.URL.Query().Get("host"))
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	tok, err := codeGitHubTokenFn(r, host)
	if err != nil || tok == "" {
		respondError(w, codeGitHubNotConnectedStatus, errCodeGitHubHostNotConnected(host).Error())
		return
	}
	owners, err := codeGitHostConfig(host).WithToken(tok).Owners(r.Context())
	if errors.Is(err, githubclient.ErrUnauthorized) {
		codeGitHubClearHost(r.Context(), codeGitHubCredStore(r), host)
		respondError(w, codeGitHubNotConnectedStatus, errCodeGitHubHostNotConnected(host).Error())
		return
	}
	if err != nil {
		slog.Warn("code github: owners", "error", err)
		respondError(w, http.StatusBadGateway, "could not list GitHub accounts")
		return
	}
	respondJSON(w, http.StatusOK, owners)
}

// registerCodeGitHubRoutes wires /api/code/github/*.
func registerCodeGitHubRoutes(router *mux.Router) {
	router.HandleFunc("/api/code/github/status", CodeGitHubStatusHandler).Methods("GET")
	router.HandleFunc("/api/code/github/device/start", CodeGitHubDeviceStartHandler).Methods("POST")
	router.HandleFunc("/api/code/github/device/poll", CodeGitHubDevicePollHandler).Methods("POST")
	router.HandleFunc("/api/code/github/owners", CodeGitHubOwnersHandler).Methods("GET")
	router.HandleFunc("/api/code/github/repos", CodeGitHubReposHandler).Methods("GET")
	router.HandleFunc("/api/code/github", CodeGitHubDisconnectHandler).Methods("DELETE")
	router.HandleFunc("/api/code/github/connections", CodeGitHubConnectionsHandler).Methods("GET")
	router.HandleFunc("/api/code/github/connections", CodeGitHubTokenConnectHandler).Methods("POST")
}
