package api

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/store"
	jose "github.com/go-jose/go-jose/v4"
	josejwt "github.com/go-jose/go-jose/v4/jwt"
	"github.com/google/uuid"
)

type refreshOIDCOrg struct {
	store.OrgDataStore
	teams store.TeamManagementStore
}

func (o *refreshOIDCOrg) Teams() store.TeamManagementStore { return o.teams }

type refreshOIDCTeams struct{ store.TeamManagementStore }

func (s *refreshOIDCTeams) GetUserTeams(context.Context, string) ([]*store.TeamMembership, error) {
	return []*store.TeamMembership{{TeamID: "general"}}, nil
}
func (s *refreshOIDCTeams) GetTeam(context.Context, string) (*store.Team, error) {
	return &store.Team{ID: "general", Slug: "general", Name: "General"}, nil
}

// Exercise discovery, signed ID-token verification, the callback and CLI polling
// over actual HTTP; a failed refresh-row insert must never publish credentials.
func TestRefreshSessionHTTPOIDCPersistence(t *testing.T) {
	for _, clientType := range []string{"web", "cli"} {
		t.Run(clientType, func(t *testing.T) {
			f := newRefreshFixture(t)
			f.backend.orgData = &refreshOIDCOrg{teams: &refreshOIDCTeams{}}
			key, err := rsa.GenerateKey(rand.Reader, 2048)
			if err != nil {
				t.Fatal(err)
			}
			var issuer, idToken string
			idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/.well-known/openid-configuration":
					_ = json.NewEncoder(w).Encode(map[string]any{"issuer": issuer, "authorization_endpoint": issuer + "/authorize", "token_endpoint": issuer + "/token", "jwks_uri": issuer + "/jwks", "id_token_signing_alg_values_supported": []string{"RS256"}})
				case "/jwks":
					_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "test", Algorithm: "RS256", Use: "sig"}}})
				case "/token":
					_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "idp-access", "token_type": "Bearer", "id_token": idToken})
				default:
					http.NotFound(w, r)
				}
			}))
			defer idp.Close()
			issuer = idp.URL
			signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithHeader("kid", "test"))
			if err != nil {
				t.Fatal(err)
			}
			idToken, err = josejwt.Signed(signer).Claims(map[string]any{"iss": issuer, "sub": "refresh-subject", "aud": "refresh-client", "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "nonce": "refresh-nonce", "email": f.user.Email, "email_verified": true}).Serialize()
			if err != nil {
				t.Fatal(err)
			}
			f.user.OIDCIssuer = issuer
			f.user.OIDCSubject = "refresh-subject"
			if err := f.db.Users().Update(context.Background(), f.user); err != nil {
				t.Fatal(err)
			}
			provider := &store.OIDCProvider{ID: uuid.NewString(), Name: "Test", IssuerURL: issuer, ClientID: "refresh-client", ClientSecret: "secret", Enabled: true, Scopes: []string{"openid"}}
			if err := f.db.OIDCProviders().Create(context.Background(), provider); err != nil {
				t.Fatal(err)
			}
			devices := &memoryDeviceSessionStore{sessions: map[string]*deviceSession{}, byState: map[string]string{}}
			sess := &deviceSession{Security: deviceSecurity{Authorized: true, PKCEVerifier: "refresh-verifier", BrowserHash: ssoSecretHash("browser-secret")}, DeviceCode: "refresh-code", State: "refresh-state", Nonce: "refresh-nonce", ProviderID: provider.ID, ClientType: clientType, Status: deviceStatusPending, CreatedAt: time.Now()}
			if err := devices.Create(context.Background(), sess); err != nil {
				t.Fatal(err)
			}
			h := NewSSOHandlerWithPG(f.pa, devices)
			old := platformBackendInstance
			platformBackendInstance = f.backend
			defer func() { platformBackendInstance = old }()
			_, err = f.db.PlatformDB().Exec(`CREATE TRIGGER fail_oidc_session BEFORE INSERT ON login_sessions BEGIN SELECT RAISE(ABORT, 'injected OIDC persistence failure'); END`)
			if err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(http.HandlerFunc(h.handleCallback))
			defer server.Close()
			callbackReq, _ := http.NewRequest("GET", server.URL+"?state=refresh-state&code=idp-code", nil)
			callbackReq.AddCookie(&http.Cookie{Name: ssoBrowserCookieName(sess.DeviceCode), Value: "browser-secret"})
			resp, err := http.DefaultClient.Do(callbackReq)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			assertNoIssuedTokens(t, authResponse{}, resp.Cookies())
			sess = devices.GetByCode(context.Background(), sess.DeviceCode)
			if sess.Status != deviceStatusFailed || sess.AccessToken != "" || sess.RefreshToken != "" || sess.ErrorMessage != "failed to create session" {
				t.Fatalf("untracked OIDC credentials published: %+v", sess)
			}
			poll := httptest.NewServer(http.HandlerFunc(h.handlePoll))
			defer poll.Close()
			req, _ := http.NewRequest("POST", poll.URL, strings.NewReader(`{"device_code":"refresh-code"}`))
			result, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer result.Body.Close()
			var body map[string]any
			_ = json.NewDecoder(result.Body).Decode(&body)
			if body["access_token"] != nil || body["refresh_token"] != nil {
				t.Fatalf("poll leaked tokens: %v", body)
			}
		})
	}
}
