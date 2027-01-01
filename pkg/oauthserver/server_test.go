package oauthserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/gorilla/mux"
	"golang.org/x/crypto/bcrypt"

	"github.com/SAP/astonish/pkg/store"
)

type memoryStore struct {
	mu      sync.Mutex
	clients map[string]*store.OAuthClient
	codes   map[string]store.OAuthAuthorization
	tokens  []store.OAuthToken
	keys    []store.OAuthSigningKey
}

func (m *memoryStore) CreateOAuthClient(_ context.Context, client store.OAuthClient) error {
	m.clients[client.ClientID] = &client
	return nil
}
func (m *memoryStore) GetOAuthClient(_ context.Context, id string) (*store.OAuthClient, error) {
	return m.clients[id], nil
}
func (m *memoryStore) ListOAuthClients(_ context.Context) ([]store.OAuthClient, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	clients := make([]store.OAuthClient, 0, len(m.clients))
	for _, client := range m.clients {
		clients = append(clients, *client)
	}
	return clients, nil
}
func (m *memoryStore) ListOAuthClientsForOwner(_ context.Context, ownerID string) ([]store.OAuthClient, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	clients := make([]store.OAuthClient, 0)
	for _, client := range m.clients {
		if client.OwnerUserID == ownerID {
			clients = append(clients, *client)
		}
	}
	return clients, nil
}
func (m *memoryStore) UpdateOAuthClient(_ context.Context, updated store.OAuthClient) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	current := m.clients[updated.ClientID]
	if current == nil {
		return nil
	}
	if updated.SecretHash == "" {
		updated.SecretHash = current.SecretHash
	}
	m.clients[updated.ClientID] = &updated
	return nil
}
func (m *memoryStore) DeleteOAuthClient(_ context.Context, clientID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.clients, clientID)
	return nil
}
func (m *memoryStore) SaveOAuthAuthorization(_ context.Context, auth store.OAuthAuthorization) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.codes[auth.CodeHash] = auth
	return nil
}
func (m *memoryStore) ConsumeOAuthAuthorization(_ context.Context, key string, now time.Time) (*store.OAuthAuthorization, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	auth, ok := m.codes[key]
	if !ok || !auth.ConsumedAt.IsZero() || !auth.ExpiresAt.After(now) {
		return nil, nil
	}
	auth.ConsumedAt = now
	m.codes[key] = auth
	return &auth, nil
}
func (m *memoryStore) SaveOAuthToken(_ context.Context, token store.OAuthToken) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tokens = append(m.tokens, token)
	return nil
}
func (m *memoryStore) GetOAuthRefreshToken(_ context.Context, handleHash string) (*store.OAuthToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.tokens {
		if m.tokens[i].HandleHash == handleHash {
			token := m.tokens[i]
			return &token, nil
		}
	}
	return nil, nil
}
func (m *memoryStore) ConsumeOAuthRefreshToken(_ context.Context, handleHash string, now time.Time) (*store.OAuthToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.tokens {
		token := &m.tokens[i]
		if token.HandleHash != handleHash || !token.RevokedAt.IsZero() || !token.ExpiresAt.After(now) {
			continue
		}
		token.RevokedAt = now
		out := *token
		return &out, nil
	}
	return nil, nil
}
func (m *memoryStore) RevokeOAuthTokenFamily(context.Context, string, time.Time) error { return nil }
func (m *memoryStore) SaveOAuthConsent(context.Context, store.OAuthConsent) error      { return nil }
func (m *memoryStore) RevokeOAuthConsent(context.Context, string, string, string, time.Time) error {
	return nil
}
func (m *memoryStore) SaveOAuthSigningKey(_ context.Context, key store.OAuthSigningKey) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.keys = append(m.keys, key)
	return nil
}
func (m *memoryStore) ListOAuthSigningKeys(_ context.Context) ([]store.OAuthSigningKey, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]store.OAuthSigningKey(nil), m.keys...), nil
}

func TestOAuthProtectedResourceMetadataSupportsMCPResourcePath(t *testing.T) {
	backend := &memoryStore{clients: map[string]*store.OAuthClient{}, codes: map[string]store.OAuthAuthorization{}}
	server, err := New(Config{Issuer: "https://issuer.example", Resource: "https://issuer.example/api/mcp"}, backend, func(context.Context, *http.Request) (Subject, error) {
		return Subject{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	router := mux.NewRouter()
	RegisterRoutes(router, server)
	for _, path := range []string{
		"/.well-known/oauth-protected-resource",
		"/.well-known/oauth-protected-resource/api/mcp",
	} {
		result := httptest.NewRecorder()
		router.ServeHTTP(result, httptest.NewRequest(http.MethodGet, path, nil))
		if result.Code != http.StatusOK {
			t.Fatalf("%s status = %d, body=%s", path, result.Code, result.Body.String())
		}
		var metadata struct {
			Resource             string   `json:"resource"`
			AuthorizationServers []string `json:"authorization_servers"`
		}
		if err := json.NewDecoder(result.Body).Decode(&metadata); err != nil {
			t.Fatal(err)
		}
		if metadata.Resource != "https://issuer.example/api/mcp" || len(metadata.AuthorizationServers) != 1 || metadata.AuthorizationServers[0] != "https://issuer.example" {
			t.Fatalf("%s metadata = %#v", path, metadata)
		}
	}
}

func TestOAuthAuthorizeRedirectsUnauthenticatedBrowserToStudioLogin(t *testing.T) {
	backend := &memoryStore{clients: map[string]*store.OAuthClient{"extension": {
		ClientID: "extension", ClientType: "public", Active: true, OrgID: "org", TeamID: "team",
		RedirectURIs: []string{"https://extension-id.chromiumapp.org/oauth2"}, GrantTypes: []string{GrantAuthorizationCode}, Scopes: []string{ScopeChat},
	}}, codes: map[string]store.OAuthAuthorization{}}
	server, err := New(Config{Issuer: "https://issuer.example", Resource: "https://api.example", LoginPath: "/?existing=1"}, backend, func(context.Context, *http.Request) (Subject, error) {
		return Subject{}, errors.New("no session")
	})
	if err != nil {
		t.Fatal(err)
	}
	requestURI := "/oauth/authorize?response_type=code&client_id=extension&redirect_uri=https%3A%2F%2Fextension-id.chromiumapp.org%2Foauth2&scope=chat&state=state&code_challenge_method=S256&code_challenge=challenge"
	result := httptest.NewRecorder()
	server.Handler().ServeHTTP(result, httptest.NewRequest(http.MethodGet, requestURI, nil))
	if result.Code != http.StatusFound {
		t.Fatalf("authorize status = %d, body=%s", result.Code, result.Body.String())
	}
	location, err := url.Parse(result.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if location.Path != "/" || location.Query().Get("existing") != "1" || location.Query().Get("oauth_continue") != requestURI {
		t.Fatalf("login continuation = %q", location.String())
	}
}

func TestOAuthAuthorizationCodePKCEAndAudience(t *testing.T) {
	secret, err := bcrypt.GenerateFromPassword([]byte("secret"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	backend := &memoryStore{clients: map[string]*store.OAuthClient{"client": {ClientID: "client", ClientType: "confidential", SecretHash: string(secret), Active: true, OrgID: "org", TeamID: "team", RedirectURIs: []string{"https://client.example/callback"}, GrantTypes: []string{GrantAuthorizationCode}, Scopes: []string{"tool:execute", "offline_access"}, Resources: []string{"https://api.example"}}}, codes: map[string]store.OAuthAuthorization{}}
	server, err := New(Config{Issuer: "https://issuer.example", Resource: "https://api.example"}, backend, func(context.Context, *http.Request) (Subject, error) {
		return Subject{ID: "user", OrgID: "org", TeamID: "team"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	verifier := "a-long-pkce-verifier"
	authorize := httptest.NewRequest(http.MethodGet, "/oauth/authorize?response_type=code&client_id=client&redirect_uri=https%3A%2F%2Fclient.example%2Fcallback&code_challenge_method=S256&code_challenge="+url.QueryEscape(pkceS256(verifier))+"&scope=tool%3Aexecute%20offline_access&resource=https%3A%2F%2Fapi.example&state=state", nil)
	result := httptest.NewRecorder()
	server.Handler().ServeHTTP(result, authorize)
	if result.Code != http.StatusFound {
		t.Fatalf("authorize status = %d, body=%s", result.Code, result.Body.String())
	}
	code := mustCode(t, result.Header().Get("Location"))

	form := url.Values{"grant_type": {GrantAuthorizationCode}, "code": {code}, "redirect_uri": {"https://client.example/callback"}, "code_verifier": {verifier}}
	token := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(form.Encode()))
	token.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	token.SetBasicAuth("client", "secret")
	result = httptest.NewRecorder()
	server.Handler().ServeHTTP(result, token)
	if result.Code != http.StatusOK {
		t.Fatalf("token status = %d, body=%s", result.Code, result.Body.String())
	}
	var response struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.NewDecoder(result.Body).Decode(&response); err != nil {
		t.Fatal(err)
	}
	if response.RefreshToken == "" || len(backend.tokens) != 1 {
		t.Fatalf("expected persisted refresh token")
	}
	claims := jwt.MapClaims{}
	parsed, err := jwt.ParseWithClaims(response.AccessToken, claims, func(token *jwt.Token) (any, error) { return &server.signing.key.PublicKey, nil })
	if err != nil || !parsed.Valid {
		t.Fatalf("parse access token: %v", err)
	}
	if claims["sub"] != "user" || claims["org_id"] != "org" || claims["team_id"] != "team" {
		t.Fatalf("identity claims = %#v", claims)
	}
	if audience, ok := claims["aud"].([]any); !ok || len(audience) != 1 || audience[0] != "https://api.example" {
		t.Fatalf("audience = %#v", claims["aud"])
	}
}

func TestOAuthAuthorizationCodeDefaultsAudienceToProtectedResource(t *testing.T) {
	secret, err := bcrypt.GenerateFromPassword([]byte("secret"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	backend := &memoryStore{clients: map[string]*store.OAuthClient{"client": {ClientID: "client", ClientType: "confidential", SecretHash: string(secret), Active: true, OrgID: "org", TeamID: "team", RedirectURIs: []string{"https://client.example/callback"}, GrantTypes: []string{GrantAuthorizationCode}, Scopes: []string{ScopeToolExecute}}}, codes: map[string]store.OAuthAuthorization{}}
	server, err := New(Config{Issuer: "https://issuer.example", Resource: "https://issuer.example/api/mcp"}, backend, func(context.Context, *http.Request) (Subject, error) { return Subject{ID: "user", OrgID: "org"}, nil })
	if err != nil {
		t.Fatal(err)
	}

	verifier := "a-long-pkce-verifier"
	authorize := httptest.NewRequest(http.MethodGet, "/oauth/authorize?response_type=code&client_id=client&redirect_uri=https%3A%2F%2Fclient.example%2Fcallback&code_challenge_method=S256&code_challenge="+url.QueryEscape(pkceS256(verifier))+"&scope=tool%3Aexecute", nil)
	result := httptest.NewRecorder()
	server.Handler().ServeHTTP(result, authorize)
	if result.Code != http.StatusFound {
		t.Fatalf("authorize status = %d, body=%s", result.Code, result.Body.String())
	}

	form := url.Values{"grant_type": {GrantAuthorizationCode}, "code": {mustCode(t, result.Header().Get("Location"))}, "redirect_uri": {"https://client.example/callback"}, "code_verifier": {verifier}}
	tokenRequest := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(form.Encode()))
	tokenRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tokenRequest.SetBasicAuth("client", "secret")
	result = httptest.NewRecorder()
	server.Handler().ServeHTTP(result, tokenRequest)
	if result.Code != http.StatusOK {
		t.Fatalf("token status = %d, body=%s", result.Code, result.Body.String())
	}

	var response struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(result.Body).Decode(&response); err != nil {
		t.Fatal(err)
	}
	if _, err := server.ValidateBearer(context.Background(), "Bearer "+response.AccessToken, "", []string{ScopeToolExecute}, "mcp"); err != nil {
		t.Fatalf("MCP bearer validation after authorization code exchange: %v", err)
	}
}

func TestOAuthAuthorizationCodeAcceptsProtocolAndGrantedCapabilityScopes(t *testing.T) {
	backend := &memoryStore{clients: map[string]*store.OAuthClient{"client": {ClientID: "client", ClientType: "public", Active: true, OrgID: "org", TeamID: "team", RedirectURIs: []string{"https://client.example/callback"}, GrantTypes: []string{GrantAuthorizationCode}, Scopes: []string{ScopeToolExecute, ScopeChat}, Resources: []string{"https://api.example"}}}, codes: map[string]store.OAuthAuthorization{}}
	server, err := New(Config{Issuer: "https://issuer.example", Resource: "https://api.example"}, backend, func(context.Context, *http.Request) (Subject, error) { return Subject{ID: "user", OrgID: "org"}, nil })
	if err != nil {
		t.Fatal(err)
	}

	request := httptest.NewRequest(http.MethodGet, "/oauth/authorize?response_type=code&client_id=client&redirect_uri=https%3A%2F%2Fclient.example%2Fcallback&code_challenge_method=S256&code_challenge=test&scope=openid+offline_access+tool%3Aexecute+chat&resource=https%3A%2F%2Fapi.example", nil)
	result := httptest.NewRecorder()
	server.Handler().ServeHTTP(result, request)
	if result.Code != http.StatusFound {
		t.Fatalf("authorize status = %d, body=%s", result.Code, result.Body.String())
	}
	for _, authorization := range backend.codes {
		if got, want := strings.Join(authorization.Scopes, " "), "openid offline_access tool:execute chat"; got != want {
			t.Fatalf("authorization scopes = %q, want %q", got, want)
		}
	}
}

func TestOAuthRejectsMissingPKCEAndWrongRedirect(t *testing.T) {
	backend := &memoryStore{clients: map[string]*store.OAuthClient{"client": {ClientID: "client", ClientType: "public", Active: true, OrgID: "org", RedirectURIs: []string{"https://client.example/callback"}, GrantTypes: []string{GrantAuthorizationCode}}}, codes: map[string]store.OAuthAuthorization{}}
	server, err := New(Config{Issuer: "https://issuer.example", Resource: "https://api.example"}, backend, func(context.Context, *http.Request) (Subject, error) { return Subject{ID: "user", OrgID: "org"}, nil })
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		"/oauth/authorize?response_type=code&client_id=client&redirect_uri=https%3A%2F%2Fclient.example%2Fcallback",
		"/oauth/authorize?response_type=code&client_id=client&redirect_uri=https%3A%2F%2Fevil.example%2Fcallback&code_challenge_method=S256&code_challenge=test",
	} {
		result := httptest.NewRecorder()
		server.Handler().ServeHTTP(result, httptest.NewRequest(http.MethodGet, path, nil))
		if result.Code != http.StatusBadRequest {
			t.Fatalf("%s status = %d", path, result.Code)
		}
	}
}

func TestChromeExtensionAuthorizationUsesAuthenticatedTenant(t *testing.T) {
	backend := &memoryStore{clients: map[string]*store.OAuthClient{}, codes: map[string]store.OAuthAuthorization{}}
	server, err := New(Config{Issuer: "https://issuer.example", Resource: "https://api.example"}, backend, func(context.Context, *http.Request) (Subject, error) {
		return Subject{ID: "user", OrgID: "org", TeamID: "team"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	request := httptest.NewRequest(http.MethodGet, "/oauth/authorize?response_type=code&client_id="+ChromeExtensionClientID+"&redirect_uri="+url.QueryEscape(ChromeExtensionRedirectURI)+"&code_challenge_method=S256&code_challenge=test&scope=chat+tool%3Aexecute+offline_access", nil)
	result := httptest.NewRecorder()
	server.Handler().ServeHTTP(result, request)
	if result.Code != http.StatusFound {
		t.Fatalf("authorize status = %d, body=%s", result.Code, result.Body.String())
	}
	if result.Header().Get("Location") == "" || !strings.HasPrefix(result.Header().Get("Location"), ChromeExtensionRedirectURI) {
		t.Fatalf("callback location = %q", result.Header().Get("Location"))
	}
	for _, authorization := range backend.codes {
		if authorization.ClientID != ChromeExtensionClientID || authorization.OrgID != "org" || authorization.TeamID != "team" {
			t.Fatalf("authorization tenant binding = %#v", authorization)
		}
		if !contains(authorization.Scopes, ScopeChat) || !contains(authorization.Scopes, ScopeToolExecute) || !contains(authorization.Scopes, "offline_access") || len(authorization.Scopes) != 3 {
			t.Fatalf("authorization scopes = %q", strings.Join(authorization.Scopes, " "))
		}
	}
}

func TestCLIAuthorizationAcceptsLoopbackRedirectAndAuthenticatedTenant(t *testing.T) {
	backend := &memoryStore{clients: map[string]*store.OAuthClient{}, codes: map[string]store.OAuthAuthorization{}}
	server, err := New(Config{Issuer: "https://issuer.example", Resource: "https://api.example"}, backend, func(context.Context, *http.Request) (Subject, error) {
		return Subject{ID: "user", OrgID: "org", TeamID: "team"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	redirect := "http://127.0.0.1:54321" + CLIRedirectPath
	request := httptest.NewRequest(http.MethodGet, "/oauth/authorize?response_type=code&client_id="+CLIClientID+"&redirect_uri="+url.QueryEscape(redirect)+"&code_challenge_method=S256&code_challenge=test&scope=openid+offline_access+chat+chat%3Atools", nil)
	result := httptest.NewRecorder()
	server.Handler().ServeHTTP(result, request)
	if result.Code != http.StatusFound {
		t.Fatalf("authorize status = %d, body=%s", result.Code, result.Body.String())
	}
	if !strings.HasPrefix(result.Header().Get("Location"), redirect) {
		t.Fatalf("callback location = %q", result.Header().Get("Location"))
	}
	for _, authorization := range backend.codes {
		if authorization.ClientID != CLIClientID || authorization.OrgID != "org" || authorization.TeamID != "team" {
			t.Fatalf("CLI authorization tenant binding = %#v", authorization)
		}
		// The CLI and the desktop app run agent turns whose tools need
		// chat:tools next to chat; tool:execute (MCP) is not granted.
		if !contains(authorization.Scopes, ScopeChat) || !contains(authorization.Scopes, ScopeChatTools) || contains(authorization.Scopes, ScopeToolExecute) || !contains(authorization.Scopes, "offline_access") {
			t.Fatalf("CLI authorization scopes = %v", authorization.Scopes)
		}
		if authorization.RedirectURI != redirect {
			t.Fatalf("CLI authorization redirect = %q", authorization.RedirectURI)
		}
	}
}

func TestCLIAuthorizationRejectsNonLoopbackRedirect(t *testing.T) {
	backend := &memoryStore{clients: map[string]*store.OAuthClient{}, codes: map[string]store.OAuthAuthorization{}}
	server, err := New(Config{Issuer: "https://issuer.example", Resource: "https://api.example"}, backend, func(context.Context, *http.Request) (Subject, error) {
		return Subject{ID: "user", OrgID: "org", TeamID: "team"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	request := httptest.NewRequest(http.MethodGet, "/oauth/authorize?response_type=code&client_id="+CLIClientID+"&redirect_uri=http%3A%2F%2Fexample.com%2Foauth%2Fcallback&code_challenge_method=S256&code_challenge=test&scope=chat", nil)
	result := httptest.NewRecorder()
	server.Handler().ServeHTTP(result, request)
	if result.Code != http.StatusBadRequest {
		t.Fatalf("authorize status = %d, body=%s", result.Code, result.Body.String())
	}
}

func TestChromeExtensionRejectsUnpinnedRedirectURI(t *testing.T) {
	backend := &memoryStore{clients: map[string]*store.OAuthClient{}, codes: map[string]store.OAuthAuthorization{}}
	server, err := New(Config{Issuer: "https://issuer.example", Resource: "https://api.example"}, backend, func(context.Context, *http.Request) (Subject, error) {
		return Subject{ID: "user", OrgID: "org", TeamID: "team"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	request := httptest.NewRequest(http.MethodGet, "/oauth/authorize?response_type=code&client_id="+ChromeExtensionClientID+"&redirect_uri=https%3A%2F%2Fevil-extension.chromiumapp.org%2Foauth2&code_challenge_method=S256&code_challenge=test&scope=chat", nil)
	result := httptest.NewRecorder()
	server.Handler().ServeHTTP(result, request)
	if result.Code != http.StatusBadRequest {
		t.Fatalf("authorize status = %d, body=%s", result.Code, result.Body.String())
	}
}

func mustCode(t *testing.T, location string) string {
	t.Helper()
	u, err := url.Parse(location)
	if err != nil {
		t.Fatal(err)
	}
	code := u.Query().Get("code")
	if code == "" {
		t.Fatalf("missing code in %q", location)
	}
	return code
}

// The CLI client's scopes are advertised so clients request tool:execute
// only from a server that grants it.
func TestDiscoveryAdvertisesCLIScopes(t *testing.T) {
	backend := &memoryStore{clients: map[string]*store.OAuthClient{}, codes: map[string]store.OAuthAuthorization{}}
	server, err := New(Config{Issuer: "https://issuer.example", Resource: "https://api.example"}, backend, func(context.Context, *http.Request) (Subject, error) { return Subject{}, nil })
	if err != nil {
		t.Fatal(err)
	}
	result := httptest.NewRecorder()
	server.Handler().ServeHTTP(result, httptest.NewRequest(http.MethodGet, "/.well-known/oauth-authorization-server", nil))
	var doc map[string]any
	if err := json.Unmarshal(result.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	got, _ := doc[CLIScopesMetadataKey].([]any)
	if len(got) != 5 || got[0] != ScopeChat || got[1] != ScopeChatTools || got[2] != ScopeApps || got[3] != ScopeBots || got[4] != ScopeCode {
		t.Fatalf("%s = %#v", CLIScopesMetadataKey, doc[CLIScopesMetadataKey])
	}
}

// The CLI client cannot obtain tool:execute, so its tokens never reach MCP.
func TestCLIAuthorizationRejectsToolExecute(t *testing.T) {
	backend := &memoryStore{clients: map[string]*store.OAuthClient{}, codes: map[string]store.OAuthAuthorization{}}
	server, err := New(Config{Issuer: "https://issuer.example", Resource: "https://api.example"}, backend, func(context.Context, *http.Request) (Subject, error) {
		return Subject{ID: "user", OrgID: "org", TeamID: "team"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	redirect := "http://127.0.0.1:54321" + CLIRedirectPath
	request := httptest.NewRequest(http.MethodGet, "/oauth/authorize?response_type=code&client_id="+CLIClientID+"&redirect_uri="+url.QueryEscape(redirect)+"&code_challenge_method=S256&code_challenge=test&scope=chat+tool%3Aexecute", nil)
	result := httptest.NewRecorder()
	server.Handler().ServeHTTP(result, request)
	if result.Code != http.StatusBadRequest || !strings.Contains(result.Body.String(), "invalid_scope") {
		t.Fatalf("authorize = %d %s, want invalid_scope", result.Code, result.Body.String())
	}
}

// The CLI and desktop client may request apps, the Apps API permission. It
// still never gains tool:execute.
func TestCLIAuthorizationGrantsApps(t *testing.T) {
	backend := &memoryStore{clients: map[string]*store.OAuthClient{}, codes: map[string]store.OAuthAuthorization{}}
	server, err := New(Config{Issuer: "https://issuer.example", Resource: "https://api.example"}, backend, func(context.Context, *http.Request) (Subject, error) {
		return Subject{ID: "user", OrgID: "org", TeamID: "team"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	redirect := "http://127.0.0.1:54321" + CLIRedirectPath
	request := httptest.NewRequest(http.MethodGet, "/oauth/authorize?response_type=code&client_id="+CLIClientID+"&redirect_uri="+url.QueryEscape(redirect)+"&code_challenge_method=S256&code_challenge=test&scope=openid+offline_access+chat+chat%3Atools+apps", nil)
	result := httptest.NewRecorder()
	server.Handler().ServeHTTP(result, request)
	if result.Code != http.StatusFound {
		t.Fatalf("authorize status = %d, body=%s", result.Code, result.Body.String())
	}
	if len(backend.codes) == 0 {
		t.Fatal("no authorization recorded")
	}
	for _, authorization := range backend.codes {
		if !contains(authorization.Scopes, ScopeApps) || !contains(authorization.Scopes, ScopeChat) || !contains(authorization.Scopes, ScopeChatTools) || contains(authorization.Scopes, ScopeToolExecute) {
			t.Fatalf("CLI authorization scopes = %v", authorization.Scopes)
		}
	}
}

// The CLI/desktop client may request bots, and gets it with its other scopes.
func TestCLIAuthorizationGrantsBots(t *testing.T) {
	backend := &memoryStore{clients: map[string]*store.OAuthClient{}, codes: map[string]store.OAuthAuthorization{}}
	server, err := New(Config{Issuer: "https://issuer.example", Resource: "https://api.example"}, backend, func(context.Context, *http.Request) (Subject, error) {
		return Subject{ID: "user", OrgID: "org", TeamID: "team"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	redirect := "http://127.0.0.1:54321" + CLIRedirectPath
	request := httptest.NewRequest(http.MethodGet, "/oauth/authorize?response_type=code&client_id="+CLIClientID+"&redirect_uri="+url.QueryEscape(redirect)+"&code_challenge_method=S256&code_challenge=test&scope=openid+offline_access+chat+chat%3Atools+apps+bots", nil)
	result := httptest.NewRecorder()
	server.Handler().ServeHTTP(result, request)
	if result.Code != http.StatusFound {
		t.Fatalf("authorize status = %d, body=%s", result.Code, result.Body.String())
	}
	if len(backend.codes) == 0 {
		t.Fatal("no authorization recorded")
	}
	for _, authorization := range backend.codes {
		if !contains(authorization.Scopes, ScopeBots) || !contains(authorization.Scopes, ScopeApps) || !contains(authorization.Scopes, ScopeChat) || !contains(authorization.Scopes, ScopeChatTools) || contains(authorization.Scopes, ScopeToolExecute) {
			t.Fatalf("CLI authorization scopes = %v", authorization.Scopes)
		}
	}
}

// The CLI/desktop client may request code, and gets it with its other scopes.
func TestCLIAuthorizationGrantsCode(t *testing.T) {
	backend := &memoryStore{clients: map[string]*store.OAuthClient{}, codes: map[string]store.OAuthAuthorization{}}
	server, err := New(Config{Issuer: "https://issuer.example", Resource: "https://api.example"}, backend, func(context.Context, *http.Request) (Subject, error) {
		return Subject{ID: "user", OrgID: "org", TeamID: "team"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	redirect := "http://127.0.0.1:54321" + CLIRedirectPath
	request := httptest.NewRequest(http.MethodGet, "/oauth/authorize?response_type=code&client_id="+CLIClientID+"&redirect_uri="+url.QueryEscape(redirect)+"&code_challenge_method=S256&code_challenge=test&scope=openid+offline_access+chat+chat%3Atools+apps+bots+code", nil)
	result := httptest.NewRecorder()
	server.Handler().ServeHTTP(result, request)
	if result.Code != http.StatusFound {
		t.Fatalf("authorize status = %d, body=%s", result.Code, result.Body.String())
	}
	if len(backend.codes) == 0 {
		t.Fatal("no authorization recorded")
	}
	for _, authorization := range backend.codes {
		if !contains(authorization.Scopes, ScopeCode) || !contains(authorization.Scopes, ScopeBots) || !contains(authorization.Scopes, ScopeApps) || !contains(authorization.Scopes, ScopeChat) || !contains(authorization.Scopes, ScopeChatTools) || contains(authorization.Scopes, ScopeToolExecute) {
			t.Fatalf("CLI authorization scopes = %v", authorization.Scopes)
		}
	}
}

// A sign-in made before apps existed keeps its scopes on refresh: apps is
// gained only by signing in again.
func TestRefreshKeepsScopesWithoutApps(t *testing.T) {
	backend := &memoryStore{clients: map[string]*store.OAuthClient{}, codes: map[string]store.OAuthAuthorization{}}
	server, err := New(Config{Issuer: "https://issuer.example", Resource: "https://api.example"}, backend, func(context.Context, *http.Request) (Subject, error) {
		return Subject{ID: "user", OrgID: "org", TeamID: "team"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	redirect := "http://127.0.0.1:54321" + CLIRedirectPath
	verifier := "a-long-pkce-verifier-for-refresh"
	authorize := httptest.NewRequest(http.MethodGet, "/oauth/authorize?response_type=code&client_id="+CLIClientID+"&redirect_uri="+url.QueryEscape(redirect)+"&code_challenge_method=S256&code_challenge="+url.QueryEscape(pkceS256(verifier))+"&scope=offline_access+chat+chat%3Atools", nil)
	result := httptest.NewRecorder()
	server.Handler().ServeHTTP(result, authorize)
	if result.Code != http.StatusFound {
		t.Fatalf("authorize status = %d, body=%s", result.Code, result.Body.String())
	}
	code := mustCode(t, result.Header().Get("Location"))

	tokenRequest := func(form url.Values) (accessToken, refreshToken string) {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(form.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		result := httptest.NewRecorder()
		server.Handler().ServeHTTP(result, request)
		if result.Code != http.StatusOK {
			t.Fatalf("token status = %d, body=%s", result.Code, result.Body.String())
		}
		var response struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
		}
		if err := json.NewDecoder(result.Body).Decode(&response); err != nil {
			t.Fatal(err)
		}
		return response.AccessToken, response.RefreshToken
	}
	_, refresh := tokenRequest(url.Values{"grant_type": {GrantAuthorizationCode}, "client_id": {CLIClientID}, "code": {code}, "redirect_uri": {redirect}, "code_verifier": {verifier}})
	if refresh == "" {
		t.Fatal("no refresh token issued")
	}
	access, _ := tokenRequest(url.Values{"grant_type": {GrantRefreshToken}, "client_id": {CLIClientID}, "refresh_token": {refresh}})
	principal, err := server.ValidateBearer(context.Background(), "Bearer "+access, "", nil, "studio")
	if err != nil {
		t.Fatalf("validate refreshed token: %v", err)
	}
	if principal.HasScope(ScopeApps) || !principal.HasScope(ScopeChat) || !principal.HasScope(ScopeChatTools) {
		t.Fatalf("refreshed scopes = %v", principal.Scopes)
	}
}

func TestIsOAuthAccessToken(t *testing.T) {
	server := newValidatorServer(t)
	ours := validValidatorToken(t, server, nil)
	if !server.IsOAuthAccessToken(ours) || !server.IsOAuthAccessToken("Bearer "+ours) {
		t.Fatal("our issued token was not recognised")
	}
	expired := validValidatorToken(t, server, jwt.MapClaims{"exp": time.Now().Add(-time.Hour).Unix()})
	if !server.IsOAuthAccessToken(expired) {
		t.Fatal("our expired token was not recognised")
	}
	other := validValidatorToken(t, server, jwt.MapClaims{"iss": "https://other.example"})
	if server.IsOAuthAccessToken(other) {
		t.Fatal("a token from another issuer was recognised")
	}
	random := signedToken(t, jwt.SigningMethodHS256, nil, "", jwt.MapClaims{"sub": "user", "exp": time.Now().Add(time.Hour).Unix()})
	if server.IsOAuthAccessToken(random) {
		t.Fatal("a random JWT was recognised")
	}
	noClient := validValidatorToken(t, server, jwt.MapClaims{"client_id": ""})
	if server.IsOAuthAccessToken(noClient) || server.IsOAuthAccessToken("not-a-jwt") {
		t.Fatal("a token without client or a non-JWT was recognised")
	}
}
