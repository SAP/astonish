package api

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gorilla/mux"

	"github.com/SAP/astonish/pkg/plugins"
	"github.com/SAP/astonish/pkg/plugins/oauthclient"
	"github.com/SAP/astonish/pkg/plugins/service"
	"github.com/SAP/astonish/pkg/store"
)

// User sign-in to a plugin's OAuth MCP servers. The authenticated Studio tab
// brokers the flow:
//
//	POST   /api/plugins/{key}/oauth/start     {server?} -> {authorize_url, state, server}
//	GET    /api/plugins/oauth/callback        (public relay page, postMessage to opener)
//	POST   /api/plugins/{key}/oauth/complete  {state, code, error?} -> PluginStateResponse
//	DELETE /api/plugins/{key}/oauth/{server}  -> PluginStateResponse
//
// The PKCE verifier, client secret and tokens stay server-side: the pending
// attempt is a daemon-only personal credential, and the tokens are stored as
// an oauth_authorization_code personal credential.

// Test seams.
var (
	newPluginOAuthHTTPClient = func() *http.Client { return oauthclient.NewHTTPClient(false) }
	pluginOAuthNow           = time.Now
)

const (
	// pluginOAuthPendingPrefix names pending sign-in records. It is under
	// store.InternalCredentialPrefix so the record is never served by the
	// credential API or agent tools and never synced into the sandbox vault.
	pluginOAuthPendingPrefix = store.InternalCredentialPrefix + "plugin-oauth-pending-"
	pluginOAuthPendingTTL    = 10 * time.Minute

	// PluginOAuthClientRequiredCode is the 409 code when neither dynamic
	// registration nor an admin client is available.
	PluginOAuthClientRequiredCode = "oauth_client_required"
	pluginOAuthClientRequiredMsg  = "Sign-in isn't configured for this plugin. Ask your administrator."
	pluginOAuthExpiredMsg         = "Sign-in expired. Try again."
	pluginOAuthMessageType        = "astonish-plugin-oauth"
)

// pluginOAuthClientSecretName is the daemon-only personal record holding the
// OAuth client secret used to refresh credName.
func pluginOAuthClientSecretName(credName string) string {
	return store.PluginOAuthClientRecordName(credName)
}

// PluginOAuthCredentialName returns the personal credential holding the
// OAuth tokens of server of plugin key.
func PluginOAuthCredentialName(key, server string) string {
	return pluginCredentialPrefix(key) + "oauth-" + strings.Trim(pluginCredSanitizer.ReplaceAllString(strings.ToLower(server), "-"), "-")
}

// pluginOAuthPending is the server-side record of one sign-in attempt.
type pluginOAuthPending struct {
	Key          string    `json:"key"`
	Server       string    `json:"server"`
	ClientID     string    `json:"client_id"`
	ClientSecret string    `json:"client_secret,omitempty"`
	TokenURL     string    `json:"token_url"`
	Verifier     string    `json:"verifier"`
	RedirectURI  string    `json:"redirect_uri"`
	Resource     string    `json:"resource,omitempty"`
	Scopes       []string  `json:"scopes,omitempty"`
	ExpiresAt    time.Time `json:"expires_at"`
}

// PluginOAuthStartRequest is the POST …/oauth/start body.
type PluginOAuthStartRequest struct {
	Server string `json:"server,omitempty"`
}

// PluginOAuthStartResponse is the POST …/oauth/start response.
type PluginOAuthStartResponse struct {
	AuthorizeURL string `json:"authorize_url"`
	State        string `json:"state"`
	Server       string `json:"server"`
}

// PluginOAuthCompleteRequest is the POST …/oauth/complete body.
type PluginOAuthCompleteRequest struct {
	State            string `json:"state"`
	Code             string `json:"code"`
	Error            string `json:"error,omitempty"`
	ErrorDescription string `json:"error_description,omitempty"`
}

// pluginOAuthEnabled resolves the user, services and the offered plugin the
// user has enabled (with its enablement row).
func pluginOAuthEnabled(w http.ResponseWriter, r *http.Request) (*PlatformUser, *store.Services, string, *service.EffectivePlugin, *store.PluginEnablement, bool) {
	user := pluginUser(w, r)
	if user == nil {
		return nil, nil, "", nil, nil, false
	}
	svc := pluginServices(w, r)
	if svc == nil {
		return nil, nil, "", nil, nil, false
	}
	if svc.PluginEnablements == nil || svc.PersonalCredentials == nil {
		respondError(w, http.StatusServiceUnavailable, "plugin sign-in is not available")
		return nil, nil, "", nil, nil, false
	}
	key, ok := pluginKeyVar(w, r)
	if !ok {
		return nil, nil, "", nil, nil, false
	}
	offered, err := service.Offered(r.Context(), svc)
	if err != nil {
		respondPluginError(w, r, http.StatusInternalServerError, "resolve plugins", err)
		return nil, nil, "", nil, nil, false
	}
	ep := service.Find(offered, key)
	if ep == nil {
		respondError(w, http.StatusNotFound, "plugin is not available")
		return nil, nil, "", nil, nil, false
	}
	en, err := svc.PluginEnablements.Get(r.Context(), key)
	if err != nil {
		respondPluginError(w, r, http.StatusInternalServerError, "load enablement", err)
		return nil, nil, "", nil, nil, false
	}
	if en == nil || !en.Enabled || en.Scope != ep.Scope {
		respondError(w, http.StatusConflict, "enable the plugin first")
		return nil, nil, "", nil, nil, false
	}
	return user, svc, key, ep, en, true
}

func pluginOAuthServer(p plugins.Plugin, name string) (plugins.MCPServerSpec, bool) {
	for _, s := range service.OAuthServers(p) {
		if s.Name == name {
			return s, true
		}
	}
	return plugins.MCPServerSpec{}, false
}

func newPluginOAuthState() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// PluginOAuthStartHandler handles POST /api/plugins/{key}/oauth/start.
func PluginOAuthStartHandler(w http.ResponseWriter, r *http.Request) {
	_, svc, key, ep, en, ok := pluginOAuthEnabled(w, r)
	if !ok {
		return
	}
	var req PluginOAuthStartRequest
	if !decodePluginBody(w, r, &req) {
		return
	}
	p := ep.Plugin.Plugin
	name := strings.TrimSpace(req.Server)
	if name == "" {
		missing := service.MissingSignIns(p, en)
		if len(missing) == 0 {
			if all := service.OAuthServers(p); len(all) > 0 {
				name = all[0].Name
			}
		} else {
			name = missing[0]
		}
	}
	spec, found := pluginOAuthServer(p, name)
	if !found {
		respondError(w, http.StatusBadRequest, "plugin has no OAuth MCP server to connect")
		return
	}
	ctx := r.Context()
	var cfg *store.PluginOAuthClient
	if cs := service.OAuthClientsFor(svc, ep.Scope); cs != nil {
		c, err := cs.Get(ctx, key, spec.Name)
		if err != nil {
			respondPluginError(w, r, http.StatusInternalServerError, "load sign-in settings", err)
			return
		}
		cfg = c
	}
	hc := newPluginOAuthHTTPClient()
	redirectURI := pluginOAuthRedirectURI(r)

	md, discErr := oauthclient.Discover(ctx, hc, spec.URL, spec.OAuthResource)
	static := cfg != nil && cfg.Mode == store.PluginOAuthStatic && cfg.ClientID != ""
	if discErr != nil {
		if !static || cfg.AuthorizeURL == "" || cfg.TokenURL == "" {
			slog.Warn("plugins: oauth discovery failed", "plugin", key, "server", spec.Name, "error", discErr)
			respondPluginError(w, r, http.StatusBadGateway, "sign-in discovery", discErr)
			return
		}
		md = &oauthclient.Metadata{Resource: spec.OAuthResource}
	}
	clientID, clientSecret := "", ""
	switch {
	case static:
		clientID, clientSecret = cfg.ClientID, cfg.ClientSecret
		if cfg.AuthorizeURL != "" {
			md.AuthorizationEndpoint = cfg.AuthorizeURL
		}
		if cfg.TokenURL != "" {
			md.TokenEndpoint = cfg.TokenURL
		}
	case cfg != nil && cfg.Mode == store.PluginOAuthDynamic && cfg.ClientID != "" && cfg.RegisteredRedirectURI == redirectURI:
		// Cached dynamic registration for this Studio origin.
		clientID, clientSecret = cfg.ClientID, cfg.ClientSecret
	case md.RegistrationEndpoint != "":
		cl, err := oauthclient.Register(ctx, hc, md, redirectURI, "Astonish")
		if err != nil {
			respondPluginError(w, r, http.StatusBadGateway, "client registration", err)
			return
		}
		clientID, clientSecret = cl.ClientID, cl.ClientSecret
		// Cache the registration for everyone only for a trusted origin;
		// otherwise it is used for this attempt only (kept in the pending
		// record) and the shared row is left untouched.
		if cs := service.OAuthClientsFor(svc, ep.Scope); cs != nil && pluginOAuthRedirectTrusted(r) {
			row := &store.PluginOAuthClient{PluginKey: key, ServerName: spec.Name, Mode: store.PluginOAuthDynamic, ClientID: clientID, ClientSecret: clientSecret, RegisteredRedirectURI: redirectURI, UpdatedBy: "dynamic-registration", UpdatedAt: pluginOAuthNow()}
			if cfg != nil {
				row.Scopes = cfg.Scopes
			}
			if err := cs.Save(ctx, row); err != nil {
				slog.Warn("plugins: cache dynamic client", "plugin", key, "server", spec.Name, "error", err)
			}
		}
	default:
		respondJSON(w, http.StatusConflict, map[string]string{"error": pluginOAuthClientRequiredMsg, "code": PluginOAuthClientRequiredCode})
		return
	}
	var configured []string
	if cfg != nil {
		configured = cfg.Scopes
	}
	scopes := oauthclient.RequestScopes(md, configured, spec.OAuthScopes)
	resource := md.Resource
	if resource == "" {
		resource = spec.OAuthResource
	}
	state, err := newPluginOAuthState()
	if err != nil {
		respondPluginError(w, r, http.StatusInternalServerError, "generate state", err)
		return
	}
	verifier, challenge := oauthclient.NewPKCE()
	authURL, err := oauthclient.AuthorizeURL(md, clientID, redirectURI, state, challenge, scopes, resource)
	if err != nil {
		respondPluginError(w, r, http.StatusBadGateway, "build authorize URL", err)
		return
	}
	pending := pluginOAuthPending{
		Key: key, Server: spec.Name, ClientID: clientID, ClientSecret: clientSecret,
		TokenURL: md.TokenEndpoint, Verifier: verifier, RedirectURI: redirectURI,
		Resource: resource, Scopes: scopes, ExpiresAt: pluginOAuthNow().Add(pluginOAuthPendingTTL),
	}
	sweepExpiredPluginOAuthPending(ctx, svc.PersonalCredentials)
	body, _ := json.Marshal(pending)
	if err := svc.PersonalCredentials.Set(ctx, pluginOAuthPendingPrefix+state, &store.Credential{Type: store.CredRawContent, Content: string(body), ContentType: "application/json"}); err != nil {
		respondPluginError(w, r, http.StatusInternalServerError, "save sign-in attempt", err)
		return
	}
	respondJSON(w, http.StatusOK, PluginOAuthStartResponse{AuthorizeURL: authURL, State: state, Server: spec.Name})
}

// loadPluginOAuthPending returns the pending attempt for state, removing
// expired records.
func loadPluginOAuthPending(ctx context.Context, cs store.CredentialStore, state string) (*pluginOAuthPending, error) {
	if state == "" || strings.ContainsAny(state, ":/") {
		return nil, errors.New("invalid state")
	}
	c := cs.Get(ctx, pluginOAuthPendingPrefix+state)
	if c == nil || c.Type != store.CredRawContent {
		return nil, errors.New("not found")
	}
	var p pluginOAuthPending
	if err := json.Unmarshal([]byte(c.Content), &p); err != nil {
		return nil, err
	}
	if !pluginOAuthNow().Before(p.ExpiresAt) {
		_ = cs.Remove(ctx, pluginOAuthPendingPrefix+state)
		return nil, errors.New("expired")
	}
	return &p, nil
}

// PluginOAuthCompleteHandler handles POST /api/plugins/{key}/oauth/complete.
func PluginOAuthCompleteHandler(w http.ResponseWriter, r *http.Request) {
	user, svc, key, ep, en, ok := pluginOAuthEnabled(w, r)
	if !ok {
		return
	}
	var req PluginOAuthCompleteRequest
	if !decodePluginBody(w, r, &req) {
		return
	}
	ctx := r.Context()
	pending, err := loadPluginOAuthPending(ctx, svc.PersonalCredentials, req.State)
	if err != nil || pending.Key != key {
		respondError(w, http.StatusBadRequest, pluginOAuthExpiredMsg)
		return
	}
	pendingName := pluginOAuthPendingPrefix + req.State
	if req.Error != "" {
		_ = svc.PersonalCredentials.Remove(ctx, pendingName)
		msg := "Sign-in was not completed: " + req.Error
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
	if _, found := pluginOAuthServer(ep.Plugin.Plugin, pending.Server); !found {
		_ = svc.PersonalCredentials.Remove(ctx, pendingName)
		respondError(w, http.StatusBadRequest, pluginOAuthExpiredMsg)
		return
	}
	// Single use: drop the attempt before redeeming the code.
	_ = svc.PersonalCredentials.Remove(ctx, pendingName)
	tok, err := oauthclient.Exchange(ctx, newPluginOAuthHTTPClient(), pending.TokenURL, pending.ClientID, pending.ClientSecret, req.Code, pending.Verifier, pending.RedirectURI, pending.Resource)
	if err != nil {
		respondPluginError(w, r, http.StatusBadGateway, "token exchange", err)
		return
	}
	spec, _ := pluginOAuthServer(ep.Plugin.Plugin, pending.Server)
	credName := PluginOAuthCredentialName(key, pending.Server)
	cred := &store.Credential{
		Type:            store.CredOAuthAuthCode,
		ClientID:        pending.ClientID,
		TokenURL:        pending.TokenURL,
		AccessToken:     tok.AccessToken,
		RefreshToken:    tok.RefreshToken,
		Scope:           firstNonEmpty(tok.Scope, strings.Join(pending.Scopes, " ")),
		PluginServerURL: spec.URL,
	}
	if !tok.ExpiresAt.IsZero() {
		cred.TokenExpiry = tok.ExpiresAt.UTC().Format(time.RFC3339)
	}
	// A client secret (admin static client or confidential registration)
	// is shared by every user: keep it in a daemon-only record that the
	// credentials API, agent tools and the sandbox vault never expose.
	secretRef := pluginOAuthClientSecretName(credName)
	if pending.ClientSecret != "" {
		if err := svc.PersonalCredentials.Set(ctx, secretRef, &store.Credential{Type: store.CredOAuthAuthCode, ClientID: pending.ClientID, ClientSecret: pending.ClientSecret, TokenURL: pending.TokenURL}); err != nil {
			slog.Warn("plugins: save sign-in client secret", "plugin", key, "error", err)
			respondError(w, http.StatusInternalServerError, "could not save the sign-in")
			return
		}
		cred.ClientSecretRef = secretRef
	} else if svc.PersonalCredentials.Get(ctx, secretRef) != nil {
		_ = svc.PersonalCredentials.Remove(ctx, secretRef)
	}
	if err := svc.PersonalCredentials.Set(ctx, credName, cred); err != nil {
		slog.Warn("plugins: save sign-in", "plugin", key, "error", err)
		respondError(w, http.StatusInternalServerError, "could not save the sign-in")
		return
	}
	if en.Variables == nil {
		en.Variables = map[string]string{}
	}
	en.Variables[service.OAuthVariable(pending.Server)] = credName
	// A new sign-in may be another account: rediscover its tools.
	delete(en.CachedTools, pending.Server)
	en.Variables[service.OAuthURLVariable(pending.Server)] = spec.URL
	en.UpdatedAt = pluginOAuthNow()
	if err := svc.PluginEnablements.Save(ctx, en); err != nil {
		respondPluginError(w, r, http.StatusInternalServerError, "save enablement", err)
		return
	}
	pluginAudit(r, svc, user, "plugin.oauth_connect", key, map[string]any{"server": pending.Server})
	pluginChatReset()
	discoverPluginTools(r, svc, key)
	respondJSON(w, http.StatusOK, pluginStateResponse(ctx, svc, key, ep.Plugin.Plugin, en))
}

// PluginOAuthDisconnectHandler handles DELETE /api/plugins/{key}/oauth/{server}.
func PluginOAuthDisconnectHandler(w http.ResponseWriter, r *http.Request) {
	user, svc, key, ep, en, ok := pluginOAuthEnabled(w, r)
	if !ok {
		return
	}
	name, err := url.PathUnescape(mux.Vars(r)["server"])
	if err != nil || name == "" {
		respondError(w, http.StatusBadRequest, "invalid server name")
		return
	}
	if _, found := pluginOAuthServer(ep.Plugin.Plugin, name); !found {
		respondError(w, http.StatusBadRequest, fmt.Sprintf("server %q is not an OAuth MCP server of this plugin", name))
		return
	}
	ctx := r.Context()
	credName := PluginOAuthCredentialName(key, name)
	for _, n := range []string{credName, pluginOAuthClientSecretName(credName)} {
		if svc.PersonalCredentials.Get(ctx, n) != nil {
			if err := svc.PersonalCredentials.Remove(ctx, n); err != nil {
				slog.Warn("plugins: remove sign-in", "plugin", key, "error", err)
				respondError(w, http.StatusInternalServerError, "could not remove the sign-in")
				return
			}
		}
	}
	delete(en.Variables, service.OAuthVariable(name))
	delete(en.Variables, service.OAuthURLVariable(name))
	delete(en.CachedTools, name)
	en.UpdatedAt = pluginOAuthNow()
	if err := svc.PluginEnablements.Save(ctx, en); err != nil {
		respondPluginError(w, r, http.StatusInternalServerError, "save enablement", err)
		return
	}
	pluginAudit(r, svc, user, "plugin.oauth_disconnect", key, map[string]any{"server": name})
	pluginChatReset()
	respondJSON(w, http.StatusOK, pluginStateResponse(ctx, svc, key, ep.Plugin.Plugin, en))
}

// pluginOAuthCallbackScript relays the provider redirect to the opener. It
// only reads location.search and never renders query values into the page.
const pluginOAuthCallbackScript = `(function(){var q=new URLSearchParams(window.location.search);` +
	`var m={type:"` + pluginOAuthMessageType + `",state:q.get("state")||"",code:q.get("code")||"",error:q.get("error")||"",error_description:q.get("error_description")||""};` +
	`try{if(window.opener){window.opener.postMessage(m,window.location.origin);}}catch(e){}` +
	`setTimeout(function(){window.close();},50);})();`

// PluginOAuthCallbackHandler handles GET /api/plugins/oauth/callback. It is
// public (the provider redirects here) and does no work besides relaying.
func PluginOAuthCallbackHandler(w http.ResponseWriter, _ *http.Request) {
	nonce, err := newPluginOAuthState()
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'nonce-"+nonce+"'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprintf(w, `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Sign-in</title></head>`+
		`<body style="font-family:system-ui,sans-serif;padding:2rem"><p>You can close this window.</p>`+
		`<script nonce="%s">%s</script></body></html>`, nonce, pluginOAuthCallbackScript)
}

// sweepExpiredPluginOAuthPending removes the user's abandoned sign-in
// attempts (they hold the client secret) once they have expired, so they do
// not linger until the same state is accessed again.
func sweepExpiredPluginOAuthPending(ctx context.Context, cs store.CredentialStore) {
	if cs == nil {
		return
	}
	now := pluginOAuthNow()
	for name := range cs.List(ctx) {
		if !strings.HasPrefix(name, pluginOAuthPendingPrefix) {
			continue
		}
		var p pluginOAuthPending
		c := cs.Get(ctx, name)
		if c == nil || json.Unmarshal([]byte(c.Content), &p) != nil || !now.Before(p.ExpiresAt) {
			_ = cs.Remove(ctx, name)
		}
	}
}

// removePluginOAuthPending drops the user's pending sign-in attempts of key
// and the daemon-only client secret records of its sign-ins.
func removePluginOAuthPending(ctx context.Context, cs store.CredentialStore, key string) {
	if cs == nil {
		return
	}
	secretPrefix := pluginOAuthClientSecretName(pluginCredentialPrefix(key))
	for name := range cs.List(ctx) {
		if strings.HasPrefix(name, secretPrefix) {
			_ = cs.Remove(ctx, name)
			continue
		}
		if !strings.HasPrefix(name, pluginOAuthPendingPrefix) {
			continue
		}
		var p pluginOAuthPending
		if c := cs.Get(ctx, name); c != nil && json.Unmarshal([]byte(c.Content), &p) == nil && p.Key != key {
			continue
		}
		_ = cs.Remove(ctx, name)
	}
}
