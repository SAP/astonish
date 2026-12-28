package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/plugins/service"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// pluginSkillScope is the skills API scope for read-only plugin skills.
const pluginSkillScope = "plugin"

// requestSandboxEnabled reports whether stdio plugin servers may run.
func requestSandboxEnabled(r *http.Request) bool {
	_ = r
	return pluginSandboxEnabled()
}

// pluginPackageCache returns the local package cache (nil = default; test seam).
var pluginPackageCache = func() *service.PackageCache { return nil }

// pluginDiscover starts async tool discovery (test seam). Discoveries that
// write to a user's own cache are de-duplicated per user.
var pluginDiscover = func(runtimeCtx context.Context, s store.MCPServerStore, name string, cfg config.MCPServerConfig, reg *sandbox.SessionRegistry) {
	flightKey := name
	if u, ok := s.(*pluginUserToolCacheStore); ok {
		flightKey = name + "\x00user:" + u.userID
	}
	asyncDiscoverAndCacheToolsKeyed(runtimeCtx, s, name, flightKey, cfg, reg)
}

// pluginSkillStoreForRequest builds the requesting user's read-only plugin
// skill store. It returns nil when the user has no enabled plugin skills.
func pluginSkillStoreForRequest(r *http.Request, svc *store.Services) store.SkillStore {
	if svc == nil || svc.PluginEnablements == nil {
		return nil
	}
	userID := ""
	if u := GetPlatformUser(r); u != nil {
		userID = u.ID
	}
	c, err := service.BuildContributions(r.Context(), svc, service.RuntimeOptions{SandboxEnabled: requestSandboxEnabled(r), UserID: userID, Cache: pluginPackageCache()})
	if err != nil {
		slog.Warn("plugins: build contributions for skills API", "error", err)
	}
	if c == nil {
		return nil
	}
	return c.SkillStore
}

// listPluginSkillItems returns the user's plugin skills as read-only list items.
func listPluginSkillItems(r *http.Request, svc *store.Services) []SkillListItem {
	ps := pluginSkillStoreForRequest(r, svc)
	if ps == nil {
		return nil
	}
	list, err := ps.List(r.Context())
	if err != nil {
		slog.Warn("plugins: list plugin skills", "error", err)
		return nil
	}
	items := make([]SkillListItem, 0, len(list))
	for _, s := range list {
		item := storeSkillToListItem(&s)
		item.Source = pluginSkillScope
		item.Scope = pluginSkillScope
		item.Editable = false
		item.Eligible = true
		item.HasDirectory = true
		item.ValidationStatus = pluginSkillScope
		items = append(items, item)
	}
	return items
}

// rejectPluginSkillWrite writes 403 and returns true when scope targets plugins.
func rejectPluginSkillWrite(w http.ResponseWriter, scope string) bool {
	if scope != pluginSkillScope {
		return false
	}
	respondError(w, http.StatusForbidden, "plugin skills are read-only")
	return true
}

// getPluginSkillContent serves GET /api/skills/{name}/content?scope=plugin.
func getPluginSkillContent(w http.ResponseWriter, r *http.Request, svc *store.Services, name string) {
	ps := pluginSkillStoreForRequest(r, svc)
	if ps == nil {
		respondError(w, http.StatusNotFound, fmt.Sprintf("Skill %q not found in plugins", name))
		return
	}
	skill, err := ps.Get(r.Context(), name)
	if err != nil || skill == nil {
		respondError(w, http.StatusNotFound, fmt.Sprintf("Skill %q not found in plugins", name))
		return
	}
	resp := SkillContentResponse{
		Name:             skill.Name,
		Description:      skill.Description,
		Source:           pluginSkillScope,
		Scope:            pluginSkillScope,
		Content:          extractBody(skill.Content),
		RawFile:          skill.Content,
		Editable:         false,
		ValidationStatus: pluginSkillScope,
	}
	if files, ferr := ps.ListFiles(r.Context(), name); ferr == nil {
		for _, f := range files {
			resp.Files = append(resp.Files, SkillFileInfo{Path: f.Path, Filename: f.Filename, Size: f.SizeBytes, IsExecutable: f.IsExecutable})
		}
	}
	respondJSON(w, http.StatusOK, resp)
}

// pluginToolCacheStore adapts a plugin catalog to store.MCPServerStore so the
// existing async discovery path can persist discovered tools on the catalog.
type pluginToolCacheStore struct {
	catalog store.PluginCatalogStore
	key     string
	server  string // server name declared by the plugin
}

var _ store.MCPServerStore = (*pluginToolCacheStore)(nil)

func (p *pluginToolCacheStore) List(context.Context) ([]store.MCPServer, error) { return nil, nil }
func (p *pluginToolCacheStore) Get(context.Context, string) (*store.MCPServer, error) {
	return nil, nil
}
func (p *pluginToolCacheStore) Save(context.Context, *store.MCPServer) error { return nil }
func (p *pluginToolCacheStore) Delete(context.Context, string) error         { return nil }
func (p *pluginToolCacheStore) UpdateCachedTools(ctx context.Context, _ string, tools json.RawMessage) error {
	return p.catalog.SetCachedTools(ctx, p.key, p.server, tools)
}

// pluginUserToolCacheStore stores the tools of a signed-in (OAuth) plugin
// server in the requesting user's own enablement: they were discovered with
// that user's token and may be personalised, so they never go to the shared
// catalog record. The write is skipped when the user disconnected (or
// re-connected with another credential) while discovery ran.
type pluginUserToolCacheStore struct {
	enablements store.PluginEnablementStore
	key         string
	server      string // server name declared by the plugin
	credential  string // credential the discovery ran with
	userID      string
}

var _ store.MCPServerStore = (*pluginUserToolCacheStore)(nil)

func (p *pluginUserToolCacheStore) List(context.Context) ([]store.MCPServer, error) { return nil, nil }
func (p *pluginUserToolCacheStore) Get(context.Context, string) (*store.MCPServer, error) {
	return nil, nil
}
func (p *pluginUserToolCacheStore) Save(context.Context, *store.MCPServer) error { return nil }
func (p *pluginUserToolCacheStore) Delete(context.Context, string) error         { return nil }
func (p *pluginUserToolCacheStore) UpdateCachedTools(ctx context.Context, _ string, tools json.RawMessage) error {
	en, err := p.enablements.Get(ctx, p.key)
	if err != nil {
		return err
	}
	if en == nil || !en.Enabled || en.Variables[service.OAuthVariable(p.server)] != p.credential {
		return nil
	}
	if en.CachedTools == nil {
		en.CachedTools = map[string]json.RawMessage{}
	}
	en.CachedTools[p.server] = tools
	return p.enablements.Save(ctx, en)
}

// pluginToolCacheFor returns where discovered tools of a contributed server
// are cached: the user's enablement for signed-in servers, the catalog
// record otherwise.
func pluginToolCacheFor(svc *store.Services, c *service.Contributions, name, key, userID string) store.MCPServerStore {
	source := c.ServerSource[name]
	if cred := pluginServerCredential(c.MCPServers[name]); cred != "" {
		if svc.PluginEnablements == nil {
			return nil
		}
		return &pluginUserToolCacheStore{enablements: svc.PluginEnablements, key: key, server: source, credential: cred, userID: userID}
	}
	cat := service.CatalogFor(svc, c.ServerScope[name])
	if cat == nil {
		return nil
	}
	return &pluginToolCacheStore{catalog: cat, key: key, server: source}
}

// pluginServerCredential returns the personal credential a contributed
// server authenticates with ("" when it uses none).
func pluginServerCredential(cfg config.MCPServerConfig) string {
	names := credentials.TokenPlaceholderCredentialNames(cfg.Env)
	if len(names) == 0 {
		return ""
	}
	return names[0]
}

// discoverPluginTools starts async tool discovery for the plugin's MCP servers
// that have no cached tools yet. It is best-effort and never blocks the caller.
func discoverPluginTools(r *http.Request, svc *store.Services, key string) {
	if svc == nil {
		return
	}
	userID := ""
	if u := GetPlatformUser(r); u != nil {
		userID = u.ID
	}
	c, err := service.BuildContributions(r.Context(), svc, service.RuntimeOptions{SandboxEnabled: requestSandboxEnabled(r), UserID: userID, Cache: pluginPackageCache()})
	if err != nil || c == nil {
		return
	}
	runtimeCtx := detachedRuntimeNetworkPolicyContext(r, effectiveAppConfig(r))
	registry := buildPGSessionRegistry(r.Context())
	for name, cfg := range c.MCPServers {
		if c.ServerPlugin[name] != key {
			continue
		}
		if len(c.CachedTools[name]) > 0 {
			continue
		}
		adapter := pluginToolCacheFor(svc, c, name, key, userID)
		if adapter == nil {
			continue
		}
		pluginDiscover(runtimeCtx, adapter, name, cfg, registry)
	}
}
