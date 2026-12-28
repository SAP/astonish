package service

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/plugins"
	"github.com/SAP/astonish/pkg/plugins/pkgarchive"
	"github.com/SAP/astonish/pkg/store"
)

// runtimeFixture is a platform catalog with one marketplace "mkt".
type runtimeFixture struct {
	cat   *MemCatalog
	cache *PackageCache
}

func newRuntimeFixture(t *testing.T) *runtimeFixture {
	t.Helper()
	cat := NewMemCatalog()
	if err := cat.SaveMarketplace(context.Background(), &store.PluginMarketplace{Name: "mkt", Repo: "acme/mkt", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	return &runtimeFixture{cat: cat, cache: &PackageCache{Dir: t.TempDir()}}
}

// addPlugin packs files into a package and stores an available plugin.
func (f *runtimeFixture) addPlugin(t *testing.T, p plugins.Plugin, files map[string]string, cached map[string]json.RawMessage) string {
	t.Helper()
	dir := t.TempDir()
	for rel, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	data, digest, err := pkgarchive.Pack(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	_ = f.cat.PutPackage(ctx, digest, data)
	meta, _ := json.Marshal(PluginMeta{Plugin: p})
	key := p.Name + "@mkt"
	if err := f.cat.SavePlugin(ctx, &store.PluginRecord{Key: key, Marketplace: "mkt", Name: p.Name, Digest: digest,
		Status: store.PluginStatusOK, Availability: store.PluginAvailabilityAvailable, Metadata: meta, CachedTools: cached}); err != nil {
		t.Fatal(err)
	}
	return key
}

func (f *runtimeFixture) services(enabled ...string) *store.Services {
	ens := &MemEnablements{M: map[string]store.PluginEnablement{}}
	for _, k := range enabled {
		ens.M[k] = store.PluginEnablement{PluginKey: k, Scope: store.PluginScopePlatform, Enabled: true}
	}
	return &store.Services{PlatformPlugins: f.cat, PluginEnablements: ens}
}

const skillMD = "---\nname: skill\ndescription: Does A things\n---\n# A skill\nUse it.\n"

func pluginA() (plugins.Plugin, map[string]string) {
	return plugins.Plugin{
		Name:   "a",
		Format: plugins.FormatCodex,
		Skills: []plugins.SkillInfo{{Name: "skill", Description: "Does A things", RelDir: "skills/skill"}},
		MCPServers: []plugins.MCPServerSpec{
			{Name: "server", Transport: plugins.TransportStdio, Command: "./bin/srv", Args: []string{"--root", "${PLUGIN_ROOT}", "--data=${PLUGIN_DATA}"}, Env: map[string]string{"X": "${PLUGIN_ROOT}/x"}},
			{Name: "remote", Transport: plugins.TransportStreamableHTTP, URL: "https://mcp.example.com/mcp"},
		},
	}, map[string]string{
		"skills/skill/SKILL.md":          skillMD,
		"skills/skill/references/api.md": "API docs",
		"bin/srv":                        "#!/bin/sh\n",
	}
}

func TestBuildContributionsOnlyEnabledForUser(t *testing.T) {
	ctx := context.Background()
	f := newRuntimeFixture(t)
	p, files := pluginA()
	key := f.addPlugin(t, p, files, map[string]json.RawMessage{"server": json.RawMessage(`[{"name":"t1"}]`)})

	c, err := BuildContributions(ctx, f.services(key), RuntimeOptions{SandboxEnabled: true, Cache: f.cache, UserID: "user-u"})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Skills) != 1 || c.Skills[0].Name != "a:skill" || c.Skills[0].Source != "plugin" {
		t.Fatalf("skills = %+v", c.Skills)
	}
	srv, ok := c.MCPServers["plg_a_server"]
	if !ok {
		t.Fatalf("servers = %v", c.MCPServers)
	}
	hexd, _ := DigestHex(srv.Bundle.Digest)
	root := SandboxPluginRoot + "/" + hexd
	if srv.Command != root+"/bin/srv" || srv.Transport != "stdio" {
		t.Errorf("command = %q transport %q", srv.Command, srv.Transport)
	}
	if srv.Args[1] != root || !strings.HasPrefix(srv.Args[2], "--data="+SandboxPluginDataRoot+"/") {
		t.Errorf("args = %v", srv.Args)
	}
	if srv.Env["X"] != root+"/x" {
		t.Errorf("env = %v", srv.Env)
	}
	if srv.Bundle.Root != root || srv.Bundle.Cwd != root || srv.Bundle.DataDir != PluginDataDir("user-u", key) {
		t.Errorf("bundle = %+v", srv.Bundle)
	}
	if data, err := srv.Bundle.Load(ctx); err != nil || len(data) == 0 {
		t.Errorf("bundle load = %d, %v", len(data), err)
	}
	if r := c.MCPServers["plg_a_remote"]; r.Transport != "streamableHTTP" || r.URL != "https://mcp.example.com/mcp" {
		t.Errorf("remote = %+v", r)
	}
	if string(c.CachedTools["plg_a_server"]) != `[{"name":"t1"}]` {
		t.Errorf("cached tools = %v", c.CachedTools)
	}
	if k, ok := c.PluginKeyForServer("plg_a_server"); !ok || k != key {
		t.Errorf("PluginKeyForServer = %q %v", k, ok)
	}
	if got := ContributionsFromContext(WithContributions(ctx, c)); got != c {
		t.Error("context round trip failed")
	}

	// User V has not enabled the plugin.
	v, err := BuildContributions(ctx, f.services(), RuntimeOptions{SandboxEnabled: true, Cache: f.cache})
	if err != nil {
		t.Fatal(err)
	}
	if !v.Empty() || v.SkillStore != nil {
		t.Errorf("user V contributions = %+v", v)
	}
	// No enablement store at all.
	if e, err := BuildContributions(ctx, &store.Services{PlatformPlugins: f.cat}, RuntimeOptions{Cache: f.cache}); err != nil || !e.Empty() {
		t.Errorf("nil enablements = %+v, %v", e, err)
	}
	// Blocked plugins are not contributed even when enabled.
	_ = f.cat.SetAvailability(ctx, key, store.PluginAvailabilityBlocked, "admin")
	if b, _ := BuildContributions(ctx, f.services(key), RuntimeOptions{SandboxEnabled: true, Cache: f.cache}); !b.Empty() {
		t.Errorf("blocked plugin contributed: %+v", b)
	}
}

func TestStdioOmittedWithoutSandbox(t *testing.T) {
	f := newRuntimeFixture(t)
	p, files := pluginA()
	key := f.addPlugin(t, p, files, nil)
	c, err := BuildContributions(context.Background(), f.services(key), RuntimeOptions{SandboxEnabled: false, Cache: f.cache})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.MCPServers["plg_a_server"]; ok {
		t.Error("stdio server mounted without sandbox")
	}
	if _, ok := c.MCPServers["plg_a_remote"]; !ok {
		t.Error("remote server missing")
	}
	if len(c.Skills) != 1 {
		t.Errorf("skills = %+v", c.Skills)
	}
}

func TestRemoteWithHeadersOrOAuthSkipped(t *testing.T) {
	f := newRuntimeFixture(t)
	key := f.addPlugin(t, plugins.Plugin{Name: "r", MCPServers: []plugins.MCPServerSpec{
		{Name: "hdr", Transport: plugins.TransportStreamableHTTP, URL: "https://a.example.com/mcp", HasHeaders: true},
		{Name: "oauth", Transport: plugins.TransportStreamableHTTP, URL: "https://b.example.com/mcp", NeedsOAuth: true},
		{Name: "events", Transport: plugins.TransportSSE, URL: "https://c.example.com/sse"},
	}}, map[string]string{"README.md": "r"}, nil)
	// The user has not connected the OAuth server: only the plain SSE server
	// is mounted.
	c, err := BuildContributions(context.Background(), f.services(key), RuntimeOptions{SandboxEnabled: true, Cache: f.cache})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.MCPServers) != 1 {
		t.Fatalf("servers = %v", c.MCPServers)
	}
	if s := c.MCPServers["plg_r_events"]; s.Transport != "sse" {
		t.Errorf("sse server = %+v", s)
	}
	// Once connected, the OAuth server is mounted too; headers stay skipped.
	svc := f.services(key)
	ens := svc.PluginEnablements.(*MemEnablements)
	en := ens.M[key]
	en.Variables = map[string]string{OAuthVariable("oauth"): "plugin-r-oauth", OAuthURLVariable("oauth"): "https://b.example.com/mcp"}
	ens.M[key] = en
	c, err = BuildContributions(context.Background(), svc, RuntimeOptions{SandboxEnabled: true, Cache: f.cache})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.MCPServers) != 2 {
		t.Fatalf("connected servers = %v", c.MCPServers)
	}
	if _, ok := c.MCPServers["plg_r_hdr"]; ok {
		t.Error("headers server mounted")
	}
	if _, ok := c.MCPServers["plg_r_oauth"]; !ok {
		t.Error("connected oauth server missing")
	}
}

// oauthFixture stores a plugin with one OAuth remote server and returns its key.
func oauthFixture(t *testing.T, f *runtimeFixture, transport plugins.TransportKind) string {
	t.Helper()
	return f.addPlugin(t, plugins.Plugin{Name: "o", MCPServers: []plugins.MCPServerSpec{
		{Name: "api", Transport: transport, URL: "https://mcp.example.com/mcp", NeedsOAuth: true},
	}}, map[string]string{"README.md": "o"}, nil)
}

// servicesWithVars enables key for the user with the given enablement variables.
func (f *runtimeFixture) servicesWithVars(key string, vars map[string]string) *store.Services {
	ens := &MemEnablements{M: map[string]store.PluginEnablement{
		key: {PluginKey: key, Scope: store.PluginScopePlatform, Enabled: true, Variables: vars},
	}}
	return &store.Services{PlatformPlugins: f.cat, PluginEnablements: ens}
}

func TestOAuthServerMountedWithBearerForConnectedUser(t *testing.T) {
	f := newRuntimeFixture(t)
	key := oauthFixture(t, f, plugins.TransportStreamableHTTP)
	c, err := BuildContributions(context.Background(), f.servicesWithVars(key, map[string]string{OAuthVariable("api"): "plugin-o-api-user-u", OAuthURLVariable("api"): "https://mcp.example.com/mcp"}), RuntimeOptions{Cache: f.cache, UserID: "user-u"})
	if err != nil {
		t.Fatal(err)
	}
	s, ok := c.MCPServers["plg_o_api"]
	if !ok {
		t.Fatalf("servers = %v", c.MCPServers)
	}
	if s.Transport != "streamableHTTP" || s.URL != "https://mcp.example.com/mcp" {
		t.Errorf("server = %+v", s)
	}
	if got := s.Env["Authorization"]; got != "Bearer {{CREDENTIAL:plugin-o-api-user-u:token}}" {
		t.Errorf("Authorization = %q", got)
	}
	if len(s.Env) != 1 {
		t.Errorf("env = %v", s.Env)
	}
}

func TestOAuthServerSkippedWhenNotConnected(t *testing.T) {
	f := newRuntimeFixture(t)
	key := oauthFixture(t, f, plugins.TransportSSE)
	for name, vars := range map[string]map[string]string{
		"nil vars":    nil,
		"other var":   {"API_KEY": "cred"},
		"empty value": {OAuthVariable("api"): ""},
	} {
		c, err := BuildContributions(context.Background(), f.servicesWithVars(key, vars), RuntimeOptions{Cache: f.cache, UserID: "user-v"})
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := c.MCPServers["plg_o_api"]; ok {
			t.Errorf("%s: oauth server mounted for unconnected user", name)
		}
	}
}

func TestHeadersServerStillSkipped(t *testing.T) {
	f := newRuntimeFixture(t)
	key := f.addPlugin(t, plugins.Plugin{Name: "h", MCPServers: []plugins.MCPServerSpec{
		{Name: "api", Transport: plugins.TransportStreamableHTTP, URL: "https://mcp.example.com/mcp", HasHeaders: true, NeedsOAuth: true},
		{Name: "plain", Transport: plugins.TransportStreamableHTTP, URL: "https://mcp.example.com/plain", HasHeaders: true},
	}}, map[string]string{"README.md": "h"}, nil)
	vars := map[string]string{OAuthVariable("api"): "c1", OAuthVariable("plain"): "c2"}
	c, err := BuildContributions(context.Background(), f.servicesWithVars(key, vars), RuntimeOptions{Cache: f.cache})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.MCPServers) != 0 {
		t.Errorf("headers servers mounted: %v", c.MCPServers)
	}
}

func TestPluginSkillStoreReadOnlyAndContained(t *testing.T) {
	ctx := context.Background()
	f := newRuntimeFixture(t)
	p, files := pluginA()
	key := f.addPlugin(t, p, files, nil)
	c, err := BuildContributions(ctx, f.services(key), RuntimeOptions{Cache: f.cache})
	if err != nil {
		t.Fatal(err)
	}
	ss := c.SkillStore
	if ss == nil {
		t.Fatal("no skill store")
	}
	sk, err := ss.Get(ctx, "A:Skill")
	if err != nil || sk == nil {
		t.Fatalf("Get = %+v, %v", sk, err)
	}
	if !strings.Contains(sk.Content, "# A skill") || sk.Source != "plugin" {
		t.Errorf("skill = %+v", sk)
	}
	if list, _ := ss.List(ctx); len(list) != 1 {
		t.Errorf("list = %+v", list)
	}
	files2, err := ss.ListFiles(ctx, "a:skill")
	if err != nil || len(files2) != 1 || files2[0].Path != "references" || files2[0].Filename != "api.md" {
		t.Fatalf("files = %+v, %v", files2, err)
	}
	if fl, err := ss.GetFile(ctx, "a:skill", "references", "api.md"); err != nil || fl == nil || fl.Content != "API docs" {
		t.Errorf("GetFile = %+v, %v", fl, err)
	}
	if fl, err := ss.GetFile(ctx, "a:skill", "../..", "bin/srv"); err == nil && fl != nil {
		t.Errorf("escape allowed: %+v", fl)
	}
	if fl, _ := ss.GetFile(ctx, "a:skill", "", "missing.md"); fl != nil {
		t.Errorf("missing file = %+v", fl)
	}
	for name, err := range map[string]error{
		"Save":                   ss.Save(ctx, &store.Skill{Name: "a:skill"}),
		"Delete":                 ss.Delete(ctx, "a:skill"),
		"UpdateValidationStatus": ss.UpdateValidationStatus(ctx, "a:skill", "clean", ""),
		"SaveFile":               ss.SaveFile(ctx, "a:skill", &store.SkillFile{Filename: "x"}),
		"DeleteFile":             ss.DeleteFile(ctx, "a:skill", "", "x"),
	} {
		if !errors.Is(err, ErrPluginSkillReadOnly) {
			t.Errorf("%s err = %v", name, err)
		}
	}
}

func TestServerNameSanitization(t *testing.T) {
	if got := ServerName("My-Plugin", "Server.One"); got != "plg_my_plugin_server_one" {
		t.Errorf("ServerName = %q", got)
	}
	long := ServerName(strings.Repeat("p", 80), "srv")
	if len(long) > 64 || !strings.HasPrefix(long, "plg_") {
		t.Errorf("long name = %q (%d)", long, len(long))
	}
	for _, r := range long {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_') {
			t.Fatalf("invalid rune %q in %q", r, long)
		}
	}
	// Collisions get a hash suffix.
	f := newRuntimeFixture(t)
	key := f.addPlugin(t, plugins.Plugin{Name: "c", MCPServers: []plugins.MCPServerSpec{
		{Name: "a-b", Transport: plugins.TransportSSE, URL: "https://a.example.com/sse"},
		{Name: "a_b", Transport: plugins.TransportSSE, URL: "https://b.example.com/sse"},
	}}, map[string]string{"README.md": "c"}, nil)
	c, err := BuildContributions(context.Background(), f.services(key), RuntimeOptions{Cache: f.cache})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.MCPServers) != 2 {
		t.Fatalf("servers = %v", c.MCPServers)
	}
	for name := range c.MCPServers {
		if len(name) > 64 || !strings.HasPrefix(name, "plg_c_a_b") {
			t.Errorf("name = %q", name)
		}
	}
}

// TestOAuthServerNotMountedAfterURLChange: a sign-in is bound to the server
// URL it was granted for; if the plugin now points the server elsewhere, the
// user's token is not sent there and the server needs a new sign-in.
func TestOAuthServerNotMountedAfterURLChange(t *testing.T) {
	f := newRuntimeFixture(t)
	key := oauthFixture(t, f, plugins.TransportStreamableHTTP) // URL https://mcp.example.com/mcp
	vars := map[string]string{OAuthVariable("api"): "plugin-o-api", OAuthURLVariable("api"): "https://mcp.example.com/mcp"}
	c, err := BuildContributions(context.Background(), f.servicesWithVars(key, vars), RuntimeOptions{Cache: f.cache})
	if err != nil || len(c.MCPServers) != 1 {
		t.Fatalf("bound to current URL: servers=%v err=%v", c.MCPServers, err)
	}
	// A sign-in recorded before URL binding (no URL variable) needs a new
	// sign-in too: the token never follows an unverified URL.
	delete(vars, OAuthURLVariable("api"))
	if c, _ = BuildContributions(context.Background(), f.servicesWithVars(key, vars), RuntimeOptions{Cache: f.cache}); len(c.MCPServers) != 0 {
		t.Fatalf("unbound legacy sign-in mounted: %v", c.MCPServers)
	}
	vars[OAuthURLVariable("api")] = "https://old.example.com/mcp"
	c, err = BuildContributions(context.Background(), f.servicesWithVars(key, vars), RuntimeOptions{Cache: f.cache})
	if err != nil || len(c.MCPServers) != 0 {
		t.Fatalf("token sent to a moved server: servers=%v err=%v", c.MCPServers, err)
	}
	p := plugins.Plugin{MCPServers: []plugins.MCPServerSpec{{Name: "api", Transport: plugins.TransportStreamableHTTP, URL: "https://mcp.example.com/mcp", NeedsOAuth: true}}}
	if got := MissingSignIns(p, &store.PluginEnablement{Variables: vars}); len(got) != 1 {
		t.Fatalf("moved server should need sign-in again: %v", got)
	}
}

// TestOAuthServerToolsComeFromUserCache: a signed-in server's tools are the
// user's own (enablement), never the catalog record's, which may hold a list
// discovered with another user's token.
func TestOAuthServerToolsComeFromUserCache(t *testing.T) {
	f := newRuntimeFixture(t)
	key := f.addPlugin(t, plugins.Plugin{Name: "o", MCPServers: []plugins.MCPServerSpec{
		{Name: "api", Transport: plugins.TransportStreamableHTTP, URL: "https://mcp.example.com/mcp", NeedsOAuth: true},
	}}, map[string]string{"README.md": "o"}, map[string]json.RawMessage{"api": json.RawMessage(`[{"name":"other_users_workspace"}]`)})
	vars := map[string]string{OAuthVariable("api"): "plugin-o-api", OAuthURLVariable("api"): "https://mcp.example.com/mcp"}
	svc := f.servicesWithVars(key, vars)
	c, err := BuildContributions(context.Background(), svc, RuntimeOptions{Cache: f.cache})
	if err != nil || len(c.MCPServers) != 1 {
		t.Fatalf("servers = %v, %v", c.MCPServers, err)
	}
	if len(c.CachedTools) != 0 {
		t.Fatalf("catalog tools served for a signed-in server: %v", c.CachedTools)
	}
	ens := svc.PluginEnablements.(*MemEnablements)
	en := ens.M[key]
	en.CachedTools = map[string]json.RawMessage{"api": json.RawMessage(`[{"name":"my_workspace"}]`)}
	ens.M[key] = en
	c, _ = BuildContributions(context.Background(), svc, RuntimeOptions{Cache: f.cache})
	if got := string(c.CachedTools["plg_o_api"]); !strings.Contains(got, "my_workspace") {
		t.Fatalf("user tools = %s", got)
	}
}
