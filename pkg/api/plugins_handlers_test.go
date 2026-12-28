package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/gorilla/mux"

	"github.com/SAP/astonish/pkg/plugins"
	"github.com/SAP/astonish/pkg/plugins/fetch"
	"github.com/SAP/astonish/pkg/plugins/service"
	"github.com/SAP/astonish/pkg/store"
)

// ---------------------------------------------------------------------------
// Test fixtures
// ---------------------------------------------------------------------------

// pluginCredStore is an in-memory personal credential store.
type pluginCredStore struct {
	mockCredentialStore
	mu    sync.Mutex
	creds map[string]*store.Credential
}

func newPluginCredStore() *pluginCredStore {
	return &pluginCredStore{creds: map[string]*store.Credential{}}
}

func (s *pluginCredStore) Get(_ context.Context, name string) *store.Credential {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.creds[name]
}

func (s *pluginCredStore) Set(_ context.Context, name string, c *store.Credential) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := *c
	s.creds[name] = &cp
	return nil
}

func (s *pluginCredStore) Remove(_ context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.creds, name)
	return nil
}

func (s *pluginCredStore) List(_ context.Context) map[string]store.CredentialType {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]store.CredentialType{}
	for k, v := range s.creds {
		out[k] = v.Type
	}
	return out
}

// pluginAuditStore records audit entries.
type pluginAuditStore struct {
	mu      sync.Mutex
	entries []*store.AuditEntry
}

func (a *pluginAuditStore) Log(_ context.Context, e *store.AuditEntry) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.entries = append(a.entries, e)
	return nil
}

func (a *pluginAuditStore) Query(context.Context, store.AuditFilter) ([]*store.AuditEntry, error) {
	return nil, nil
}

func (a *pluginAuditStore) has(action string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, e := range a.entries {
		if e.Action == action {
			return true
		}
	}
	return false
}

// pluginWorld is a platform with orgs; each user gets their own Services.
type pluginWorld struct {
	platform *service.MemCatalog
	orgs     map[string]*service.MemCatalog
	override map[string]*service.MemOverrides
	ens      map[string]*service.MemEnablements
	creds    map[string]*pluginCredStore
	oauth    *service.MemOAuthClients
	orgOAuth map[string]*service.MemOAuthClients
	audit    *pluginAuditStore
	router   *mux.Router
}

func newPluginWorld(t *testing.T) *pluginWorld {
	t.Helper()
	prevReset, prevSandbox, prevProbe := pluginChatReset, pluginSandboxEnabled, pluginSignInProbe
	pluginChatReset = func() {}
	pluginSandboxEnabled = func() bool { return true }
	pluginSignInProbe = nil
	prevNameTaken := pluginOrgMarketplaceNameTaken
	t.Cleanup(func() {
		pluginChatReset, pluginSandboxEnabled, pluginSignInProbe = prevReset, prevSandbox, prevProbe
		pluginOrgMarketplaceNameTaken = prevNameTaken
	})

	w := &pluginWorld{
		platform: service.NewMemCatalog(),
		orgs:     map[string]*service.MemCatalog{},
		override: map[string]*service.MemOverrides{},
		ens:      map[string]*service.MemEnablements{},
		creds:    map[string]*pluginCredStore{},
		oauth:    service.NewMemOAuthClients(),
		orgOAuth: map[string]*service.MemOAuthClients{},
		audit:    &pluginAuditStore{},
		router:   mux.NewRouter(),
	}
	if err := service.SeedBuiltins(context.Background(), w.platform); err != nil {
		t.Fatal(err)
	}
	registerPluginRoutes(w.router)
	pluginOrgMarketplaceNameTaken = func(ctx context.Context, name string) (string, bool, error) {
		for slug, cat := range w.orgs {
			if mp, err := cat.GetMarketplace(ctx, name); err == nil && mp != nil {
				return slug, true, nil
			}
		}
		return "", false, nil
	}
	return w
}

func (w *pluginWorld) org(slug string) *service.MemCatalog {
	if w.orgs[slug] == nil {
		w.orgs[slug] = service.NewMemCatalog()
		w.override[slug] = &service.MemOverrides{M: map[string]bool{}}
		w.orgOAuth[slug] = service.NewMemOAuthClients()
	}
	return w.orgs[slug]
}

func (w *pluginWorld) services(u *PlatformUser) *store.Services {
	w.org(u.OrgSlug)
	if w.ens[u.ID] == nil {
		w.ens[u.ID] = &service.MemEnablements{M: map[string]store.PluginEnablement{}}
		w.creds[u.ID] = newPluginCredStore()
	}
	return &store.Services{
		Mode:                store.ModePlatform,
		PlatformPlugins:     w.platform,
		OrgPlugins:          w.orgs[u.OrgSlug],
		OrgPluginOverrides:  w.override[u.OrgSlug],
		PluginEnablements:   w.ens[u.ID],
		PersonalCredentials: w.creds[u.ID],
		Audit:               w.audit,

		PlatformPluginOAuthClients: w.oauth,
		OrgPluginOAuthClients:      w.orgOAuth[u.OrgSlug],
	}
}

func (w *pluginWorld) do(t *testing.T, u *PlatformUser, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	r := httptest.NewRequest(method, target, &buf)
	ctx := store.WithServices(r.Context(), w.services(u))
	ctx = WithPlatformUser(ctx, u)
	rec := httptest.NewRecorder()
	w.router.ServeHTTP(rec, r.WithContext(ctx))
	return rec
}

// doHost is do with an explicit request Host (Studio origin).
func (w *pluginWorld) doHost(t *testing.T, u *PlatformUser, host, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	r := httptest.NewRequest(method, target, &buf)
	r.Host = host
	ctx := store.WithServices(r.Context(), w.services(u))
	ctx = WithPlatformUser(ctx, u)
	rec := httptest.NewRecorder()
	w.router.ServeHTTP(rec, r.WithContext(ctx))
	return rec
}

func expectStatus(t *testing.T, rec *httptest.ResponseRecorder, want int, what string) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("%s: status = %d, want %d; body=%s", what, rec.Code, want, rec.Body.String())
	}
}

var (
	superadmin = &PlatformUser{ID: "root", OrgSlug: "org1", Role: "member", PlatformRole: "superadmin"}
	org1Admin  = &PlatformUser{ID: "alice", OrgSlug: "org1", Role: "admin"}
	org1User   = &PlatformUser{ID: "ursula", OrgSlug: "org1", Role: "member"}
	org1User2  = &PlatformUser{ID: "victor", OrgSlug: "org1", Role: "member"}
	org2Admin  = &PlatformUser{ID: "bob", OrgSlug: "org2", Role: "owner"}
	org2User   = &PlatformUser{ID: "wendy", OrgSlug: "org2", Role: "member"}
)

// addPlugin inserts a synced plugin record directly into a catalog.
func addPlugin(t *testing.T, cat *service.MemCatalog, mp, name string, avail store.PluginAvailability, p plugins.Plugin) string {
	t.Helper()
	ctx := context.Background()
	if m, _ := cat.GetMarketplace(ctx, mp); m == nil {
		if err := cat.SaveMarketplace(ctx, &store.PluginMarketplace{Name: mp, DisplayName: mp, Repo: "acme/" + mp, Enabled: true}); err != nil {
			t.Fatal(err)
		}
	} else if !m.Enabled {
		m.Enabled = true
		if err := cat.SaveMarketplace(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	p.Name = name
	meta, _ := json.Marshal(service.PluginMeta{Plugin: p, SourceRepo: "acme/" + mp, SourceSHA: "abc123"})
	key := plugins.PluginKey(name, mp)
	if err := cat.SavePlugin(ctx, &store.PluginRecord{
		Key: key, Marketplace: mp, Name: name, Digest: "sha256:" + strings.Repeat("a", 64),
		Status: store.PluginStatusOK, Availability: avail, Metadata: meta,
	}); err != nil {
		t.Fatal(err)
	}
	return key
}

func keyPath(key string) string { return url.PathEscape(key) }

func listPlugins(t *testing.T, w *pluginWorld, u *PlatformUser) PluginListResponse {
	t.Helper()
	rec := w.do(t, u, "GET", "/api/plugins", nil)
	expectStatus(t, rec, http.StatusOK, "list plugins")
	var resp PluginListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	return resp
}

func hasCard(resp PluginListResponse, key string) *PluginCardDTO {
	for i := range resp.Plugins {
		if resp.Plugins[i].Key == key {
			return &resp.Plugins[i]
		}
	}
	return nil
}

// fakePluginGitHub serves one repo snapshot (map of path -> content).
func fakePluginGitHub(t *testing.T, repo, sha string, files map[string]string) *httptest.Server {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	top := strings.ReplaceAll(repo, "/", "-") + "-" + sha[:7]
	_ = tw.WriteHeader(&tar.Header{Name: top + "/", Typeflag: tar.TypeDir, Mode: 0o755})
	dirs := map[string]bool{}
	for p, c := range files {
		parts := strings.Split(p, "/")
		for i := 1; i < len(parts); i++ {
			d := strings.Join(parts[:i], "/")
			if !dirs[d] {
				dirs[d] = true
				_ = tw.WriteHeader(&tar.Header{Name: top + "/" + d + "/", Typeflag: tar.TypeDir, Mode: 0o755})
			}
		}
		_ = tw.WriteHeader(&tar.Header{Name: top + "/" + p, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(c))})
		_, _ = tw.Write([]byte(c))
	}
	_ = tw.Close()
	_ = gz.Close()
	tarball := buf.Bytes()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/repos/"+repo+"/commits/"):
			_, _ = w.Write([]byte(sha))
		case r.URL.Path == "/"+repo+"/tar.gz/"+sha:
			_, _ = w.Write(tarball)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

func TestPluginsAdminPlatformRequiresSuperadmin(t *testing.T) {
	w := newPluginWorld(t)

	// Superadmin sees the three built-ins, disabled.
	rec := w.do(t, superadmin, "GET", "/api/plugins/admin/marketplaces?scope=platform", nil)
	expectStatus(t, rec, http.StatusOK, "superadmin list")
	var resp struct {
		Marketplaces []store.PluginMarketplace `json:"marketplaces"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if len(resp.Marketplaces) != 3 {
		t.Fatalf("marketplaces = %d, want 3", len(resp.Marketplaces))
	}
	for _, m := range resp.Marketplaces {
		if !m.Builtin || m.Enabled {
			t.Errorf("%s: builtin=%v enabled=%v, want builtin disabled", m.Name, m.Builtin, m.Enabled)
		}
	}

	// Superadmin syncs a platform marketplace against a fake GitHub and
	// offers a plugin.
	sha := "0123456789abcdef0123456789abcdef01234567"
	srv := fakePluginGitHub(t, "openai/plugins", sha, map[string]string{
		".agents/plugins/marketplace.json":        `{"name":"x","plugins":[{"name":"demo","source":{"source":"local","path":"./plugins/demo"},"category":"Coding"}]}`,
		"plugins/demo/.claude-plugin/plugin.json": `{"name":"demo"}`,
		"plugins/demo/skills/hello/SKILL.md":      "---\nname: hello\ndescription: Say hello\n---\nHello.\n",
	})
	prevSyncer, prevShared := newPluginSyncer, pluginSyncerShared
	newPluginSyncer = func() *service.Syncer {
		return &service.Syncer{Fetch: &fetch.Client{HTTP: srv.Client(), APIBase: srv.URL, CodeloadBase: srv.URL}}
	}
	pluginSyncerShared = nil
	t.Cleanup(func() { newPluginSyncer, pluginSyncerShared = prevSyncer, prevShared })

	enable := true
	// Wait for the background sync started by enabling.
	done := make(chan struct{}, 1)
	pluginBackgroundSyncHook = func() { done <- struct{}{} }
	t.Cleanup(func() { pluginBackgroundSyncHook = nil })
	rec = w.do(t, superadmin, "PATCH", "/api/plugins/admin/marketplaces/openai-curated?scope=platform", UpdateMarketplaceRequest{Enabled: &enable})
	expectStatus(t, rec, http.StatusOK, "enable marketplace")
	<-done

	rec = w.do(t, superadmin, "POST", "/api/plugins/admin/marketplaces/openai-curated/sync?scope=platform", nil)
	expectStatus(t, rec, http.StatusOK, "sync")
	mp, _ := w.platform.GetMarketplace(context.Background(), "openai-curated")
	if mp.ResolvedSHA != sha || mp.PluginCount != 1 || mp.LastError != "" {
		t.Fatalf("marketplace after sync = sha %q count %d err %q", mp.ResolvedSHA, mp.PluginCount, mp.LastError)
	}
	key := "demo@openai-curated"
	if list := listPlugins(t, w, org1User); hasCard(list, key) != nil {
		t.Fatal("new plugin must be blocked by default")
	}
	rec = w.do(t, superadmin, "PUT", "/api/plugins/admin/catalog/"+keyPath(key)+"/availability?scope=platform", map[string]string{"availability": "available"})
	expectStatus(t, rec, http.StatusOK, "set availability")
	if c := hasCard(listPlugins(t, w, org2User), key); c == nil || c.Components.Skills != 1 {
		t.Fatalf("platform plugin must be offered to every org, got %+v", c)
	}
	if !w.audit.has("plugin.availability") || !w.audit.has("plugin.marketplace.sync") {
		t.Error("admin mutations must be audited")
	}

	// Non-superadmins (even org owners) are refused platform scope.
	for _, u := range []*PlatformUser{org1Admin, org2Admin, org1User} {
		rec = w.do(t, u, "GET", "/api/plugins/admin/marketplaces?scope=platform", nil)
		expectStatus(t, rec, http.StatusForbidden, u.ID+" platform list")
	}
}

func TestPluginsOrgAdminCannotManagePlatform(t *testing.T) {
	w := newPluginWorld(t)
	key := addPlugin(t, w.platform, "openai-curated", "demo", store.PluginAvailabilityBlocked, plugins.Plugin{})

	enable := true
	cases := []struct {
		method, target string
		body           any
	}{
		{"POST", "/api/plugins/admin/marketplaces?scope=platform", CreateMarketplaceRequest{Name: "x", Repo: "a/b"}},
		{"PATCH", "/api/plugins/admin/marketplaces/openai-curated?scope=platform", UpdateMarketplaceRequest{Enabled: &enable}},
		{"DELETE", "/api/plugins/admin/marketplaces/openai-curated?scope=platform", nil},
		{"POST", "/api/plugins/admin/marketplaces/openai-curated/sync?scope=platform", nil},
		{"GET", "/api/plugins/admin/catalog?scope=platform", nil},
		{"PUT", "/api/plugins/admin/catalog/" + keyPath(key) + "/availability?scope=platform", map[string]string{"availability": "available"}},
		{"POST", "/api/plugins/admin/catalog/" + keyPath(key) + "/approve-update?scope=platform", nil},
	}
	for _, c := range cases {
		rec := w.do(t, org1Admin, c.method, c.target, c.body)
		expectStatus(t, rec, http.StatusForbidden, c.method+" "+c.target)
	}
	if r, _ := w.platform.GetPlugin(context.Background(), key); r.Availability != store.PluginAvailabilityBlocked {
		t.Fatal("org admin changed platform policy")
	}

	// Org admin may hide a platform plugin in their org (org scope only).
	_ = w.platform.SetAvailability(context.Background(), key, store.PluginAvailabilityAvailable, "root")
	if hasCard(listPlugins(t, w, org1User), key) == nil {
		t.Fatal("platform plugin should be offered")
	}
	rec := w.do(t, org1Admin, "PUT", "/api/plugins/admin/overrides/"+keyPath(key)+"?scope=org", map[string]bool{"hidden": true})
	expectStatus(t, rec, http.StatusOK, "hide platform plugin")
	if hasCard(listPlugins(t, w, org1User), key) != nil {
		t.Fatal("hidden platform plugin still offered in org1")
	}
	if hasCard(listPlugins(t, w, org2User), key) == nil {
		t.Fatal("org1 override must not affect org2")
	}
	// Plugins not offered to the org cannot be hidden (no stale rows), but
	// un-hiding still works so existing rows can be cleared.
	_ = w.platform.SetAvailability(context.Background(), key, store.PluginAvailabilityBlocked, "root")
	rec = w.do(t, org1Admin, "PUT", "/api/plugins/admin/overrides/"+keyPath(key)+"?scope=org", map[string]bool{"hidden": true})
	expectStatus(t, rec, http.StatusNotFound, "hide blocked platform plugin")
	rec = w.do(t, org1Admin, "PUT", "/api/plugins/admin/overrides/"+keyPath(key)+"?scope=org", map[string]bool{"hidden": false})
	expectStatus(t, rec, http.StatusOK, "unhide blocked platform plugin")
	_ = w.platform.SetAvailability(context.Background(), key, store.PluginAvailabilityAvailable, "root")
	// Superadmins cannot create a platform marketplace with a name an org uses.
	_ = w.org("org1").SaveMarketplace(context.Background(), &store.PluginMarketplace{Name: "team-only", Repo: "a/b"})
	rec = w.do(t, superadmin, "POST", "/api/plugins/admin/marketplaces?scope=platform", CreateMarketplaceRequest{Name: "team-only", Repo: "a/b"})
	expectStatus(t, rec, http.StatusConflict, "platform marketplace clashing with org name")
	// Org admins cannot reuse a platform marketplace name.
	rec = w.do(t, org1Admin, "POST", "/api/plugins/admin/marketplaces?scope=org", CreateMarketplaceRequest{Name: "openai-curated", Repo: "a/b"})
	expectStatus(t, rec, http.StatusConflict, "clashing org marketplace name")
}

func TestPluginsMemberForbiddenOnAdmin(t *testing.T) {
	w := newPluginWorld(t)
	key := addPlugin(t, w.org("org1"), "team-mkt", "demo", store.PluginAvailabilityBlocked, plugins.Plugin{})
	for _, scope := range []string{"platform", "org"} {
		for _, c := range []struct{ method, target string }{
			{"GET", "/api/plugins/admin/marketplaces"},
			{"POST", "/api/plugins/admin/marketplaces"},
			{"GET", "/api/plugins/admin/catalog"},
			{"PUT", "/api/plugins/admin/catalog/" + keyPath(key) + "/availability"},
			{"DELETE", "/api/plugins/admin/marketplaces/team-mkt"},
		} {
			rec := w.do(t, org1User, c.method, c.target+"?scope="+scope, map[string]string{"availability": "available", "name": "x", "repo": "a/b"})
			expectStatus(t, rec, http.StatusForbidden, scope+" "+c.method+" "+c.target)
		}
	}
	rec := w.do(t, org1User, "GET", "/api/plugins/admin/overrides?scope=org", nil)
	expectStatus(t, rec, http.StatusForbidden, "overrides")

	resp := listPlugins(t, w, org1User)
	if resp.CanManageOrg || resp.CanManagePlatform {
		t.Errorf("member flags = %v/%v, want false/false", resp.CanManagePlatform, resp.CanManageOrg)
	}
}

func TestPluginsOrgMarketplaceIsolation(t *testing.T) {
	w := newPluginWorld(t)
	rec := w.do(t, org1Admin, "POST", "/api/plugins/admin/marketplaces?scope=org", CreateMarketplaceRequest{Name: "acme-internal", Repo: "acme/plugins", Path: "catalog"})
	expectStatus(t, rec, http.StatusCreated, "create org marketplace")
	var created store.PluginMarketplace
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	if created.Enabled || created.Builtin {
		t.Fatalf("new marketplace = %+v, want disabled non-builtin", created)
	}
	rec = w.do(t, org1Admin, "POST", "/api/plugins/admin/marketplaces?scope=org", CreateMarketplaceRequest{Name: "bad", Repo: "acme/plugins", Path: "../etc"})
	expectStatus(t, rec, http.StatusBadRequest, "path traversal")

	// Simulate a synced catalog, enable the marketplace and offer B.
	key := addPlugin(t, w.org("org1"), "acme-internal", "b", store.PluginAvailabilityBlocked, plugins.Plugin{
		Interface: plugins.Interface{DisplayName: "Plugin B", Category: "Internal"},
	})
	enable := true
	rec = w.do(t, org1Admin, "PATCH", "/api/plugins/admin/marketplaces/acme-internal?scope=org", UpdateMarketplaceRequest{Enabled: &enable})
	expectStatus(t, rec, http.StatusOK, "enable org marketplace")
	rec = w.do(t, org1Admin, "PUT", "/api/plugins/admin/catalog/"+keyPath(key)+"/availability?scope=org", map[string]string{"availability": "available"})
	expectStatus(t, rec, http.StatusOK, "org availability")

	if c := hasCard(listPlugins(t, w, org1User), key); c == nil || c.Scope != store.PluginScopeOrg {
		t.Fatalf("org1 user should see B as org plugin, got %+v", c)
	}
	if hasCard(listPlugins(t, w, org2User), key) != nil {
		t.Fatal("org2 user must not see org1's plugin")
	}
	rec = w.do(t, org2User, "GET", "/api/plugins/"+keyPath(key), nil)
	expectStatus(t, rec, http.StatusNotFound, "org2 detail")
	rec = w.do(t, org2User, "POST", "/api/plugins/"+keyPath(key)+"/enable", nil)
	expectStatus(t, rec, http.StatusNotFound, "org2 enable")

	// Org2 admin does not see org1's marketplaces.
	rec = w.do(t, org2Admin, "GET", "/api/plugins/admin/marketplaces?scope=org", nil)
	expectStatus(t, rec, http.StatusOK, "org2 admin list")
	if strings.Contains(rec.Body.String(), "acme-internal") {
		t.Fatal("org2 admin sees org1 marketplace")
	}
}

func TestPluginsEnableDisableRoundTrip(t *testing.T) {
	w := newPluginWorld(t)
	resetCount := 0
	pluginChatReset = func() { resetCount++ }
	key := addPlugin(t, w.platform, "openai-curated", "linear", store.PluginAvailabilityAvailable, plugins.Plugin{
		Interface: plugins.Interface{DisplayName: "Linear", Category: "Productivity", ShortDescription: "Manage issues", Keywords: []string{"tickets"}},
		Skills:    []plugins.SkillInfo{{Name: "triage", Description: "Triage issues", RelDir: "skills/triage"}},
		MCPServers: []plugins.MCPServerSpec{
			{Name: "helper", Transport: plugins.TransportStdio, Command: "node", Variables: []string{"LINEAR_A"}},
			{Name: "linear", Transport: plugins.TransportStreamableHTTP, URL: "https://mcp.linear.app/mcp", NeedsOAuth: true},
		},
	})

	// Search matches keywords case-insensitively.
	rec := w.do(t, org1User, "GET", "/api/plugins?q=TICKETS", nil)
	expectStatus(t, rec, http.StatusOK, "search")
	if !strings.Contains(rec.Body.String(), key) {
		t.Fatal("keyword search should match")
	}
	rec = w.do(t, org1User, "GET", "/api/plugins?q=nomatch", nil)
	if strings.Contains(rec.Body.String(), key) {
		t.Fatal("search should not match")
	}

	// Detail.
	rec = w.do(t, org1User, "GET", "/api/plugins/"+keyPath(key), nil)
	expectStatus(t, rec, http.StatusOK, "detail")
	var d PluginDetailDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &d)
	if d.State != service.StateAvailable || len(d.Skills) != 1 || len(d.MCPServers) != 2 || len(d.Variables) != 1 || d.Source.SHA != "abc123" {
		t.Fatalf("detail = %+v", d)
	}
	if d.MCPServers[0].Kind != "sandbox" || d.MCPServers[1].Status != "needs_sign_in" || !d.MCPServers[1].Connectable || d.MCPServers[0].Connectable || d.MCPServers[1].Host != "mcp.linear.app" {
		t.Fatalf("mcp servers = %+v", d.MCPServers)
	}

	// Enable without the variable -> needs_setup.
	rec = w.do(t, org1User, "POST", "/api/plugins/"+keyPath(key)+"/enable", nil)
	expectStatus(t, rec, http.StatusOK, "enable without vars")
	if c := hasCard(listPlugins(t, w, org1User), key); c == nil || c.State != service.StateNeedsSetup {
		t.Fatalf("state = %+v, want needs_setup", c)
	}
	// Unknown variables are rejected.
	rec = w.do(t, org1User, "POST", "/api/plugins/"+keyPath(key)+"/enable", EnablePluginRequest{Variables: map[string]string{"NOPE": "x"}})
	expectStatus(t, rec, http.StatusBadRequest, "unknown variable")

	// Enable with the variable -> enabled; value stored as personal credential.
	rec = w.do(t, org1User, "POST", "/api/plugins/"+keyPath(key)+"/enable", EnablePluginRequest{Variables: map[string]string{"LINEAR_A": "secret-a"}})
	expectStatus(t, rec, http.StatusOK, "enable")
	credName := PluginCredentialName(key, "LINEAR_A")
	if credName != "plugin-linear-openai-curated-linear-a" {
		t.Errorf("credential name = %q", credName)
	}
	if c := w.creds[org1User.ID].Get(context.Background(), credName); c == nil || c.Value != "secret-a" {
		t.Fatalf("credential = %+v", c)
	}
	// Variables set, but the OAuth server is not connected yet.
	var er PluginStateResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &er)
	if er.Key != key || er.State != service.StateNeedsSetup || er.Reason != service.ReasonSignInRequired || len(er.SignIn) != 1 || er.SignIn[0] != "linear" {
		t.Fatalf("enable response = %s", rec.Body.String())
	}
	// Simulate a completed sign-in (see plugins_oauth_connect_test.go).
	oauthCred := PluginOAuthCredentialName(key, "linear")
	_ = w.creds[org1User.ID].Set(context.Background(), oauthCred, &store.Credential{Type: store.CredOAuthAuthCode, AccessToken: "at"})
	en, _ := w.ens[org1User.ID].Get(context.Background(), key)
	en.Variables[service.OAuthVariable("linear")] = oauthCred
	en.Variables[service.OAuthURLVariable("linear")] = "https://mcp.linear.app/mcp"
	_ = w.ens[org1User.ID].Save(context.Background(), en)
	if c := hasCard(listPlugins(t, w, org1User), key); c == nil || c.State != service.StateEnabled {
		t.Fatalf("state = %+v, want enabled", c)
	}
	rec = w.do(t, org1User, "GET", "/api/plugins/skills", nil)
	if !strings.Contains(rec.Body.String(), `"linear:triage"`) {
		t.Fatalf("plugin skills = %s", rec.Body.String())
	}

	// Another user is unaffected.
	if c := hasCard(listPlugins(t, w, org1User2), key); c == nil || c.State != service.StateAvailable {
		t.Fatalf("other user's state = %+v", c)
	}
	if w.creds[org1User2.ID].Get(context.Background(), credName) != nil {
		t.Fatal("variables leaked to another user")
	}
	rec = w.do(t, org1User2, "GET", "/api/plugins/skills", nil)
	if strings.Contains(rec.Body.String(), "linear:triage") {
		t.Fatal("other user sees enabled plugin skills")
	}

	// Admin blocks it -> disabled_by_admin is shown to the user who enabled it.
	_ = w.platform.SetAvailability(context.Background(), key, store.PluginAvailabilityBlocked, "root")
	if c := hasCard(listPlugins(t, w, org1User), key); c == nil || c.State != service.StateDisabledByAdmin {
		t.Fatalf("state = %+v, want disabled_by_admin", c)
	}
	if hasCard(listPlugins(t, w, org1User2), key) != nil {
		t.Fatal("blocked plugin shown to user who never enabled it")
	}
	_ = w.platform.SetAvailability(context.Background(), key, store.PluginAvailabilityAvailable, "root")

	// Disable removes enablement and credentials.
	rec = w.do(t, org1User, "POST", "/api/plugins/"+keyPath(key)+"/disable", nil)
	expectStatus(t, rec, http.StatusOK, "disable")
	if c := hasCard(listPlugins(t, w, org1User), key); c == nil || c.State != service.StateAvailable {
		t.Fatalf("state after disable = %+v", c)
	}
	if w.creds[org1User.ID].Get(context.Background(), credName) != nil {
		t.Fatal("plugin credential not removed on disable")
	}
	if w.creds[org1User.ID].Get(context.Background(), oauthCred) != nil {
		t.Fatal("plugin OAuth credential not removed on disable")
	}
	if resetCount < 3 {
		t.Errorf("chat resets = %d, want >= 3", resetCount)
	}
	if !w.audit.has("plugin.enable") || !w.audit.has("plugin.disable") {
		t.Error("enable/disable must be audited")
	}
}

func TestPluginsEnableRequiresAvailable(t *testing.T) {
	w := newPluginWorld(t)
	blocked := addPlugin(t, w.platform, "openai-curated", "blocked", store.PluginAvailabilityBlocked, plugins.Plugin{})
	rec := w.do(t, org1User, "POST", "/api/plugins/"+keyPath(blocked)+"/enable", nil)
	expectStatus(t, rec, http.StatusNotFound, "enable blocked")
	rec = w.do(t, org1User, "GET", "/api/plugins/"+keyPath(blocked), nil)
	expectStatus(t, rec, http.StatusNotFound, "detail blocked")

	// Available plugin in a disabled marketplace is not offered either.
	ctx := context.Background()
	off := addPlugin(t, w.platform, "openai-community", "off", store.PluginAvailabilityAvailable, plugins.Plugin{})
	mp, _ := w.platform.GetMarketplace(ctx, "openai-community")
	mp.Enabled = false
	_ = w.platform.SaveMarketplace(ctx, mp)
	rec = w.do(t, org1User, "POST", "/api/plugins/"+keyPath(off)+"/enable", nil)
	expectStatus(t, rec, http.StatusNotFound, "enable in disabled marketplace")

	rec = w.do(t, org1User, "POST", "/api/plugins/not-a-key/enable", nil)
	expectStatus(t, rec, http.StatusBadRequest, "invalid key")
	if n := len(w.ens[org1User.ID].M); n != 0 {
		t.Fatalf("enablements = %d, want 0", n)
	}
}

func TestPluginsBuiltinCannotBeDeleted(t *testing.T) {
	w := newPluginWorld(t)
	for _, b := range service.BuiltinMarketplaces() {
		rec := w.do(t, superadmin, "DELETE", "/api/plugins/admin/marketplaces/"+b.Name+"?scope=platform", nil)
		expectStatus(t, rec, http.StatusBadRequest, "delete builtin "+b.Name)
	}
	rec := w.do(t, superadmin, "POST", "/api/plugins/admin/marketplaces?scope=platform", CreateMarketplaceRequest{Name: "custom", Repo: "acme/plugins"})
	expectStatus(t, rec, http.StatusCreated, "create custom")
	rec = w.do(t, superadmin, "DELETE", "/api/plugins/admin/marketplaces/custom?scope=platform", nil)
	expectStatus(t, rec, http.StatusOK, "delete custom")
	if m, _ := w.platform.GetMarketplace(context.Background(), "custom"); m != nil {
		t.Fatal("custom marketplace not deleted")
	}
	if !w.audit.has("plugin.marketplace.delete") {
		t.Error("delete must be audited")
	}
}

// TestPluginsAppOnlyPluginNotEnableable covers a ChatGPT-app-only plugin
// (like Teams): it is listed as unsupported, cannot be enabled, and an
// enablement made before this check is reported as not running.
func TestPluginsAppOnlyPluginNotEnableable(t *testing.T) {
	w := newPluginWorld(t)
	key := addPlugin(t, w.platform, "openai-curated", "teams", store.PluginAvailabilityAvailable, plugins.Plugin{
		Interface:   plugins.Interface{DisplayName: "Teams", Category: "Communication"},
		Unsupported: []string{"ChatGPT app"},
	})
	c := hasCard(listPlugins(t, w, org1User), key)
	if c == nil || c.State != service.StateUnsupported || !strings.Contains(c.Reason, "ChatGPT app") {
		t.Fatalf("card = %+v", c)
	}
	rec := w.do(t, org1User, "POST", "/api/plugins/"+keyPath(key)+"/enable", nil)
	expectStatus(t, rec, http.StatusConflict, "enable app-only plugin")
	if en, _ := w.ens[org1User.ID].Get(context.Background(), key); en != nil {
		t.Fatalf("enablement saved: %+v", en)
	}
	// Legacy enablement: still unsupported, flagged as user-enabled so it
	// can be disabled, and never offered to the runtime.
	_ = w.ens[org1User.ID].Save(context.Background(), &store.PluginEnablement{PluginKey: key, Scope: store.PluginScopePlatform, Enabled: true})
	c = hasCard(listPlugins(t, w, org1User), key)
	if c == nil || c.State != service.StateUnsupported || !c.UserEnabled {
		t.Fatalf("legacy card = %+v", c)
	}
	rec = w.do(t, org1User, "POST", "/api/plugins/"+keyPath(key)+"/disable", nil)
	expectStatus(t, rec, http.StatusOK, "disable legacy")
}

// TestPluginsEnableDetectsUndeclaredSignIn covers a remote server that does
// not declare OAuth but answers with a Bearer challenge (Cloudflare): Enable
// probes it, persists the detection and asks for sign-in.
func TestPluginsEnableDetectsUndeclaredSignIn(t *testing.T) {
	w := newPluginWorld(t)
	probes := 0
	pluginSignInProbe = func(_ context.Context, u string) (bool, error) {
		probes++
		return u == "https://mcp.cloudflare.example/mcp", nil
	}
	key := addPlugin(t, w.platform, "openai-curated", "cloudflare", store.PluginAvailabilityAvailable, plugins.Plugin{
		Interface:  plugins.Interface{DisplayName: "Cloudflare", Category: "Developer Tools"},
		Skills:     []plugins.SkillInfo{{Name: "wrangler", RelDir: "skills/wrangler"}},
		MCPServers: []plugins.MCPServerSpec{{Name: "cloudflare-api", Transport: plugins.TransportStreamableHTTP, URL: "https://mcp.cloudflare.example/mcp"}},
	})
	rec := w.do(t, org1User, "POST", "/api/plugins/"+keyPath(key)+"/enable", nil)
	expectStatus(t, rec, http.StatusOK, "enable")
	var resp PluginStateResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp.State != service.StateNeedsSetup || resp.Reason != service.ReasonSignInRequired || strings.Join(resp.SignIn, ",") != "cloudflare-api" {
		t.Fatalf("enable response = %+v", resp)
	}
	if probes != 1 {
		t.Fatalf("probes = %d", probes)
	}
	r, _ := w.platform.GetPlugin(context.Background(), key)
	if m := service.DecodeMeta(r); !m.MCPServers[0].NeedsOAuth || !m.MCPServers[0].SignInDetected {
		t.Fatalf("detection not persisted: %+v", m.MCPServers)
	}
	// The detail now offers Connect for that server.
	rec = w.do(t, org1User, "GET", "/api/plugins/"+keyPath(key), nil)
	var d PluginDetailDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &d)
	if len(d.MCPServers) != 1 || d.MCPServers[0].Status != "needs_sign_in" || !d.MCPServers[0].Connectable {
		t.Fatalf("detail servers = %+v", d.MCPServers)
	}
}
