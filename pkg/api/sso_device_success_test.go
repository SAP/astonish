package api

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	josejwt "github.com/go-jose/go-jose/v4/jwt"
	"github.com/google/uuid"
	"github.com/gorilla/mux"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/store"
)

// Exercise the successful browser and terminal journeys without manufacturing
// completed device rows: the provider verifies PKCE and signs the real nonce.
func TestSSODeviceSuccessHTTP(t *testing.T) {
	for _, clientType := range []string{"web", "cli"} {
		t.Run(clientType, func(t *testing.T) {
			f := newRefreshFixture(t)
			f.backend.orgData = &refreshOIDCOrg{teams: &refreshOIDCTeams{}}
			// SQLite's default is no-auth; this journey explicitly uses OIDC.
			f.pa = NewPlatformAuth(config.PlatformAuthConfig{Mode: config.AuthModeOIDC}, f.backend, config.StorageConfig{Backend: "sqlite"})
			key, err := rsa.GenerateKey(rand.Reader, 2048)
			if err != nil {
				t.Fatal(err)
			}
			signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithHeader("kid", "success-test"))
			if err != nil {
				t.Fatal(err)
			}
			var issuer string
			var mu sync.Mutex
			var challenge, signedIDToken, redirectURI string
			var exchanges atomic.Int32
			var pkceValidated atomic.Bool
			idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/.well-known/openid-configuration":
					_ = json.NewEncoder(w).Encode(map[string]any{"issuer": issuer, "authorization_endpoint": issuer + "/authorize", "token_endpoint": issuer + "/token", "jwks_uri": issuer + "/jwks", "id_token_signing_alg_values_supported": []string{"RS256"}})
				case "/jwks":
					_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "success-test", Algorithm: "RS256", Use: "sig"}}})
				case "/token":
					exchanges.Add(1)
					if r.Method != http.MethodPost || r.ParseForm() != nil {
						http.Error(w, "invalid token request", http.StatusBadRequest)
						return
					}
					mu.Lock()
					defer mu.Unlock()
					digest := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
					if challenge == "" || r.PostForm.Get("code_verifier") == "" || base64.RawURLEncoding.EncodeToString(digest[:]) != challenge || r.PostForm.Get("grant_type") != "authorization_code" || r.PostForm.Get("code") != "success-idp-code" || r.PostForm.Get("redirect_uri") != redirectURI {
						http.Error(w, "invalid code or PKCE proof", http.StatusBadRequest)
						return
					}
					pkceValidated.Store(true)
					_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "idp-access", "token_type": "Bearer", "id_token": signedIDToken})
				default:
					http.NotFound(w, r)
				}
			}))
			defer idp.Close()
			issuer = idp.URL
			f.user.OIDCIssuer, f.user.OIDCSubject = issuer, "success-subject"
			if err := f.db.Users().Update(context.Background(), f.user); err != nil {
				t.Fatal(err)
			}
			provider := &store.OIDCProvider{ID: uuid.NewString(), Name: "Success", IssuerURL: issuer, ClientID: "success-client", ClientSecret: "secret", Enabled: true, Scopes: []string{"openid"}}
			if err := f.db.OIDCProviders().Create(context.Background(), provider); err != nil {
				t.Fatal(err)
			}
			old := platformBackendInstance
			platformBackendInstance = f.backend
			defer func() { platformBackendInstance = old }()
			backend := DeviceSessionBackendFromStore(f.db)
			if backend == nil {
				t.Fatal("production SQLite device backend unavailable")
			}
			router := mux.NewRouter()
			RegisterSSORoutes(router, NewSSOHandlerWithPG(f.pa, backend))
			server := httptest.NewServer(PlatformAuthMiddleware(f.pa, router))
			defer server.Close()
			jar, err := cookiejar.New(nil)
			if err != nil {
				t.Fatal(err)
			}
			browser := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			terminal := &http.Client{CheckRedirect: browser.CheckRedirect}
			readBody := func(resp *http.Response, err error) ([]byte, *http.Response) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				body, err := io.ReadAll(resp.Body)
				if err != nil {
					t.Fatal(err)
				}
				return body, resp
			}
			initiator := browser
			if clientType == "cli" {
				initiator = terminal
			}
			body, resp := readBody(initiator.Post(server.URL+"/api/auth/sso/init", "application/json", strings.NewReader(`{"client_type":"`+clientType+`","provider_id":"`+provider.ID+`"}`)))
			var init ssoInitResponse
			if err := json.Unmarshal(body, &init); err != nil || resp.StatusCode != http.StatusOK || init.DeviceCode == "" || init.VerifyURL == "" {
				t.Fatalf("init failed: status=%d error=%v body=%s", resp.StatusCode, err, body)
			}
			if strings.Contains(init.VerifyURL, init.DeviceCode) || (init.UserCode != "" && strings.Contains(init.VerifyURL, init.UserCode)) {
				t.Fatal("verification URL exposed redemption or approval secret")
			}
			body, resp = readBody(browser.Get(init.VerifyURL))
			if clientType == "cli" {
				if init.UserCode == "" || resp.StatusCode != http.StatusOK || resp.Header.Get("Location") != "" || strings.Contains(string(body), init.UserCode) {
					t.Fatalf("CLI approval page failed: status=%d body=%s", resp.StatusCode, body)
				}
				verifyURL, err := url.Parse(init.VerifyURL)
				if err != nil {
					t.Fatal(err)
				}
				var csrf string
				for _, cookie := range jar.Cookies(verifyURL) {
					if cookie.Name == ssoBrowserCookieName(init.DeviceCode) {
						csrf = cookie.Value
					}
				}
				if csrf == "" || !strings.Contains(string(body), csrf) {
					t.Fatal("approval form is not bound to browser CSRF cookie")
				}
				body, resp = readBody(browser.PostForm(init.VerifyURL, url.Values{"user_code": {init.UserCode}, "csrf": {csrf}}))
			}
			if resp.StatusCode != http.StatusFound {
				t.Fatalf("authorization redirect failed: status=%d body=%s", resp.StatusCode, body)
			}
			authURL, err := url.Parse(resp.Header.Get("Location"))
			if err != nil {
				t.Fatal(err)
			}
			q := authURL.Query()
			if authURL.Scheme+"://"+authURL.Host+authURL.Path != issuer+"/authorize" || q.Get("state") == "" || q.Get("nonce") == "" || q.Get("code_challenge") == "" || q.Get("code_challenge_method") != "S256" || q.Get("client_id") != provider.ClientID || q.Get("response_type") != "code" {
				t.Fatalf("invalid authorization redirect: %s", authURL)
			}
			mu.Lock()
			challenge, redirectURI = q.Get("code_challenge"), q.Get("redirect_uri")
			signedIDToken, err = josejwt.Signed(signer).Claims(map[string]any{"iss": issuer, "sub": f.user.OIDCSubject, "aud": provider.ClientID, "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "nonce": q.Get("nonce"), "email": f.user.Email, "email_verified": true}).Serialize()
			mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			if redirectURI != server.URL+"/api/auth/sso/callback" {
				t.Fatalf("unexpected callback URI: %s", redirectURI)
			}
			callbackURL := redirectURI + "?" + url.Values{"state": {q.Get("state")}, "code": {"success-idp-code"}}.Encode()
			body, resp = readBody(browser.Get(callbackURL))
			if resp.StatusCode != http.StatusOK || exchanges.Load() != 1 || !pkceValidated.Load() {
				t.Fatalf("callback failed: status=%d exchanges=%d PKCE=%v body=%s", resp.StatusCode, exchanges.Load(), pkceValidated.Load(), body)
			}
			var accessToken, refreshToken string
			if clientType == "web" {
				for _, cookie := range resp.Cookies() {
					if cookie.Name == accessCookieName || cookie.Name == refreshCookieName {
						if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
							t.Fatalf("unsafe session cookie: %s", cookie.Name)
						}
						if cookie.Name == accessCookieName {
							accessToken = cookie.Value
						} else {
							refreshToken = cookie.Value
						}
					}
				}
				body, resp = readBody(terminal.Post(server.URL+"/api/auth/sso/poll", "application/json", strings.NewReader(`{"device_code":"`+init.DeviceCode+`"}`)))
				if (resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusGone) || strings.Contains(string(body), "access_token") || strings.Contains(string(body), "refresh_token") {
					t.Fatalf("web credentials leaked to poll: status=%d body=%s", resp.StatusCode, body)
				}
			} else {
				assertNoIssuedTokens(t, authResponse{}, resp.Cookies())
				body, resp = readBody(terminal.Post(server.URL+"/api/auth/sso/poll", "application/json", strings.NewReader(`{"device_code":"`+init.DeviceCode+`"}`)))
				var result struct {
					authResponse
					Status string `json:"status"`
				}
				if err := json.Unmarshal(body, &result); err != nil || resp.StatusCode != http.StatusOK || result.Status != "complete" || result.User.ID != f.user.ID || result.Org.ID != f.org.ID || result.TeamSlug != "general" {
					t.Fatalf("CLI redemption failed: status=%d error=%v body=%s", resp.StatusCode, err, body)
				}
				accessToken, refreshToken = result.AccessToken, result.RefreshToken
				body, resp = readBody(terminal.Post(server.URL+"/api/auth/sso/poll", "application/json", strings.NewReader(`{"device_code":"`+init.DeviceCode+`"}`)))
				if resp.StatusCode != http.StatusGone || strings.Contains(string(body), "access_token") || strings.Contains(string(body), "refresh_token") {
					t.Fatalf("CLI redeemed twice: status=%d body=%s", resp.StatusCode, body)
				}
			}
			accessClaims, err := f.pa.jwt.ValidateAccessToken(accessToken)
			if err != nil || accessClaims.UserID != f.user.ID || accessClaims.Email != f.user.Email || accessClaims.OrgSlug != f.org.Slug || accessClaims.DefaultTeamSlug != "general" {
				t.Fatalf("invalid platform access identity: claims=%+v error=%v", accessClaims, err)
			}
			refreshClaims, err := f.pa.jwt.ValidateRefreshToken(refreshToken)
			if err != nil || refreshClaims.UserID != f.user.ID || refreshClaims.OrgSlug != f.org.Slug || refreshClaims.DefaultTeamSlug != "general" {
				t.Fatalf("invalid platform refresh identity: claims=%+v error=%v", refreshClaims, err)
			}
			tracked, err := f.db.LoginSessions().Validate(context.Background(), hashRefreshToken(refreshToken))
			if err != nil || tracked == nil || tracked.UserID != f.user.ID || tracked.OrgID != f.org.ID {
				t.Fatalf("issued refresh token not persisted: session=%+v error=%v", tracked, err)
			}
			_, resp = readBody(browser.Get(callbackURL))
			assertNoIssuedTokens(t, authResponse{}, resp.Cookies())
			if exchanges.Load() != 1 {
				t.Fatalf("callback replay exchanged the code again: %d exchanges", exchanges.Load())
			}
		})
	}
}
