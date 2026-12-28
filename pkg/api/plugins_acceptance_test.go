package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/toolconfirmation"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/chatruntime"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/plugins/fetch"
	"github.com/SAP/astonish/pkg/plugins/service"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/tools"
)

// acceptanceToolCtx is a minimal tool.Context that forwards context values.
type acceptanceToolCtx struct {
	tool.Context
	base context.Context
}

func (c acceptanceToolCtx) ToolConfirmation() *toolconfirmation.ToolConfirmation { return nil }
func (c acceptanceToolCtx) Value(k any) any                                      { return c.base.Value(k) }
func (c acceptanceToolCtx) Deadline() (time.Time, bool)                          { return c.base.Deadline() }
func (c acceptanceToolCtx) Done() <-chan struct{}                                { return c.base.Done() }
func (c acceptanceToolCtx) Err() error                                           { return c.base.Err() }

type acceptanceUnusedPool struct{ sandbox.ToolNodePool }

func (acceptanceUnusedPool) GetBackend() sandbox.Backend { return nil }

// TestPluginsAcceptanceJourney is the controlled end-to-end Agent Plugins
// journey: superadmin curation of a built-in marketplace, org-scoped
// marketplace curation, per-org visibility, per-user enablement, and the
// resulting chat runtime inputs (skill index, plg_* MCP server, skill_lookup
// auxiliary file), plus removal of the MCP Store API.
//
// Composition: real plugin HTTP handlers (registerPluginRoutes) + the real
// Syncer against a fake GitHub (tarballs over HTTP) + in-memory plugin
// catalog/enablement stores (service.MemCatalog et al. via pluginWorld).
// The in-memory stores implement the same store interfaces as the Ent/SQLite
// implementations, which are covered by pkg/store tests; reusing pluginWorld
// keeps this journey hermetic and fast.
func TestPluginsAcceptanceJourney(t *testing.T) {
	w := newPluginWorld(t)
	ctx := context.Background()

	// Seams: local package cache, no async tool discovery goroutines.
	cache := &service.PackageCache{Dir: t.TempDir()}
	prevCache, prevDiscover := pluginPackageCache, pluginDiscover
	pluginPackageCache = func() *service.PackageCache { return cache }
	pluginDiscover = func(context.Context, store.MCPServerStore, string, config.MCPServerConfig, *sandbox.SessionRegistry) {
	}
	t.Cleanup(func() { pluginPackageCache, pluginDiscover = prevCache, prevDiscover })

	// Fake GitHub serving two repositories behind one origin.
	shaA := "aaaaaaa111111111111111111111111111111111"
	shaB := "bbbbbbb222222222222222222222222222222222"
	openai := fakePluginGitHub(t, "openai/plugins", shaA, map[string]string{
		".agents/plugins/marketplace.json":         `{"name":"openai-curated","plugins":[{"name":"a","source":{"source":"local","path":"./plugins/a"},"category":"Coding"}]}`,
		"plugins/a/.codex-plugin/plugin.json":      `{"name":"a","version":"1.0.0","description":"Plugin A","skills":"./skills/","mcpServers":"./.mcp.json","interface":{"displayName":"Plugin A","category":"Coding"}}`,
		"plugins/a/skills/skill/SKILL.md":          "---\nname: skill\ndescription: Does A things\n---\n# A skill\nUse it.\n",
		"plugins/a/skills/skill/references/api.md": "A API docs",
		"plugins/a/.mcp.json":                      `{"mcpServers":{"server":{"command":"./bin/srv","args":["--stdio"]}}}`,
		"plugins/a/bin/srv":                        "#!/bin/sh\nexit 0\n",
	})
	team := fakePluginGitHub(t, "acme/team-tools", shaB, map[string]string{
		".agents/plugins/marketplace.json":     `{"name":"team-tools","plugins":[{"name":"b","source":{"source":"local","path":"./plugins/b"},"category":"Internal"}]}`,
		"plugins/b/.claude-plugin/plugin.json": `{"name":"b","description":"Plugin B"}`,
		"plugins/b/skills/bskill/SKILL.md":     "---\nname: bskill\ndescription: Does B things\n---\nB body.\n",
	})
	front := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		backend := openai.URL
		if strings.Contains(r.URL.Path, "acme/team-tools") {
			backend = team.URL
		}
		resp, err := http.Get(backend + r.URL.RequestURI())
		if err != nil {
			http.Error(rw, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		rw.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(rw, resp.Body)
	}))
	t.Cleanup(front.Close)
	prevSyncer, prevShared := newPluginSyncer, pluginSyncerShared
	newPluginSyncer = func() *service.Syncer {
		return &service.Syncer{Fetch: &fetch.Client{HTTP: front.Client(), APIBase: front.URL, CodeloadBase: front.URL}}
	}
	pluginSyncerShared = nil
	done := make(chan struct{}, 4)
	pluginBackgroundSyncHook = func() { done <- struct{}{} }
	t.Cleanup(func() {
		newPluginSyncer, pluginSyncerShared = prevSyncer, prevShared
		pluginBackgroundSyncHook = nil
	})
	waitSync := func(what string) {
		t.Helper()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Fatalf("%s: background sync did not finish", what)
		}
	}

	// 1. Built-ins seeded and disabled.
	rec := w.do(t, superadmin, "GET", "/api/plugins/admin/marketplaces?scope=platform", nil)
	expectStatus(t, rec, http.StatusOK, "list platform marketplaces")
	var mps struct {
		Marketplaces []store.PluginMarketplace `json:"marketplaces"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &mps); err != nil {
		t.Fatal(err)
	}
	if len(mps.Marketplaces) != 3 {
		t.Fatalf("built-in marketplaces = %d, want 3", len(mps.Marketplaces))
	}
	for _, m := range mps.Marketplaces {
		if !m.Builtin || m.Enabled {
			t.Fatalf("%s: builtin=%v enabled=%v, want builtin+disabled", m.Name, m.Builtin, m.Enabled)
		}
	}

	// 2. Superadmin enables, syncs and offers a@openai-curated.
	enable := true
	rec = w.do(t, superadmin, "PATCH", "/api/plugins/admin/marketplaces/openai-curated?scope=platform", UpdateMarketplaceRequest{Enabled: &enable})
	expectStatus(t, rec, http.StatusOK, "enable openai-curated")
	waitSync("openai-curated enable")
	rec = w.do(t, superadmin, "POST", "/api/plugins/admin/marketplaces/openai-curated/sync?scope=platform", nil)
	expectStatus(t, rec, http.StatusOK, "sync openai-curated")
	mp, _ := w.platform.GetMarketplace(ctx, "openai-curated")
	if mp == nil || mp.ResolvedSHA != shaA || mp.PluginCount != 1 || mp.LastError != "" {
		t.Fatalf("openai-curated after sync = %+v", mp)
	}
	keyA := "a@openai-curated"
	if r, _ := w.platform.GetPlugin(ctx, keyA); r == nil || r.Status != store.PluginStatusOK {
		t.Fatalf("plugin a record = %+v", r)
	}
	rec = w.do(t, superadmin, "PUT", "/api/plugins/admin/catalog/"+keyPath(keyA)+"/availability?scope=platform", map[string]string{"availability": "available"})
	expectStatus(t, rec, http.StatusOK, "a available")

	// 3. Org-1 admin creates, enables, syncs and offers b@team-tools.
	rec = w.do(t, org1Admin, "POST", "/api/plugins/admin/marketplaces?scope=org", CreateMarketplaceRequest{Name: "team-tools", Repo: "acme/team-tools"})
	expectStatus(t, rec, http.StatusCreated, "create team-tools")
	rec = w.do(t, org1Admin, "PATCH", "/api/plugins/admin/marketplaces/team-tools?scope=org", UpdateMarketplaceRequest{Enabled: &enable})
	expectStatus(t, rec, http.StatusOK, "enable team-tools")
	waitSync("team-tools enable")
	rec = w.do(t, org1Admin, "POST", "/api/plugins/admin/marketplaces/team-tools/sync?scope=org", nil)
	expectStatus(t, rec, http.StatusOK, "sync team-tools")
	if tm, _ := w.org("org1").GetMarketplace(ctx, "team-tools"); tm == nil || tm.ResolvedSHA != shaB || tm.PluginCount != 1 || tm.LastError != "" {
		t.Fatalf("team-tools after sync = %+v", tm)
	}
	keyB := "b@team-tools"
	rec = w.do(t, org1Admin, "PUT", "/api/plugins/admin/catalog/"+keyPath(keyB)+"/availability?scope=org", map[string]string{"availability": "available"})
	expectStatus(t, rec, http.StatusOK, "b available")

	// 4. Visibility: org-2 user does not see B; org-1 user sees A and B.
	if l := listPlugins(t, w, org2User); hasCard(l, keyB) != nil || hasCard(l, keyA) == nil {
		t.Fatalf("org2 user plugins = %+v", l.Plugins)
	}
	l := listPlugins(t, w, org1User)
	if hasCard(l, keyA) == nil || hasCard(l, keyB) == nil {
		t.Fatalf("org1 user plugins = %+v", l.Plugins)
	}

	// 5. U enables A.
	rec = w.do(t, org1User, "POST", "/api/plugins/"+keyPath(keyA)+"/enable", nil)
	expectStatus(t, rec, http.StatusOK, "enable a")
	if c := hasCard(listPlugins(t, w, org1User), keyA); c == nil || c.State != service.StateEnabled {
		t.Fatalf("a state for U = %+v", c)
	}

	// 6/7. Chat runtime inputs for U contain A; V's contain none of it.
	// The in-memory world has no platform directory, so the runtime is
	// composed with a non-platform mode and a local principal whose subject
	// is the user (plugins are resolved from the user's Services).
	buildInputs := func(u *PlatformUser) (*chatruntime.Inputs, context.Context) {
		t.Helper()
		svc := *w.services(u)
		svc.Mode = store.DeploymentMode("local-fixture")
		p := execution.Principal{Kind: execution.PrincipalKindLocal, Authentication: execution.AuthMethodLocalOS, Surface: execution.SurfaceCode, Subject: u.ID, Authenticated: true}
		in, err := chatruntime.BuildScopedChatRuntimeInputs(ctx, chatruntime.BuildOptions{
			Principal: p, Services: &svc, ResourceScope: chatruntime.ResourceScopePersonal,
			AppConfig: &config.AppConfig{}, MCPConfig: &config.MCPConfig{MCPServers: map[string]config.MCPServerConfig{}},
			PluginCache: cache, Pool: acceptanceUnusedPool{},
		})
		if err != nil {
			t.Fatalf("build inputs for %s: %v", u.ID, err)
		}
		bound, err := in.Bind(ctx)
		if err != nil {
			t.Fatalf("bind inputs for %s: %v", u.ID, err)
		}
		return in, bound
	}

	in, bound := buildInputs(org1User)
	c := in.Plugins()
	if c == nil {
		t.Fatal("U has no plugin contributions")
	}
	srvA, ok := c.MCPServers["plg_a_server"]
	if !ok {
		t.Fatalf("U MCP servers = %v, want plg_a_server", c.MCPServers)
	}
	// Stdio server is sandbox-only: it carries the package bundle (unpacked
	// to Bundle.Root where PLUGIN_ROOT is set at sandbox connect). Tool
	// groups appear once tool discovery has cached schemas; discovery is
	// stubbed here.
	if srvA.Transport != "stdio" || srvA.Bundle == nil || srvA.Bundle.Root == "" || !strings.HasPrefix(srvA.Command, srvA.Bundle.Root+"/") {
		t.Fatalf("plg_a_server config = %+v", srvA)
	}
	foundSkill := false
	for _, s := range c.Skills {
		if s.Name == "a:skill" {
			foundSkill = true
		}
		if strings.HasPrefix(s.Name, "b:") {
			t.Fatalf("B skill contributed without enablement: %s", s.Name)
		}
	}
	if !foundSkill {
		t.Fatalf("U skills = %+v, want a:skill", c.Skills)
	}
	if po := agent.PromptOverridesFromContext(bound); po == nil || !strings.Contains(po.SkillIndex, "a:skill") {
		t.Fatal("U prompt skill index missing a:skill")
	}
	ss := store.SkillStoresFromContext(bound)
	if ss == nil || ss.Plugin == nil {
		t.Fatal("plugin skill store not bound for U")
	}
	files, err := ss.Plugin.ListFiles(bound, "a:skill")
	if err != nil {
		t.Fatal(err)
	}
	hasAPI := false
	for _, f := range files {
		if f.Filename == "api.md" {
			hasAPI = true
		}
	}
	if !hasAPI {
		t.Fatalf("a:skill files = %+v, want api.md", files)
	}
	lookup := tools.SkillLookup(nil, tools.SkillLookupModePlatform)
	tctx := acceptanceToolCtx{base: bound}
	res, err := lookup(tctx, tools.SkillLookupArgs{Name: "a:skill"})
	if err != nil || res.Error != "" || !strings.Contains(res.Content, "Use it.") {
		t.Fatalf("skill_lookup a:skill = %+v, %v", res, err)
	}
	res, err = lookup(tctx, tools.SkillLookupArgs{Name: "a:skill", File: "references/api.md"})
	if err != nil || res.Error != "" || res.Content != "A API docs" {
		t.Fatalf("skill_lookup aux file = %+v, %v", res, err)
	}

	vin, vbound := buildInputs(org1User2)
	if vin.Plugins() != nil {
		t.Fatalf("V got plugin contributions: %+v", vin.Plugins())
	}
	if vin.RequestToolGroups()["mcp:plg_a_server"] != nil {
		t.Fatal("V has plg_a_server tool group")
	}
	if vss := store.SkillStoresFromContext(vbound); vss != nil && vss.Plugin != nil {
		if sk, _ := vss.Plugin.Get(vbound, "a:skill"); sk != nil {
			t.Fatal("V can resolve a:skill")
		}
	}
	if res, _ := lookup(acceptanceToolCtx{base: vbound}, tools.SkillLookupArgs{Name: "a:skill"}); res.Error == "" {
		t.Fatalf("V skill_lookup resolved a:skill: %+v", res)
	}

	// 8. The MCP Store API is gone from the real route table.
	router := mux.NewRouter()
	RegisterRoutes(router, nil, nil, nil)
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/mcp-store", nil))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("GET /api/mcp-store = %d, want 404", rr.Code)
	}
}
