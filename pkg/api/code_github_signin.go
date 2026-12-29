package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SAP/astonish/pkg/githubclient"
	"github.com/SAP/astonish/pkg/plugins"
	"github.com/SAP/astonish/pkg/plugins/oauthclient"
	"github.com/SAP/astonish/pkg/plugins/service"
	"github.com/SAP/astonish/pkg/store"
)

// GitHub sign-in for Code Cloud through the GitHub plugin's OAuth app. An
// administrator configures the plugin's sign-in client (client ID and
// secret, Plugins ▸ GitHub ▸ Sign-in settings); Code Cloud reuses that
// client for its own authorization-code flow with PKCE:
//
//	POST /api/code/github/oauth/start     -> {authorizeUrl, state}
//	GET  /api/plugins/oauth/callback      (plugin relay page, postMessage to opener)
//	POST /api/code/github/oauth/complete  {state, code} -> {status, login}
//
// The resulting token is Code Cloud's own daemon-only credential
// (codeGitHubCredential), separate from the plugin's per-user sign-in. The
// client secret is only sent to GitHub's token endpoint, which (like the
// authorize URL) always comes from Code Cloud's GitHub host, never from
// plugin data.

const (
	codeGitHubPendingPrefix  = store.InternalCredentialPrefix + "code-github-oauth-pending-"
	codeGitHubPendingTTL     = 10 * time.Minute
	codeGitHubDiscoverTTL    = 10 * time.Minute
	codeGitHubDiscoverErrTTL = time.Minute

	codeGitHubSignInNotSetUp = "GitHub sign-in isn't set up on this server: an administrator configures the GitHub plugin's sign-in (Plugins ▸ GitHub ▸ Sign-in settings), or connect with a personal access token"
	codeGitHubSignInExpired  = "Sign-in expired. Try again."
)

// codeGitHubSignIn is the plugin OAuth client Code Cloud signs in with.
type codeGitHubSignIn struct {
	PluginKey    string
	Server       string
	PluginName   string
	ClientID     string
	ClientSecret string
}

// codeGitHubDiscover returns the authorization endpoint of an OAuth MCP
// server (tests swap it).
var codeGitHubDiscover = func(ctx context.Context, serverURL, resource string) (string, error) {
	md, err := oauthclient.Discover(ctx, newPluginOAuthHTTPClient(), serverURL, resource)
	if err != nil {
		return "", err
	}
	return md.AuthorizationEndpoint, nil
}

type codeGitHubDiscovered struct {
	endpoint string
	err      error
	until    time.Time
}

// codeGitHubDiscoverCache caches discovery per plugin key, server and client.
var codeGitHubDiscoverCache sync.Map

func codeGitHubAuthEndpoint(ctx context.Context, key string, spec plugins.MCPServerSpec, clientID string) (string, error) {
	ck := key + "|" + spec.Name + "|" + clientID
	if v, ok := codeGitHubDiscoverCache.Load(ck); ok {
		d := v.(codeGitHubDiscovered)
		if time.Now().Before(d.until) {
			return d.endpoint, d.err
		}
	}
	ep, err := codeGitHubDiscover(ctx, spec.URL, spec.OAuthResource)
	ttl := codeGitHubDiscoverTTL
	if err != nil {
		ttl = codeGitHubDiscoverErrTTL
	}
	codeGitHubDiscoverCache.Store(ck, codeGitHubDiscovered{endpoint: ep, err: err, until: time.Now().Add(ttl)})
	return ep, err
}

// codeGitHubSignInClient finds the GitHub plugin sign-in client Code Cloud
// can use for its default GitHub host: an offered plugin whose OAuth MCP
// server has an admin static client with a secret and signs in at
// <GitHub>/login/oauth/. Nil when none qualifies.
func codeGitHubSignInClient(r *http.Request) *codeGitHubSignIn {
	svc := store.FromRequest(r)
	if svc == nil {
		return nil
	}
	ctx := r.Context()
	offered, err := service.Offered(ctx, svc)
	if err != nil {
		slog.Warn("code github: list plugins for sign-in", "error", err)
		return nil
	}
	sort.SliceStable(offered, func(i, j int) bool {
		if offered[i].Scope != offered[j].Scope {
			return offered[i].Scope == store.PluginScopePlatform
		}
		return offered[i].Key < offered[j].Key
	})
	want := strings.TrimRight(codeGitHubConfig().WebURL, "/") + "/login/oauth/"
	for _, ep := range offered {
		cs := service.OAuthClientsFor(svc, ep.Scope)
		if cs == nil {
			continue
		}
		for _, spec := range service.OAuthServers(ep.Plugin.Plugin) {
			cfg, err := cs.Get(ctx, ep.Key, spec.Name)
			if err != nil || cfg == nil || cfg.Mode != store.PluginOAuthStatic || cfg.ClientID == "" || cfg.ClientSecret == "" {
				continue
			}
			if cfg.AuthorizeURL != "" {
				if cfg.AuthorizeURL != want+"authorize" {
					continue
				}
			} else if endpoint, err := codeGitHubAuthEndpoint(ctx, ep.Key, spec, cfg.ClientID); err != nil || !strings.HasPrefix(endpoint, want) {
				continue
			}
			name := ep.Plugin.Plugin.Interface.DisplayName
			if name == "" {
				name = ep.Plugin.Plugin.Name
			}
			return &codeGitHubSignIn{PluginKey: ep.Key, Server: spec.Name, PluginName: name, ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret}
		}
	}
	return nil
}

// codeGitHubPending is the server-side record of one sign-in attempt. It
// never holds the client secret.
type codeGitHubPending struct {
	PluginKey   string    `json:"pluginKey"`
	Server      string    `json:"server"`
	ClientID    string    `json:"clientId"`
	RedirectURI string    `json:"redirectUri"`
	Verifier    string    `json:"verifier"`
	ExpiresAt   time.Time `json:"expiresAt"`
}

func sweepExpiredCodeGitHubPending(ctx context.Context, cs store.CredentialStore) {
	now := time.Now()
	for name := range cs.List(ctx) {
		if !strings.HasPrefix(name, codeGitHubPendingPrefix) {
			continue
		}
		var p codeGitHubPending
		c := cs.Get(ctx, name)
		if c == nil || json.Unmarshal([]byte(c.Content), &p) != nil || !now.Before(p.ExpiresAt) {
			_ = cs.Remove(ctx, name)
		}
	}
}

// CodeGitHubSignInStartHandler handles POST /api/code/github/oauth/start.
func CodeGitHubSignInStartHandler(w http.ResponseWriter, r *http.Request) {
	si := codeGitHubSignInClient(r)
	if si == nil {
		respondError(w, http.StatusPreconditionFailed, codeGitHubSignInNotSetUp)
		return
	}
	cs := codeGitHubCredStore(r)
	if cs == nil {
		respondError(w, http.StatusServiceUnavailable, "credential store unavailable")
		return
	}
	ctx := r.Context()
	state, err := newPluginOAuthState()
	if err != nil {
		respondError(w, http.StatusInternalServerError, "could not start GitHub sign-in")
		return
	}
	verifier, challenge := oauthclient.NewPKCE()
	redirect := pluginOAuthRedirectURI(r)
	sweepExpiredCodeGitHubPending(ctx, cs)
	body, _ := json.Marshal(codeGitHubPending{PluginKey: si.PluginKey, Server: si.Server, ClientID: si.ClientID, RedirectURI: redirect, Verifier: verifier, ExpiresAt: time.Now().Add(codeGitHubPendingTTL)})
	if err := cs.Set(ctx, codeGitHubPendingPrefix+state, &store.Credential{Type: store.CredRawContent, Content: string(body), ContentType: "application/json"}); err != nil {
		slog.Warn("code github: save sign-in attempt", "error", err)
		respondError(w, http.StatusInternalServerError, "could not start GitHub sign-in")
		return
	}
	respondJSON(w, http.StatusOK, map[string]string{"authorizeUrl": codeGitHubConfig().AuthorizeURL(si.ClientID, redirect, state, challenge), "state": state})
}

// codeGitHubSignInComplete is the POST …/oauth/complete body.
type codeGitHubSignInComplete struct {
	State            string `json:"state"`
	Code             string `json:"code"`
	Error            string `json:"error,omitempty"`
	ErrorDescription string `json:"errorDescription,omitempty"`
}

// CodeGitHubSignInCompleteHandler handles POST /api/code/github/oauth/complete.
func CodeGitHubSignInCompleteHandler(w http.ResponseWriter, r *http.Request) {
	var req codeGitHubSignInComplete
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	cs := codeGitHubCredStore(r)
	if cs == nil {
		respondError(w, http.StatusServiceUnavailable, "credential store unavailable")
		return
	}
	ctx := r.Context()
	if req.State == "" || strings.ContainsAny(req.State, ":/") {
		respondError(w, http.StatusBadRequest, codeGitHubSignInExpired)
		return
	}
	name := codeGitHubPendingPrefix + req.State
	c := cs.Get(ctx, name)
	var pending codeGitHubPending
	if c == nil || c.Type != store.CredRawContent || json.Unmarshal([]byte(c.Content), &pending) != nil {
		respondError(w, http.StatusBadRequest, codeGitHubSignInExpired)
		return
	}
	// Single use: drop the attempt before anything else.
	_ = cs.Remove(ctx, name)
	if !time.Now().Before(pending.ExpiresAt) {
		respondError(w, http.StatusBadRequest, codeGitHubSignInExpired)
		return
	}
	if req.Error != "" {
		msg := "GitHub sign-in was not completed: " + req.Error
		if req.ErrorDescription != "" {
			msg += " (" + req.ErrorDescription + ")"
		}
		respondError(w, http.StatusBadRequest, msg)
		return
	}
	if req.Code == "" {
		respondError(w, http.StatusBadRequest, "code is required")
		return
	}
	si := codeGitHubSignInClient(r)
	if si == nil || si.PluginKey != pending.PluginKey || si.Server != pending.Server || si.ClientID != pending.ClientID {
		respondError(w, http.StatusConflict, "GitHub sign-in settings changed; try again")
		return
	}
	cfg := codeGitHubConfig()
	tok, err := cfg.ExchangeCode(ctx, si.ClientID, si.ClientSecret, req.Code, pending.RedirectURI, pending.Verifier)
	if err != nil {
		msg := "could not reach GitHub"
		var apiErr *githubclient.APIError
		if errors.As(err, &apiErr) && apiErr.Message != "" {
			msg = apiErr.Message
		}
		slog.Warn("code github: token exchange", "error", msg)
		respondError(w, http.StatusBadGateway, "GitHub sign-in failed: "+msg)
		return
	}
	login := ""
	if u, err := cfg.WithToken(tok).User(ctx); err == nil {
		login = u.Login
	}
	cred := &store.Credential{Type: store.CredBearer, Token: tok, AuthURL: codeDefaultGitHost(), TokenURL: cfg.APIURL, Username: login, Scope: codeGitHubKindOAuth}
	if err := cs.Set(ctx, codeGitHubCredential, cred); err != nil {
		slog.Warn("code github: save credential", "error", err)
		respondError(w, http.StatusInternalServerError, "could not save GitHub connection")
		return
	}
	out := map[string]string{"status": "connected"}
	if login != "" {
		out["login"] = login
	}
	respondJSON(w, http.StatusOK, out)
}

// CodeTestGitHubPluginHandler handles POST /api/code/github/_test/plugin
// (test routes only): seeds a platform GitHub plugin whose admin sign-in
// client signs in at the configured GitHub, as an administrator would.
func CodeTestGitHubPluginHandler(w http.ResponseWriter, r *http.Request) {
	if !codeTestRoutesEnabled() {
		http.NotFound(w, r)
		return
	}
	var req struct {
		ClientID     string `json:"clientId"`
		ClientSecret string `json:"clientSecret"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil || req.ClientID == "" || req.ClientSecret == "" {
		respondError(w, http.StatusBadRequest, "clientId and clientSecret are required")
		return
	}
	svc := store.FromRequest(r)
	cat := service.CatalogFor(svc, store.PluginScopePlatform)
	oc := service.OAuthClientsFor(svc, store.PluginScopePlatform)
	if cat == nil || oc == nil {
		respondError(w, http.StatusServiceUnavailable, "plugin stores unavailable")
		return
	}
	ctx := r.Context()
	const mp = "codecloud-smoke"
	if m, err := cat.GetMarketplace(ctx, mp); err != nil || m == nil {
		if err := cat.SaveMarketplace(ctx, &store.PluginMarketplace{Name: mp, DisplayName: "Code Cloud smoke", Repo: "smoke/codecloud", Enabled: true}); err != nil {
			respondError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	key := plugins.PluginKey("github", mp)
	meta, _ := json.Marshal(service.PluginMeta{Plugin: plugins.Plugin{
		Name:      "github",
		Interface: plugins.Interface{DisplayName: "GitHub"},
		MCPServers: []plugins.MCPServerSpec{
			{Name: "github", Transport: plugins.TransportStreamableHTTP, URL: "https://api.githubcopilot.com/mcp/", NeedsOAuth: true},
		},
	}})
	if err := cat.SavePlugin(ctx, &store.PluginRecord{Key: key, Marketplace: mp, Name: "github", Digest: "sha256:" + strings.Repeat("a", 64),
		Status: store.PluginStatusOK, Availability: store.PluginAvailabilityAvailable, Metadata: meta}); err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	web := strings.TrimRight(codeGitHubConfig().WebURL, "/")
	if err := oc.Save(ctx, &store.PluginOAuthClient{PluginKey: key, ServerName: "github", Mode: store.PluginOAuthStatic, ClientID: req.ClientID, ClientSecret: req.ClientSecret,
		AuthorizeURL: web + "/login/oauth/authorize", TokenURL: web + "/login/oauth/access_token", UpdatedBy: mp, UpdatedAt: time.Now()}); err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	respondJSON(w, http.StatusOK, map[string]string{"pluginKey": key})
}
