package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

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

// codeGitHubConfig resolves the GitHub endpoints; tests override it.
var codeGitHubConfig = githubclient.ConfigFromEnv

// errCodeGitHubNotConnected is returned when no token is stored.
var errCodeGitHubNotConnected = errors.New("Connect GitHub first")

// codeGitHubNotConnectedStatus is returned when the caller has no usable
// GitHub token. Not 401: Studio treats 401 as its own session expiring.
const codeGitHubNotConnectedStatus = http.StatusPreconditionRequired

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
// sign-in through the GitHub plugin's OAuth app is available (default host
// only; signInPlugin names the plugin); a personal access token can always
// be used.
func CodeGitHubStatusHandler(w http.ResponseWriter, r *http.Request) {
	host, err := codeRequestGitHost(r.URL.Query().Get("host"))
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	isDefault := codeIsDefaultGitHost(host)
	cfg := codeGitHostConfig(host)
	var si *codeGitHubSignIn
	if isDefault {
		si = codeGitHubSignInCachedClient(r)
	}
	out := map[string]any{
		"configured": si != nil, "connected": false,
		"host": host, "label": codeGitHostLabel(host), "default": isDefault,
	}
	if si != nil {
		out["signInPlugin"] = si.PluginName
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
	codeGitHubWarnLegacyEnv()
	router.HandleFunc("/api/code/github/status", CodeGitHubStatusHandler).Methods("GET")
	router.HandleFunc("/api/code/github/oauth/start", CodeGitHubSignInStartHandler).Methods("POST")
	router.HandleFunc("/api/code/github/oauth/complete", CodeGitHubSignInCompleteHandler).Methods("POST")
	if codeTestRoutesEnabled() {
		router.HandleFunc("/api/code/github/_test/plugin", CodeTestGitHubPluginHandler).Methods("POST")
	}
	router.HandleFunc("/api/code/github/owners", CodeGitHubOwnersHandler).Methods("GET")
	router.HandleFunc("/api/code/github/repos", CodeGitHubReposHandler).Methods("GET")
	router.HandleFunc("/api/code/github", CodeGitHubDisconnectHandler).Methods("DELETE")
	router.HandleFunc("/api/code/github/connections", CodeGitHubConnectionsHandler).Methods("GET")
	router.HandleFunc("/api/code/github/connections", CodeGitHubTokenConnectHandler).Methods("POST")
}
