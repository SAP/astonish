package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/mux"

	"github.com/SAP/astonish/pkg/githubclient"
	"github.com/SAP/astonish/pkg/store"
)

const codeGitHubTestToken = "gho_test_secret_token_123"

type memCodeCredStore struct {
	mockCredentialStore
	mu    sync.Mutex
	creds map[string]*store.Credential
}

func (m *memCodeCredStore) Get(_ context.Context, name string) *store.Credential {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.creds[name]
}

func (m *memCodeCredStore) Set(_ context.Context, name string, c *store.Credential) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.creds[name] = c
	return nil
}

func (m *memCodeCredStore) Remove(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.creds, name)
	return nil
}

type fakeGitHubForAPI struct {
	mu       sync.Mutex
	approved bool
	polls    int
}

type codeGitHubTestEnv struct {
	router *mux.Router
	creds  *memCodeCredStore
	gh     *fakeGitHubForAPI
	bodies []string
}

func newCodeGitHubTestEnv(t *testing.T, clientID string, interval int) *codeGitHubTestEnv {
	t.Helper()
	gh := &fakeGitHubForAPI{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gh.mu.Lock()
		defer gh.mu.Unlock()
		switch r.URL.Path {
		case "/login/device/code":
			_ = json.NewEncoder(w).Encode(map[string]any{"device_code": "server-only-device-code", "user_code": "WXYZ-1234", "verification_uri": "http://fake/login/device", "expires_in": 600, "interval": interval})
		case "/login/oauth/access_token":
			gh.polls++
			if !gh.approved {
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "authorization_pending"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"access_token": codeGitHubTestToken})
		default:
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
		}
	}))
	t.Cleanup(srv.Close)
	old := codeGitHubConfig
	codeGitHubConfig = func() githubclient.Config {
		return githubclient.Config{WebURL: srv.URL, APIURL: srv.URL, ClientID: clientID, HTTP: srv.Client()}
	}
	t.Cleanup(func() { codeGitHubConfig = old })
	codeGitHubDevices.Lock()
	codeGitHubDevices.m = map[string]*codeGitHubPending{}
	codeGitHubDevices.Unlock()
	env := &codeGitHubTestEnv{router: mux.NewRouter(), creds: &memCodeCredStore{creds: map[string]*store.Credential{}}, gh: gh}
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

// pollDue makes every pending device poll eligible to reach GitHub now.
func pollDue() {
	codeGitHubDevices.Lock()
	for _, p := range codeGitHubDevices.m {
		p.next = time.Now().Add(-time.Second)
	}
	codeGitHubDevices.Unlock()
}

func decodeMap(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return m
}

func (e *codeGitHubTestEnv) connect(t *testing.T) {
	t.Helper()
	if rec := e.do(t, http.MethodPost, "/api/code/github/device/start"); rec.Code != http.StatusOK {
		t.Fatalf("start = %d %s", rec.Code, rec.Body.String())
	}
	e.gh.mu.Lock()
	e.gh.approved = true
	e.gh.mu.Unlock()
	pollDue()
	rec := e.do(t, http.MethodPost, "/api/code/github/device/poll")
	if m := decodeMap(t, rec); m["status"] != "connected" {
		t.Fatalf("poll = %v", m)
	}
}

func TestCodeGitHubStatusNotConfigured(t *testing.T) {
	env := newCodeGitHubTestEnv(t, "", 0)
	m := decodeMap(t, env.do(t, http.MethodGet, "/api/code/github/status"))
	if m["configured"] != false || m["connected"] != false {
		t.Fatalf("status = %v", m)
	}
	rec := env.do(t, http.MethodPost, "/api/code/github/device/start")
	if rec.Code != http.StatusPreconditionFailed || !strings.Contains(rec.Body.String(), "ASTONISH_GITHUB_CLIENT_ID") {
		t.Fatalf("start = %d %s", rec.Code, rec.Body.String())
	}
}

func TestCodeGitHubDeviceFlowStoresTokenNotReturned(t *testing.T) {
	env := newCodeGitHubTestEnv(t, "cid", 0)
	rec := env.do(t, http.MethodPost, "/api/code/github/device/start")
	m := decodeMap(t, rec)
	if rec.Code != http.StatusOK || m["userCode"] != "WXYZ-1234" || m["verificationUri"] != "http://fake/login/device" {
		t.Fatalf("start = %d %v", rec.Code, m)
	}
	if strings.Contains(rec.Body.String(), "server-only-device-code") {
		t.Fatal("device code leaked to the browser")
	}
	pollDue()
	if m := decodeMap(t, env.do(t, http.MethodPost, "/api/code/github/device/poll")); m["status"] != "pending" {
		t.Fatalf("poll before approval = %v", m)
	}
	env.gh.mu.Lock()
	env.gh.approved = true
	env.gh.mu.Unlock()
	pollDue()
	if m := decodeMap(t, env.do(t, http.MethodPost, "/api/code/github/device/poll")); m["status"] != "connected" || m["login"] != "tester" {
		t.Fatalf("poll after approval = %v", m)
	}
	cred := env.creds.Get(context.Background(), codeGitHubCredential)
	if cred == nil || cred.Token != codeGitHubTestToken || cred.Type != store.CredBearer {
		t.Fatalf("credential not stored: %+v", cred)
	}
	m = decodeMap(t, env.do(t, http.MethodGet, "/api/code/github/status"))
	if m["connected"] != true || m["login"] != "tester" || m["configured"] != true {
		t.Fatalf("status = %v", m)
	}
	if rec := env.do(t, http.MethodPost, "/api/code/github/device/poll"); rec.Code != http.StatusConflict {
		t.Fatalf("poll without pending = %d", rec.Code)
	}
	env.do(t, http.MethodGet, "/api/code/github/owners")
	for _, b := range env.bodies {
		if strings.Contains(b, codeGitHubTestToken) {
			t.Fatalf("token leaked in response body %q", b)
		}
	}
}

func TestCodeGitHubPollRespectsInterval(t *testing.T) {
	env := newCodeGitHubTestEnv(t, "cid", 5)
	env.do(t, http.MethodPost, "/api/code/github/device/start")
	for i := 0; i < 3; i++ {
		if m := decodeMap(t, env.do(t, http.MethodPost, "/api/code/github/device/poll")); m["status"] != "pending" {
			t.Fatalf("poll = %v", m)
		}
	}
	env.gh.mu.Lock()
	polls := env.gh.polls
	env.gh.mu.Unlock()
	if polls != 0 {
		t.Fatalf("GitHub polled %d times before the interval elapsed", polls)
	}
	// Elapse the interval: the next poll reaches GitHub.
	pollDue()
	env.do(t, http.MethodPost, "/api/code/github/device/poll")
	env.gh.mu.Lock()
	polls = env.gh.polls
	env.gh.mu.Unlock()
	if polls != 1 {
		t.Fatalf("expected one GitHub poll, got %d", polls)
	}
}

func TestCodeGitHubOwnersRequiresConnection(t *testing.T) {
	env := newCodeGitHubTestEnv(t, "cid", 0)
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
	env := newCodeGitHubTestEnv(t, "cid", 0)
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
