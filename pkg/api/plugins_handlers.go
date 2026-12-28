package api

// plugins_handlers.go — Agent Plugins REST API.
//
// User routes list the plugins offered to the requesting user and let them
// enable/disable plugins (with per-user variables stored in the personal
// credential store). Admin routes manage marketplaces and plugin policy at
// platform scope (superadmin) or org scope (org owner/admin).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/gorilla/mux"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/plugins"
	"github.com/SAP/astonish/pkg/plugins/service"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// newPluginSyncer builds the syncer used by admin routes (test seam).
var newPluginSyncer = func() *service.Syncer { return service.NewSyncer() }

// pluginSyncer is shared so per-marketplace locks apply across requests.
var pluginSyncerShared *service.Syncer

func pluginSyncer() *service.Syncer {
	if pluginSyncerShared == nil {
		pluginSyncerShared = newPluginSyncer()
	}
	return pluginSyncerShared
}

// pluginChatReset resets the chat agent after plugin changes (test seam).
var pluginChatReset = func() { GetChatManager().Reset() }

// pluginSignInProbe detects remote plugin MCP servers that require OAuth
// without declaring it (test seam; nil disables probing).
var pluginSignInProbe service.SignInProbe = service.DefaultSignInProbe

// pluginSandboxEnabled reports whether stdio plugin servers can run (test seam).
var pluginSandboxEnabled = func() bool {
	cfg, _ := config.LoadAppConfig()
	return cfg != nil && sandbox.IsSandboxEnabled(&cfg.Sandbox)
}

// registerPluginRoutes registers the /api/plugins routes. Specific routes are
// registered before the /api/plugins/{key} catch-alls.
func registerPluginRoutes(router *mux.Router) {
	router.HandleFunc("/api/plugins", ListPluginsHandler).Methods("GET")
	router.HandleFunc("/api/plugins/skills", ListPluginSkillsHandler).Methods("GET")

	router.HandleFunc("/api/plugins/admin/marketplaces", AdminListMarketplacesHandler).Methods("GET")
	router.HandleFunc("/api/plugins/admin/marketplaces", AdminCreateMarketplaceHandler).Methods("POST")
	router.HandleFunc("/api/plugins/admin/marketplaces/{name}", AdminUpdateMarketplaceHandler).Methods("PATCH")
	router.HandleFunc("/api/plugins/admin/marketplaces/{name}", AdminDeleteMarketplaceHandler).Methods("DELETE")
	router.HandleFunc("/api/plugins/admin/marketplaces/{name}/sync", AdminSyncMarketplaceHandler).Methods("POST")
	router.HandleFunc("/api/plugins/admin/catalog", AdminListCatalogHandler).Methods("GET")
	router.HandleFunc("/api/plugins/admin/catalog/{key}/availability", AdminSetAvailabilityHandler).Methods("PUT")
	router.HandleFunc("/api/plugins/admin/catalog/{key}/approve-update", AdminApproveUpdateHandler).Methods("POST")
	router.HandleFunc("/api/plugins/admin/catalog/{key}/oauth", AdminGetPluginOAuthHandler).Methods("GET")
	router.HandleFunc("/api/plugins/admin/catalog/{key}/oauth/{server}", AdminPutPluginOAuthHandler).Methods("PUT")
	router.HandleFunc("/api/plugins/admin/catalog/{key}/oauth/{server}", AdminDeletePluginOAuthHandler).Methods("DELETE")
	router.HandleFunc("/api/plugins/admin/overrides", AdminListOverridesHandler).Methods("GET")
	router.HandleFunc("/api/plugins/admin/overrides/{key}", AdminSetOverrideHandler).Methods("PUT")

	router.HandleFunc(PluginOAuthCallbackPath, PluginOAuthCallbackHandler).Methods("GET")

	router.HandleFunc("/api/plugins/{key}", GetPluginHandler).Methods("GET")
	router.HandleFunc("/api/plugins/{key}/enable", EnablePluginHandler).Methods("POST")
	router.HandleFunc("/api/plugins/{key}/disable", DisablePluginHandler).Methods("POST")
	router.HandleFunc("/api/plugins/{key}/oauth/start", PluginOAuthStartHandler).Methods("POST")
	router.HandleFunc("/api/plugins/{key}/oauth/complete", PluginOAuthCompleteHandler).Methods("POST")
	router.HandleFunc("/api/plugins/{key}/oauth/{server}", PluginOAuthDisconnectHandler).Methods("DELETE")
}

// ---------------------------------------------------------------------------
// DTOs
// ---------------------------------------------------------------------------

// PluginComponentsDTO summarises what a plugin contains.
type PluginComponentsDTO struct {
	Skills      int      `json:"skills"`
	MCP         int      `json:"mcp"`
	RunsCode    bool     `json:"runs_code"`
	Unsupported []string `json:"unsupported,omitempty"`
	// SignIn reports remote MCP servers that need OAuth sign-in, so the UI
	// can open the sign-in popup synchronously in the Enable click.
	SignIn bool `json:"sign_in,omitempty"`
}

// PluginCardDTO is one plugin card in the directory.
type PluginCardDTO struct {
	Key              string              `json:"key"`
	Name             string              `json:"name"`
	DisplayName      string              `json:"display_name"`
	ShortDescription string              `json:"short_description,omitempty"`
	Category         string              `json:"category,omitempty"`
	IconDataURI      string              `json:"icon_data_uri,omitempty"`
	BrandColor       string              `json:"brand_color,omitempty"`
	Scope            store.PluginScope   `json:"scope"`
	Marketplace      string              `json:"marketplace"`
	State            service.PluginState `json:"state"`
	Reason           string              `json:"reason,omitempty"`
	Components       PluginComponentsDTO `json:"components"`
	// UserEnabled reports that the user has an enablement row, also for
	// states that are not running (unsupported, disabled_by_admin).
	UserEnabled bool `json:"user_enabled,omitempty"`
}

// PluginListResponse is the GET /api/plugins payload.
type PluginListResponse struct {
	Plugins           []PluginCardDTO `json:"plugins"`
	Categories        []string        `json:"categories"`
	CanManagePlatform bool            `json:"can_manage_platform"`
	CanManageOrg      bool            `json:"can_manage_org"`
}

// PluginSkillDTO is one skill of a plugin.
type PluginSkillDTO struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// PluginMCPServerDTO is one MCP server of a plugin.
type PluginMCPServerDTO struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"` // remote | sandbox
	Host   string `json:"host,omitempty"`
	Status string `json:"status"` // ok | requires_sandbox | needs_sign_in | connected | needs_oauth | unsupported_headers
	// Connectable reports whether the user can sign in to this server
	// (POST /api/plugins/{key}/oauth/start).
	Connectable bool `json:"connectable"`
}

// PluginSourceDTO describes where a plugin came from.
type PluginSourceDTO struct {
	Marketplace string `json:"marketplace"`
	Repo        string `json:"repo,omitempty"`
	SHA         string `json:"sha,omitempty"`
	Version     string `json:"version,omitempty"`
	License     string `json:"license,omitempty"`
	Homepage    string `json:"homepage,omitempty"`
	PrivacyURL  string `json:"privacy_url,omitempty"`
	TermsURL    string `json:"terms_url,omitempty"`
}

// PluginVariableDTO is one declared variable and whether the user set it.
type PluginVariableDTO struct {
	Name string `json:"name"`
	Set  bool   `json:"set"`
}

// PluginDetailDTO is the GET /api/plugins/{key} payload.
type PluginDetailDTO struct {
	PluginCardDTO
	LongDescription string               `json:"long_description,omitempty"`
	DefaultPrompts  []string             `json:"default_prompts,omitempty"`
	Developer       string               `json:"developer,omitempty"`
	Capabilities    []string             `json:"capabilities,omitempty"`
	Skills          []PluginSkillDTO     `json:"skills"`
	MCPServers      []PluginMCPServerDTO `json:"mcp_servers"`
	Variables       []PluginVariableDTO  `json:"variables"`
	Source          PluginSourceDTO      `json:"source"`
}

// PluginAdminRecordDTO is one catalog entry in the admin view.
type PluginAdminRecordDTO struct {
	store.PluginRecord
	Scope            store.PluginScope    `json:"scope"`
	DisplayName      string               `json:"display_name"`
	ShortDescription string               `json:"short_description,omitempty"`
	Category         string               `json:"category,omitempty"`
	IconDataURI      string               `json:"icon_data_uri,omitempty"`
	BrandColor       string               `json:"brand_color,omitempty"`
	Components       PluginComponentsDTO  `json:"components"`
	Pending          *PluginComponentsDTO `json:"pending_components,omitempty"`
	PendingVersion   string               `json:"pending_version,omitempty"`
	// OAuthServers is the number of remote MCP servers that need sign-in
	// (admins can configure their OAuth client).
	OAuthServers int `json:"oauth_servers"`
}

// PluginOverrideDTO is one platform plugin with its org override.
type PluginOverrideDTO struct {
	Key         string `json:"key"`
	DisplayName string `json:"display_name"`
	Marketplace string `json:"marketplace"`
	Category    string `json:"category,omitempty"`
	Hidden      bool   `json:"hidden"`
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// pluginLocalAdmin is the implicit user in personal (non-platform) mode,
// where the single local user is both superadmin and org owner.
var pluginLocalAdmin = &PlatformUser{ID: studioChatUserID, Role: "owner", PlatformRole: "superadmin"}

// pluginUser returns the requesting user (the implicit local admin in
// personal mode); nil (with 401 written) if unauthenticated in platform mode.
func pluginUser(w http.ResponseWriter, r *http.Request) *PlatformUser {
	if u := GetPlatformUser(r); u != nil {
		return u
	}
	if !isPlatformMode(r) {
		return pluginLocalAdmin
	}
	respondError(w, http.StatusUnauthorized, "authentication required")
	return nil
}

func pluginServices(w http.ResponseWriter, r *http.Request) *store.Services {
	svc := store.FromRequest(r)
	if svc == nil {
		respondError(w, http.StatusServiceUnavailable, "plugins are not available")
		return nil
	}
	return svc
}

func pluginKeyVar(w http.ResponseWriter, r *http.Request) (string, bool) {
	raw := mux.Vars(r)["key"]
	key, err := url.PathUnescape(raw)
	if err != nil {
		respondError(w, http.StatusBadRequest, "invalid plugin key")
		return "", false
	}
	if _, _, err := plugins.ParsePluginKey(key); err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return "", false
	}
	return key, true
}

func decodePluginBody(w http.ResponseWriter, r *http.Request, v any) bool {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		respondError(w, http.StatusBadRequest, "read body: "+err.Error())
		return false
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return true
	}
	if err := json.Unmarshal(body, v); err != nil {
		respondError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return false
	}
	return true
}

// pluginAudit writes an audit entry; a no-op when no audit store exists.
func pluginAudit(r *http.Request, svc *store.Services, user *PlatformUser, action, resource string, detail map[string]any) {
	if svc == nil || svc.Audit == nil {
		return
	}
	entry := &store.AuditEntry{
		Timestamp: time.Now(),
		Action:    action,
		Resource:  resource,
		Detail:    detail,
		IPAddress: clientIP(r),
	}
	if user != nil {
		entry.UserID = user.ID
	}
	if err := svc.Audit.Log(r.Context(), entry); err != nil {
		slog.Warn("plugins: audit log failed", "action", action, "resource", resource, "error", err)
	}
}

func pluginComponents(p plugins.Plugin) PluginComponentsDTO {
	c := PluginComponentsDTO{Skills: len(p.Skills), MCP: len(p.MCPServers), Unsupported: p.Unsupported, SignIn: len(service.OAuthServers(p)) > 0}
	for _, s := range p.MCPServers {
		if s.Transport == plugins.TransportStdio {
			c.RunsCode = true
		}
	}
	return c
}

func pluginCard(ep service.EffectivePlugin) PluginCardDTO {
	p := ep.Plugin
	mpName := ep.Record.Marketplace
	if ep.Marketplace != nil {
		mpName = ep.Marketplace.Name
	}
	name := ep.Record.Name
	if name == "" {
		name = p.Name
	}
	return PluginCardDTO{
		Key:              ep.Key,
		Name:             name,
		DisplayName:      service.DisplayName(p),
		ShortDescription: p.Interface.ShortDescription,
		Category:         p.Interface.Category,
		IconDataURI:      p.Interface.IconDataURI,
		BrandColor:       p.Interface.BrandColor,
		Scope:            ep.Scope,
		Marketplace:      mpName,
		State:            ep.State,
		Reason:           ep.Reason,
		Components:       pluginComponents(p.Plugin),
		UserEnabled:      ep.Enablement != nil && ep.Enablement.Enabled,
	}
}

func pluginMatches(ep service.EffectivePlugin, q string) bool {
	if q == "" {
		return true
	}
	p := ep.Plugin
	fields := []string{p.Name, ep.Key, p.Interface.DisplayName, p.Interface.ShortDescription, p.Interface.LongDescription}
	fields = append(fields, p.Interface.Keywords...)
	for _, f := range fields {
		if strings.Contains(strings.ToLower(f), q) {
			return true
		}
	}
	return false
}

func pluginMCPServers(p plugins.Plugin, en *store.PluginEnablement) []PluginMCPServerDTO {
	sandboxOK := pluginSandboxEnabled()
	out := make([]PluginMCPServerDTO, 0, len(p.MCPServers))
	for _, s := range p.MCPServers {
		d := PluginMCPServerDTO{Name: s.Name, Status: "ok"}
		if s.Transport == plugins.TransportStdio {
			d.Kind = "sandbox"
			if !sandboxOK {
				d.Status = "requires_sandbox"
			}
		} else {
			d.Kind = "remote"
			if u, err := url.Parse(s.URL); err == nil {
				d.Host = u.Host
			}
			switch {
			case service.IsOAuthServer(s):
				d.Connectable = true
				d.Status = "needs_sign_in"
				if service.OAuthConnected(s, en) {
					d.Status = "connected"
				}
			case s.NeedsOAuth:
				d.Status = "needs_oauth"
			case s.HasHeaders:
				d.Status = "unsupported_headers"
			}
		}
		out = append(out, d)
	}
	return out
}

var pluginCredSanitizer = regexp.MustCompile(`[^a-z0-9]+`)

// pluginCredentialPrefix returns the personal credential name prefix for key.
func pluginCredentialPrefix(key string) string {
	s := strings.Trim(pluginCredSanitizer.ReplaceAllString(strings.ToLower(key), "-"), "-")
	return "plugin-" + s + "-"
}

// PluginCredentialName returns the personal credential holding variable v of
// plugin key. Its value resolves via {{CREDENTIAL:<name>:value}}.
func PluginCredentialName(key, v string) string {
	return pluginCredentialPrefix(key) + strings.Trim(pluginCredSanitizer.ReplaceAllString(strings.ToLower(v), "-"), "-")
}

func resolvePluginsForRequest(w http.ResponseWriter, r *http.Request, svc *store.Services) ([]service.EffectivePlugin, bool) {
	list, err := service.Resolve(r.Context(), svc)
	if err != nil {
		respondPluginError(w, r, http.StatusInternalServerError, "resolve plugins", err)
		return nil, false
	}
	return list, true
}

// ---------------------------------------------------------------------------
// User routes
// ---------------------------------------------------------------------------

// ListPluginsHandler handles GET /api/plugins?q=&category=.
func ListPluginsHandler(w http.ResponseWriter, r *http.Request) {
	user := pluginUser(w, r)
	if user == nil {
		return
	}
	svc := pluginServices(w, r)
	if svc == nil {
		return
	}
	list, ok := resolvePluginsForRequest(w, r, svc)
	if !ok {
		return
	}
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	category := strings.TrimSpace(r.URL.Query().Get("category"))
	resp := PluginListResponse{
		Plugins:           []PluginCardDTO{},
		Categories:        []string{},
		CanManagePlatform: IsPlatformAdmin(user),
		CanManageOrg:      CanManageOrg(user),
	}
	cats := map[string]bool{}
	for _, ep := range list {
		// disabled_by_admin entries only exist for plugins the user enabled.
		if c := ep.Plugin.Interface.Category; c != "" && ep.Offered() {
			cats[c] = true
		}
		if category != "" && !strings.EqualFold(ep.Plugin.Interface.Category, category) {
			continue
		}
		if !pluginMatches(ep, q) {
			continue
		}
		resp.Plugins = append(resp.Plugins, pluginCard(ep))
	}
	for c := range cats {
		resp.Categories = append(resp.Categories, c)
	}
	sort.Strings(resp.Categories)
	respondJSON(w, http.StatusOK, resp)
}

// GetPluginHandler handles GET /api/plugins/{key}.
func GetPluginHandler(w http.ResponseWriter, r *http.Request) {
	if pluginUser(w, r) == nil {
		return
	}
	svc := pluginServices(w, r)
	if svc == nil {
		return
	}
	key, ok := pluginKeyVar(w, r)
	if !ok {
		return
	}
	list, ok := resolvePluginsForRequest(w, r, svc)
	if !ok {
		return
	}
	ep := service.Find(list, key)
	if ep == nil {
		respondError(w, http.StatusNotFound, "plugin not found")
		return
	}
	p := ep.Plugin
	d := PluginDetailDTO{
		PluginCardDTO:   pluginCard(*ep),
		LongDescription: p.Interface.LongDescription,
		DefaultPrompts:  p.Interface.DefaultPrompts,
		Developer:       p.Interface.Developer,
		Capabilities:    p.Interface.Capabilities,
		Skills:          []PluginSkillDTO{},
		MCPServers:      pluginMCPServers(p.Plugin, ep.Enablement),
		Variables:       []PluginVariableDTO{},
		Source: PluginSourceDTO{
			Marketplace: ep.Record.Marketplace,
			Repo:        p.SourceRepo,
			SHA:         p.SourceSHA,
			Version:     p.Version,
			License:     p.Interface.License,
			Homepage:    firstNonEmpty(p.Interface.Homepage, p.Interface.WebsiteURL),
			PrivacyURL:  p.Interface.PrivacyURL,
			TermsURL:    p.Interface.TermsURL,
		},
	}
	if d.Source.Repo == "" && ep.Marketplace != nil {
		d.Source.Repo = ep.Marketplace.Repo
	}
	if d.Source.SHA == "" && ep.Marketplace != nil {
		d.Source.SHA = ep.Marketplace.ResolvedSHA
	}
	for _, s := range p.Skills {
		d.Skills = append(d.Skills, PluginSkillDTO{Name: s.Name, Description: s.Description})
	}
	missing := map[string]bool{}
	for _, v := range service.MissingVariables(r.Context(), svc, p.Plugin, ep.Enablement) {
		missing[v] = true
	}
	for _, v := range service.Variables(p.Plugin) {
		d.Variables = append(d.Variables, PluginVariableDTO{Name: v, Set: !missing[v]})
	}
	respondJSON(w, http.StatusOK, d)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// EnablePluginRequest is the POST /api/plugins/{key}/enable body.
type EnablePluginRequest struct {
	Variables map[string]string `json:"variables"`
}

// EnablePluginHandler handles POST /api/plugins/{key}/enable.
func EnablePluginHandler(w http.ResponseWriter, r *http.Request) {
	user := pluginUser(w, r)
	if user == nil {
		return
	}
	svc := pluginServices(w, r)
	if svc == nil {
		return
	}
	if svc.PluginEnablements == nil {
		respondError(w, http.StatusServiceUnavailable, "plugin enablement is not available")
		return
	}
	key, ok := pluginKeyVar(w, r)
	if !ok {
		return
	}
	var req EnablePluginRequest
	if !decodePluginBody(w, r, &req) {
		return
	}
	offered, err := service.Offered(r.Context(), svc)
	if err != nil {
		respondPluginError(w, r, http.StatusInternalServerError, "resolve plugins", err)
		return
	}
	ep := service.Find(offered, key)
	if ep == nil {
		respondError(w, http.StatusNotFound, "plugin is not available")
		return
	}
	if !service.Usable(ep.Plugin.Plugin) {
		respondError(w, http.StatusConflict, service.UnsupportedReason(ep.Plugin.Plugin))
		return
	}
	ctx := r.Context()
	// Servers can require sign-in without declaring it; probe before
	// enabling so the sign-in starts right away (detections are persisted on
	// the catalog record).
	if cat := service.CatalogFor(svc, ep.Scope); cat != nil && pluginSignInProbe != nil {
		if m, changed, err := service.RefreshSignIns(ctx, cat, &ep.Record, pluginSignInProbe); err != nil {
			slog.Warn("plugins: save detected sign-in", "plugin", key, "error", err)
		} else if changed {
			ep.Plugin = m
		}
	}
	existing, err := svc.PluginEnablements.Get(ctx, key)
	if err != nil {
		respondPluginError(w, r, http.StatusInternalServerError, "load enablement", err)
		return
	}
	vars := map[string]string{}
	if existing != nil && existing.Scope == ep.Scope {
		for k, v := range existing.Variables {
			vars[k] = v
		}
	}
	declared := map[string]bool{}
	for _, v := range service.Variables(ep.Plugin.Plugin) {
		declared[v] = true
	}
	for name, value := range req.Variables {
		if !declared[name] {
			respondError(w, http.StatusBadRequest, fmt.Sprintf("unknown variable %q", name))
			return
		}
		if value == "" {
			continue
		}
		if svc.PersonalCredentials == nil {
			respondError(w, http.StatusServiceUnavailable, "personal credential store is not available")
			return
		}
		credName := PluginCredentialName(key, name)
		if err := svc.PersonalCredentials.Set(ctx, credName, &store.Credential{Type: store.CredAPIKey, Header: "X-Plugin-Variable", Value: value}); err != nil {
			respondPluginError(w, r, http.StatusInternalServerError, "save variable", err)
			return
		}
		vars[name] = credName
	}
	en := &store.PluginEnablement{PluginKey: key, Scope: ep.Scope, Enabled: true, Variables: vars, UpdatedAt: time.Now()}
	if err := svc.PluginEnablements.Save(ctx, en); err != nil {
		respondPluginError(w, r, http.StatusInternalServerError, "save enablement", err)
		return
	}
	varNames := make([]string, 0, len(req.Variables))
	for k := range req.Variables {
		varNames = append(varNames, k)
	}
	sort.Strings(varNames)
	pluginAudit(r, svc, user, "plugin.enable", key, map[string]any{"scope": ep.Scope, "variables": varNames})
	pluginChatReset()
	discoverPluginTools(r, svc, key)

	respondJSON(w, http.StatusOK, pluginStateResponse(ctx, svc, key, ep.Plugin.Plugin, en))
}

// PluginStateResponse is the enable / sign-in response: the plugin's state
// for the requesting user and the OAuth servers still to connect.
type PluginStateResponse struct {
	Key    string              `json:"key"`
	State  service.PluginState `json:"state"`
	Reason string              `json:"reason,omitempty"`
	SignIn []string            `json:"sign_in"`
}

func pluginStateResponse(ctx context.Context, svc *store.Services, key string, p plugins.Plugin, en *store.PluginEnablement) PluginStateResponse {
	resp := PluginStateResponse{Key: key, State: service.StateEnabled, SignIn: []string{}}
	if missing := service.MissingVariables(ctx, svc, p, en); len(missing) > 0 {
		resp.State = service.StateNeedsSetup
		resp.Reason = "missing variables: " + strings.Join(missing, ", ")
	}
	if missing := service.MissingSignIns(p, en); len(missing) > 0 {
		resp.SignIn = missing
		if resp.State == service.StateEnabled {
			resp.State = service.StateNeedsSetup
			resp.Reason = service.ReasonSignInRequired
		}
	}
	return resp
}

// DisablePluginHandler handles POST /api/plugins/{key}/disable.
func DisablePluginHandler(w http.ResponseWriter, r *http.Request) {
	user := pluginUser(w, r)
	if user == nil {
		return
	}
	svc := pluginServices(w, r)
	if svc == nil {
		return
	}
	if svc.PluginEnablements == nil {
		respondError(w, http.StatusServiceUnavailable, "plugin enablement is not available")
		return
	}
	key, ok := pluginKeyVar(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	if err := svc.PluginEnablements.Delete(ctx, key); err != nil {
		respondPluginError(w, r, http.StatusInternalServerError, "delete enablement", err)
		return
	}
	if svc.PersonalCredentials != nil {
		prefix := pluginCredentialPrefix(key)
		for name := range svc.PersonalCredentials.List(ctx) {
			if strings.HasPrefix(name, prefix) {
				if err := svc.PersonalCredentials.Remove(ctx, name); err != nil {
					slog.Warn("plugins: remove plugin credential", "name", name, "error", err)
				}
			}
		}
	}
	removePluginOAuthPending(ctx, svc.PersonalCredentials, key)
	pluginAudit(r, svc, user, "plugin.disable", key, nil)
	pluginChatReset()
	respondJSON(w, http.StatusOK, map[string]any{"key": key, "state": "disabled"})
}

// PluginSkillListItem is one skill from an enabled plugin.
type PluginSkillListItem struct {
	Name        string `json:"name"` // <plugin>:<skill>
	Skill       string `json:"skill"`
	Description string `json:"description,omitempty"`
	PluginKey   string `json:"plugin_key"`
	Plugin      string `json:"plugin"`
	DisplayName string `json:"plugin_display_name"`
}

// ListPluginSkillsHandler handles GET /api/plugins/skills.
func ListPluginSkillsHandler(w http.ResponseWriter, r *http.Request) {
	if pluginUser(w, r) == nil {
		return
	}
	svc := pluginServices(w, r)
	if svc == nil {
		return
	}
	list, ok := resolvePluginsForRequest(w, r, svc)
	if !ok {
		return
	}
	out := []PluginSkillListItem{}
	for _, ep := range service.EnabledForRuntime(list) {
		for _, s := range ep.Plugin.Skills {
			out = append(out, PluginSkillListItem{
				Name:        ep.Plugin.Name + ":" + s.Name,
				Skill:       s.Name,
				Description: s.Description,
				PluginKey:   ep.Key,
				Plugin:      ep.Plugin.Name,
				DisplayName: service.DisplayName(ep.Plugin),
			})
		}
	}
	respondJSON(w, http.StatusOK, map[string]any{"skills": out})
}

// ---------------------------------------------------------------------------
// Admin routes
// ---------------------------------------------------------------------------

// pluginAdminScope authorizes an admin request by ?scope=platform|org and
// returns the user and the catalog store of that scope.
func pluginAdminScope(w http.ResponseWriter, r *http.Request) (*PlatformUser, *store.Services, store.PluginScope, store.PluginCatalogStore, bool) {
	scope := store.PluginScope(strings.TrimSpace(r.URL.Query().Get("scope")))
	if scope == "" {
		scope = store.PluginScopePlatform
	}
	var user *PlatformUser
	switch scope {
	case store.PluginScopePlatform:
		if isPlatformMode(r) {
			user = RequirePlatformAdmin(w, r)
		} else {
			user = pluginLocalAdmin
		}
	case store.PluginScopeOrg:
		if isPlatformMode(r) {
			user = RequireOrgAdmin(w, r)
		} else {
			user = pluginLocalAdmin
		}
	default:
		respondError(w, http.StatusBadRequest, "scope must be platform or org")
		return nil, nil, "", nil, false
	}
	if user == nil {
		return nil, nil, "", nil, false
	}
	svc := pluginServices(w, r)
	if svc == nil {
		return nil, nil, "", nil, false
	}
	cat := service.CatalogFor(svc, scope)
	if cat == nil {
		respondError(w, http.StatusServiceUnavailable, fmt.Sprintf("%s plugin catalog is not available", scope))
		return nil, nil, "", nil, false
	}
	return user, svc, scope, cat, true
}

var (
	pluginMarketplaceNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	pluginRepoRe            = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9._-]{1,100}$`)
	pluginRefRe             = regexp.MustCompile(`^[A-Za-z0-9._/-]{0,200}$`)
)

func validatePluginPath(p string) error {
	if p == "" {
		return nil
	}
	if strings.HasPrefix(p, "/") || strings.Contains(p, "\\") {
		return errors.New("path must be relative")
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return errors.New("path must not contain ..")
		}
	}
	return nil
}

func validatePluginRef(ref string) error {
	if !pluginRefRe.MatchString(ref) || strings.Contains(ref, "..") {
		return errors.New("invalid ref")
	}
	return nil
}

func pluginMarketplaceName(w http.ResponseWriter, r *http.Request) (string, bool) {
	name, err := url.PathUnescape(mux.Vars(r)["name"])
	if err != nil || name == "" {
		respondError(w, http.StatusBadRequest, "invalid marketplace name")
		return "", false
	}
	return name, true
}

// AdminListMarketplacesHandler handles GET /api/plugins/admin/marketplaces.
func AdminListMarketplacesHandler(w http.ResponseWriter, r *http.Request) {
	_, _, scope, cat, ok := pluginAdminScope(w, r)
	if !ok {
		return
	}
	mps, err := cat.ListMarketplaces(r.Context())
	if err != nil {
		respondPluginError(w, r, http.StatusInternalServerError, "list marketplaces", err)
		return
	}
	if mps == nil {
		mps = []store.PluginMarketplace{}
	}
	for i := range mps {
		mps[i].TokenSecret = ""
	}
	respondJSON(w, http.StatusOK, map[string]any{"scope": scope, "marketplaces": mps})
}

// CreateMarketplaceRequest is the POST /api/plugins/admin/marketplaces body.
type CreateMarketplaceRequest struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	Repo        string `json:"repo"`
	Ref         string `json:"ref"`
	Path        string `json:"path"`
}

// AdminCreateMarketplaceHandler handles POST /api/plugins/admin/marketplaces.
func AdminCreateMarketplaceHandler(w http.ResponseWriter, r *http.Request) {
	user, svc, scope, cat, ok := pluginAdminScope(w, r)
	if !ok {
		return
	}
	var req CreateMarketplaceRequest
	if !decodePluginBody(w, r, &req) {
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	req.Repo = strings.TrimSpace(req.Repo)
	req.Ref = strings.TrimSpace(req.Ref)
	req.Path = strings.Trim(strings.TrimSpace(req.Path), "/")
	if !pluginMarketplaceNameRe.MatchString(req.Name) {
		respondError(w, http.StatusBadRequest, "name must be a lowercase slug (a-z, 0-9, -)")
		return
	}
	if !pluginRepoRe.MatchString(req.Repo) {
		respondError(w, http.StatusBadRequest, "repo must be owner/repo")
		return
	}
	if err := validatePluginRef(req.Ref); err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := validatePluginPath(req.Path); err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx := r.Context()
	if existing, err := cat.GetMarketplace(ctx, req.Name); err != nil {
		respondPluginError(w, r, http.StatusInternalServerError, "load marketplace", err)
		return
	} else if existing != nil {
		respondError(w, http.StatusConflict, fmt.Sprintf("marketplace %q already exists", req.Name))
		return
	}
	if scope == store.PluginScopePlatform {
		// The reverse of the org check below: a new platform marketplace
		// must not take a name an organization already uses, or plugin keys
		// (name@marketplace) would collide in that org.
		if org, taken, err := pluginOrgMarketplaceNameTaken(ctx, req.Name); err != nil {
			respondPluginError(w, r, http.StatusInternalServerError, "check marketplace name", err)
			return
		} else if taken {
			slog.Info("plugins: platform marketplace name used by an organization", "name", req.Name, "org", org)
			respondError(w, http.StatusConflict, fmt.Sprintf("marketplace name %q is used by an organization marketplace", req.Name))
			return
		}
	}
	if scope == store.PluginScopeOrg {
		if service.IsBuiltinName(req.Name) {
			respondError(w, http.StatusConflict, fmt.Sprintf("marketplace name %q is reserved by the platform", req.Name))
			return
		}
		if svc.PlatformPlugins != nil {
			if pm, err := svc.PlatformPlugins.GetMarketplace(ctx, req.Name); err == nil && pm != nil {
				respondError(w, http.StatusConflict, fmt.Sprintf("marketplace name %q is used by a platform marketplace", req.Name))
				return
			}
		}
	}
	now := time.Now()
	mp := &store.PluginMarketplace{
		Name:        req.Name,
		DisplayName: firstNonEmpty(strings.TrimSpace(req.DisplayName), req.Name),
		Repo:        req.Repo,
		Ref:         req.Ref,
		Path:        req.Path,
		Enabled:     false,
		CreatedBy:   user.ID,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := cat.SaveMarketplace(ctx, mp); err != nil {
		if errors.Is(err, store.ErrPluginMarketplaceExists) {
			respondError(w, http.StatusConflict, fmt.Sprintf("marketplace %q already exists", req.Name))
			return
		}
		respondPluginError(w, r, http.StatusInternalServerError, "save marketplace", err)
		return
	}
	pluginAudit(r, svc, user, "plugin.marketplace.create", string(scope)+":"+mp.Name, map[string]any{"repo": mp.Repo, "ref": mp.Ref, "path": mp.Path})
	respondJSON(w, http.StatusCreated, mp)
}

// UpdateMarketplaceRequest is the PATCH body.
type UpdateMarketplaceRequest struct {
	Enabled     *bool   `json:"enabled"`
	Ref         *string `json:"ref"`
	Path        *string `json:"path"`
	DisplayName *string `json:"display_name"`
}

// AdminUpdateMarketplaceHandler handles PATCH /api/plugins/admin/marketplaces/{name}.
func AdminUpdateMarketplaceHandler(w http.ResponseWriter, r *http.Request) {
	user, svc, scope, cat, ok := pluginAdminScope(w, r)
	if !ok {
		return
	}
	name, ok := pluginMarketplaceName(w, r)
	if !ok {
		return
	}
	var req UpdateMarketplaceRequest
	if !decodePluginBody(w, r, &req) {
		return
	}
	ctx := r.Context()
	mp, err := cat.GetMarketplace(ctx, name)
	if err != nil {
		respondPluginError(w, r, http.StatusInternalServerError, "load marketplace", err)
		return
	}
	if mp == nil {
		respondError(w, http.StatusNotFound, "marketplace not found")
		return
	}
	wasEnabled := mp.Enabled
	changes := map[string]any{}
	if req.Ref != nil {
		ref := strings.TrimSpace(*req.Ref)
		if err := validatePluginRef(ref); err != nil {
			respondError(w, http.StatusBadRequest, err.Error())
			return
		}
		mp.Ref = ref
		changes["ref"] = ref
	}
	if req.Path != nil {
		p := strings.Trim(strings.TrimSpace(*req.Path), "/")
		if err := validatePluginPath(p); err != nil {
			respondError(w, http.StatusBadRequest, err.Error())
			return
		}
		mp.Path = p
		changes["path"] = p
	}
	if req.DisplayName != nil {
		mp.DisplayName = strings.TrimSpace(*req.DisplayName)
		changes["display_name"] = mp.DisplayName
	}
	if req.Enabled != nil {
		mp.Enabled = *req.Enabled
		changes["enabled"] = mp.Enabled
	}
	mp.UpdatedAt = time.Now()
	if err := cat.SaveMarketplace(ctx, mp); err != nil {
		respondPluginError(w, r, http.StatusInternalServerError, "save marketplace", err)
		return
	}
	pluginAudit(r, svc, user, "plugin.marketplace.update", string(scope)+":"+name, changes)
	if mp.Enabled != wasEnabled {
		pluginChatReset()
	}
	if mp.Enabled && !wasEnabled {
		startPluginBackgroundSync(cat, *mp, scope, pluginSyncToken(scope, mp))
	}
	out := *mp
	out.TokenSecret = ""
	respondJSON(w, http.StatusOK, out)
}

// pluginBackgroundSyncs lets tests wait for syncs started by PATCH.
var pluginBackgroundSyncHook func()

func startPluginBackgroundSync(cat store.PluginCatalogStore, mp store.PluginMarketplace, scope store.PluginScope, token string) {
	go func() {
		if pluginBackgroundSyncHook != nil {
			defer pluginBackgroundSyncHook()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		if _, err := pluginSyncer().SyncMarketplace(ctx, cat, &mp, service.SyncOptions{Force: true, Token: token, Scope: scope}); err != nil {
			slog.Warn("plugins: background sync after enable failed", "marketplace", mp.Name, "error", err)
		}
	}()
}

func pluginSyncToken(scope store.PluginScope, mp *store.PluginMarketplace) string {
	if scope != store.PluginScopePlatform {
		return ""
	}
	return service.PlatformToken(getPlatformBackend(), mp)
}

// AdminDeleteMarketplaceHandler handles DELETE /api/plugins/admin/marketplaces/{name}.
func AdminDeleteMarketplaceHandler(w http.ResponseWriter, r *http.Request) {
	user, svc, scope, cat, ok := pluginAdminScope(w, r)
	if !ok {
		return
	}
	name, ok := pluginMarketplaceName(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	mp, err := cat.GetMarketplace(ctx, name)
	if err != nil {
		respondPluginError(w, r, http.StatusInternalServerError, "load marketplace", err)
		return
	}
	if mp == nil {
		respondError(w, http.StatusNotFound, "marketplace not found")
		return
	}
	if mp.Builtin {
		respondError(w, http.StatusBadRequest, "built-in marketplaces cannot be deleted; disable it instead")
		return
	}
	if err := cat.DeleteMarketplace(ctx, name); err != nil {
		respondPluginError(w, r, http.StatusInternalServerError, "delete marketplace", err)
		return
	}
	pluginAudit(r, svc, user, "plugin.marketplace.delete", string(scope)+":"+name, nil)
	pluginChatReset()
	respondJSON(w, http.StatusOK, map[string]any{"deleted": name})
}

// AdminSyncMarketplaceHandler handles POST /api/plugins/admin/marketplaces/{name}/sync.
func AdminSyncMarketplaceHandler(w http.ResponseWriter, r *http.Request) {
	user, svc, scope, cat, ok := pluginAdminScope(w, r)
	if !ok {
		return
	}
	name, ok := pluginMarketplaceName(w, r)
	if !ok {
		return
	}
	mp, err := cat.GetMarketplace(r.Context(), name)
	if err != nil {
		respondPluginError(w, r, http.StatusInternalServerError, "load marketplace", err)
		return
	}
	if mp == nil {
		respondError(w, http.StatusNotFound, "marketplace not found")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
	defer cancel()
	opts := service.SyncOptions{Force: true, Token: pluginSyncToken(scope, mp), Scope: scope}
	if scope == store.PluginScopeOrg && user != nil {
		opts.Tenant = user.OrgSlug
	}
	res, err := pluginSyncer().SyncMarketplace(ctx, cat, mp, opts)
	pluginAudit(r, svc, user, "plugin.marketplace.sync", string(scope)+":"+name, map[string]any{"error": errString(err)})
	if err != nil {
		cur, _ := cat.GetMarketplace(r.Context(), name)
		respondJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error(), "marketplace": cur})
		return
	}
	pluginChatReset()
	cur, _ := cat.GetMarketplace(r.Context(), name)
	if cur != nil {
		cur.TokenSecret = ""
	}
	respondJSON(w, http.StatusOK, map[string]any{"result": res, "marketplace": cur})
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func pluginAdminRecord(scope store.PluginScope, rec store.PluginRecord) PluginAdminRecordDTO {
	m := service.DecodeMeta(&rec)
	d := PluginAdminRecordDTO{
		PluginRecord:     rec,
		Scope:            scope,
		DisplayName:      service.DisplayName(m),
		ShortDescription: m.Interface.ShortDescription,
		Category:         m.Interface.Category,
		IconDataURI:      m.Interface.IconDataURI,
		BrandColor:       m.Interface.BrandColor,
		Components:       pluginComponents(m.Plugin),
		OAuthServers:     len(service.OAuthServers(m.Plugin)),
	}
	d.Metadata = nil
	if m.Pending != nil {
		pc := pluginComponents(m.Pending.Plugin)
		d.Pending = &pc
		d.PendingVersion = m.Pending.Version
	}
	return d
}

// AdminListCatalogHandler handles GET /api/plugins/admin/catalog?marketplace=.
func AdminListCatalogHandler(w http.ResponseWriter, r *http.Request) {
	_, _, scope, cat, ok := pluginAdminScope(w, r)
	if !ok {
		return
	}
	recs, err := cat.ListPlugins(r.Context(), r.URL.Query().Get("marketplace"))
	if err != nil {
		respondPluginError(w, r, http.StatusInternalServerError, "list plugins", err)
		return
	}
	out := make([]PluginAdminRecordDTO, 0, len(recs))
	for _, rec := range recs {
		out = append(out, pluginAdminRecord(scope, rec))
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	respondJSON(w, http.StatusOK, map[string]any{"scope": scope, "plugins": out})
}

// AdminSetAvailabilityHandler handles PUT /api/plugins/admin/catalog/{key}/availability.
func AdminSetAvailabilityHandler(w http.ResponseWriter, r *http.Request) {
	user, svc, scope, cat, ok := pluginAdminScope(w, r)
	if !ok {
		return
	}
	key, ok := pluginKeyVar(w, r)
	if !ok {
		return
	}
	var req struct {
		Availability store.PluginAvailability `json:"availability"`
	}
	if !decodePluginBody(w, r, &req) {
		return
	}
	if req.Availability != store.PluginAvailabilityAvailable && req.Availability != store.PluginAvailabilityBlocked {
		respondError(w, http.StatusBadRequest, "availability must be blocked or available")
		return
	}
	if err := cat.SetAvailability(r.Context(), key, req.Availability, user.ID); err != nil {
		if errors.Is(err, store.ErrPluginNotFound) {
			respondError(w, http.StatusNotFound, "plugin not found")
			return
		}
		respondPluginError(w, r, http.StatusInternalServerError, "set availability", err)
		return
	}
	pluginAudit(r, svc, user, "plugin.availability", string(scope)+":"+key, map[string]any{"availability": req.Availability})
	pluginChatReset()
	respondJSON(w, http.StatusOK, map[string]any{"key": key, "availability": req.Availability})
}

// AdminApproveUpdateHandler handles POST /api/plugins/admin/catalog/{key}/approve-update.
func AdminApproveUpdateHandler(w http.ResponseWriter, r *http.Request) {
	user, svc, scope, cat, ok := pluginAdminScope(w, r)
	if !ok {
		return
	}
	key, ok := pluginKeyVar(w, r)
	if !ok {
		return
	}
	rec, err := service.ApproveUpdate(r.Context(), cat, key, user.ID)
	if err != nil {
		if errors.Is(err, store.ErrPluginNotFound) {
			respondError(w, http.StatusNotFound, "plugin not found")
			return
		}
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	pluginAudit(r, svc, user, "plugin.approve_update", string(scope)+":"+key, map[string]any{"digest": rec.Digest})
	pluginChatReset()
	discoverPluginTools(r, svc, key)
	respondJSON(w, http.StatusOK, pluginAdminRecord(scope, *rec))
}

// pluginOverrideScope authorizes override routes: org scope only.
func pluginOverrideScope(w http.ResponseWriter, r *http.Request) (*PlatformUser, *store.Services, bool) {
	if s := r.URL.Query().Get("scope"); s != "" && s != string(store.PluginScopeOrg) {
		respondError(w, http.StatusBadRequest, "overrides are only available at org scope")
		return nil, nil, false
	}
	var user *PlatformUser
	if isPlatformMode(r) {
		user = RequireOrgAdmin(w, r)
	} else {
		user = pluginLocalAdmin
	}
	if user == nil {
		return nil, nil, false
	}
	svc := pluginServices(w, r)
	if svc == nil {
		return nil, nil, false
	}
	if svc.OrgPluginOverrides == nil || svc.PlatformPlugins == nil {
		respondError(w, http.StatusServiceUnavailable, "plugin overrides are not available")
		return nil, nil, false
	}
	return user, svc, true
}

// AdminListOverridesHandler handles GET /api/plugins/admin/overrides: the
// platform plugins offered to the org, with their hidden flag.
func AdminListOverridesHandler(w http.ResponseWriter, r *http.Request) {
	_, svc, ok := pluginOverrideScope(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	hidden, err := service.HiddenPlatformKeys(ctx, svc)
	if err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	mps, err := svc.PlatformPlugins.ListMarketplaces(ctx)
	if err != nil {
		respondPluginError(w, r, http.StatusInternalServerError, "list marketplaces", err)
		return
	}
	out := []PluginOverrideDTO{}
	for _, mp := range mps {
		if !mp.Enabled {
			continue
		}
		recs, err := svc.PlatformPlugins.ListPlugins(ctx, mp.Name)
		if err != nil {
			respondPluginError(w, r, http.StatusInternalServerError, "list plugins", err)
			return
		}
		for _, rec := range recs {
			if rec.Availability != store.PluginAvailabilityAvailable {
				continue
			}
			m := service.DecodeMeta(&rec)
			out = append(out, PluginOverrideDTO{Key: rec.Key, DisplayName: service.DisplayName(m), Marketplace: rec.Marketplace, Category: m.Interface.Category, Hidden: hidden[rec.Key]})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	respondJSON(w, http.StatusOK, map[string]any{"overrides": out})
}

// AdminSetOverrideHandler handles PUT /api/plugins/admin/overrides/{key}.
func AdminSetOverrideHandler(w http.ResponseWriter, r *http.Request) {
	user, svc, ok := pluginOverrideScope(w, r)
	if !ok {
		return
	}
	key, ok := pluginKeyVar(w, r)
	if !ok {
		return
	}
	var req struct {
		Hidden bool `json:"hidden"`
	}
	if !decodePluginBody(w, r, &req) {
		return
	}
	ctx := r.Context()
	rec, err := svc.PlatformPlugins.GetPlugin(ctx, key)
	if err != nil {
		respondPluginError(w, r, http.StatusInternalServerError, "load plugin", err)
		return
	}
	if rec == nil {
		respondError(w, http.StatusNotFound, "platform plugin not found")
		return
	}
	// Only plugins actually offered to the org (available, in an enabled
	// marketplace) can be hidden; anything else would leave a stale row.
	// Un-hiding is always allowed so stale rows can be cleared.
	if req.Hidden {
		mp, err := svc.PlatformPlugins.GetMarketplace(ctx, rec.Marketplace)
		if err != nil {
			respondPluginError(w, r, http.StatusInternalServerError, "load marketplace", err)
			return
		}
		if rec.Availability != store.PluginAvailabilityAvailable || mp == nil || !mp.Enabled {
			respondError(w, http.StatusNotFound, "platform plugin is not offered to this organization")
			return
		}
	}
	if err := svc.OrgPluginOverrides.SetHidden(ctx, key, req.Hidden, user.ID); err != nil {
		respondPluginError(w, r, http.StatusInternalServerError, "save override", err)
		return
	}
	pluginAudit(r, svc, user, "plugin.override", "org:"+key, map[string]any{"hidden": req.Hidden})
	pluginChatReset()
	respondJSON(w, http.StatusOK, map[string]any{"key": key, "hidden": req.Hidden})
}

// respondPluginError logs err with the request context and returns a generic
// message: internal errors (store failures, probed URLs, blocked internal
// addresses from discovery) are never echoed to the client.
func respondPluginError(w http.ResponseWriter, r *http.Request, status int, what string, err error) {
	slog.Warn("plugins: request failed", "path", r.URL.Path, "op", what, "error", err)
	code := "internal_error"
	if status == http.StatusBadGateway {
		code = "upstream_error"
	}
	respondJSON(w, status, map[string]string{"error": what + " failed", "code": code})
}

// pluginOrgMarketplaceNameTaken reports whether any organization has a
// marketplace named name (and which). It is a seam for tests.
var pluginOrgMarketplaceNameTaken = func(ctx context.Context, name string) (string, bool, error) {
	backend := getPlatformBackend()
	if backend == nil {
		return "", false, nil
	}
	orgs, err := backend.Organizations().List(ctx)
	if err != nil {
		return "", false, fmt.Errorf("list organizations: %w", err)
	}
	for _, org := range orgs {
		ods, err := backend.ForOrg(org.Slug)
		if err != nil {
			return "", false, fmt.Errorf("open org %s: %w", org.Slug, err)
		}
		cat, _ := store.OrgPluginStoresFrom(ods)
		if cat == nil {
			continue
		}
		mp, err := cat.GetMarketplace(ctx, name)
		if err != nil {
			return "", false, fmt.Errorf("org %s: %w", org.Slug, err)
		}
		if mp != nil {
			return org.Slug, true, nil
		}
	}
	return "", false, nil
}
