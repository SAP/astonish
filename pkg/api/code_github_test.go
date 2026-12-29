package api

import (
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

const codeGitHubTestToken = "gho_test_secret_token_123"

type memCodeCredStore struct {
	mockCredentialStore
	mu      sync.Mutex
	creds   map[string]*store.Credential
	failSet bool
}

func (m *memCodeCredStore) Get(_ context.Context, name string) *store.Credential {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.creds[name]
}

func (m *memCodeCredStore) Set(_ context.Context, name string, c *store.Credential) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failSet {
		return errors.New("injected save failure")
	}
	m.creds[name] = c
	return nil
}

func (m *memCodeCredStore) Remove(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.creds, name)
	return nil
}

type codeGitHubTestEnv struct {
	router *mux.Router
	creds  *memCodeCredStore
	bodies []string
}

// newCodeGitHubTestEnv serves a fake GitHub REST API that accepts
// codeGitHubTestToken.
func newCodeGitHubTestEnv(t *testing.T) *codeGitHubTestEnv {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+codeGitHubTestToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"Bad credentials"}`))
			return
		}
		switch r.URL.Path {
		case "/user":
			_ = json.NewEncoder(w).Encode(map[string]string{"login": "tester", "avatar_url": "http://a"})
		case "/user/orgs":
			_ = json.NewEncoder(w).Encode([]map[string]string{{"login": "acme"}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	old := codeGitHubConfig
	codeGitHubConfig = func() githubclient.Config {
		return githubclient.Config{WebURL: srv.URL, APIURL: srv.URL, HTTP: srv.Client()}
	}
	t.Cleanup(func() { codeGitHubConfig = old })
	env := &codeGitHubTestEnv{router: mux.NewRouter(), creds: &memCodeCredStore{creds: map[string]*store.Credential{}}}
	registerCodeGitHubRoutes(env.router)
	return env
}

func (e *codeGitHubTestEnv) do(t *testing.T, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	svc := &store.Services{Mode: store.ModePlatform, PersonalCredentials: e.creds}
	req = req.WithContext(store.WithServices(req.Context(), svc))
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	e.bodies = append(e.bodies, rec.Body.String())
	return rec
}

func decodeMap(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return m
}

// connect stores a sign-in as the OAuth flow does.
func (e *codeGitHubTestEnv) connect(t *testing.T) {
	t.Helper()
	if err := e.creds.Set(context.Background(), codeGitHubCredential, &store.Credential{Type: store.CredBearer, Token: codeGitHubTestToken, Username: "tester", Scope: codeGitHubKindOAuth}); err != nil {
		t.Fatal(err)
	}
}

func TestCodeGitHubStatusNotConfigured(t *testing.T) {
	env := newCodeGitHubTestEnv(t)
	m := decodeMap(t, env.do(t, http.MethodGet, "/api/code/github/status"))
	if m["configured"] != false || m["connected"] != false {
		t.Fatalf("status = %v", m)
	}
	env.connect(t)
	m = decodeMap(t, env.do(t, http.MethodGet, "/api/code/github/status"))
	if m["connected"] != true || m["login"] != "tester" || m["kind"] != "oauth" {
		t.Fatalf("status = %v", m)
	}
	for _, b := range env.bodies {
		if strings.Contains(b, codeGitHubTestToken) {
			t.Fatalf("token leaked in response body %q", b)
		}
	}
}

func TestCodeGitHubOwnersRequiresConnection(t *testing.T) {
	env := newCodeGitHubTestEnv(t)
	rec := env.do(t, http.MethodGet, "/api/code/github/owners")
	if rec.Code != codeGitHubNotConnectedStatus || !strings.Contains(rec.Body.String(), "Connect GitHub first") {
		t.Fatalf("owners = %d %s", rec.Code, rec.Body.String())
	}
	env.connect(t)
	rec = env.do(t, http.MethodGet, "/api/code/github/owners")
	var owners []githubclient.Owner
	if err := json.Unmarshal(rec.Body.Bytes(), &owners); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("owners = %d %s", rec.Code, rec.Body.String())
	}
	if len(owners) != 2 || owners[0].Login != "tester" || owners[0].Type != "user" || owners[1].Login != "acme" || owners[1].Type != "org" {
		t.Fatalf("owners = %+v", owners)
	}
}

func TestCodeGitHubDisconnect(t *testing.T) {
	env := newCodeGitHubTestEnv(t)
	env.connect(t)
	if rec := env.do(t, http.MethodDelete, "/api/code/github"); rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d", rec.Code)
	}
	if env.creds.Get(context.Background(), codeGitHubCredential) != nil {
		t.Fatal("credential not removed")
	}
	if m := decodeMap(t, env.do(t, http.MethodGet, "/api/code/github/status")); m["connected"] != false {
		t.Fatalf("status = %v", m)
	}
	// A revoked token (401) is cleared by status.
	_ = env.creds.Set(context.Background(), codeGitHubCredential, &store.Credential{Type: store.CredBearer, Token: "revoked"})
	if m := decodeMap(t, env.do(t, http.MethodGet, "/api/code/github/status")); m["connected"] != false {
		t.Fatalf("status with revoked token = %v", m)
	}
	if env.creds.Get(context.Background(), codeGitHubCredential) != nil {
		t.Fatal("revoked credential not cleared")
	}
}

func TestCodeGitHubTokenStoredUnderInternalName(t *testing.T) {
	env := newCodeGitHubTestEnv(t)
	env.connect(t)
	if !store.IsInternalCredential(codeGitHubCredential) {
		t.Fatalf("credential name %q is not internal", codeGitHubCredential)
	}
	if env.creds.Get(context.Background(), codeGitHubCredential) == nil {
		t.Fatal("token not stored under the internal name")
	}
	if env.creds.Get(context.Background(), codeGitHubLegacyCredential) != nil {
		t.Fatal("token stored under the user-visible legacy name")
	}
}

func TestCodeGitHubLegacyCredentialRemovedNotMigrated(t *testing.T) {
	env := newCodeGitHubTestEnv(t)
	_ = env.creds.Set(context.Background(), codeGitHubLegacyCredential, &store.Credential{Type: store.CredBearer, Token: codeGitHubTestToken})
	if m := decodeMap(t, env.do(t, http.MethodGet, "/api/code/github/status")); m["connected"] != false {
		t.Fatalf("legacy (exposed) token still used: %v", m)
	}
	if env.creds.Get(context.Background(), codeGitHubLegacyCredential) != nil {
		t.Fatal("legacy credential not removed")
	}
	if env.creds.Get(context.Background(), codeGitHubCredential) != nil {
		t.Fatal("legacy token migrated instead of discarded")
	}
}

func TestCodeGitHubPlatformNoPersonalStoreNoTeamFallback(t *testing.T) {
	env := newCodeGitHubTestEnv(t)
	team := &memCodeCredStore{creds: map[string]*store.Credential{}}
	_ = env
	req := httptest.NewRequest(http.MethodGet, "/api/code/github/status", nil)
	req = req.WithContext(store.WithServices(req.Context(), &store.Services{Mode: store.ModePlatform, Credentials: team}))
	_ = team.Set(context.Background(), codeGitHubCredential, &store.Credential{Type: store.CredBearer, Token: codeGitHubTestToken})
	if tok, err := codeGitHubToken(req); err == nil || tok != "" {
		t.Fatalf("team store used for a personal GitHub token: %q %v", tok, err)
	}
}
