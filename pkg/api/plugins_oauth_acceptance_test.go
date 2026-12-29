package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/plugins/fetch"
	"github.com/SAP/astonish/pkg/plugins/oauthclient"
	"github.com/SAP/astonish/pkg/plugins/oauthclient/oauthtest"
	"github.com/SAP/astonish/pkg/plugins/service"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// TestPluginsOAuthAcceptanceJourney is the controlled end-to-end plugin
// sign-in journey: the superadmin syncs a marketplace whose plugin declares
// a remote OAuth MCP server, makes it available and configures a static
// sign-in client (the fake provider offers no dynamic registration); a user
// enables the plugin, signs in through start/complete, and the plugin's
// server is contributed to that user's runtime with an Authorization
// placeholder referencing their own oauth_authorization_code credential.
// Another user gets nothing, and disconnecting removes the server.
//
// Composition: real plugin HTTP handlers + the real Syncer against a fake
// GitHub + the oauthtest fake provider + in-memory stores (pluginWorld).
func TestPluginsOAuthAcceptanceJourney(t *testing.T) {
	p := oauthtest.New(false)
	p.StaticClientID, p.StaticClientSecret = "admin-client-id", "admin-client-secret"
	defer p.Close()

	w := newPluginWorld(t)
	ctx := context.Background()

	// Seams: local package cache, loopback-capable sign-in client, no async
	// tool discovery goroutines.
	cache := &service.PackageCache{Dir: t.TempDir()}
	prevCache, prevDiscover, prevHC := pluginPackageCache, pluginDiscover, newPluginOAuthHTTPClient
	pluginPackageCache = func() *service.PackageCache { return cache }
	pluginDiscover = func(context.Context, store.MCPServerStore, string, config.MCPServerConfig, *sandbox.SessionRegistry) {
	}
	newPluginOAuthHTTPClient = func() *http.Client { return oauthclient.NewHTTPClient(true) }
	t.Cleanup(func() {
		pluginPackageCache, pluginDiscover, newPluginOAuthHTTPClient = prevCache, prevDiscover, prevHC
	})

	sha := "ccccccc333333333333333333333333333333333"
	gh := fakePluginGitHub(t, "openai/plugins", sha, map[string]string{
		".agents/plugins/marketplace.json":         `{"name":"openai-curated","plugins":[{"name":"linear","source":{"source":"local","path":"./plugins/linear"},"category":"Productivity"}]}`,
		"plugins/linear/.codex-plugin/plugin.json": `{"name":"linear","version":"1.0.0","description":"Linear","mcpServers":"./.mcp.json","interface":{"displayName":"Linear","category":"Productivity"}}`,
		"plugins/linear/.mcp.json":                 `{"mcpServers":{"linear":{"url":"` + p.MCPURL() + `","oauth":{"scopes":["read"]}}}}`,
	})
	prevSyncer, prevShared := newPluginSyncer, pluginSyncerShared
	newPluginSyncer = func() *service.Syncer {
		return &service.Syncer{Fetch: &fetch.Client{HTTP: gh.Client(), APIBase: gh.URL, CodeloadBase: gh.URL}}
	}
	pluginSyncerShared = nil
	done := make(chan struct{}, 4)
	pluginBackgroundSyncHook = func() { done <- struct{}{} }
	t.Cleanup(func() {
		newPluginSyncer, pluginSyncerShared = prevSyncer, prevShared
		pluginBackgroundSyncHook = nil
	})

	// 1. Superadmin enables + syncs the marketplace, offers the plugin and
	// configures a static sign-in client.
	enable := true
	rec := w.do(t, superadmin, "PATCH", "/api/plugins/admin/marketplaces/openai-curated?scope=platform", UpdateMarketplaceRequest{Enabled: &enable})
	expectStatus(t, rec, http.StatusOK, "enable openai-curated")
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("background sync did not finish")
	}
	rec = w.do(t, superadmin, "POST", "/api/plugins/admin/marketplaces/openai-curated/sync?scope=platform", nil)
	expectStatus(t, rec, http.StatusOK, "sync openai-curated")
	key := "linear@openai-curated"
	if r, _ := w.platform.GetPlugin(ctx, key); r == nil || r.Status != store.PluginStatusOK {
		t.Fatalf("plugin record = %+v", r)
	}
	rec = w.do(t, superadmin, "PUT", "/api/plugins/admin/catalog/"+keyPath(key)+"/availability?scope=platform", map[string]string{"availability": "available"})
	expectStatus(t, rec, http.StatusOK, "available")
	rec = w.do(t, superadmin, "PUT", "/api/plugins/admin/catalog/"+keyPath(key)+"/oauth/linear?scope=platform", map[string]any{
		"mode": "static", "client_id": "admin-client-id", "client_secret": "admin-client-secret", "scopes": []string{"read"},
	})
	expectStatus(t, rec, http.StatusOK, "put sign-in settings")
	if strings.Contains(rec.Body.String(), "admin-client-secret") {
		t.Fatal("sign-in settings response leaks the client secret")
	}

	// 2. U enables: sign-in is required.
	rec = w.do(t, org1User, "POST", "/api/plugins/"+keyPath(key)+"/enable", nil)
	expectStatus(t, rec, http.StatusOK, "enable")
	if st := decodeState(t, rec); st.State != service.StateNeedsSetup || st.Reason != service.ReasonSignInRequired || len(st.SignIn) != 1 || st.SignIn[0] != "linear" {
		t.Fatalf("enable = %+v", st)
	}

	// 3. Start uses the admin client (no dynamic registration).
	s := startPluginOAuth(t, w, org1User, key)
	au, _ := url.Parse(s.AuthorizeURL)
	if au.Query().Get("client_id") != "admin-client-id" || au.Query().Get("code_challenge") == "" {
		t.Fatalf("authorize url = %s", s.AuthorizeURL)
	}
	if p.Registered != 0 {
		t.Fatalf("registered = %d, want 0", p.Registered)
	}

	// 4/5. Provider issues a code; complete enables the plugin.
	code, state, err := p.Approve(s.AuthorizeURL)
	if err != nil {
		t.Fatal(err)
	}
	rec = w.do(t, org1User, "POST", "/api/plugins/"+keyPath(key)+"/oauth/complete", PluginOAuthCompleteRequest{State: state, Code: code})
	expectStatus(t, rec, http.StatusOK, "complete")
	if st := decodeState(t, rec); st.State != service.StateEnabled || len(st.SignIn) != 0 {
		t.Fatalf("complete = %+v", st)
	}
	if strings.Contains(rec.Body.String(), "admin-client-secret") {
		t.Fatal("complete response leaks the client secret")
	}

	// 6. U's runtime mounts the server with their own credential.
	credName := PluginOAuthCredentialName(key, "linear")
	cred := w.creds[org1User.ID].Get(ctx, credName)
	if cred == nil || cred.Type != store.CredOAuthAuthCode || cred.AccessToken == "" || cred.ClientID != "admin-client-id" {
		t.Fatalf("credential = %+v", cred)
	}
	build := func(u *PlatformUser) *service.Contributions {
		t.Helper()
		c, err := service.BuildContributions(ctx, w.services(u), service.RuntimeOptions{SandboxEnabled: true, Cache: cache, UserID: u.ID})
		if err != nil {
			t.Fatalf("build contributions for %s: %v", u.ID, err)
		}
		return c
	}
	srvName := service.ServerName("linear", "linear")
	c := build(org1User)
	srv, ok := c.MCPServers[srvName]
	if !ok {
		t.Fatalf("U servers = %v, want %s", c.MCPServers, srvName)
	}
	if srv.URL != p.MCPURL() || srv.Transport != "streamableHTTP" || srv.Env["Authorization"] != "Bearer {{CREDENTIAL:"+credName+":token}}" {
		t.Fatalf("%s = %+v", srvName, srv)
	}
	if c.ServerPlugin[srvName] != key {
		t.Fatalf("server plugin = %q", c.ServerPlugin[srvName])
	}

	// 7. V has neither the credential nor the server.
	if c := build(org1User2); len(c.MCPServers) != 0 {
		t.Fatalf("V servers = %v", c.MCPServers)
	}
	if w.creds[org1User2.ID].Get(ctx, credName) != nil {
		t.Fatal("V must not have U's credential")
	}

	// 8. U disconnects: the server and the tokens are gone.
	rec = w.do(t, org1User, "DELETE", "/api/plugins/"+keyPath(key)+"/oauth/linear", nil)
	expectStatus(t, rec, http.StatusOK, "disconnect")
	if st := decodeState(t, rec); st.State != service.StateNeedsSetup || st.Reason != service.ReasonSignInRequired {
		t.Fatalf("disconnect = %+v", st)
	}
	if w.creds[org1User.ID].Get(ctx, credName) != nil {
		t.Fatal("disconnect must remove the credential")
	}
	if c := build(org1User); len(c.MCPServers) != 0 {
		t.Fatalf("U servers after disconnect = %v", c.MCPServers)
	}

	// The admin view reports a secret is set without returning it.
	var cfg PluginOAuthConfigResponse
	rec = w.do(t, superadmin, "GET", "/api/plugins/admin/catalog/"+keyPath(key)+"/oauth?scope=platform", nil)
	expectStatus(t, rec, http.StatusOK, "get sign-in settings")
	if err := json.Unmarshal(rec.Body.Bytes(), &cfg); err != nil || len(cfg.Servers) != 1 || !cfg.Servers[0].HasSecret || strings.Contains(rec.Body.String(), "admin-client-secret") {
		t.Fatalf("sign-in settings = %s (%v)", rec.Body.String(), err)
	}
}
