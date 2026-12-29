package entstore_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
)

func newPluginTestStore(t *testing.T) *entstore.Store {
	t.Helper()
	tmp := t.TempDir()
	_, s, err := entstore.NewPlatformServices(context.Background(), entstore.Config{
		DSN:     "file:" + filepath.Join(tmp, "platform.db"),
		DataDir: tmp,
	})
	if err != nil {
		t.Fatalf("NewPlatformServices: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func provisionPluginTestOrg(t *testing.T, s *entstore.Store, slug string) store.OrgDataStore {
	t.Helper()
	ctx := context.Background()
	orgID := uuid.New().String()
	if err := s.Organizations().Create(ctx, &store.Organization{
		ID: orgID, Name: slug, Slug: slug, DBName: "org_" + slug, Status: "active", CreatedAt: time.Now(),
	}); err != nil {
		t.Fatalf("create org %s: %v", slug, err)
	}
	if err := s.ProvisionOrg(ctx, orgID, slug); err != nil {
		t.Fatalf("provision org %s: %v", slug, err)
	}
	orgStore, err := s.ForOrg(slug)
	if err != nil {
		t.Fatalf("ForOrg %s: %v", slug, err)
	}
	return orgStore
}

func orgCatalog(t *testing.T, o store.OrgDataStore) (store.PluginCatalogStore, store.PluginOverrideStore) {
	t.Helper()
	p, ok := o.(store.OrgPluginProvider)
	if !ok {
		t.Fatal("org data store does not implement store.OrgPluginProvider")
	}
	return p.OrgPlugins(), p.OrgPluginOverrides()
}

func TestPlatformPluginCatalogCRUD(t *testing.T) {
	ctx := context.Background()
	s := newPluginTestStore(t)
	var provider store.PlatformPluginProvider = s
	cat := provider.PlatformPlugins()

	if m, err := cat.GetMarketplace(ctx, "openai-curated"); err != nil || m != nil {
		t.Fatalf("GetMarketplace missing = %+v, %v; want nil, nil", m, err)
	}
	if p, err := cat.GetPlugin(ctx, "x@y"); err != nil || p != nil {
		t.Fatalf("GetPlugin missing = %+v, %v; want nil, nil", p, err)
	}

	m := &store.PluginMarketplace{
		Name: "openai-curated", DisplayName: "OpenAI Plugins", Repo: "openai/plugins",
		Builtin: true, TokenSecret: "gh-token", CreatedBy: "admin",
	}
	if err := cat.SaveMarketplace(ctx, m); err != nil {
		t.Fatalf("SaveMarketplace: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	m.Enabled, m.ResolvedSHA, m.PluginCount, m.LastSyncAt, m.Format = true, "a1b2c3d", 2, &now, "codex"
	if err := cat.SaveMarketplace(ctx, m); err != nil {
		t.Fatalf("SaveMarketplace update: %v", err)
	}
	got, err := cat.GetMarketplace(ctx, "openai-curated")
	if err != nil || got == nil {
		t.Fatalf("GetMarketplace: %+v, %v", got, err)
	}
	if !got.Enabled || !got.Builtin || got.ResolvedSHA != "a1b2c3d" || got.PluginCount != 2 ||
		got.TokenSecret != "gh-token" || got.Format != "codex" || got.LastSyncAt == nil || !got.LastSyncAt.Equal(now) {
		t.Fatalf("marketplace round-trip = %+v", got)
	}
	if err := cat.SaveMarketplace(ctx, &store.PluginMarketplace{Name: "Bad Name", Repo: "o/r"}); err == nil {
		t.Fatal("SaveMarketplace accepted an invalid name")
	}
	if err := cat.SaveMarketplace(ctx, &store.PluginMarketplace{Name: "other", Repo: "o/r"}); err != nil {
		t.Fatalf("SaveMarketplace other: %v", err)
	}
	list, err := cat.ListMarketplaces(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("ListMarketplaces = %d, %v; want 2", len(list), err)
	}

	meta := json.RawMessage(`{"description":"A plugin","skills":["s1"]}`)
	for _, p := range []*store.PluginRecord{
		{Key: "a@openai-curated", Marketplace: "openai-curated", Name: "a", Version: "1.0.0", Digest: "sha256:aa", Metadata: meta},
		{Key: "b@openai-curated", Marketplace: "openai-curated", Name: "b"},
		{Key: "c@other", Marketplace: "other", Name: "c"},
	} {
		if err := cat.SavePlugin(ctx, p); err != nil {
			t.Fatalf("SavePlugin %s: %v", p.Key, err)
		}
	}
	pa, err := cat.GetPlugin(ctx, "a@openai-curated")
	if err != nil || pa == nil {
		t.Fatalf("GetPlugin a: %+v, %v", pa, err)
	}
	if pa.Status != store.PluginStatusOK || pa.Availability != store.PluginAvailabilityBlocked {
		t.Fatalf("defaults = %s/%s; want ok/blocked", pa.Status, pa.Availability)
	}
	var gotMeta map[string]any
	if err := json.Unmarshal(pa.Metadata, &gotMeta); err != nil || gotMeta["description"] != "A plugin" {
		t.Fatalf("metadata = %s, %v", pa.Metadata, err)
	}

	// Upsert keeps one row and updates fields.
	pa.Version, pa.PendingDigest, pa.PendingReason = "1.1.0", "sha256:bb", "exec_changed"
	if err := cat.SavePlugin(ctx, pa); err != nil {
		t.Fatalf("SavePlugin update: %v", err)
	}
	if all, _ := cat.ListPlugins(ctx, ""); len(all) != 3 {
		t.Fatalf("ListPlugins all = %d; want 3", len(all))
	}
	mine, err := cat.ListPlugins(ctx, "openai-curated")
	if err != nil || len(mine) != 2 || mine[0].Key != "a@openai-curated" || mine[0].Version != "1.1.0" || mine[0].PendingDigest != "sha256:bb" {
		t.Fatalf("ListPlugins openai-curated = %+v, %v", mine, err)
	}

	if err := cat.SetAvailability(ctx, "a@openai-curated", store.PluginAvailabilityAvailable, "admin"); err != nil {
		t.Fatalf("SetAvailability: %v", err)
	}
	if err := cat.SetAvailability(ctx, "missing@x", store.PluginAvailabilityAvailable, "admin"); !errors.Is(err, store.ErrPluginNotFound) {
		t.Fatalf("SetAvailability missing = %v; want ErrPluginNotFound", err)
	}
	if err := cat.SetCachedTools(ctx, "a@openai-curated", "server", json.RawMessage(`[{"name":"t1"}]`)); err != nil {
		t.Fatalf("SetCachedTools: %v", err)
	}
	if err := cat.SetCachedTools(ctx, "a@openai-curated", "other", json.RawMessage(`[]`)); err != nil {
		t.Fatalf("SetCachedTools other: %v", err)
	}
	if err := cat.SetCachedTools(ctx, "missing@x", "server", json.RawMessage(`[]`)); !errors.Is(err, store.ErrPluginNotFound) {
		t.Fatalf("SetCachedTools missing = %v; want ErrPluginNotFound", err)
	}
	pa, _ = cat.GetPlugin(ctx, "a@openai-curated")
	if pa.Availability != store.PluginAvailabilityAvailable || pa.UpdatedBy != "admin" {
		t.Fatalf("availability = %s by %q", pa.Availability, pa.UpdatedBy)
	}
	if len(pa.CachedTools) != 2 || string(pa.CachedTools["server"]) != `[{"name":"t1"}]` {
		t.Fatalf("cached tools = %v", pa.CachedTools)
	}

	if err := cat.DeleteMarketplace(ctx, "openai-curated"); err != nil {
		t.Fatalf("DeleteMarketplace: %v", err)
	}
	if m, _ := cat.GetMarketplace(ctx, "openai-curated"); m != nil {
		t.Fatal("marketplace still present after delete")
	}
	left, _ := cat.ListPlugins(ctx, "")
	if len(left) != 1 || left[0].Key != "c@other" {
		t.Fatalf("plugins after delete = %+v; want only c@other", left)
	}
}

func TestOrgPluginCatalogIsolatedPerOrg(t *testing.T) {
	ctx := context.Background()
	s := newPluginTestStore(t)
	catA, _ := orgCatalog(t, provisionPluginTestOrg(t, s, "orga"))
	catB, _ := orgCatalog(t, provisionPluginTestOrg(t, s, "orgb"))

	if err := catA.SaveMarketplace(ctx, &store.PluginMarketplace{Name: "acme", Repo: "acme/plugins"}); err != nil {
		t.Fatalf("SaveMarketplace A: %v", err)
	}
	if err := catA.SavePlugin(ctx, &store.PluginRecord{Key: "b@acme", Marketplace: "acme", Name: "b", Availability: store.PluginAvailabilityAvailable}); err != nil {
		t.Fatalf("SavePlugin A: %v", err)
	}
	if err := catA.PutPackage(ctx, "sha256:org", []byte("pkg")); err != nil {
		t.Fatalf("PutPackage A: %v", err)
	}

	if ms, err := catA.ListMarketplaces(ctx); err != nil || len(ms) != 1 {
		t.Fatalf("org A marketplaces = %d, %v; want 1", len(ms), err)
	}
	if ms, err := catB.ListMarketplaces(ctx); err != nil || len(ms) != 0 {
		t.Fatalf("org B marketplaces = %+v, %v; want none", ms, err)
	}
	if p, err := catB.GetPlugin(ctx, "b@acme"); err != nil || p != nil {
		t.Fatalf("org B sees org A plugin: %+v, %v", p, err)
	}
	if ps, _ := catB.ListPlugins(ctx, ""); len(ps) != 0 {
		t.Fatalf("org B plugins = %+v; want none", ps)
	}
	if _, err := catB.GetPackage(ctx, "sha256:org"); !errors.Is(err, store.ErrPluginPackageNotFound) {
		t.Fatalf("org B package = %v; want ErrPluginPackageNotFound", err)
	}
	// Platform catalog is separate from org catalogs.
	if ps, _ := s.PlatformPlugins().ListPlugins(ctx, ""); len(ps) != 0 {
		t.Fatalf("platform plugins = %+v; want none", ps)
	}
	// Org marketplaces never carry a token secret.
	m, _ := catA.GetMarketplace(ctx, "acme")
	if m == nil || m.TokenSecret != "" {
		t.Fatalf("org marketplace = %+v", m)
	}
}

func TestPluginEnablementPerUser(t *testing.T) {
	ctx := context.Background()
	s := newPluginTestStore(t)
	orgStore := provisionPluginTestOrg(t, s, "orgu")
	u, v := uuid.New().String(), uuid.New().String()
	enablements := func(userID string) store.PluginEnablementStore {
		ps := orgStore.ForUser(userID)
		if ps == nil {
			t.Fatalf("ForUser %s unavailable", userID)
		}
		p, ok := ps.(store.PersonalPluginProvider)
		if !ok {
			t.Fatal("personal data store does not implement store.PersonalPluginProvider")
		}
		return p.PluginEnablements()
	}
	eu, ev := enablements(u), enablements(v)

	if got, err := eu.Get(ctx, "a@m"); err != nil || got != nil {
		t.Fatalf("Get missing = %+v, %v", got, err)
	}
	if err := eu.Save(ctx, &store.PluginEnablement{PluginKey: "a@m", Scope: "bogus", Enabled: true}); err == nil {
		t.Fatal("Save accepted an invalid scope")
	}
	if err := eu.Save(ctx, &store.PluginEnablement{
		PluginKey: "a@m", Scope: store.PluginScopePlatform, Enabled: true,
		Variables: map[string]string{"REGION": "eu"},
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if err := eu.Save(ctx, &store.PluginEnablement{PluginKey: "a@m", Scope: store.PluginScopePlatform, Enabled: false}); err != nil {
		t.Fatalf("Save update: %v", err)
	}
	// Per-user tool cache round-trips and is not visible to another user.
	if err := eu.Save(ctx, &store.PluginEnablement{PluginKey: "t@m", Scope: store.PluginScopePlatform, Enabled: true,
		CachedTools: map[string]json.RawMessage{"api": json.RawMessage(`[{"name":"mine"}]`)}}); err != nil {
		t.Fatalf("Save tools: %v", err)
	}
	if got, err := eu.Get(ctx, "t@m"); err != nil || got == nil || !strings.Contains(string(got.CachedTools["api"]), "mine") {
		t.Fatalf("cached tools = %+v, %v", got, err)
	}
	if got, _ := ev.Get(ctx, "t@m"); got != nil {
		t.Fatalf("other user sees the enablement: %+v", got)
	}
	if err := eu.Delete(ctx, "t@m"); err != nil {
		t.Fatal(err)
	}
	got, err := eu.Get(ctx, "a@m")
	if err != nil || got == nil || got.Enabled || got.Variables != nil {
		t.Fatalf("Get after update = %+v, %v", got, err)
	}
	if err := eu.Save(ctx, &store.PluginEnablement{
		PluginKey: "b@org", Scope: store.PluginScopeOrg, Enabled: true,
		Variables: map[string]string{"K": "V"},
	}); err != nil {
		t.Fatalf("Save b: %v", err)
	}
	list, err := eu.List(ctx)
	if err != nil || len(list) != 2 || list[1].Scope != store.PluginScopeOrg || list[1].Variables["K"] != "V" {
		t.Fatalf("List u = %+v, %v", list, err)
	}

	// User V sees nothing of U's enablements.
	if l, err := ev.List(ctx); err != nil || len(l) != 0 {
		t.Fatalf("List v = %+v, %v; want none", l, err)
	}
	if g, err := ev.Get(ctx, "a@m"); err != nil || g != nil {
		t.Fatalf("Get v = %+v, %v; want nil", g, err)
	}
	if err := ev.Delete(ctx, "b@org"); err != nil {
		t.Fatalf("Delete v: %v", err)
	}
	if l, _ := eu.List(ctx); len(l) != 2 {
		t.Fatalf("V's delete affected U: %+v", l)
	}
	if err := eu.Delete(ctx, "b@org"); err != nil {
		t.Fatalf("Delete u: %v", err)
	}
	if l, _ := eu.List(ctx); len(l) != 1 {
		t.Fatalf("List u after delete = %+v; want 1", l)
	}
}

func TestPluginPackageDedupByDigest(t *testing.T) {
	ctx := context.Background()
	s := newPluginTestStore(t)
	orgCat, _ := orgCatalog(t, provisionPluginTestOrg(t, s, "orgp"))
	for name, cat := range map[string]store.PluginCatalogStore{"platform": s.PlatformPlugins(), "org": orgCat} {
		t.Run(name, func(t *testing.T) {
			if _, err := cat.GetPackage(ctx, "sha256:none"); !errors.Is(err, store.ErrPluginPackageNotFound) {
				t.Fatalf("GetPackage missing = %v; want ErrPluginPackageNotFound", err)
			}
			if err := cat.PutPackage(ctx, "sha256:one", []byte("first")); err != nil {
				t.Fatalf("PutPackage: %v", err)
			}
			// Same digest again is a no-op, even with different bytes.
			if err := cat.PutPackage(ctx, "sha256:one", []byte("second")); err != nil {
				t.Fatalf("PutPackage dup: %v", err)
			}
			data, err := cat.GetPackage(ctx, "sha256:one")
			if err != nil || string(data) != "first" {
				t.Fatalf("GetPackage = %q, %v; want first", data, err)
			}
		})
	}
}

func TestPluginOverrideHidden(t *testing.T) {
	ctx := context.Background()
	s := newPluginTestStore(t)
	_, ovA := orgCatalog(t, provisionPluginTestOrg(t, s, "orgh"))
	_, ovB := orgCatalog(t, provisionPluginTestOrg(t, s, "orgi"))

	if l, err := ovA.List(ctx); err != nil || len(l) != 0 {
		t.Fatalf("List empty = %+v, %v", l, err)
	}
	if err := ovA.SetHidden(ctx, "a@openai-curated", true, "orgadmin"); err != nil {
		t.Fatalf("SetHidden: %v", err)
	}
	l, err := ovA.List(ctx)
	if err != nil || len(l) != 1 || !l[0].Hidden || l[0].UpdatedBy != "orgadmin" || l[0].PluginKey != "a@openai-curated" {
		t.Fatalf("List = %+v, %v", l, err)
	}
	if err := ovA.SetHidden(ctx, "a@openai-curated", false, "other"); err != nil {
		t.Fatalf("SetHidden false: %v", err)
	}
	l, _ = ovA.List(ctx)
	if len(l) != 1 || l[0].Hidden || l[0].UpdatedBy != "other" {
		t.Fatalf("List after unhide = %+v", l)
	}
	if lb, _ := ovB.List(ctx); len(lb) != 0 {
		t.Fatalf("org B overrides = %+v; want none", lb)
	}
}

const pluginOAuthTestMasterKey = "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"

// rawPluginOAuthSecret reads the stored client_secret column directly.
func rawPluginOAuthSecret(t *testing.T, dbPath, table, key, server string) []byte {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open %s: %v", dbPath, err)
	}
	defer db.Close()
	var raw []byte
	if err := db.QueryRow("SELECT client_secret FROM "+table+" WHERE plugin_key = ? AND server_name = ?", key, server).Scan(&raw); err != nil {
		t.Fatalf("query %s: %v", table, err)
	}
	return raw
}

func TestPluginOAuthClientRoundTripEncrypted(t *testing.T) {
	t.Setenv("ASTONISH_MASTER_KEY", pluginOAuthTestMasterKey)
	ctx := context.Background()
	tmp := t.TempDir()
	_, s, err := entstore.NewPlatformServices(ctx, entstore.Config{
		DSN:     "file:" + filepath.Join(tmp, "platform.db"),
		DataDir: tmp,
	})
	if err != nil {
		t.Fatalf("NewPlatformServices: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	check := func(t *testing.T, cs store.PluginOAuthClientStore, dbPath, table string) {
		t.Helper()
		if got, err := cs.Get(ctx, "linear@m", "linear"); err != nil || got != nil {
			t.Fatalf("Get missing = %+v, %v; want nil, nil", got, err)
		}
		in := &store.PluginOAuthClient{
			PluginKey: "linear@m", ServerName: "linear", Mode: store.PluginOAuthStatic,
			ClientID: "cid", ClientSecret: "top-secret-value", AuthorizeURL: "https://a.example/authorize",
			TokenURL: "https://a.example/token", Scopes: []string{"read", "write"}, UpdatedBy: "admin",
		}
		if err := cs.Save(ctx, in); err != nil {
			t.Fatalf("Save: %v", err)
		}
		raw := rawPluginOAuthSecret(t, dbPath, table, "linear@m", "linear")
		if len(raw) == 0 || string(raw) == in.ClientSecret || strings.Contains(string(raw), in.ClientSecret) {
			t.Fatalf("client_secret stored unencrypted: %q", raw)
		}
		got, err := cs.Get(ctx, "linear@m", "linear")
		if err != nil || got == nil {
			t.Fatalf("Get = %+v, %v", got, err)
		}
		if got.ClientSecret != in.ClientSecret || got.ClientID != "cid" || got.Mode != store.PluginOAuthStatic ||
			got.AuthorizeURL != in.AuthorizeURL || got.TokenURL != in.TokenURL ||
			strings.Join(got.Scopes, ",") != "read,write" || got.UpdatedBy != "admin" {
			t.Fatalf("round trip = %+v", got)
		}
		// Upsert without a secret clears it; mode defaults to dynamic.
		if err := cs.Save(ctx, &store.PluginOAuthClient{PluginKey: "linear@m", ServerName: "linear"}); err != nil {
			t.Fatalf("Save update: %v", err)
		}
		got, _ = cs.Get(ctx, "linear@m", "linear")
		if got == nil || got.ClientSecret != "" || got.Mode != store.PluginOAuthDynamic || got.ClientID != "" {
			t.Fatalf("after update = %+v", got)
		}
		list, err := cs.List(ctx, "linear@m")
		if err != nil || len(list) != 1 {
			t.Fatalf("List = %+v, %v", list, err)
		}
		if err := cs.Delete(ctx, "linear@m", "linear"); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		if got, _ := cs.Get(ctx, "linear@m", "linear"); got != nil {
			t.Fatalf("after delete = %+v", got)
		}
	}

	t.Run("platform", func(t *testing.T) {
		cs := store.PlatformPluginOAuthClientsFrom(s)
		if cs == nil {
			t.Fatal("Store does not provide platform plugin oauth clients")
		}
		check(t, cs, filepath.Join(tmp, "platform.db"), "platform_plugin_oauth_clients")
	})
	t.Run("org", func(t *testing.T) {
		o := provisionPluginTestOrg(t, s, "oauthorg")
		cs := store.OrgPluginOAuthClientsFrom(o)
		if cs == nil {
			t.Fatal("org store does not provide plugin oauth clients")
		}
		check(t, cs, filepath.Join(tmp, "orgs", "oauthorg", "org.db"), "org_plugin_oauth_clients")
	})
}

func TestOrgPluginOAuthClientIsolated(t *testing.T) {
	ctx := context.Background()
	s := newPluginTestStore(t)
	a := store.OrgPluginOAuthClientsFrom(provisionPluginTestOrg(t, s, "oauth-a"))
	b := store.OrgPluginOAuthClientsFrom(provisionPluginTestOrg(t, s, "oauth-b"))
	plat := store.PlatformPluginOAuthClientsFrom(s)
	if a == nil || b == nil || plat == nil {
		t.Fatal("missing plugin oauth client stores")
	}
	if err := a.Save(ctx, &store.PluginOAuthClient{PluginKey: "p@m", ServerName: "srv", Mode: store.PluginOAuthStatic, ClientID: "a-id", ClientSecret: "a-secret"}); err != nil {
		t.Fatal(err)
	}
	if got, err := b.Get(ctx, "p@m", "srv"); err != nil || got != nil {
		t.Fatalf("org b sees org a config: %+v, %v", got, err)
	}
	if got, err := plat.Get(ctx, "p@m", "srv"); err != nil || got != nil {
		t.Fatalf("platform sees org a config: %+v, %v", got, err)
	}
	if got, err := a.Get(ctx, "p@m", "srv"); err != nil || got == nil || got.ClientSecret != "a-secret" {
		t.Fatalf("org a config = %+v, %v", got, err)
	}
}
