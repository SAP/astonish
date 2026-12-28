package chatruntime

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/plugins"
	"github.com/SAP/astonish/pkg/plugins/pkgarchive"
	pluginsvc "github.com/SAP/astonish/pkg/plugins/service"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

func pluginFixtureServices(t *testing.T, enabled bool) *store.Services {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	for rel, content := range map[string]string{
		"skills/skill/SKILL.md":     "---\nname: skill\ndescription: Plugin A skill\n---\nBody\n",
		"skills/skill/files/aux.md": "aux",
		"bin/srv":                   "#!/bin/sh\n",
	} {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	data, digest, err := pkgarchive.Pack(dir)
	if err != nil {
		t.Fatal(err)
	}
	cat := pluginsvc.NewMemCatalog()
	_ = cat.SaveMarketplace(ctx, &store.PluginMarketplace{Name: "mkt", Repo: "acme/mkt", Enabled: true})
	_ = cat.PutPackage(ctx, digest, data)
	meta, _ := json.Marshal(pluginsvc.PluginMeta{Plugin: plugins.Plugin{
		Name:       "a",
		Skills:     []plugins.SkillInfo{{Name: "skill", Description: "Plugin A skill", RelDir: "skills/skill"}},
		MCPServers: []plugins.MCPServerSpec{{Name: "server", Transport: plugins.TransportStdio, Command: "./bin/srv"}},
	}})
	_ = cat.SavePlugin(ctx, &store.PluginRecord{Key: "a@mkt", Marketplace: "mkt", Name: "a", Digest: digest, Status: store.PluginStatusOK,
		Availability: store.PluginAvailabilityAvailable, Metadata: meta,
		CachedTools: map[string]json.RawMessage{"server": json.RawMessage(`[{"name":"do_thing","description":"does"}]`)}})
	ens := &pluginsvc.MemEnablements{M: map[string]store.PluginEnablement{}}
	if enabled {
		ens.M["a@mkt"] = store.PluginEnablement{PluginKey: "a@mkt", Scope: store.PluginScopePlatform, Enabled: true}
	}
	return &store.Services{Mode: store.DeploymentMode("local-fixture"), PlatformPlugins: cat, PluginEnablements: ens}
}

func buildPluginInputs(t *testing.T, svc *store.Services) *Inputs {
	t.Helper()
	in, err := Build(context.Background(), BuildOptions{
		Principal: testPrincipal(), Services: svc, ResourceScope: ResourceScopePersonal,
		AppConfig: &config.AppConfig{}, MCPConfig: &config.MCPConfig{MCPServers: map[string]config.MCPServerConfig{}},
		PluginCache: &pluginsvc.PackageCache{Dir: t.TempDir()},
		// Strict runtimes require a pool for stdio servers; it is only used
		// lazily when a tool is called.
		Pool: unusedPool{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func TestInputsIncludePluginSkillsAndMCP(t *testing.T) {
	in := buildPluginInputs(t, pluginFixtureServices(t, true))
	if !strings.Contains(in.skillIndex, "a:skill") {
		t.Fatalf("skill index missing plugin skill:\n%s", in.skillIndex)
	}
	if _, ok := in.options.MCPConfig.MCPServers["plg_a_server"]; !ok {
		t.Fatalf("MCP config = %v", in.options.MCPConfig.MCPServers)
	}
	if in.RequestToolGroups()["mcp:plg_a_server"] == nil {
		t.Fatalf("tool groups = %v", in.RequestToolGroups())
	}
	bound, err := in.Bind(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ss := store.SkillStoresFromContext(bound)
	if ss == nil || ss.Plugin == nil {
		t.Fatal("plugin skill store not bound")
	}
	if sk, _ := ss.Plugin.Get(bound, "a:skill"); sk == nil {
		t.Fatal("plugin skill not served")
	}
	if pluginsvc.ContributionsFromContext(bound) == nil {
		t.Fatal("contributions not bound")
	}
	if got := PluginCachedTools(bound, "plg_a_server"); len(got) != 1 || got[0].Name != "do_thing" {
		t.Fatalf("cached tools = %+v", got)
	}
	if po := agent.PromptOverridesFromContext(bound); po == nil || !strings.Contains(po.SkillIndex, "a:skill") {
		t.Fatal("prompt skill index missing plugin skill")
	}

	// Another user who has not enabled the plugin sees none of it.
	v := buildPluginInputs(t, pluginFixtureServices(t, false))
	if strings.Contains(v.skillIndex, "a:skill") || len(v.options.MCPConfig.MCPServers) != 0 || v.Plugins() != nil {
		t.Fatalf("user V got plugin contributions: %q %v", v.skillIndex, v.options.MCPConfig.MCPServers)
	}
}

type unusedPool struct{ sandbox.ToolNodePool }

func (unusedPool) GetBackend() sandbox.Backend { return nil }

type failingEnablements struct{ store.PluginEnablementStore }

func (failingEnablements) List(context.Context) ([]store.PluginEnablement, error) {
	return nil, errors.New("enablement store down")
}

func TestPluginFailureDoesNotBlockInputs(t *testing.T) {
	svc := pluginFixtureServices(t, true)
	svc.PluginEnablements = failingEnablements{}
	in := buildPluginInputs(t, svc)
	if in.Plugins() != nil || len(in.options.MCPConfig.MCPServers) != 0 {
		t.Fatalf("unexpected contributions: %+v", in.Plugins())
	}
	if _, err := in.Bind(context.Background()); err != nil {
		t.Fatal(err)
	}

	// A package missing from the catalog skips that plugin only.
	svc = pluginFixtureServices(t, true)
	cat := svc.PlatformPlugins.(*pluginsvc.MemCatalog)
	for k := range cat.Packages {
		delete(cat.Packages, k)
	}
	in = buildPluginInputs(t, svc)
	if in.Plugins() != nil {
		t.Fatalf("broken plugin contributed: %+v", in.Plugins())
	}
}
