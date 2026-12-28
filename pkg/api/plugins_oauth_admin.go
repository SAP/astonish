package api

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/mux"

	"github.com/SAP/astonish/pkg/plugins"
	"github.com/SAP/astonish/pkg/plugins/service"
	"github.com/SAP/astonish/pkg/store"
)

// Admin sign-in client configuration for plugin MCP servers that need OAuth.
//
//	GET    /api/plugins/admin/catalog/{key}/oauth?scope=
//	PUT    /api/plugins/admin/catalog/{key}/oauth/{server}?scope=
//	DELETE /api/plugins/admin/catalog/{key}/oauth/{server}?scope=
//
// Client secrets are write-only: responses only report has_secret.

// PluginOAuthCallbackPath is the provider redirect target for plugin sign-in.
const PluginOAuthCallbackPath = "/api/plugins/oauth/callback"

// PluginOAuthServerConfigDTO is one OAuth MCP server of a plugin with its
// admin sign-in client configuration. The secret is never included.
type PluginOAuthServerConfigDTO struct {
	Server         string                `json:"server"`
	Resource       string                `json:"resource,omitempty"`
	URL            string                `json:"url"`
	DeclaredScopes []string              `json:"declared_scopes"`
	Mode           store.PluginOAuthMode `json:"mode"`
	ClientID       string                `json:"client_id"`
	HasSecret      bool                  `json:"has_secret"`
	AuthorizeURL   string                `json:"authorize_url"`
	TokenURL       string                `json:"token_url"`
	Scopes         []string              `json:"scopes"`
	UpdatedBy      string                `json:"updated_by,omitempty"`
	UpdatedAt      *time.Time            `json:"updated_at,omitempty"`
}

// PluginOAuthConfigResponse is the GET …/oauth response.
type PluginOAuthConfigResponse struct {
	Scope       store.PluginScope            `json:"scope"`
	PluginKey   string                       `json:"plugin_key"`
	RedirectURI string                       `json:"redirect_uri"`
	Servers     []PluginOAuthServerConfigDTO `json:"servers"`
}

// PluginOAuthConfigRequest is the PUT …/oauth/{server} body. An omitted or
// empty client_secret keeps the stored one; clear_secret removes it.
type PluginOAuthConfigRequest struct {
	Mode         store.PluginOAuthMode `json:"mode"`
	ClientID     string                `json:"client_id"`
	ClientSecret *string               `json:"client_secret,omitempty"`
	ClearSecret  bool                  `json:"clear_secret,omitempty"`
	AuthorizeURL string                `json:"authorize_url,omitempty"`
	TokenURL     string                `json:"token_url,omitempty"`
	Scopes       []string              `json:"scopes,omitempty"`
}

// pluginOAuthPublicOrigin is the configured public origin of this instance
// (oauth_server.issuer), e.g. "https://astonish.example.com". When set, the
// sign-in redirect URI is always built from it and the request Host is
// ignored, so a forged Host cannot steer registrations.
var (
	pluginOAuthOriginMu     sync.RWMutex
	pluginOAuthPublicOrigin string
)

// SetPluginOAuthPublicOrigin configures the public origin used for plugin
// sign-in redirect URIs ("" = derive from the request, loopback only for
// shared client registrations).
func SetPluginOAuthPublicOrigin(origin string) {
	origin = strings.TrimRight(strings.TrimSpace(origin), "/")
	if u, err := url.Parse(origin); err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		origin = ""
	} else {
		origin = u.Scheme + "://" + u.Host
	}
	pluginOAuthOriginMu.Lock()
	pluginOAuthPublicOrigin = origin
	pluginOAuthOriginMu.Unlock()
}

func configuredPluginOAuthOrigin() string {
	pluginOAuthOriginMu.RLock()
	defer pluginOAuthOriginMu.RUnlock()
	return pluginOAuthPublicOrigin
}

// pluginOAuthRedirectTrusted reports whether the redirect URI of r may be
// stored in the shared (platform/org) dynamic client registration: either it
// comes from the configured public origin, or the request is to a loopback
// host (a local Studio). Otherwise the Host header is caller-controlled and a
// member could overwrite the shared registration with an arbitrary origin.
func pluginOAuthRedirectTrusted(r *http.Request) bool {
	return configuredPluginOAuthOrigin() != "" || isLoopbackHost(r.Host)
}

// pluginOAuthRedirectURI returns the absolute sign-in callback URL for r: the
// configured public origin when set, otherwise derived like
// buildOAuth2Config (https unless a plain-HTTP loopback request, and
// X-Forwarded-Proto may only upgrade to https).
func pluginOAuthRedirectURI(r *http.Request) string {
	if origin := configuredPluginOAuthOrigin(); origin != "" {
		return origin + PluginOAuthCallbackPath
	}
	scheme := "https"
	if r.TLS == nil && isLoopbackHost(r.Host) {
		scheme = "http"
	}
	if r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	return fmt.Sprintf("%s://%s%s", scheme, r.Host, PluginOAuthCallbackPath)
}

// validatePluginOAuthURL accepts "" or an absolute https URL (http only for
// loopback hosts), without credentials or fragments.
func validatePluginOAuthURL(field, raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("%s must be an absolute URL", field)
	}
	if u.User != nil || u.Fragment != "" {
		return fmt.Errorf("%s must not contain credentials or a fragment", field)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		host := u.Hostname()
		if host == "localhost" {
			return nil
		}
		if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
			return nil
		}
	}
	return fmt.Errorf("%s must use https (http is allowed only for loopback hosts)", field)
}

// pluginOAuthTarget resolves scope authorization, the plugin record of that
// scope's catalog and the scope's OAuth client store.
func pluginOAuthTarget(w http.ResponseWriter, r *http.Request) (*PlatformUser, *store.Services, store.PluginScope, string, plugins.Plugin, store.PluginOAuthClientStore, bool) {
	user, svc, scope, cat, ok := pluginAdminScope(w, r)
	if !ok {
		return nil, nil, "", "", plugins.Plugin{}, nil, false
	}
	key, ok := pluginKeyVar(w, r)
	if !ok {
		return nil, nil, "", "", plugins.Plugin{}, nil, false
	}
	rec, err := cat.GetPlugin(r.Context(), key)
	if err != nil {
		respondPluginError(w, r, http.StatusInternalServerError, "load plugin", err)
		return nil, nil, "", "", plugins.Plugin{}, nil, false
	}
	if rec == nil {
		respondError(w, http.StatusNotFound, "plugin not found")
		return nil, nil, "", "", plugins.Plugin{}, nil, false
	}
	cs := service.OAuthClientsFor(svc, scope)
	if cs == nil {
		respondError(w, http.StatusServiceUnavailable, fmt.Sprintf("%s plugin sign-in settings are not available", scope))
		return nil, nil, "", "", plugins.Plugin{}, nil, false
	}
	return user, svc, scope, key, service.DecodeMeta(rec).Plugin, cs, true
}

// pluginOAuthServerVar returns the {server} path variable when it names one
// of p's OAuth servers.
func pluginOAuthServerVar(w http.ResponseWriter, r *http.Request, p plugins.Plugin) (plugins.MCPServerSpec, bool) {
	name, err := url.PathUnescape(mux.Vars(r)["server"])
	if err != nil || name == "" {
		respondError(w, http.StatusBadRequest, "invalid server name")
		return plugins.MCPServerSpec{}, false
	}
	for _, s := range service.OAuthServers(p) {
		if s.Name == name {
			return s, true
		}
	}
	respondError(w, http.StatusBadRequest, fmt.Sprintf("server %q is not an OAuth MCP server of this plugin", name))
	return plugins.MCPServerSpec{}, false
}

func cleanPluginOAuthScopes(in []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, raw := range in {
		for _, s := range strings.Fields(raw) {
			if !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	return out
}

// AdminGetPluginOAuthHandler handles GET /api/plugins/admin/catalog/{key}/oauth.
func AdminGetPluginOAuthHandler(w http.ResponseWriter, r *http.Request) {
	_, _, scope, key, p, cs, ok := pluginOAuthTarget(w, r)
	if !ok {
		return
	}
	cfgs, err := cs.List(r.Context(), key)
	if err != nil {
		respondPluginError(w, r, http.StatusInternalServerError, "load sign-in settings", err)
		return
	}
	byServer := make(map[string]store.PluginOAuthClient, len(cfgs))
	for _, c := range cfgs {
		byServer[c.ServerName] = c
	}
	resp := PluginOAuthConfigResponse{
		Scope:       scope,
		PluginKey:   key,
		RedirectURI: pluginOAuthRedirectURI(r),
		Servers:     []PluginOAuthServerConfigDTO{},
	}
	for _, s := range service.OAuthServers(p) {
		dto := PluginOAuthServerConfigDTO{
			Server:         s.Name,
			Resource:       s.OAuthResource,
			URL:            s.URL,
			DeclaredScopes: append([]string{}, s.OAuthScopes...),
			Mode:           store.PluginOAuthDynamic,
			Scopes:         []string{},
		}
		if c, ok := byServer[s.Name]; ok {
			dto.Mode = c.Mode
			if dto.Mode == "" {
				dto.Mode = store.PluginOAuthDynamic
			}
			dto.ClientID = c.ClientID
			dto.HasSecret = c.ClientSecret != ""
			dto.AuthorizeURL = c.AuthorizeURL
			dto.TokenURL = c.TokenURL
			dto.Scopes = append([]string{}, c.Scopes...)
			dto.UpdatedBy = c.UpdatedBy
			if !c.UpdatedAt.IsZero() {
				t := c.UpdatedAt
				dto.UpdatedAt = &t
			}
		}
		resp.Servers = append(resp.Servers, dto)
	}
	respondJSON(w, http.StatusOK, resp)
}

// AdminPutPluginOAuthHandler handles PUT /api/plugins/admin/catalog/{key}/oauth/{server}.
func AdminPutPluginOAuthHandler(w http.ResponseWriter, r *http.Request) {
	user, svc, scope, key, p, cs, ok := pluginOAuthTarget(w, r)
	if !ok {
		return
	}
	srv, ok := pluginOAuthServerVar(w, r, p)
	if !ok {
		return
	}
	var req PluginOAuthConfigRequest
	if !decodePluginBody(w, r, &req) {
		return
	}
	if req.Mode == "" {
		req.Mode = store.PluginOAuthDynamic
	}
	if req.Mode != store.PluginOAuthDynamic && req.Mode != store.PluginOAuthStatic {
		respondError(w, http.StatusBadRequest, "mode must be dynamic or static")
		return
	}
	req.ClientID = strings.TrimSpace(req.ClientID)
	req.AuthorizeURL = strings.TrimSpace(req.AuthorizeURL)
	req.TokenURL = strings.TrimSpace(req.TokenURL)
	if req.Mode == store.PluginOAuthStatic && req.ClientID == "" {
		respondError(w, http.StatusBadRequest, "client_id is required for a specific client")
		return
	}
	for _, f := range []struct{ name, val string }{{"authorize_url", req.AuthorizeURL}, {"token_url", req.TokenURL}} {
		if err := validatePluginOAuthURL(f.name, f.val); err != nil {
			respondError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	ctx := r.Context()
	existing, err := cs.Get(ctx, key, srv.Name)
	if err != nil {
		respondPluginError(w, r, http.StatusInternalServerError, "load sign-in settings", err)
		return
	}
	secret := ""
	if existing != nil {
		secret = existing.ClientSecret
	}
	secretAction := "kept"
	switch {
	case req.ClearSecret:
		secret, secretAction = "", "cleared"
	case req.ClientSecret != nil && *req.ClientSecret != "":
		secret, secretAction = *req.ClientSecret, "set"
	}
	cfg := &store.PluginOAuthClient{
		PluginKey:    key,
		ServerName:   srv.Name,
		Mode:         req.Mode,
		ClientID:     req.ClientID,
		ClientSecret: secret,
		AuthorizeURL: req.AuthorizeURL,
		TokenURL:     req.TokenURL,
		Scopes:       cleanPluginOAuthScopes(req.Scopes),
		UpdatedBy:    user.ID,
		UpdatedAt:    time.Now(),
	}
	if err := cs.Save(ctx, cfg); err != nil {
		respondPluginError(w, r, http.StatusInternalServerError, "save sign-in settings", err)
		return
	}
	pluginAudit(r, svc, user, "plugin.oauth_config", string(scope)+":"+key+"/"+srv.Name, map[string]any{
		"mode": string(cfg.Mode), "client_id": cfg.ClientID, "secret": secretAction,
	})
	respondJSON(w, http.StatusOK, PluginOAuthServerConfigDTO{
		Server:         srv.Name,
		Resource:       srv.OAuthResource,
		URL:            srv.URL,
		DeclaredScopes: append([]string{}, srv.OAuthScopes...),
		Mode:           cfg.Mode,
		ClientID:       cfg.ClientID,
		HasSecret:      cfg.ClientSecret != "",
		AuthorizeURL:   cfg.AuthorizeURL,
		TokenURL:       cfg.TokenURL,
		Scopes:         cfg.Scopes,
		UpdatedBy:      cfg.UpdatedBy,
		UpdatedAt:      &cfg.UpdatedAt,
	})
}

// AdminDeletePluginOAuthHandler handles DELETE /api/plugins/admin/catalog/{key}/oauth/{server}.
func AdminDeletePluginOAuthHandler(w http.ResponseWriter, r *http.Request) {
	user, svc, scope, key, p, cs, ok := pluginOAuthTarget(w, r)
	if !ok {
		return
	}
	srv, ok := pluginOAuthServerVar(w, r, p)
	if !ok {
		return
	}
	if err := cs.Delete(r.Context(), key, srv.Name); err != nil {
		respondPluginError(w, r, http.StatusInternalServerError, "delete sign-in settings", err)
		return
	}
	pluginAudit(r, svc, user, "plugin.oauth_config", string(scope)+":"+key+"/"+srv.Name, map[string]any{"deleted": true})
	respondJSON(w, http.StatusOK, map[string]any{"deleted": srv.Name})
}
