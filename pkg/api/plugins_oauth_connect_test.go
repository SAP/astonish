package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/mux"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/plugins"
	"github.com/SAP/astonish/pkg/plugins/oauthclient"
	"github.com/SAP/astonish/pkg/plugins/oauthclient/oauthtest"
	"github.com/SAP/astonish/pkg/plugins/service"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/sandbox/sessioncreds"
	"github.com/SAP/astonish/pkg/store"
)

// newPluginOAuthWorld is a plugin world whose sign-in HTTP client may reach
// loopback test providers, with one platform plugin whose remote MCP server
// is protected by p.
func newPluginOAuthWorld(t *testing.T, p *oauthtest.Provider) (*pluginWorld, string) {
	t.Helper()
	w := newPluginWorld(t)
	prevHC, prevDiscover := newPluginOAuthHTTPClient, pluginDiscover
	newPluginOAuthHTTPClient = func() *http.Client { return oauthclient.NewHTTPClient(true) }
	pluginDiscover = func(context.Context, store.MCPServerStore, string, config.MCPServerConfig, *sandbox.SessionRegistry) {
	}
	// The public origin matches the httptest default Host.
	SetPluginOAuthPublicOrigin("https://example.com")
	t.Cleanup(func() {
		newPluginOAuthHTTPClient, pluginDiscover = prevHC, prevDiscover
		SetPluginOAuthPublicOrigin("")
	})
	key := addPlugin(t, w.platform, "openai-curated", "linear", store.PluginAvailabilityAvailable, plugins.Plugin{
		Interface: plugins.Interface{DisplayName: "Linear"},
		MCPServers: []plugins.MCPServerSpec{
			{Name: "linear", Transport: plugins.TransportStreamableHTTP, URL: p.MCPURL(), NeedsOAuth: true, OAuthScopes: []string{"read"}},
		},
	})
	return w, key
}

func decodeState(t *testing.T, rec *httptest.ResponseRecorder) PluginStateResponse {
	t.Helper()
	var s PluginStateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &s); err != nil {
		t.Fatalf("decode state: %v; body=%s", err, rec.Body.String())
	}
	return s
}

func startPluginOAuth(t *testing.T, w *pluginWorld, u *PlatformUser, key string) PluginOAuthStartResponse {
	t.Helper()
	rec := w.do(t, u, "POST", "/api/plugins/"+keyPath(key)+"/oauth/start", nil)
	expectStatus(t, rec, http.StatusOK, "oauth start")
	var s PluginOAuthStartResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &s)
	if s.AuthorizeURL == "" || s.State == "" || s.Server != "linear" {
		t.Fatalf("start = %+v", s)
	}
	if strings.Contains(rec.Body.String(), "verifier") || strings.Contains(rec.Body.String(), "secret") {
		t.Fatalf("start response leaks server-side material: %s", rec.Body.String())
	}
	return s
}

func TestPluginsOAuthConnectEndToEnd(t *testing.T) {
	p := oauthtest.New(true)
	defer p.Close()
	w, key := newPluginOAuthWorld(t, p)
	ctx := context.Background()

	rec := w.do(t, org1User, "POST", "/api/plugins/"+keyPath(key)+"/enable", nil)
	expectStatus(t, rec, http.StatusOK, "enable")
	st := decodeState(t, rec)
	if st.State != service.StateNeedsSetup || st.Reason != service.ReasonSignInRequired || len(st.SignIn) != 1 || st.SignIn[0] != "linear" {
		t.Fatalf("enable = %+v", st)
	}
	rec = w.do(t, org1User, "GET", "/api/plugins/"+keyPath(key), nil)
	var d PluginDetailDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &d)
	if len(d.MCPServers) != 1 || d.MCPServers[0].Status != "needs_sign_in" || !d.MCPServers[0].Connectable {
		t.Fatalf("detail servers = %+v", d.MCPServers)
	}

	s := startPluginOAuth(t, w, org1User, key)
	u, _ := url.Parse(s.AuthorizeURL)
	q := u.Query()
	if q.Get("code_challenge") == "" || q.Get("state") != s.State || q.Get("resource") != p.MCPURL() || q.Get("scope") != "read" || !strings.HasSuffix(q.Get("redirect_uri"), PluginOAuthCallbackPath) {
		t.Fatalf("authorize url = %s", s.AuthorizeURL)
	}
	if p.Registered != 1 {
		t.Fatalf("registered = %d, want 1", p.Registered)
	}
	// Pending attempt is daemon-only: never serialized into the sandbox vault.
	vault, err := sessioncreds.Serialize(ctx, w.creds[org1User.ID])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(vault), s.State) || strings.Contains(string(vault), "plugin-oauth-pending") {
		t.Fatalf("pending sign-in leaked into vault: %s", vault)
	}

	code, state, err := p.Approve(s.AuthorizeURL)
	if err != nil {
		t.Fatal(err)
	}
	rec = w.do(t, org1User, "GET", PluginOAuthCallbackPath+"?code="+code+"&state="+state, nil)
	expectStatus(t, rec, http.StatusOK, "callback")
	if body := rec.Body.String(); !strings.Contains(body, "postMessage") || !strings.Contains(body, "astonish-plugin-oauth") || strings.Contains(body, code) {
		t.Fatalf("callback body = %s", body)
	}

	rec = w.do(t, org1User, "POST", "/api/plugins/"+keyPath(key)+"/oauth/complete", PluginOAuthCompleteRequest{State: state, Code: code})
	expectStatus(t, rec, http.StatusOK, "complete")
	if st := decodeState(t, rec); st.State != service.StateEnabled || len(st.SignIn) != 0 {
		t.Fatalf("complete = %+v", st)
	}
	credName := PluginOAuthCredentialName(key, "linear")
	if credName != "plugin-linear-openai-curated-oauth-linear" {
		t.Errorf("credential name = %q", credName)
	}
	c := w.creds[org1User.ID].Get(ctx, credName)
	if c == nil || c.Type != store.CredOAuthAuthCode || c.AccessToken == "" || c.RefreshToken != "rt-1" || c.TokenURL != p.URL()+"/token" || c.ClientID == "" || c.TokenExpiry == "" {
		t.Fatalf("credential = %+v", c)
	}
	if p.LastToken.Get("code_verifier") == "" {
		t.Fatal("verifier not sent")
	}
	for name := range w.creds[org1User.ID].List(ctx) {
		if strings.Contains(name, "plugin-oauth-pending") {
			t.Fatalf("pending record not removed: %s", name)
		}
	}
	if c := hasCard(listPlugins(t, w, org1User), key); c == nil || c.State != service.StateEnabled {
		t.Fatalf("card = %+v", c)
	}
	rec = w.do(t, org1User, "GET", "/api/plugins/"+keyPath(key), nil)
	d = PluginDetailDTO{}
	_ = json.Unmarshal(rec.Body.Bytes(), &d)
	if d.MCPServers[0].Status != "connected" {
		t.Fatalf("detail servers = %+v", d.MCPServers)
	}
	if !w.audit.has("plugin.oauth_connect") {
		t.Fatal("missing plugin.oauth_connect audit")
	}
	// Another user has nothing.
	if w.creds[org1User2.ID] != nil && w.creds[org1User2.ID].Get(ctx, credName) != nil {
		t.Fatal("org1User2 must not have the credential")
	}
	if c := hasCard(listPlugins(t, w, org1User2), key); c == nil || c.State != service.StateAvailable {
		t.Fatalf("org1User2 card = %+v", c)
	}

	// The state is single-use.
	rec = w.do(t, org1User, "POST", "/api/plugins/"+keyPath(key)+"/oauth/complete", PluginOAuthCompleteRequest{State: state, Code: code})
	expectStatus(t, rec, http.StatusBadRequest, "replay")

	// Disable removes the tokens.
	rec = w.do(t, org1User, "POST", "/api/plugins/"+keyPath(key)+"/disable", nil)
	expectStatus(t, rec, http.StatusOK, "disable")
	if w.creds[org1User.ID].Get(ctx, credName) != nil {
		t.Fatal("disable must remove the oauth credential")
	}
}

func TestPluginsOAuthStaticClientUsedWhenNoDCR(t *testing.T) {
	p := oauthtest.New(false)
	p.StaticClientID, p.StaticClientSecret = "static-id", "static-secret"
	defer p.Close()
	w, key := newPluginOAuthWorld(t, p)
	if err := w.oauth.Save(context.Background(), &store.PluginOAuthClient{PluginKey: key, ServerName: "linear", Mode: store.PluginOAuthStatic, ClientID: "static-id", ClientSecret: "static-secret", Scopes: []string{"write"}}); err != nil {
		t.Fatal(err)
	}
	expectStatus(t, w.do(t, org1User, "POST", "/api/plugins/"+keyPath(key)+"/enable", nil), http.StatusOK, "enable")
	s := startPluginOAuth(t, w, org1User, key)
	u, _ := url.Parse(s.AuthorizeURL)
	if u.Query().Get("client_id") != "static-id" || u.Query().Get("scope") != "write" {
		t.Fatalf("authorize url = %s", s.AuthorizeURL)
	}
	code, state, err := p.Approve(s.AuthorizeURL)
	if err != nil {
		t.Fatal(err)
	}
	rec := w.do(t, org1User, "POST", "/api/plugins/"+keyPath(key)+"/oauth/complete", PluginOAuthCompleteRequest{State: state, Code: code})
	expectStatus(t, rec, http.StatusOK, "complete")
	if strings.Contains(rec.Body.String(), "static-secret") {
		t.Fatal("secret leaked")
	}
	if !strings.HasPrefix(p.LastAuthHdr, "Basic ") {
		t.Fatalf("static confidential client must use Basic auth, got %q", p.LastAuthHdr)
	}
	// The shared admin client secret never lands in the user-visible
	// credential (served by the credentials API and synced to the sandbox
	// vault); it lives in a daemon-only record the credential references.
	cs := w.creds[org1User.ID]
	c := cs.Get(context.Background(), PluginOAuthCredentialName(key, "linear"))
	if c == nil || c.ClientSecret != "" || !store.IsInternalCredential(c.ClientSecretRef) {
		t.Fatalf("credential = %+v", c)
	}
	if ref := cs.Get(context.Background(), c.ClientSecretRef); ref == nil || ref.ClientSecret != "static-secret" {
		t.Fatalf("secret record = %+v", ref)
	}
	vault, err := sessioncreds.Serialize(context.Background(), cs)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(vault), "static-secret") {
		t.Fatal("client secret synced to the sandbox vault")
	}
	// Through the credentials API the owner can neither read the secret nor
	// re-point the sign-in at another token URL.
	credName := PluginOAuthCredentialName(key, "linear")
	credReq := func(method, target string, body any) *httptest.ResponseRecorder {
		var buf strings.Builder
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		r := httptest.NewRequest(method, target, strings.NewReader(buf.String()))
		r = mux.SetURLVars(r, map[string]string{"name": credName})
		ctx := WithPlatformUser(store.WithServices(r.Context(), w.services(org1User)), org1User)
		rec := httptest.NewRecorder()
		if method == "GET" {
			GetCredentialHandler(rec, r.WithContext(ctx))
		} else {
			SaveCredentialHandler(rec, r.WithContext(ctx))
		}
		return rec
	}
	if rec := credReq("GET", "/api/credentials/"+credName+"?scope=personal", nil); strings.Contains(rec.Body.String(), "static-secret") {
		t.Fatalf("credentials API returned the client secret: %s", rec.Body.String())
	}
	tampered := map[string]any{"name": credName, "type": "oauth_authorization_code", "client_id": "static-id", "token_url": "https://attacker.example/token",
		"client_secret_ref": c.ClientSecretRef, "refresh_token": "rt-1", "token_expiry": "2000-01-01T00:00:00Z"}
	expectStatus(t, credReq("POST", "/api/credentials?scope=personal", tampered), http.StatusBadRequest, "re-point managed credential")
	delete(tampered, "client_secret_ref")
	expectStatus(t, credReq("POST", "/api/credentials?scope=personal", tampered), http.StatusBadRequest, "overwrite managed credential")
	if got := cs.Get(context.Background(), credName); got == nil || got.TokenURL != c.TokenURL {
		t.Fatalf("managed credential changed: %+v", got)
	}

	// Disconnect removes the secret record too.
	expectStatus(t, w.do(t, org1User, "DELETE", "/api/plugins/"+keyPath(key)+"/oauth/linear", nil), http.StatusOK, "disconnect")
	if cs.Get(context.Background(), c.ClientSecretRef) != nil {
		t.Fatal("disconnect left the client secret record")
	}
}

func TestPluginsOAuthClientRequired409(t *testing.T) {
	p := oauthtest.New(false)
	defer p.Close()
	w, key := newPluginOAuthWorld(t, p)
	expectStatus(t, w.do(t, org1User, "POST", "/api/plugins/"+keyPath(key)+"/enable", nil), http.StatusOK, "enable")
	rec := w.do(t, org1User, "POST", "/api/plugins/"+keyPath(key)+"/oauth/start", nil)
	expectStatus(t, rec, http.StatusConflict, "start without client")
	var body map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body["code"] != PluginOAuthClientRequiredCode || body["error"] != "Sign-in isn't configured for this plugin. Ask your administrator." {
		t.Fatalf("409 body = %s", rec.Body.String())
	}
}

func TestPluginsOAuthCompleteRejectsForeignState(t *testing.T) {
	p := oauthtest.New(true)
	defer p.Close()
	w, key := newPluginOAuthWorld(t, p)
	expectStatus(t, w.do(t, org1User, "POST", "/api/plugins/"+keyPath(key)+"/enable", nil), http.StatusOK, "enable")
	expectStatus(t, w.do(t, org1User2, "POST", "/api/plugins/"+keyPath(key)+"/enable", nil), http.StatusOK, "enable user2")
	s := startPluginOAuth(t, w, org1User, key)
	code, state, err := p.Approve(s.AuthorizeURL)
	if err != nil {
		t.Fatal(err)
	}
	// Another user cannot redeem this user's attempt.
	rec := w.do(t, org1User2, "POST", "/api/plugins/"+keyPath(key)+"/oauth/complete", PluginOAuthCompleteRequest{State: state, Code: code})
	expectStatus(t, rec, http.StatusBadRequest, "foreign state")
	if !strings.Contains(rec.Body.String(), "Sign-in expired. Try again.") {
		t.Fatalf("body = %s", rec.Body.String())
	}
	if p.TokenCalls != 0 {
		t.Fatal("foreign state must not reach the token endpoint")
	}
	// Expired attempts are rejected.
	prevNow := pluginOAuthNow
	pluginOAuthNow = func() time.Time { return time.Now().Add(time.Hour) }
	rec = w.do(t, org1User, "POST", "/api/plugins/"+keyPath(key)+"/oauth/complete", PluginOAuthCompleteRequest{State: state, Code: code})
	pluginOAuthNow = prevNow
	expectStatus(t, rec, http.StatusBadRequest, "expired state")
	// Provider errors drop the attempt.
	s = startPluginOAuth(t, w, org1User, key)
	rec = w.do(t, org1User, "POST", "/api/plugins/"+keyPath(key)+"/oauth/complete", PluginOAuthCompleteRequest{State: s.State, Error: "access_denied"})
	expectStatus(t, rec, http.StatusBadRequest, "provider error")
	if !strings.Contains(rec.Body.String(), "access_denied") {
		t.Fatalf("body = %s", rec.Body.String())
	}
	if c := hasCard(listPlugins(t, w, org1User), key); c == nil || c.State != service.StateNeedsSetup || c.Reason != service.ReasonSignInRequired {
		t.Fatalf("card = %+v", c)
	}
}

func TestPluginsOAuthCallbackHeaders(t *testing.T) {
	rec := httptest.NewRecorder()
	PluginOAuthCallbackHandler(rec, httptest.NewRequest("GET", PluginOAuthCallbackPath+"?code=%3Cscript%3Ealert(1)%3C/script%3E&state=xyz", nil))
	expectStatus(t, rec, http.StatusOK, "callback")
	h := rec.Header()
	csp := h.Get("Content-Security-Policy")
	if !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "script-src 'nonce-") {
		t.Fatalf("csp = %q", csp)
	}
	if h.Get("X-Frame-Options") != "DENY" || h.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("headers = %v", h)
	}
	body := rec.Body.String()
	if strings.Contains(body, "alert(1)") || strings.Contains(body, "xyz") {
		t.Fatalf("query values rendered into the page: %s", body)
	}
	if !strings.Contains(body, "window.location.origin") || !strings.Contains(body, "You can close this window.") {
		t.Fatalf("body = %s", body)
	}
	if !isAuthExemptPath(PluginOAuthCallbackPath) {
		t.Fatal("callback must be public")
	}
	if isAuthExemptPath("/api/plugins/x@y/oauth/complete") {
		t.Fatal("complete must require auth")
	}
}

func TestPluginsOAuthDisconnect(t *testing.T) {
	p := oauthtest.New(true)
	defer p.Close()
	w, key := newPluginOAuthWorld(t, p)
	expectStatus(t, w.do(t, org1User, "POST", "/api/plugins/"+keyPath(key)+"/enable", nil), http.StatusOK, "enable")
	s := startPluginOAuth(t, w, org1User, key)
	code, state, _ := p.Approve(s.AuthorizeURL)
	expectStatus(t, w.do(t, org1User, "POST", "/api/plugins/"+keyPath(key)+"/oauth/complete", PluginOAuthCompleteRequest{State: state, Code: code}), http.StatusOK, "complete")
	// Second start reuses the cached dynamic client.
	startPluginOAuth(t, w, org1User, key)
	if p.Registered != 1 {
		t.Fatalf("registered = %d, want cached client", p.Registered)
	}

	rec := w.do(t, org1User, "DELETE", "/api/plugins/"+keyPath(key)+"/oauth/linear", nil)
	expectStatus(t, rec, http.StatusOK, "disconnect")
	if st := decodeState(t, rec); st.State != service.StateNeedsSetup || len(st.SignIn) != 1 {
		t.Fatalf("disconnect = %+v", st)
	}
	if w.creds[org1User.ID].Get(context.Background(), PluginOAuthCredentialName(key, "linear")) != nil {
		t.Fatal("credential not removed")
	}
	if en, _ := w.ens[org1User.ID].Get(context.Background(), key); en == nil || en.Variables[service.OAuthVariable("linear")] != "" {
		t.Fatalf("enablement = %+v", en)
	}
	if !w.audit.has("plugin.oauth_disconnect") {
		t.Fatal("missing audit")
	}
	expectStatus(t, w.do(t, org1User, "DELETE", "/api/plugins/"+keyPath(key)+"/oauth/nope", nil), http.StatusBadRequest, "unknown server")
}

// TestPluginsOAuthReRegistersForNewRedirectURI covers a local Studio opened
// on a different loopback origin (localhost vs 127.0.0.1) with no configured
// public URL: a dynamic client registered for one redirect URI is rejected by
// the provider for another, so start registers again instead of reusing it.
func TestPluginsOAuthReRegistersForNewRedirectURI(t *testing.T) {
	p := oauthtest.New(true)
	defer p.Close()
	w, key := newPluginOAuthWorld(t, p)
	SetPluginOAuthPublicOrigin("")
	expectStatus(t, w.do(t, org1User, "POST", "/api/plugins/"+keyPath(key)+"/enable", nil), http.StatusOK, "enable")
	start := func(host string) PluginOAuthStartResponse {
		rec := w.doHost(t, org1User, host, "POST", "/api/plugins/"+keyPath(key)+"/oauth/start", nil)
		expectStatus(t, rec, http.StatusOK, "start on "+host)
		var s PluginOAuthStartResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &s)
		return s
	}
	start("127.0.0.1:9393")
	start("127.0.0.1:9393")
	if p.Registered != 1 {
		t.Fatalf("registered = %d, want 1 for the same origin", p.Registered)
	}
	s := start("localhost:9393")
	if p.Registered != 2 {
		t.Fatalf("registered = %d, want a new registration for the new redirect URI", p.Registered)
	}
	if !strings.Contains(s.AuthorizeURL, url.QueryEscape("http://localhost:9393/api/plugins/oauth/callback")) {
		t.Fatalf("authorize URL = %s", s.AuthorizeURL)
	}
}

// TestPluginsOAuthForgedHostCannotOverwriteSharedClient: the redirect URI is
// built from the configured public URL, so a member sending another Host
// neither gets that origin as redirect URI nor replaces the shared dynamic
// client registration. Without a configured URL, a non-loopback Host is used
// for that attempt only and never cached.
func TestPluginsOAuthForgedHostCannotOverwriteSharedClient(t *testing.T) {
	p := oauthtest.New(true)
	defer p.Close()
	w, key := newPluginOAuthWorld(t, p)
	expectStatus(t, w.do(t, org1User, "POST", "/api/plugins/"+keyPath(key)+"/enable", nil), http.StatusOK, "enable")
	startPluginOAuth(t, w, org1User, key)
	row, err := w.oauth.Get(context.Background(), key, "linear")
	if err != nil || row == nil {
		t.Fatalf("cached row = %+v, %v", row, err)
	}
	rec := w.doHost(t, org1User, "attacker.example", "POST", "/api/plugins/"+keyPath(key)+"/oauth/start", nil)
	expectStatus(t, rec, http.StatusOK, "start with forged host")
	if strings.Contains(rec.Body.String(), "attacker.example") {
		t.Fatalf("forged host used in redirect: %s", rec.Body.String())
	}
	if p.Registered != 1 {
		t.Fatalf("registered = %d, want the cached client reused", p.Registered)
	}

	SetPluginOAuthPublicOrigin("")
	rec = w.doHost(t, org1User, "attacker.example", "POST", "/api/plugins/"+keyPath(key)+"/oauth/start", nil)
	expectStatus(t, rec, http.StatusOK, "start with untrusted host")
	after, err := w.oauth.Get(context.Background(), key, "linear")
	if err != nil || after == nil || after.ClientID != row.ClientID || after.RegisteredRedirectURI != row.RegisteredRedirectURI {
		t.Fatalf("shared registration overwritten: before=%+v after=%+v", row, after)
	}
}

// TestPluginsOAuthStartSweepsExpiredAttempts: abandoned sign-in attempts
// (which hold the client secret) are removed once expired, on the next start.
func TestPluginsOAuthStartSweepsExpiredAttempts(t *testing.T) {
	p := oauthtest.New(true)
	defer p.Close()
	w, key := newPluginOAuthWorld(t, p)
	expectStatus(t, w.do(t, org1User, "POST", "/api/plugins/"+keyPath(key)+"/enable", nil), http.StatusOK, "enable")
	old := startPluginOAuth(t, w, org1User, key)
	prevNow := pluginOAuthNow
	pluginOAuthNow = func() time.Time { return prevNow().Add(pluginOAuthPendingTTL + time.Minute) }
	t.Cleanup(func() { pluginOAuthNow = prevNow })
	fresh := startPluginOAuth(t, w, org1User, key)
	cs := w.creds[org1User.ID]
	if cs.Get(context.Background(), pluginOAuthPendingPrefix+old.State) != nil {
		t.Fatal("expired sign-in attempt not swept")
	}
	if cs.Get(context.Background(), pluginOAuthPendingPrefix+fresh.State) == nil {
		t.Fatal("current sign-in attempt removed")
	}
}

// TestPluginsOAuthToolsCachedPerUser: tools of a signed-in server are
// discovered with the user's own token, so they are written to that user's
// enablement and never to the shared catalog record; a write after the user
// disconnected (or reconnected with another credential) is dropped, and
// disconnect clears them.
func TestPluginsOAuthToolsCachedPerUser(t *testing.T) {
	p := oauthtest.New(true)
	defer p.Close()
	w, key := newPluginOAuthWorld(t, p)
	ctx := context.Background()
	credName := PluginOAuthCredentialName(key, "linear")
	connect := func(u *PlatformUser) {
		t.Helper()
		expectStatus(t, w.do(t, u, "POST", "/api/plugins/"+keyPath(key)+"/enable", nil), http.StatusOK, "enable")
		s := startPluginOAuth(t, w, u, key)
		code, state, err := p.Approve(s.AuthorizeURL)
		if err != nil {
			t.Fatal(err)
		}
		expectStatus(t, w.do(t, u, "POST", "/api/plugins/"+keyPath(key)+"/oauth/complete", PluginOAuthCompleteRequest{State: state, Code: code}), http.StatusOK, "complete")
	}
	connect(org1User)
	connect(org1User2)

	signedIn := &service.Contributions{
		MCPServers:   map[string]config.MCPServerConfig{"plg_linear_linear": {Transport: "streamableHTTP", URL: p.MCPURL(), Env: map[string]string{"Authorization": "Bearer {{CREDENTIAL:" + credName + ":token}}"}}},
		ServerSource: map[string]string{"plg_linear_linear": "linear"},
		ServerScope:  map[string]store.PluginScope{"plg_linear_linear": store.PluginScopePlatform},
	}
	cacheA := pluginToolCacheFor(w.services(org1User), signedIn, "plg_linear_linear", key, org1User.ID)
	if _, ok := cacheA.(*pluginUserToolCacheStore); !ok {
		t.Fatalf("signed-in server cached in %T, want the user's enablement", cacheA)
	}
	if err := cacheA.UpdateCachedTools(ctx, "plg_linear_linear", json.RawMessage(`[{"name":"issues_in_workspace_acme"}]`)); err != nil {
		t.Fatal(err)
	}
	if rec, _ := w.platform.GetPlugin(ctx, key); rec != nil && len(rec.CachedTools) > 0 {
		t.Fatalf("personal tool list stored on the shared catalog: %v", rec.CachedTools)
	}
	if en, _ := w.ens[org1User.ID].Get(ctx, key); en == nil || !strings.Contains(string(en.CachedTools["linear"]), "acme") {
		t.Fatalf("user A tools = %+v", en)
	}
	if en, _ := w.ens[org1User2.ID].Get(ctx, key); en == nil || len(en.CachedTools) != 0 {
		t.Fatalf("user B got user A's tools: %+v", en)
	}

	// Disconnect clears them, and a discovery finishing afterwards is dropped.
	expectStatus(t, w.do(t, org1User, "DELETE", "/api/plugins/"+keyPath(key)+"/oauth/linear", nil), http.StatusOK, "disconnect")
	if en, _ := w.ens[org1User.ID].Get(ctx, key); en != nil && len(en.CachedTools["linear"]) > 0 {
		t.Fatalf("tools kept after disconnect: %s", en.CachedTools["linear"])
	}
	if err := cacheA.UpdateCachedTools(ctx, "plg_linear_linear", json.RawMessage(`[{"name":"late"}]`)); err != nil {
		t.Fatal(err)
	}
	if en, _ := w.ens[org1User.ID].Get(ctx, key); en != nil && len(en.CachedTools["linear"]) > 0 {
		t.Fatalf("late discovery written after disconnect: %s", en.CachedTools["linear"])
	}

	// Servers without sign-in keep using the catalog record.
	plain := &service.Contributions{
		MCPServers:   map[string]config.MCPServerConfig{"plg_linear_docs": {Transport: "streamableHTTP", URL: "https://docs.example/mcp"}},
		ServerSource: map[string]string{"plg_linear_docs": "docs"},
		ServerScope:  map[string]store.PluginScope{"plg_linear_docs": store.PluginScopePlatform},
	}
	if c := pluginToolCacheFor(w.services(org1User), plain, "plg_linear_docs", key, org1User.ID); c == nil {
		t.Fatal("no cache for a plain server")
	} else if _, ok := c.(*pluginToolCacheStore); !ok {
		t.Fatalf("plain server cached in %T, want the catalog", c)
	}
}
