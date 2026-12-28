package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/gorilla/mux"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/plugins"
	"github.com/SAP/astonish/pkg/plugins/pkgarchive"
	"github.com/SAP/astonish/pkg/plugins/service"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

const pluginSkillMD = "---\nname: skill\ndescription: Does A things\n---\n# A skill\nUse it.\n"

// pluginSkillWorld is a platform with one enabled plugin "a" that ships a
// skill with an auxiliary file and a stdio MCP server without cached tools.
type pluginSkillWorld struct {
	cat   *service.MemCatalog
	key   string
	ens   *service.MemEnablements
	empty *service.MemEnablements
	team  *apiSkillStore
}

func newPluginSkillWorld(t *testing.T) *pluginSkillWorld {
	t.Helper()
	prevCache, prevSandbox := pluginPackageCache, pluginSandboxEnabled
	cache := &service.PackageCache{Dir: t.TempDir()}
	pluginPackageCache = func() *service.PackageCache { return cache }
	pluginSandboxEnabled = func() bool { return true }
	t.Cleanup(func() { pluginPackageCache, pluginSandboxEnabled = prevCache, prevSandbox })

	dir := t.TempDir()
	for rel, content := range map[string]string{
		"skills/skill/SKILL.md":          pluginSkillMD,
		"skills/skill/references/api.md": "API docs",
		"bin/srv":                        "#!/bin/sh\n",
	} {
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
	cat := service.NewMemCatalog()
	if err := cat.SaveMarketplace(ctx, &store.PluginMarketplace{Name: "mkt", Repo: "acme/mkt", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := cat.PutPackage(ctx, digest, data); err != nil {
		t.Fatal(err)
	}
	p := plugins.Plugin{
		Name:       "a",
		Format:     plugins.FormatCodex,
		Skills:     []plugins.SkillInfo{{Name: "skill", Description: "Does A things", RelDir: "skills/skill"}},
		MCPServers: []plugins.MCPServerSpec{{Name: "server", Transport: plugins.TransportStdio, Command: "./bin/srv"}},
	}
	meta, _ := json.Marshal(service.PluginMeta{Plugin: p, SourceRepo: "acme/mkt", SourceSHA: "abc"})
	key := plugins.PluginKey("a", "mkt")
	if err := cat.SavePlugin(ctx, &store.PluginRecord{Key: key, Marketplace: "mkt", Name: "a", Digest: digest,
		Status: store.PluginStatusOK, Availability: store.PluginAvailabilityAvailable, Metadata: meta}); err != nil {
		t.Fatal(err)
	}
	ens := &service.MemEnablements{M: map[string]store.PluginEnablement{
		key: {PluginKey: key, Scope: store.PluginScopePlatform, Enabled: true},
	}}
	return &pluginSkillWorld{
		cat: cat, key: key, ens: ens,
		empty: &service.MemEnablements{M: map[string]store.PluginEnablement{}},
		team:  &apiSkillStore{skills: []store.Skill{{Name: "team-skill", Description: "team", Content: "---\nname: team-skill\ndescription: team\n---\nbody"}}},
	}
}

func (w *pluginSkillWorld) do(t *testing.T, enabled bool, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	return w.doBody(t, enabled, method, target, "")
}

func (w *pluginSkillWorld) doBody(t *testing.T, enabled bool, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	ens := w.empty
	if enabled {
		ens = w.ens
	}
	svc := &store.Services{Mode: store.ModePlatform, TeamSkills: w.team, PlatformPlugins: w.cat, PluginEnablements: ens}
	router := mux.NewRouter()
	router.HandleFunc("/api/skills", ListSkillsHandler).Methods("GET")
	router.HandleFunc("/api/skills", CreateSkillHandler).Methods("POST")
	router.HandleFunc("/api/skills/{name}/content", GetSkillContentHandler).Methods("GET")
	router.HandleFunc("/api/skills/{name}/content", UpdateSkillContentHandler).Methods("PUT")
	router.HandleFunc("/api/skills/{name}/file", SaveSkillFileHandler).Methods("PUT")
	router.HandleFunc("/api/skills/{name}/validate", ValidateSkillHandler).Methods("POST")
	router.HandleFunc("/api/skills/{name}/acknowledge", AcknowledgeSkillHandler).Methods("POST")
	router.HandleFunc("/api/skills/{name}", DeleteSkillHandler).Methods("DELETE")
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	ctx := store.WithServices(r.Context(), svc)
	ctx = WithPlatformUser(ctx, &PlatformUser{ID: "ursula", OrgSlug: "org1", Role: "admin", PlatformRole: "superadmin"})
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, r.WithContext(ctx))
	return rec
}

func TestListSkillsExcludesPluginSkillsFromMergedView(t *testing.T) {
	w := newPluginSkillWorld(t)

	rec := w.do(t, true, "GET", "/api/skills")
	if rec.Code != http.StatusOK {
		t.Fatalf("list: %d %s", rec.Code, rec.Body.String())
	}
	var resp SkillsListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	// The merged Skills view excludes plugin skills (they are shown in the
	// plugin detail instead).
	for _, s := range resp.Skills {
		if s.Scope == "plugin" || s.Name == "a:skill" {
			t.Fatalf("plugin skill in merged view: %+v", s)
		}
	}

	// scope=plugin lists only plugin skills, read-only.
	rec = w.do(t, true, "GET", "/api/skills?scope=plugin")
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if len(resp.Skills) != 1 || resp.Skills[0].Name != "a:skill" {
		t.Fatalf("scope=plugin = %+v", resp.Skills)
	}
	if found := resp.Skills[0]; found.Scope != "plugin" || found.Source != "plugin" || found.Editable || !found.HasDirectory {
		t.Errorf("plugin skill item = %+v", found)
	}

	// Content read includes the auxiliary file.
	rec = w.do(t, true, "GET", "/api/skills/a:skill/content?scope=plugin")
	if rec.Code != http.StatusOK {
		t.Fatalf("content: %d %s", rec.Code, rec.Body.String())
	}
	var content SkillContentResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &content)
	if content.Editable || content.Scope != "plugin" || len(content.Files) != 1 || content.Files[0].Filename != "api.md" {
		t.Errorf("content = %+v", content)
	}

	// A user who has not enabled the plugin sees none of it.
	rec = w.do(t, false, "GET", "/api/skills")
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	for _, s := range resp.Skills {
		if s.Scope == "plugin" {
			t.Errorf("user without enablement sees %q", s.Name)
		}
	}
	rec = w.do(t, false, "GET", "/api/skills/a:skill/content?scope=plugin")
	if rec.Code != http.StatusNotFound {
		t.Errorf("content without enablement = %d", rec.Code)
	}
}

func TestPluginSkillWritesForbidden(t *testing.T) {
	w := newPluginSkillWorld(t)
	for _, tc := range []struct{ method, target, body string }{
		{"PUT", "/api/skills/a:skill/content?scope=plugin", `{"raw_file":"x"}`},
		{"PUT", "/api/skills/a:skill/file?scope=plugin&path=references&filename=x.md", `{"content":"x"}`},
		{"POST", "/api/skills/a:skill/validate?scope=plugin", ""},
		{"POST", "/api/skills/a:skill/acknowledge?scope=plugin", ""},
		{"DELETE", "/api/skills/a:skill?scope=plugin", ""},
		{"POST", "/api/skills", `{"name":"newskill","scope":"plugin"}`},
	} {
		rec := w.doBody(t, true, tc.method, tc.target, tc.body)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s %s = %d (%s), want 403", tc.method, tc.target, rec.Code, rec.Body.String())
		}
	}
}

func TestPluginSkillDiscoveryUsesCatalogCache(t *testing.T) {
	w := newPluginSkillWorld(t)
	var mu sync.Mutex
	var got []string
	prev := pluginDiscover
	pluginDiscover = func(ctx context.Context, s store.MCPServerStore, name string, cfg config.MCPServerConfig, _ *sandbox.SessionRegistry) {
		mu.Lock()
		got = append(got, name)
		mu.Unlock()
		if cfg.Bundle == nil {
			t.Errorf("stdio plugin server %s has no bundle", name)
		}
		if err := s.UpdateCachedTools(ctx, name, json.RawMessage(`[{"name":"t1"}]`)); err != nil {
			t.Errorf("update cached tools: %v", err)
		}
	}
	t.Cleanup(func() { pluginDiscover = prev })

	r := httptest.NewRequest("POST", "/api/plugins/x/enable", nil)
	svc := &store.Services{Mode: store.ModePlatform, PlatformPlugins: w.cat, PluginEnablements: w.ens}
	r = r.WithContext(WithPlatformUser(store.WithServices(r.Context(), svc), &PlatformUser{ID: "ursula", OrgSlug: "org1"}))
	discoverPluginTools(r, svc, w.key)

	if len(got) != 1 || got[0] != "plg_a_server" {
		t.Fatalf("discovered servers = %v", got)
	}
	rec, err := w.cat.GetPlugin(context.Background(), w.key)
	if err != nil || rec == nil {
		t.Fatal(err)
	}
	if string(rec.CachedTools["server"]) != `[{"name":"t1"}]` {
		t.Errorf("cached tools = %v", rec.CachedTools)
	}

	// With tools cached, discovery is not started again.
	got = nil
	discoverPluginTools(r, svc, w.key)
	if len(got) != 0 {
		t.Errorf("rediscovered with cached tools: %v", got)
	}
}
