package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/plugins"
	"github.com/SAP/astonish/pkg/store"
)

// oauthPlugin declares one OAuth MCP server ("linear"), one plain remote
// server and one header-based server (neither is an OAuth server).
func oauthPlugin() plugins.Plugin {
	return plugins.Plugin{MCPServers: []plugins.MCPServerSpec{
		{Name: "linear", Transport: plugins.TransportStreamableHTTP, URL: "https://mcp.linear.app/mcp",
			NeedsOAuth: true, OAuthResource: "https://mcp.linear.app", OAuthScopes: []string{"read"}},
		{Name: "plain", Transport: plugins.TransportStreamableHTTP, URL: "https://plain.example/mcp"},
		{Name: "hdr", Transport: plugins.TransportStreamableHTTP, URL: "https://h.example/mcp", NeedsOAuth: true, HasHeaders: true},
	}}
}

func decodeOAuthConfig(t *testing.T, rec interface{ Bytes() []byte }) PluginOAuthConfigResponse {
	t.Helper()
	var resp PluginOAuthConfigResponse
	if err := json.Unmarshal(rec.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestPluginsOAuthConfigSuperadminRoundTrip(t *testing.T) {
	w := newPluginWorld(t)
	key := addPlugin(t, w.platform, "openai-curated", "linear", store.PluginAvailabilityAvailable, oauthPlugin())
	base := "/api/plugins/admin/catalog/" + keyPath(key) + "/oauth"

	rec := w.do(t, superadmin, "GET", base+"?scope=platform", nil)
	expectStatus(t, rec, http.StatusOK, "get empty")
	resp := decodeOAuthConfig(t, rec.Body)
	if resp.RedirectURI != "https://example.com"+PluginOAuthCallbackPath {
		t.Errorf("redirect_uri = %q", resp.RedirectURI)
	}
	if len(resp.Servers) != 1 || resp.Servers[0].Server != "linear" || resp.Servers[0].Mode != store.PluginOAuthDynamic ||
		resp.Servers[0].Resource != "https://mcp.linear.app" || strings.Join(resp.Servers[0].DeclaredScopes, ",") != "read" {
		t.Fatalf("servers = %+v", resp.Servers)
	}

	const secret = "super-secret-value-123"
	rec = w.do(t, superadmin, "PUT", base+"/linear?scope=platform", map[string]any{
		"mode": "static", "client_id": "cid-1", "client_secret": secret,
		"authorize_url": "https://linear.app/oauth/authorize", "token_url": "https://api.linear.app/oauth/token",
		"scopes": []string{"read", "write read"},
	})
	expectStatus(t, rec, http.StatusOK, "put")
	if strings.Contains(rec.Body.String(), secret) {
		t.Fatal("PUT response leaks the client secret")
	}

	rec = w.do(t, superadmin, "GET", base+"?scope=platform", nil)
	expectStatus(t, rec, http.StatusOK, "get")
	if strings.Contains(rec.Body.String(), secret) {
		t.Fatal("GET response leaks the client secret")
	}
	s := decodeOAuthConfig(t, rec.Body).Servers[0]
	if s.Mode != store.PluginOAuthStatic || s.ClientID != "cid-1" || !s.HasSecret ||
		s.TokenURL != "https://api.linear.app/oauth/token" || strings.Join(s.Scopes, ",") != "read,write" || s.UpdatedBy != superadmin.ID {
		t.Fatalf("server config = %+v", s)
	}
	if got, _ := w.oauth.Get(context.Background(), key, "linear"); got == nil || got.ClientSecret != secret {
		t.Fatalf("stored config = %+v", got)
	}
	if !w.audit.has("plugin.oauth_config") {
		t.Error("sign-in settings change must be audited")
	}
	for _, e := range w.audit.entries {
		if b, _ := json.Marshal(e); strings.Contains(string(b), secret) {
			t.Fatal("audit entry leaks the client secret")
		}
	}

	// Validation.
	rec = w.do(t, superadmin, "PUT", base+"/linear?scope=platform", map[string]any{"mode": "static"})
	expectStatus(t, rec, http.StatusBadRequest, "static without client_id")
	rec = w.do(t, superadmin, "PUT", base+"/linear?scope=platform", map[string]any{"mode": "dynamic", "token_url": "http://evil.example/token"})
	expectStatus(t, rec, http.StatusBadRequest, "non-https token url")
	rec = w.do(t, superadmin, "PUT", base+"/linear?scope=platform", map[string]any{"mode": "dynamic", "token_url": "http://127.0.0.1:8080/token"})
	expectStatus(t, rec, http.StatusOK, "loopback http token url")
	rec = w.do(t, superadmin, "PUT", base+"/linear?scope=platform", map[string]any{"mode": "bogus"})
	expectStatus(t, rec, http.StatusBadRequest, "bad mode")

	// Delete.
	rec = w.do(t, superadmin, "DELETE", base+"/linear?scope=platform", nil)
	expectStatus(t, rec, http.StatusOK, "delete")
	if got, _ := w.oauth.Get(context.Background(), key, "linear"); got != nil {
		t.Fatalf("config after delete = %+v", got)
	}

	// Unknown plugin in this scope.
	rec = w.do(t, superadmin, "GET", "/api/plugins/admin/catalog/"+keyPath("nope@openai-curated")+"/oauth?scope=platform", nil)
	expectStatus(t, rec, http.StatusNotFound, "unknown plugin")
}

func TestPluginsOAuthConfigOrgAdminPlatformForbidden(t *testing.T) {
	w := newPluginWorld(t)
	platKey := addPlugin(t, w.platform, "openai-curated", "linear", store.PluginAvailabilityAvailable, oauthPlugin())
	orgKey := addPlugin(t, w.org("org1"), "acme", "linear", store.PluginAvailabilityAvailable, oauthPlugin())

	for _, c := range []struct{ method, target string }{
		{"GET", "/api/plugins/admin/catalog/" + keyPath(platKey) + "/oauth?scope=platform"},
		{"PUT", "/api/plugins/admin/catalog/" + keyPath(platKey) + "/oauth/linear?scope=platform"},
		{"DELETE", "/api/plugins/admin/catalog/" + keyPath(platKey) + "/oauth/linear?scope=platform"},
	} {
		rec := w.do(t, org1Admin, c.method, c.target, map[string]any{"mode": "static", "client_id": "x"})
		expectStatus(t, rec, http.StatusForbidden, c.method+" "+c.target)
	}
	if got, _ := w.oauth.List(context.Background(), platKey); len(got) != 0 {
		t.Fatalf("org admin changed platform settings: %+v", got)
	}

	// Org admin manages their own org's plugin.
	base := "/api/plugins/admin/catalog/" + keyPath(orgKey) + "/oauth"
	rec := w.do(t, org1Admin, "PUT", base+"/linear?scope=org", map[string]any{"mode": "static", "client_id": "org-cid", "client_secret": "org-secret"})
	expectStatus(t, rec, http.StatusOK, "org put")
	rec = w.do(t, org1Admin, "GET", base+"?scope=org", nil)
	expectStatus(t, rec, http.StatusOK, "org get")
	if strings.Contains(rec.Body.String(), "org-secret") {
		t.Fatal("org GET leaks the client secret")
	}
	if s := decodeOAuthConfig(t, rec.Body).Servers[0]; s.ClientID != "org-cid" || !s.HasSecret {
		t.Fatalf("org config = %+v", s)
	}
	if got, _ := w.oauth.Get(context.Background(), orgKey, "linear"); got != nil {
		t.Fatal("org config written to the platform store")
	}
	// Another org's admin does not see org1's plugin.
	rec = w.do(t, org2Admin, "GET", base+"?scope=org", nil)
	expectStatus(t, rec, http.StatusNotFound, "org2 admin on org1 plugin")
}

func TestPluginsOAuthConfigMemberForbidden(t *testing.T) {
	w := newPluginWorld(t)
	platKey := addPlugin(t, w.platform, "openai-curated", "linear", store.PluginAvailabilityAvailable, oauthPlugin())
	orgKey := addPlugin(t, w.org("org1"), "acme", "linear", store.PluginAvailabilityAvailable, oauthPlugin())
	for scope, key := range map[string]string{"platform": platKey, "org": orgKey} {
		for _, c := range []struct{ method, target string }{
			{"GET", "/api/plugins/admin/catalog/" + keyPath(key) + "/oauth"},
			{"PUT", "/api/plugins/admin/catalog/" + keyPath(key) + "/oauth/linear"},
			{"DELETE", "/api/plugins/admin/catalog/" + keyPath(key) + "/oauth/linear"},
		} {
			rec := w.do(t, org1User, c.method, c.target+"?scope="+scope, map[string]any{"mode": "dynamic"})
			expectStatus(t, rec, http.StatusForbidden, scope+" "+c.method+" "+c.target)
		}
	}
}

func TestPluginsOAuthConfigRejectsUnknownServer(t *testing.T) {
	w := newPluginWorld(t)
	key := addPlugin(t, w.platform, "openai-curated", "linear", store.PluginAvailabilityAvailable, oauthPlugin())
	base := "/api/plugins/admin/catalog/" + keyPath(key) + "/oauth/"
	for _, srv := range []string{"missing", "plain", "hdr"} {
		rec := w.do(t, superadmin, "PUT", base+srv+"?scope=platform", map[string]any{"mode": "dynamic"})
		expectStatus(t, rec, http.StatusBadRequest, "put "+srv)
		rec = w.do(t, superadmin, "DELETE", base+srv+"?scope=platform", nil)
		expectStatus(t, rec, http.StatusBadRequest, "delete "+srv)
	}
	if got, _ := w.oauth.List(context.Background(), key); len(got) != 0 {
		t.Fatalf("configs = %+v, want none", got)
	}
}

func TestPluginsOAuthConfigKeepAndClearSecret(t *testing.T) {
	w := newPluginWorld(t)
	ctx := context.Background()
	key := addPlugin(t, w.platform, "openai-curated", "linear", store.PluginAvailabilityAvailable, oauthPlugin())
	target := "/api/plugins/admin/catalog/" + keyPath(key) + "/oauth/linear?scope=platform"

	rec := w.do(t, superadmin, "PUT", target, map[string]any{"mode": "static", "client_id": "a", "client_secret": "s1"})
	expectStatus(t, rec, http.StatusOK, "set")

	// Omitted secret keeps the stored one.
	rec = w.do(t, superadmin, "PUT", target, map[string]any{"mode": "static", "client_id": "b"})
	expectStatus(t, rec, http.StatusOK, "keep")
	if got, _ := w.oauth.Get(ctx, key, "linear"); got == nil || got.ClientSecret != "s1" || got.ClientID != "b" {
		t.Fatalf("after keep = %+v", got)
	}
	// Empty secret also keeps it.
	rec = w.do(t, superadmin, "PUT", target, map[string]any{"mode": "static", "client_id": "b", "client_secret": ""})
	expectStatus(t, rec, http.StatusOK, "keep empty")
	if got, _ := w.oauth.Get(ctx, key, "linear"); got == nil || got.ClientSecret != "s1" {
		t.Fatalf("after empty = %+v", got)
	}
	// New secret replaces it.
	rec = w.do(t, superadmin, "PUT", target, map[string]any{"mode": "static", "client_id": "b", "client_secret": "s2"})
	expectStatus(t, rec, http.StatusOK, "replace")
	if got, _ := w.oauth.Get(ctx, key, "linear"); got == nil || got.ClientSecret != "s2" {
		t.Fatalf("after replace = %+v", got)
	}
	// clear_secret removes it.
	rec = w.do(t, superadmin, "PUT", target, map[string]any{"mode": "static", "client_id": "b", "clear_secret": true})
	expectStatus(t, rec, http.StatusOK, "clear")
	if got, _ := w.oauth.Get(ctx, key, "linear"); got == nil || got.ClientSecret != "" {
		t.Fatalf("after clear = %+v", got)
	}
	var dto PluginOAuthServerConfigDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &dto)
	if dto.HasSecret {
		t.Fatal("has_secret true after clear")
	}
}
