package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/mux"

	"github.com/SAP/astonish/pkg/githubclient"
	"github.com/SAP/astonish/pkg/plugins"
	"github.com/SAP/astonish/pkg/store"
)

// signInFakeGitHub is a GitHub whose token endpoint checks the code grant.
type signInFakeGitHub struct {
	mu        sync.Mutex
	srv       *httptest.Server
	last      url.Values
	exchanges int
	// challenge is the PKCE challenge the code was issued for.
	challenge string
	// scopes, when set, is sent as X-OAuth-Scopes on GET /user.
	scopes string
}

type signInEnv struct {
	gh     *signInFakeGitHub
	world  *pluginWorld
	router *mux.Router
	bodies []string
}

func newSignInEnv(t *testing.T) *signInEnv {
	t.Helper()
	gh := &signInFakeGitHub{}
	gh.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/oauth/access_token":
			_ = r.ParseForm()
			gh.mu.Lock()
			gh.last, gh.exchanges = r.PostForm, gh.exchanges+1
			ch := gh.challenge
			gh.mu.Unlock()
			sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
			if r.PostForm.Get("client_secret") != "static-secret" || r.PostForm.Get("code") != "good-code" || base64.RawURLEncoding.EncodeToString(sum[:]) != ch {
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "bad_verification_code", "error_description": "The code passed is incorrect or expired."})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"access_token": codeGitHubTestToken, "token_type": "bearer"})
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+codeGitHubTestToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/user":
			gh.mu.Lock()
			if gh.scopes != "" {
				w.Header().Set("X-OAuth-Scopes", gh.scopes)
			}
			gh.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]string{"login": "tester"})
		case "/user/orgs":
			_ = json.NewEncoder(w).Encode([]map[string]string{})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(gh.srv.Close)
	old, oldDiscover := codeGitHubConfig, codeGitHubDiscover
	codeGitHubConfig = func() githubclient.Config {
		return githubclient.Config{WebURL: gh.srv.URL, APIURL: gh.srv.URL, HTTP: gh.srv.Client()}
	}
	codeGitHubDiscover = func(context.Context, string, string) (string, error) {
		t.Fatal("unexpected discovery")
		return "", nil
	}
	codeGitHubDiscoverCache.Range(func(k, _ any) bool { codeGitHubDiscoverCache.Delete(k); return true })
	codeGitHubSignInCache.Range(func(k, _ any) bool { codeGitHubSignInCache.Delete(k); return true })
	oldTTL := codeGitHubSignInCacheTTL
	codeGitHubSignInCacheTTL = 0
	SetPluginOAuthPublicOrigin("https://studio.example")
	t.Cleanup(func() {
		codeGitHubConfig, codeGitHubDiscover = old, oldDiscover
		codeGitHubSignInCacheTTL = oldTTL
		SetPluginOAuthPublicOrigin("")
	})
	env := &signInEnv{gh: gh, world: newPluginWorld(t), router: mux.NewRouter()}
	registerCodeGitHubRoutes(env.router)
	return env
}

// addGitHubPlugin adds a platform plugin with one OAuth MCP server and the
// given admin client (nil: none).
func (e *signInEnv) addGitHubPlugin(t *testing.T, name string, client *store.PluginOAuthClient) string {
	t.Helper()
	key := addPlugin(t, e.world.platform, "openai-curated", name, store.PluginAvailabilityAvailable, plugins.Plugin{
		Interface:  plugins.Interface{DisplayName: "GitHub"},
		MCPServers: []plugins.MCPServerSpec{{Name: "github", Transport: plugins.TransportStreamableHTTP, URL: "https://api.githubcopilot.com/mcp/", NeedsOAuth: true}},
	})
	if client != nil {
		client.PluginKey, client.ServerName = key, "github"
		if err := e.world.oauth.Save(context.Background(), client); err != nil {
			t.Fatal(err)
		}
	}
	return key
}

func (e *signInEnv) staticClient(authorize string) *store.PluginOAuthClient {
	return &store.PluginOAuthClient{Mode: store.PluginOAuthStatic, ClientID: "static-id", ClientSecret: "static-secret", AuthorizeURL: authorize}
}

func (e *signInEnv) do(t *testing.T, u *PlatformUser, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, path, &buf)
	ctx := WithPlatformUser(store.WithServices(req.Context(), e.world.services(u)), u)
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req.WithContext(ctx))
	e.bodies = append(e.bodies, rec.Body.String())
	return rec
}

func (e *signInEnv) start(t *testing.T, u *PlatformUser) (state string, q url.Values) {
	t.Helper()
	rec := e.do(t, u, http.MethodPost, "/api/code/github/oauth/start", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("start = %d %s", rec.Code, rec.Body.String())
	}
	var s struct {
		AuthorizeURL string `json:"authorizeUrl"`
		State        string `json:"state"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &s)
	au, err := url.Parse(s.AuthorizeURL)
	if err != nil || s.State == "" {
		t.Fatalf("start body %s", rec.Body.String())
	}
	e.gh.mu.Lock()
	e.gh.challenge = au.Query().Get("code_challenge")
	e.gh.mu.Unlock()
	return s.State, au.Query()
}

func TestCodeGitHubSignInNotConfiguredWithoutPlugin(t *testing.T) {
	env := newSignInEnv(t)
	m := decodeMap(t, env.do(t, org1User, http.MethodGet, "/api/code/github/status", nil))
	if m["configured"] != false || m["signInPlugin"] != nil {
		t.Fatalf("status = %v", m)
	}
	rec := env.do(t, org1User, http.MethodPost, "/api/code/github/oauth/start", nil)
	if rec.Code != http.StatusPreconditionFailed || !strings.Contains(rec.Body.String(), "personal access token") {
		t.Fatalf("start = %d %s", rec.Code, rec.Body.String())
	}
}

func TestCodeGitHubSignInDetectsStaticClient(t *testing.T) {
	env := newSignInEnv(t)
	env.addGitHubPlugin(t, "github", env.staticClient(env.gh.srv.URL+"/login/oauth/authorize"))
	m := decodeMap(t, env.do(t, org1User, http.MethodGet, "/api/code/github/status", nil))
	if m["configured"] != true || m["signInPlugin"] != "GitHub" {
		t.Fatalf("status = %v", m)
	}
	m = decodeMap(t, env.do(t, org1User, http.MethodGet, "/api/code/github/connections", nil))
	if m["oauth"] != true || m["signInPlugin"] != "GitHub" {
		t.Fatalf("connections = %v", m)
	}
	rec := env.do(t, org1User, http.MethodPost, "/api/code/github/oauth/start", nil)
	body := rec.Body.String()
	if strings.Contains(body, "static-secret") || strings.Contains(body, "verifier") {
		t.Fatalf("start leaks server-side material: %s", body)
	}
	_, q := env.start(t, org1User)
	if q.Get("client_id") != "static-id" || q.Get("redirect_uri") != "https://studio.example"+PluginOAuthCallbackPath ||
		q.Get("scope") != "repo read:org" || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
		t.Fatalf("authorize query %v", q)
	}
}

func TestCodeGitHubSignInDetectsByDiscovery(t *testing.T) {
	env := newSignInEnv(t)
	calls := 0
	endpoint := env.gh.srv.URL + "/login/oauth/authorize"
	codeGitHubDiscover = func(_ context.Context, serverURL, _ string) (string, error) {
		calls++
		return endpoint, nil
	}
	env.addGitHubPlugin(t, "github", env.staticClient(""))
	for i := 0; i < 3; i++ {
		if m := decodeMap(t, env.do(t, org1User, http.MethodGet, "/api/code/github/status", nil)); m["configured"] != true {
			t.Fatalf("status = %v", m)
		}
	}
	if calls != 1 {
		t.Fatalf("discovery not cached: %d calls", calls)
	}
	// A plugin whose server signs in elsewhere is not GitHub's.
	codeGitHubDiscoverCache.Range(func(k, _ any) bool { codeGitHubDiscoverCache.Delete(k); return true })
	endpoint = "https://login.example.com/authorize"
	if m := decodeMap(t, env.do(t, org1User, http.MethodGet, "/api/code/github/status", nil)); m["configured"] != false {
		t.Fatalf("non-GitHub plugin detected: %v", m)
	}
}

func TestCodeGitHubSignInIgnoresUnusableClients(t *testing.T) {
	env := newSignInEnv(t)
	noSecret := env.staticClient(env.gh.srv.URL + "/login/oauth/authorize")
	noSecret.ClientSecret = ""
	env.addGitHubPlugin(t, "github", noSecret)
	env.addGitHubPlugin(t, "linear", env.staticClient("https://linear.app/oauth/authorize"))
	env.addGitHubPlugin(t, "dynamic", &store.PluginOAuthClient{Mode: store.PluginOAuthDynamic, ClientID: "dyn", ClientSecret: "s"})
	if m := decodeMap(t, env.do(t, org1User, http.MethodGet, "/api/code/github/status", nil)); m["configured"] != false {
		t.Fatalf("status = %v", m)
	}
}

func TestCodeGitHubSignInCompleteStoresInternalToken(t *testing.T) {
	env := newSignInEnv(t)
	env.addGitHubPlugin(t, "github", env.staticClient(env.gh.srv.URL+"/login/oauth/authorize"))
	state, q := env.start(t, org1User)
	creds := env.world.creds[org1User.ID]
	for name, c := range creds.creds {
		if strings.HasPrefix(name, codeGitHubPendingPrefix) && strings.Contains(c.Content, "static-secret") {
			t.Fatal("client secret stored in the pending record")
		}
	}
	rec := env.do(t, org1User, http.MethodPost, "/api/code/github/oauth/complete", map[string]string{"state": state, "code": "good-code"})
	if rec.Code != http.StatusOK {
		t.Fatalf("complete = %d %s", rec.Code, rec.Body.String())
	}
	if m := decodeMap(t, rec); m["status"] != "connected" || m["login"] != "tester" {
		t.Fatalf("complete = %v", m)
	}
	env.gh.mu.Lock()
	last := env.gh.last
	env.gh.mu.Unlock()
	if last.Get("client_id") != "static-id" || last.Get("client_secret") != "static-secret" || last.Get("redirect_uri") != q.Get("redirect_uri") || last.Get("code_verifier") == "" {
		t.Fatalf("exchange form %v", last)
	}
	cred := creds.Get(context.Background(), codeGitHubCredential)
	if cred == nil || cred.Token != codeGitHubTestToken || cred.Scope != codeGitHubKindOAuth || cred.Username != "tester" || !store.IsInternalCredential(codeGitHubCredential) {
		t.Fatalf("credential %+v", cred)
	}
	for name := range creds.creds {
		if strings.HasPrefix(name, codeGitHubPendingPrefix) {
			t.Fatalf("pending record left: %s", name)
		}
	}
	m := decodeMap(t, env.do(t, org1User, http.MethodGet, "/api/code/github/status", nil))
	if m["connected"] != true || m["kind"] != "oauth" {
		t.Fatalf("status = %v", m)
	}
	// Single use.
	if rec := env.do(t, org1User, http.MethodPost, "/api/code/github/oauth/complete", map[string]string{"state": state, "code": "good-code"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("replay = %d", rec.Code)
	}
	for _, b := range env.bodies {
		if strings.Contains(b, codeGitHubTestToken) || strings.Contains(b, "static-secret") {
			t.Fatalf("leak in %q", b)
		}
	}
}

func TestCodeGitHubSignInForeignAndExpiredState(t *testing.T) {
	env := newSignInEnv(t)
	env.addGitHubPlugin(t, "github", env.staticClient(env.gh.srv.URL+"/login/oauth/authorize"))
	state, _ := env.start(t, org1User)
	// Another user (org1User2, a separate personal credential store) has no
	// such attempt and cannot consume it: org1User's attempt survives (the
	// provider error below still finds it).
	if rec := env.do(t, org1User2, http.MethodPost, "/api/code/github/oauth/complete", map[string]string{"state": state, "code": "good-code"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("foreign = %d %s", rec.Code, rec.Body.String())
	}
	// A provider error drops the attempt.
	rec := env.do(t, org1User, http.MethodPost, "/api/code/github/oauth/complete", map[string]string{"state": state, "error": "access_denied", "errorDescription": "The user denied"})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "access_denied") {
		t.Fatalf("error = %d %s", rec.Code, rec.Body.String())
	}
	if rec := env.do(t, org1User, http.MethodPost, "/api/code/github/oauth/complete", map[string]string{"state": state, "code": "good-code"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("after error = %d", rec.Code)
	}
	// An expired attempt is refused.
	state, _ = env.start(t, org1User)
	creds := env.world.creds[org1User.ID]
	c := creds.Get(context.Background(), codeGitHubPendingPrefix+state)
	var p codeGitHubPending
	_ = json.Unmarshal([]byte(c.Content), &p)
	p.ExpiresAt = time.Now().Add(-time.Second)
	raw, _ := json.Marshal(p)
	c.Content = string(raw)
	_ = creds.Set(context.Background(), codeGitHubPendingPrefix+state, c)
	if rec := env.do(t, org1User, http.MethodPost, "/api/code/github/oauth/complete", map[string]string{"state": state, "code": "good-code"}); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "expired") {
		t.Fatalf("expired = %d %s", rec.Code, rec.Body.String())
	}
	if creds.Get(context.Background(), codeGitHubCredential) != nil {
		t.Fatal("connected through a refused attempt")
	}
	// A bad code is reported without the secret.
	state, _ = env.start(t, org1User)
	rec = env.do(t, org1User, http.MethodPost, "/api/code/github/oauth/complete", map[string]string{"state": state, "code": "bad"})
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "bad_verification_code") || strings.Contains(rec.Body.String(), "static-secret") {
		t.Fatalf("bad code = %d %s", rec.Code, rec.Body.String())
	}
}

func TestCodeGitHubSignInSettingsChanged(t *testing.T) {
	env := newSignInEnv(t)
	key := env.addGitHubPlugin(t, "github", env.staticClient(env.gh.srv.URL+"/login/oauth/authorize"))
	state, _ := env.start(t, org1User)
	cl := env.staticClient(env.gh.srv.URL + "/login/oauth/authorize")
	cl.PluginKey, cl.ServerName, cl.ClientID = key, "github", "other-id"
	if err := env.world.oauth.Save(context.Background(), cl); err != nil {
		t.Fatal(err)
	}
	if rec := env.do(t, org1User, http.MethodPost, "/api/code/github/oauth/complete", map[string]string{"state": state, "code": "good-code"}); rec.Code != http.StatusConflict {
		t.Fatalf("changed settings = %d %s", rec.Code, rec.Body.String())
	}
	env.gh.mu.Lock()
	defer env.gh.mu.Unlock()
	if env.gh.exchanges != 0 {
		t.Fatal("code exchanged with changed settings")
	}
}

func TestCodeGitHubDeviceRoutesRemoved(t *testing.T) {
	env := newSignInEnv(t)
	for _, p := range []string{"/api/code/github/" + "device/start", "/api/code/github/" + "device/poll"} {
		if rec := env.do(t, org1User, http.MethodPost, p, nil); rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s = %d", p, rec.Code)
		}
	}
}

func TestCodeGitHubSignInRefusesTokenWithoutRepoScope(t *testing.T) {
	env := newSignInEnv(t)
	env.addGitHubPlugin(t, "github", env.staticClient(env.gh.srv.URL+"/login/oauth/authorize"))
	env.gh.mu.Lock()
	env.gh.scopes = "read:org, gist"
	env.gh.mu.Unlock()
	state, _ := env.start(t, org1User)
	rec := env.do(t, org1User, http.MethodPost, "/api/code/github/oauth/complete", map[string]string{"state": state, "code": "good-code"})
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "repo scope") {
		t.Fatalf("no repo scope = %d %s", rec.Code, rec.Body.String())
	}
	if env.world.creds[org1User.ID].Get(context.Background(), codeGitHubCredential) != nil {
		t.Fatal("stored a token without the repo scope")
	}
	// With repo the same flow connects.
	env.gh.mu.Lock()
	env.gh.scopes = "repo, read:org"
	env.gh.mu.Unlock()
	state, _ = env.start(t, org1User)
	if rec := env.do(t, org1User, http.MethodPost, "/api/code/github/oauth/complete", map[string]string{"state": state, "code": "good-code"}); rec.Code != http.StatusOK {
		t.Fatalf("with repo = %d %s", rec.Code, rec.Body.String())
	}
}

func TestCodeGitHubSignInNeedsTrustedRedirect(t *testing.T) {
	env := newSignInEnv(t)
	env.addGitHubPlugin(t, "github", env.staticClient(env.gh.srv.URL+"/login/oauth/authorize"))
	// No public origin and a non-loopback Host: the callback URL would come
	// from a caller-controlled header, so sign-in is refused.
	SetPluginOAuthPublicOrigin("")
	rec := env.do(t, org1User, http.MethodPost, "/api/code/github/oauth/start", nil)
	if rec.Code != http.StatusPreconditionFailed || !strings.Contains(rec.Body.String(), "public address") {
		t.Fatalf("untrusted host = %d %s", rec.Code, rec.Body.String())
	}
	// A loopback Studio may derive it.
	req := httptest.NewRequest(http.MethodPost, "http://localhost:9393/api/code/github/oauth/start", nil)
	ctx := WithPlatformUser(store.WithServices(req.Context(), env.world.services(org1User)), org1User)
	rr := httptest.NewRecorder()
	env.router.ServeHTTP(rr, req.WithContext(ctx))
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), url.QueryEscape("http://localhost:9393/api/plugins/oauth/callback")) {
		t.Fatalf("loopback = %d %s", rr.Code, rr.Body.String())
	}
	// Status does not offer a sign-in that start would refuse, and says why.
	m := decodeMap(t, env.do(t, org1User, http.MethodGet, "/api/code/github/status", nil))
	if m["configured"] != false || !strings.Contains(fmt.Sprint(m["signInUnavailable"]), "public address") {
		t.Fatalf("status without a trusted callback = %v", m)
	}
	c := decodeMap(t, env.do(t, org1User, http.MethodGet, "/api/code/github/connections", nil))
	if c["oauth"] != false || c["signInUnavailable"] == nil {
		t.Fatalf("connections without a trusted callback = %v", c)
	}
}

func TestCodeGitHubSignInClipsProviderError(t *testing.T) {
	env := newSignInEnv(t)
	env.addGitHubPlugin(t, "github", env.staticClient(env.gh.srv.URL+"/login/oauth/authorize"))
	state, _ := env.start(t, org1User)
	long := strings.Repeat("x", 5000)
	rec := env.do(t, org1User, http.MethodPost, "/api/code/github/oauth/complete", map[string]string{"state": state, "error": "access_denied", "errorDescription": long})
	if rec.Code != http.StatusBadRequest || len(rec.Body.String()) > 600 {
		t.Fatalf("provider error = %d (%d bytes)", rec.Code, len(rec.Body.String()))
	}
}
