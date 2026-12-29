package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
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
	codeGitHubSignInNoOrigin = "GitHub sign-in needs this server's public address: an administrator sets the public origin (the OAuth issuer in the server configuration), or connect with a personal access token"
	codeGitHubSignInExpired  = "Sign-in expired. Try again."
	codeGitHubSignInNoRepo   = "GitHub did not grant the repo scope this sign-in needs (the GitHub plugin's app may be restricted, or the organization has not approved it). Connect with a personal access token, or ask an administrator to check the GitHub plugin's sign-in app"
	// codeGitHubProviderErrMax bounds the provider error echoed back.
	codeGitHubProviderErrMax = 200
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
	now := time.Now()
	// Drop expired entries (a rotated client leaves its old key behind).
	codeGitHubDiscoverCache.Range(func(k, v any) bool {
		if !now.Before(v.(codeGitHubDiscovered).until) {
			codeGitHubDiscoverCache.Delete(k)
		}
		return true
	})
	codeGitHubDiscoverCache.Store(ck, codeGitHubDiscovered{endpoint: ep, err: err, until: now.Add(ttl)})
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

// codeGitHubSignInCacheTTL is how long the detected sign-in client is
// reused for status pages (start and complete always look it up afresh).
var codeGitHubSignInCacheTTL = 30 * time.Second

type codeGitHubSignInCached struct {
	si    *codeGitHubSignIn
	until time.Time
}

// codeGitHubSignInCache caches codeGitHubSignInCachedClient per caller
// (user, org, team) and GitHub host.
var codeGitHubSignInCache sync.Map

// codeGitHubSignInCachedClient is codeGitHubSignInClient cached for a short
// time per caller, for status and connection listings that pages poll.
func codeGitHubSignInCachedClient(r *http.Request) *codeGitHubSignIn {
	u := GetPlatformUser(r)
	if u == nil {
		return codeGitHubSignInClient(r)
	}
	key := u.ID + "|" + u.OrgSlug + "|" + u.TeamSlug + "|" + codeGitHubConfig().WebURL
	now := time.Now()
	if v, ok := codeGitHubSignInCache.Load(key); ok {
		if c := v.(codeGitHubSignInCached); now.Before(c.until) {
			return c.si
		}
	}
	si := codeGitHubSignInClient(r)
	codeGitHubSignInCache.Range(func(k, v any) bool {
		if !now.Before(v.(codeGitHubSignInCached).until) {
			codeGitHubSignInCache.Delete(k)
		}
		return true
	})
	// Only a found client is cached, so a newly configured plugin shows up
	// at once; a removed one disappears within the TTL (start refuses at
	// once, it always looks the client up afresh).
	if si != nil {
		codeGitHubSignInCache.Store(key, codeGitHubSignInCached{si: si, until: now.Add(codeGitHubSignInCacheTTL)})
	}
	return si
}

// codeGitHubSignInFields sets the sign-in fields of a status or connection
// listing: flag (configured / oauth) is true only when start would accept
// the request (a plugin client and a trusted callback URL). With a client
// but an untrusted callback, signInUnavailable says why, so Studio offers
// the personal access token straight away instead of a button that fails.
func codeGitHubSignInFields(r *http.Request, si *codeGitHubSignIn, out map[string]any, flag string) {
	if si == nil {
		return
	}
	if !pluginOAuthRedirectTrusted(r) {
		out["signInUnavailable"] = codeGitHubSignInNoOrigin
		return
	}
	out[flag], out["signInPlugin"] = true, si.PluginName
}

// codeGitHubHasScope reports whether scopes include want (repo is also
// granted by nothing broader on GitHub, so an exact match is required).
func codeGitHubHasScope(scopes []string, want string) bool {
	for _, s := range scopes {
		if s == want {
			return true
		}
	}
	return false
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

// codeGitHubLegacyClientEnv is the environment variable that set Code
// Cloud's own OAuth client before sign-in moved to the GitHub plugin.
const codeGitHubLegacyClientEnv = "ASTONISH_GITHUB_" + "CLIENT_ID"

var codeGitHubWarnOnce sync.Once

// codeGitHubWarnLegacyEnv logs once when the removed client variable is
// still set, so operators learn that sign-in now uses the GitHub plugin.
func codeGitHubWarnLegacyEnv() {
	codeGitHubWarnOnce.Do(func() {
		if os.Getenv(codeGitHubLegacyClientEnv) != "" {
			slog.Warn("code cloud: " + codeGitHubLegacyClientEnv + " is no longer used; GitHub sign-in now uses the GitHub plugin's sign-in client (Plugins ▸ GitHub ▸ Sign-in settings). Existing connections keep working; personal access tokens still work.")
		}
	})
}

// CodeGitHubSignInStartHandler handles POST /api/code/github/oauth/start.
func CodeGitHubSignInStartHandler(w http.ResponseWriter, r *http.Request) {
	si := codeGitHubSignInClient(r)
	if si == nil {
		respondError(w, http.StatusPreconditionFailed, codeGitHubSignInNotSetUp)
		return
	}
	// The callback URL comes from the Host header unless a public origin
	// is configured; like the plugin sign-in, only trust it then (or on a
	// loopback host) instead of relying on GitHub to reject it.
	if !pluginOAuthRedirectTrusted(r) {
		respondError(w, http.StatusPreconditionFailed, codeGitHubSignInNoOrigin)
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
		msg := "GitHub sign-in was not completed: " + botClip(req.Error, 64)
		if req.ErrorDescription != "" {
			msg += " (" + botClip(req.ErrorDescription, codeGitHubProviderErrMax) + ")"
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
	u, scopes, reported, err := cfg.WithToken(tok).UserScopes(ctx)
	if err == nil {
		login = u.Login
	} else {
		// The code is spent, so the token is kept rather than asking for a
		// new sign-in; the scope check is skipped and the first GitHub call
		// that needs repo reports it.
		slog.Warn("code github: sign-in user lookup failed; storing the token without the scope check", "error", err)
	}
	// An OAuth App token reports its scopes; without repo Code Cloud
	// cannot import, publish or open pull requests. (GitHub App user
	// tokens report none and carry the app's permissions instead.)
	if err == nil && reported && !codeGitHubHasScope(scopes, "repo") {
		slog.Warn("code github: sign-in token lacks repo scope", "scopes", strings.Join(scopes, ","))
		respondError(w, http.StatusForbidden, codeGitHubSignInNoRepo)
		return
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
