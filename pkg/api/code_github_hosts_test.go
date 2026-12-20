package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gorilla/mux"

	"github.com/SAP/astonish/pkg/githubclient"
	"github.com/SAP/astonish/pkg/store"
)

const codeGHEToken = "ghe_pat_secret_456"

// memListCodeCredStore adds List to memCodeCredStore.
type memListCodeCredStore struct{ memCodeCredStore }

func (m *memListCodeCredStore) List(_ context.Context) map[string]store.CredentialType {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]store.CredentialType{}
	for k, v := range m.creds {
		out[k] = v.Type
	}
	return out
}

type codeHostsTestEnv struct {
	router  *mux.Router
	creds   *memListCodeCredStore
	ghe     *httptest.Server
	mu      sync.Mutex
	gheHits []string
	bodies  []string
}

// newCodeHostsTestEnv serves a default host (github.com stand-in) with
// codeGitHubTestToken and a second "enterprise" host whose REST API lives
// under /api/v3 and accepts codeGHEToken.
func newCodeHostsTestEnv(t *testing.T) *codeHostsTestEnv {
	t.Helper()
	env := &codeHostsTestEnv{router: mux.NewRouter(), creds: &memListCodeCredStore{memCodeCredStore{creds: map[string]*store.Credential{}}}}
	def := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+codeGitHubTestToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"Bad credentials"}`))
			return
		}
		switch r.URL.Path {
		case "/user":
			_ = json.NewEncoder(w).Encode(map[string]string{"login": "octo", "avatar_url": "http://a"})
		case "/user/orgs":
			_ = json.NewEncoder(w).Encode([]map[string]string{})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(def.Close)
	env.ghe = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		env.mu.Lock()
		env.gheHits = append(env.gheHits, r.Method+" "+r.URL.Path)
		env.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+codeGHEToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"Bad credentials"}`))
			return
		}
		switch r.URL.Path {
		case "/api/v3/user":
			_ = json.NewEncoder(w).Encode(map[string]string{"login": "i-user", "avatar_url": "http://b"})
		case "/api/v3/user/orgs":
			_ = json.NewEncoder(w).Encode([]map[string]string{{"login": "corp"}})
		case "/api/v3/user/repos":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"full_name": "i-user/tool", "name": "tool", "owner": map[string]string{"login": "i-user"}, "default_branch": "main"}})
		case "/api/v3/repos/corp/app":
			_ = json.NewEncoder(w).Encode(map[string]any{"full_name": "corp/app", "name": "app", "html_url": env.ghe.URL + "/corp/app", "clone_url": env.ghe.URL + "/corp/app.git", "default_branch": "main", "private": true, "owner": map[string]string{"login": "corp"}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(env.ghe.Close)
	old := codeGitHubConfig
	codeGitHubConfig = func() githubclient.Config {
		return githubclient.Config{WebURL: def.URL, APIURL: def.URL, ClientID: "cid", HTTP: def.Client()}
	}
	t.Cleanup(func() { codeGitHubConfig = old })
	registerCodeGitHubRoutes(env.router)
	return env
}

func (e *codeHostsTestEnv) do(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var rd *bytes.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	} else {
		rd = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, rd)
	svc := &store.Services{Mode: store.ModePlatform, PersonalCredentials: e.creds}
	// An org admin: connecting a non-default host is admin-only.
	ctx := WithPlatformUser(store.WithServices(req.Context(), svc), &PlatformUser{ID: "admin", OrgSlug: "acme", TeamSlug: "dev", Role: "admin"})
	req = req.WithContext(ctx)
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	e.bodies = append(e.bodies, rec.Body.String())
	return rec
}

func TestCodeNormalizeGitHost(t *testing.T) {
	ok := map[string]string{
		"https://github.example.com":      "https://github.example.com",
		"https://GitHub.Example.com/":     "https://github.example.com",
		"github.example.com":              "https://github.example.com",
		"https://github.example.com:443":  "https://github.example.com",
		"https://github.example.com:8443": "https://github.example.com:8443",
		"http://127.0.0.1:9000":           "http://127.0.0.1:9000",
		"https://api.github.com":          "https://github.com",
	}
	for in, want := range ok {
		if got, err := codeNormalizeGitHost(in); err != nil || got != want {
			t.Errorf("%q = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "ftp://x", "https://user:pw@h", "https://h/org/repo", "https://h/?x=1", "https://h/#f", "https://"} {
		if got, err := codeNormalizeGitHost(bad); err == nil {
			t.Errorf("%q accepted as %q", bad, got)
		}
	}
}

func TestCodeGitHostConfigDerivesEnterpriseAPI(t *testing.T) {
	newCodeHostsTestEnv(t)
	cfg := codeGitHostConfig("https://github.example.com")
	if cfg.APIURL != "https://github.example.com/api/v3" || cfg.WebURL != "https://github.example.com" || cfg.Configured() {
		t.Fatalf("enterprise config %+v (must have no OAuth client)", cfg)
	}
	if def := codeGitHostConfig(""); !def.Configured() {
		t.Fatalf("default host lost its OAuth client: %+v", def)
	}
}

func TestCodeGitHubPATConnectsEnterpriseHost(t *testing.T) {
	env := newCodeHostsTestEnv(t)
	host := env.ghe.URL
	// A wrong token is rejected and nothing is stored.
	if rec := env.do(t, http.MethodPost, "/api/code/github/connections", map[string]string{"url": host, "token": "nope"}); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "rejected the token") {
		t.Fatalf("bad token = %d %s", rec.Code, rec.Body.String())
	}
	if len(env.creds.creds) != 0 {
		t.Fatal("rejected token was stored")
	}
	rec := env.do(t, http.MethodPost, "/api/code/github/connections", map[string]string{"url": host + "/", "token": codeGHEToken})
	if rec.Code != http.StatusOK {
		t.Fatalf("connect = %d %s", rec.Code, rec.Body.String())
	}
	var c CodeGitHubConnection
	_ = json.Unmarshal(rec.Body.Bytes(), &c)
	if c.Host != host || c.Kind != codeGitHubKindPAT || c.Login != "i-user" || c.APIURL != host+"/api/v3" || c.Default {
		t.Fatalf("connection = %+v", c)
	}
	cred := env.creds.Get(context.Background(), codeGitHubCredName(host))
	if cred == nil || cred.Token != codeGHEToken || !store.IsInternalCredential(codeGitHubCredName(host)) {
		t.Fatalf("stored credential %+v under %q", cred, codeGitHubCredName(host))
	}
	// The default host is still not connected; status per host.
	if m := decodeMap(t, env.do(t, http.MethodGet, "/api/code/github/status", nil)); m["connected"] != false || m["configured"] != true {
		t.Fatalf("default status = %v", m)
	}
	m := decodeMap(t, env.do(t, http.MethodGet, "/api/code/github/status?host="+host, nil))
	if m["connected"] != true || m["login"] != "i-user" || m["configured"] != false || m["kind"] != "pat" || m["default"] != false {
		t.Fatalf("enterprise status = %v", m)
	}
	// Owners and repos go to the enterprise API.
	if rec := env.do(t, http.MethodGet, "/api/code/github/owners?host="+host, nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "corp") {
		t.Fatalf("owners = %d %s", rec.Code, rec.Body.String())
	}
	if rec := env.do(t, http.MethodGet, "/api/code/github/repos?host="+host, nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "i-user/tool") {
		t.Fatalf("repos = %d %s", rec.Code, rec.Body.String())
	}
	// Connections list both kinds after a default-host PAT.
	if rec := env.do(t, http.MethodPost, "/api/code/github/connections", map[string]string{"token": codeGitHubTestToken}); rec.Code != http.StatusOK {
		t.Fatalf("default PAT = %d %s", rec.Code, rec.Body.String())
	}
	var list struct {
		DefaultHost string                 `json:"defaultHost"`
		OAuth       bool                   `json:"oauth"`
		Connections []CodeGitHubConnection `json:"connections"`
	}
	_ = json.Unmarshal(env.do(t, http.MethodGet, "/api/code/github/connections", nil).Body.Bytes(), &list)
	if !list.OAuth || len(list.Connections) != 2 || !list.Connections[0].Default || list.Connections[0].Kind != "pat" || list.Connections[1].Host != host {
		t.Fatalf("connections = %+v", list)
	}
	// Disconnect one host keeps the other.
	if rec := env.do(t, http.MethodDelete, "/api/code/github?host="+host, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("disconnect = %d", rec.Code)
	}
	if env.creds.Get(context.Background(), codeGitHubCredName(host)) != nil || env.creds.Get(context.Background(), codeGitHubCredential) == nil {
		t.Fatal("disconnect removed the wrong connection")
	}
	if m := decodeMap(t, env.do(t, http.MethodGet, "/api/code/github/owners?host="+host, nil)); !strings.Contains(m["error"].(string), "Connect GitHub") {
		t.Fatalf("owners after disconnect = %v", m)
	}
	for _, b := range env.bodies {
		if strings.Contains(b, codeGHEToken) || strings.Contains(b, codeGitHubTestToken) {
			t.Fatalf("token leaked in %q", b)
		}
	}
}

func TestCodeGitHubDeviceFlowOnlyOnDefaultHost(t *testing.T) {
	env := newCodeHostsTestEnv(t)
	m := decodeMap(t, env.do(t, http.MethodGet, "/api/code/github/status?host=https://github.example.com", nil))
	if m["configured"] != false || m["default"] != false || m["label"] != "github.example.com" {
		t.Fatalf("enterprise host must not offer the device flow: %v", m)
	}
	if rec := env.do(t, http.MethodGet, "/api/code/github/status?host=ftp://x", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad host = %d", rec.Code)
	}
}

func TestCodeProjectTokenUsesProjectHost(t *testing.T) {
	env := newCodeHostsTestEnv(t)
	host := env.ghe.URL
	_ = env.creds.Set(context.Background(), codeGitHubCredential, &store.Credential{Type: store.CredBearer, Token: "default-tok"})
	_ = env.creds.Set(context.Background(), codeGitHubCredName(host), &store.Credential{Type: store.CredBearer, Token: codeGHEToken, Scope: codeGitHubKindPAT})
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = req.WithContext(store.WithServices(req.Context(), &store.Services{Mode: store.ModePlatform, PersonalCredentials: env.creds}))
	ghe := &store.CodeProject{Setup: store.CodeSetupState{GitHost: host}}
	if tok, err := codeProjectToken(req, ghe); err != nil || tok != codeGHEToken {
		t.Fatalf("enterprise project token = %q %v", tok, err)
	}
	// Projects from before multi-host support use the default host.
	if tok, err := codeProjectToken(req, &store.CodeProject{RepoURL: "https://elsewhere.example/o/r"}); err != nil || tok != "default-tok" {
		t.Fatalf("legacy project token = %q %v", tok, err)
	}
	// Background jobs resolve per host as well.
	if tok, err := CodeGitHubTokenFromHost(context.Background(), env.creds, host+"/"); err != nil || tok != codeGHEToken {
		t.Fatalf("background token = %q %v", tok, err)
	}
	if _, err := CodeGitHubTokenFromHost(context.Background(), env.creds, "https://other.example"); err == nil || !strings.Contains(err.Error(), "Connect GitHub (other.example)") {
		t.Fatalf("missing host err = %v", err)
	}
}

func TestCodeImportFromEnterpriseHost(t *testing.T) {
	env := newCodeHostsTestEnv(t)
	host := env.ghe.URL
	_ = env.creds.Set(context.Background(), codeGitHubCredName(host), &store.Credential{Type: store.CredBearer, Token: codeGHEToken, Scope: codeGitHubKindPAT})
	ps := newMemCodeProjects()
	savedPS := codeProjectStoreOverride
	codeProjectStoreOverride = ps
	t.Cleanup(func() { codeProjectStoreOverride = savedPS })
	savedFetch, savedTok := codeHostFetchBundleFn, codeGitHubTokenFn
	t.Cleanup(func() { codeHostFetchBundleFn, codeGitHubTokenFn = savedFetch, savedTok })
	codeGitHubTokenFn = codeGitHubTokenForHost
	var fetched string
	codeHostFetchBundleFn = func(_ context.Context, cloneURL, branch, token string) (string, string, error) {
		fetched = cloneURL + "|" + token
		return "", "", errors.New("no fetch in this test")
	}
	r := mux.NewRouter()
	r.HandleFunc("/api/code/projects/import", CodeProjectImportHandler).Methods("POST")
	raw, _ := json.Marshal(map[string]string{"owner": "corp", "name": "app", "host": host})
	req := httptest.NewRequest(http.MethodPost, "/api/code/projects/import", bytes.NewReader(raw))
	req = req.WithContext(store.WithServices(req.Context(), &store.Services{Mode: store.ModePlatform, PersonalCredentials: env.creds}))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("import = %d %s", rec.Code, rec.Body.String())
	}
	var view CodeProjectResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &view)
	if view.GitHost != host || view.CloneURL != host+"/corp/app.git" {
		t.Fatalf("project view %+v", view)
	}
	if fetched != host+"/corp/app.git|"+codeGHEToken {
		t.Fatalf("fetch used %q", fetched)
	}
	if strings.Contains(rec.Body.String(), codeGHEToken) {
		t.Fatal("token leaked")
	}
	// Without a connection for the host the import asks to connect it.
	_ = env.creds.Remove(context.Background(), codeGitHubCredName(host))
	raw, _ = json.Marshal(map[string]string{"owner": "corp", "name": "app2", "host": host})
	req = httptest.NewRequest(http.MethodPost, "/api/code/projects/import", bytes.NewReader(raw))
	req = req.WithContext(store.WithServices(req.Context(), &store.Services{Mode: store.ModePlatform, PersonalCredentials: env.creds}))
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != codeGitHubNotConnectedStatus || !strings.Contains(rec.Body.String(), "Connect GitHub") {
		t.Fatalf("import without connection = %d %s", rec.Code, rec.Body.String())
	}
}

func TestCodeNormalizeGitHostRejectsHTTP(t *testing.T) {
	codeGitStrict(t)
	for _, in := range []string{"http://127.0.0.1:9000", "http://github.example.com", "HTTP://github.example.com"} {
		if got, err := codeNormalizeGitHost(in); err == nil || !strings.Contains(err.Error(), "must start with https://") {
			t.Errorf("%q = %q, %v; want https error", in, got, err)
		}
	}
	if got, err := codeNormalizeGitHost("https://github.example.com"); err != nil || got != "https://github.example.com" {
		t.Fatalf("https = %q %v", got, err)
	}
	codeGitAllowHTTP = true
	if got, err := codeNormalizeGitHost("http://127.0.0.1:80"); err != nil || got != "http://127.0.0.1" {
		t.Fatalf("allowed http = %q %v", got, err)
	}
}

func TestCodeDefaultHTTPHostStillResolvesWhenHTTPDisallowed(t *testing.T) {
	codeGitStrict(t)
	old := codeGitHubConfig
	codeGitHubConfig = func() githubclient.Config { return githubclient.Config{WebURL: "http://ghe.internal/"} }
	t.Cleanup(func() { codeGitHubConfig = old })
	if got, err := codeRequestGitHost(""); err != nil || got != "http://ghe.internal" {
		t.Fatalf("default = %q %v", got, err)
	}
	if got, err := codeRequestGitHost("http://ghe.internal"); err != nil || got != "http://ghe.internal" || !codeIsDefaultGitHost(got) {
		t.Fatalf("explicit default = %q %v", got, err)
	}
	if _, err := codeRequestGitHost("http://other.internal"); err == nil {
		t.Fatal("non-default http host accepted")
	}
}

func TestCodeValidCloneURL(t *testing.T) {
	cases := []struct {
		name, host, clone    string
		allowHTTP, allowFile bool
		ok                   bool
	}{
		{"github https", "https://github.com", "https://github.com/o/r.git", false, false, true},
		{"ghe https", "https://ghe.example.com", "https://GHE.example.com:443/o/r.git", false, false, true},
		{"ghe port", "https://ghe.example.com:8443", "https://ghe.example.com:8443/o/r.git", false, false, true},
		{"other host", "https://ghe.example.com", "https://attacker.example/o/r.git", false, false, false},
		{"other port", "https://ghe.example.com", "https://ghe.example.com:8443/o/r.git", false, false, false},
		{"subdomain", "https://github.com", "https://github.com.attacker.example/o/r.git", false, false, false},
		{"file rejected", "https://github.com", "file:///srv/repos/r.git", false, false, false},
		{"file allowed", "https://github.com", "file:///srv/repos/r.git", false, true, true},
		{"http rejected", "http://127.0.0.1:9000", "http://127.0.0.1:9000/o/r.git", false, false, false},
		{"http allowed", "http://127.0.0.1:9000", "http://127.0.0.1:9000/o/r.git", true, false, true},
		{"userinfo", "https://github.com", "https://x-access-token:t@github.com/o/r.git", false, false, false},
		{"user only", "https://github.com", "https://evil@github.com/o/r.git", false, false, false},
		{"ext", "https://github.com", "ext::sh -c id", false, true, false},
		{"ssh", "https://github.com", "ssh://git@github.com/o/r.git", false, false, false},
		{"scp style", "https://github.com", "git@github.com:o/r.git", false, false, false},
		{"empty", "https://github.com", "", false, false, false},
		{"relative", "https://github.com", "/srv/repos/r.git", false, true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			codeGitStrict(t)
			codeGitAllowHTTP, codeGitAllowFile = c.allowHTTP, c.allowFile
			err := codeValidCloneURL(c.host, c.clone)
			if (err == nil) != c.ok {
				t.Fatalf("codeValidCloneURL(%q, %q) = %v, want ok=%v", c.host, c.clone, err, c.ok)
			}
			if err != nil && err.Error() != "GitHub returned an unexpected repository URL" {
				t.Fatalf("error = %q", err)
			}
		})
	}
}

func TestCodeGitHubConnectNonDefaultHostRequiresAdmin(t *testing.T) {
	env := newCodeHostsTestEnv(t)
	host := env.ghe.URL
	post := func(user *PlatformUser, body map[string]string) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "/api/code/github/connections", bytes.NewReader(raw))
		ctx := store.WithServices(req.Context(), &store.Services{Mode: store.ModePlatform, PersonalCredentials: env.creds})
		if user != nil {
			ctx = WithPlatformUser(ctx, user)
		}
		rec := httptest.NewRecorder()
		env.router.ServeHTTP(rec, req.WithContext(ctx))
		return rec
	}
	member := &PlatformUser{ID: "u1", OrgSlug: "acme", TeamSlug: "dev", Role: "member"}
	rec := post(member, map[string]string{"url": host, "token": codeGHEToken})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("member connect = %d %s", rec.Code, rec.Body.String())
	}
	if rec := post(nil, map[string]string{"url": host, "token": codeGHEToken}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous connect = %d %s", rec.Code, rec.Body.String())
	}
	env.mu.Lock()
	hits := len(env.gheHits)
	env.mu.Unlock()
	if hits != 0 || len(env.creds.creds) != 0 {
		t.Fatalf("non-admin reached the host (%d hits) or stored %d creds", hits, len(env.creds.creds))
	}
	// The default host stays open to every member.
	if rec := post(member, map[string]string{"token": codeGitHubTestToken}); rec.Code != http.StatusOK {
		t.Fatalf("member default connect = %d %s", rec.Code, rec.Body.String())
	}
	// Org admins may add a new host.
	admin := &PlatformUser{ID: "u2", OrgSlug: "acme", TeamSlug: "dev", Role: "admin"}
	if rec := post(admin, map[string]string{"url": host, "token": codeGHEToken}); rec.Code != http.StatusOK {
		t.Fatalf("admin connect = %d %s", rec.Code, rec.Body.String())
	}
}
