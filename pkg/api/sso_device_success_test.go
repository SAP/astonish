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
	"path/filepath"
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
	"github.com/SAP/astonish/pkg/store/entstore"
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

	t.Run("attacker_preapproval_direct_idp_phishing", func(t *testing.T) {
		f := newRefreshFixture(t)
		f.backend.orgData = &refreshOIDCOrg{teams: &refreshOIDCTeams{}}
		f.pa = NewPlatformAuth(config.PlatformAuthConfig{Mode: config.AuthModeOIDC}, f.backend, config.StorageConfig{Backend: "sqlite"})
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithHeader("kid", "phish-test"))
		if err != nil {
			t.Fatal(err)
		}
		var issuer, signedIDToken string
		var exchanges atomic.Int32
		idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/.well-known/openid-configuration":
				_ = json.NewEncoder(w).Encode(map[string]any{"issuer": issuer, "authorization_endpoint": issuer + "/authorize", "token_endpoint": issuer + "/token", "jwks_uri": issuer + "/jwks", "id_token_signing_alg_values_supported": []string{"RS256"}})
			case "/jwks":
				_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "phish-test", Algorithm: "RS256", Use: "sig"}}})
			case "/token":
				exchanges.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "idp-access", "token_type": "Bearer", "id_token": signedIDToken})
			default:
				http.NotFound(w, r)
			}
		}))
		defer idp.Close()
		issuer = idp.URL
		f.user.OIDCIssuer, f.user.OIDCSubject = issuer, "victim-subject"
		if err := f.db.Users().Update(context.Background(), f.user); err != nil {
			t.Fatal(err)
		}
		provider := &store.OIDCProvider{ID: uuid.NewString(), Name: "PhishTest", IssuerURL: issuer, ClientID: "phish-client", ClientSecret: "secret", Enabled: true, Scopes: []string{"openid"}}
		if err := f.db.OIDCProviders().Create(context.Background(), provider); err != nil {
			t.Fatal(err)
		}
		old := platformBackendInstance
		platformBackendInstance = f.backend
		defer func() { platformBackendInstance = old }()
		backend := DeviceSessionBackendFromStore(f.db)
		router := mux.NewRouter()
		RegisterSSORoutes(router, NewSSOHandlerWithPG(f.pa, backend))
		server := httptest.NewServer(PlatformAuthMiddleware(f.pa, router))
		defer server.Close()

		attackerJar, _ := cookiejar.New(nil)
		victimJar, _ := cookiejar.New(nil)
		noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		attackerBrowser := &http.Client{Jar: attackerJar, CheckRedirect: noRedirect}
		victimBrowser := &http.Client{Jar: victimJar, CheckRedirect: noRedirect}

		// 1. Attacker initiates CLI flow and pre-approves it in attackerBrowser.
		resp, err := attackerBrowser.Post(server.URL+"/api/auth/sso/init", "application/json", strings.NewReader(`{"client_type":"cli"}`))
		if err != nil {
			t.Fatal(err)
		}
		var init ssoInitResponse
		_ = json.NewDecoder(resp.Body).Decode(&init)
		resp.Body.Close()

		resp, err = attackerBrowser.Get(init.VerifyURL)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		vu, _ := url.Parse(init.VerifyURL)
		var attackerCSRF string
		for _, c := range attackerJar.Cookies(vu) {
			if c.Name == ssoBrowserCookieName(init.DeviceCode) {
				attackerCSRF = c.Value
			}
		}
		resp, err = attackerBrowser.PostForm(init.VerifyURL, url.Values{"user_code": {init.UserCode}, "csrf": {attackerCSRF}})
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusFound {
			t.Fatalf("attacker approval status = %d", resp.StatusCode)
		}
		idpAuthURL, _ := url.Parse(resp.Header.Get("Location"))
		q := idpAuthURL.Query()
		signedIDToken, err = josejwt.Signed(signer).Claims(map[string]any{
			"iss": issuer, "sub": f.user.OIDCSubject, "aud": provider.ClientID,
			"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(),
			"nonce": q.Get("nonce"), "email": f.user.Email, "email_verified": true,
		}).Serialize()
		if err != nil {
			t.Fatal(err)
		}

		// 2. Victim opens the IdP authorization URL in victimBrowser, authenticates, and hits callback.
		callbackURL := q.Get("redirect_uri") + "?" + url.Values{"state": {q.Get("state")}, "code": {"victim-idp-code"}}.Encode()
		resp, err = victimBrowser.Get(callbackURL)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "unconfirmed") || exchanges.Load() != 0 {
			t.Fatalf("victim callback in separate browser was not rejected: status=%d exchanges=%d body=%s", resp.StatusCode, exchanges.Load(), body)
		}
		assertNoIssuedTokens(t, authResponse{}, resp.Cookies())

		// 3. Attacker polls with device_code and receives no credentials.
		resp, err = attackerBrowser.Post(server.URL+"/api/auth/sso/poll", "application/json", strings.NewReader(`{"device_code":"`+init.DeviceCode+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		pollBody, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusAccepted || strings.Contains(string(pollBody), "access_token") || strings.Contains(string(pollBody), "refresh_token") {
			t.Fatalf("attacker poll after direct-IdP phishing returned credentials: status=%d body=%s", resp.StatusCode, pollBody)
		}
	})

	t.Run("multi_replica_concurrent_claims_and_redemption", func(t *testing.T) {
		ctx := context.Background()
		dir := t.TempDir()
		dsn := "file:" + filepath.Join(dir, "shared_platform.db") + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
		cfgA := entstore.Config{DSN: dsn, DataDir: filepath.Join(dir, "a")}
		if err := entstore.BootstrapPlatform(ctx, cfgA, nil); err != nil {
			t.Fatal(err)
		}
		storeA, err := entstore.New(ctx, cfgA)
		if err != nil {
			t.Fatal(err)
		}
		defer storeA.Close()
		storeB, err := entstore.New(ctx, entstore.Config{DSN: dsn, DataDir: filepath.Join(dir, "b")})
		if err != nil {
			t.Fatal(err)
		}
		defer storeB.Close()

		user := &store.User{
			ID: uuid.NewString(), Email: "replica-user@example.com", DisplayName: "Replica User",
			Status: "active", CreatedAt: time.Now(),
		}
		if err := storeA.Users().Create(ctx, user); err != nil {
			t.Fatal(err)
		}
		org := &store.Organization{
			ID: uuid.NewString(), Name: "Replica Org", Slug: "replica-org",
			Status: "active", CreatedAt: time.Now(),
		}
		if err := storeA.Organizations().Create(ctx, org); err != nil {
			t.Fatal(err)
		}
		if err := storeA.Organizations().AddMember(ctx, user.ID, org.ID, "member"); err != nil {
			t.Fatal(err)
		}

		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithHeader("kid", "replica-test"))
		if err != nil {
			t.Fatal(err)
		}
		var issuer string
		var mu sync.Mutex
		var challenge, signedIDToken, redirectURI string
		var exchanges atomic.Int32
		idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/.well-known/openid-configuration":
				_ = json.NewEncoder(w).Encode(map[string]any{"issuer": issuer, "authorization_endpoint": issuer + "/authorize", "token_endpoint": issuer + "/token", "jwks_uri": issuer + "/jwks", "id_token_signing_alg_values_supported": []string{"RS256"}})
			case "/jwks":
				_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "replica-test", Algorithm: "RS256", Use: "sig"}}})
			case "/token":
				exchanges.Add(1)
				if r.Method != http.MethodPost || r.ParseForm() != nil {
					http.Error(w, "invalid token request", http.StatusBadRequest)
					return
				}
				mu.Lock()
				defer mu.Unlock()
				digest := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
				if challenge == "" || base64.RawURLEncoding.EncodeToString(digest[:]) != challenge || r.PostForm.Get("redirect_uri") != redirectURI {
					http.Error(w, "invalid PKCE or redirect", http.StatusBadRequest)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "idp-access", "token_type": "Bearer", "id_token": signedIDToken})
			default:
				http.NotFound(w, r)
			}
		}))
		defer idp.Close()
		issuer = idp.URL
		user.OIDCIssuer, user.OIDCSubject = issuer, "replica-subject"
		if err := storeA.Users().Update(ctx, user); err != nil {
			t.Fatal(err)
		}
		provider := &store.OIDCProvider{ID: uuid.NewString(), Name: "ReplicaIdP", IssuerURL: issuer, ClientID: "replica-client", ClientSecret: "secret", Enabled: true, Scopes: []string{"openid"}}
		if err := storeA.OIDCProviders().Create(ctx, provider); err != nil {
			t.Fatal(err)
		}

		backendA := &refreshBackend{PlatformBackend: storeA, sessions: storeA.LoginSessions(), orgData: &refreshOIDCOrg{teams: &refreshOIDCTeams{}}}
		pa := NewPlatformAuth(config.PlatformAuthConfig{Mode: config.AuthModeOIDC, JWTSecret: "shared-replica-jwt-secret-0123456789"}, backendA, config.StorageConfig{Backend: "sqlite"})
		old := platformBackendInstance
		platformBackendInstance = backendA
		defer func() { platformBackendInstance = old }()

		publicHost := "127.0.0.1:18092"
		redirectURI = "http://" + publicHost + "/api/auth/sso/callback"
		var callbackHitsA, callbackHitsB atomic.Int32

		routerA := mux.NewRouter()
		RegisterSSORoutes(routerA, NewSSOHandlerWithPG(pa, DeviceSessionBackendFromStore(storeA)))
		serverA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/auth/sso/callback" {
				callbackHitsA.Add(1)
			}
			PlatformAuthMiddleware(pa, routerA).ServeHTTP(w, r)
		}))
		defer serverA.Close()

		routerB := mux.NewRouter()
		RegisterSSORoutes(routerB, NewSSOHandlerWithPG(pa, DeviceSessionBackendFromStore(storeB)))
		serverB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/auth/sso/callback" {
				callbackHitsB.Add(1)
			}
			PlatformAuthMiddleware(pa, routerB).ServeHTTP(w, r)
		}))
		defer serverB.Close()
		servers := []*httptest.Server{serverA, serverB}

		noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		client := &http.Client{CheckRedirect: noRedirect}

		// Initiate on replica A.
		initReq, err := http.NewRequest(http.MethodPost, serverA.URL+"/api/auth/sso/init", strings.NewReader(`{"client_type":"cli"}`))
		if err != nil {
			t.Fatal(err)
		}
		initReq.Host = publicHost
		initReq.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(initReq)
		if err != nil {
			t.Fatal(err)
		}
		var init ssoInitResponse
		_ = json.NewDecoder(resp.Body).Decode(&init)
		resp.Body.Close()
		vu, _ := url.Parse(init.VerifyURL)
		locator := vu.Path[strings.LastIndex(vu.Path, "/")+1:]

		// GET approval page on replica B to obtain CSRF cookie.
		getVerifyReq, err := http.NewRequest(http.MethodGet, serverB.URL+"/api/auth/sso/verify/"+locator, nil)
		if err != nil {
			t.Fatal(err)
		}
		getVerifyReq.Host = publicHost
		resp, err = client.Do(getVerifyReq)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		var csrfCookie *http.Cookie
		for _, c := range resp.Cookies() {
			if c.Name == ssoBrowserCookieName(init.DeviceCode) {
				csrfCookie = c
			}
		}
		if csrfCookie == nil {
			t.Fatal("missing CSRF cookie from replica B")
		}

		// Race 8 concurrent approval POSTs across replica A and replica B.
		var verifyWins atomic.Int32
		var winningLocation string
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				target := servers[idx%2].URL + "/api/auth/sso/verify/" + locator
				req, e := http.NewRequest(http.MethodPost, target, strings.NewReader(url.Values{"user_code": {init.UserCode}, "csrf": {csrfCookie.Value}}.Encode()))
				if e != nil {
					return
				}
				req.Host = publicHost
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				req.AddCookie(csrfCookie)
				res, e := client.Do(req)
				if e != nil {
					return
				}
				defer res.Body.Close()
				if res.StatusCode == http.StatusFound {
					verifyWins.Add(1)
					mu.Lock()
					winningLocation = res.Header.Get("Location")
					mu.Unlock()
				}
			}(i)
		}
		wg.Wait()
		if verifyWins.Load() != 1 || winningLocation == "" {
			t.Fatalf("expected 1 verify approval winner across replicas, got %d", verifyWins.Load())
		}

		authURL, _ := url.Parse(winningLocation)
		q := authURL.Query()
		mu.Lock()
		challenge = q.Get("code_challenge")
		signedIDToken, err = josejwt.Signed(signer).Claims(map[string]any{
			"iss": issuer, "sub": user.OIDCSubject, "aud": provider.ClientID,
			"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(),
			"nonce": q.Get("nonce"), "email": user.Email, "email_verified": true,
		}).Serialize()
		mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}

		// Race 8 concurrent callback GETs across replica A and replica B.
		var callbackWins atomic.Int32
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				srv := servers[idx%2]
				cbTarget := srv.URL + "/api/auth/sso/callback?" + url.Values{"state": {q.Get("state")}, "code": {"success-idp-code"}}.Encode()
				req, e := http.NewRequest(http.MethodGet, cbTarget, nil)
				if e != nil {
					return
				}
				req.Host = publicHost
				req.AddCookie(csrfCookie)
				res, e := client.Do(req)
				if e != nil {
					return
				}
				body, _ := io.ReadAll(res.Body)
				res.Body.Close()
				if res.StatusCode == http.StatusOK && strings.Contains(string(body), "Login Successful") {
					callbackWins.Add(1)
				}
			}(i)
		}
		wg.Wait()
		if callbackHitsA.Load() != 4 || callbackHitsB.Load() != 4 || callbackWins.Load() != 1 || exchanges.Load() != 1 {
			t.Fatalf("expected 4 hits per replica, 1 callback winner, and 1 token exchange across replicas, got hitsA=%d hitsB=%d wins=%d exchanges=%d", callbackHitsA.Load(), callbackHitsB.Load(), callbackWins.Load(), exchanges.Load())
		}

		// Race 8 concurrent poll redemptions across replica A and replica B.
		var pollWins, pollGone atomic.Int32
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				srv := servers[idx%2]
				res, e := client.Post(srv.URL+"/api/auth/sso/poll", "application/json", strings.NewReader(`{"device_code":"`+init.DeviceCode+`"}`))
				if e != nil {
					return
				}
				body, _ := io.ReadAll(res.Body)
				res.Body.Close()
				switch res.StatusCode {
				case http.StatusOK:
					if strings.Contains(string(body), "access_token") {
						pollWins.Add(1)
					}
				case http.StatusGone:
					pollGone.Add(1)
				}
			}(i)
		}
		wg.Wait()
		if pollWins.Load() != 1 || pollGone.Load() != 7 {
			t.Fatalf("expected 1 poll redemption winner and 7 gone across replicas, got wins=%d gone=%d", pollWins.Load(), pollGone.Load())
		}
	})

	t.Run("completion_web_consumption_expiry_and_negative_oidc_checks", func(t *testing.T) {
		f := newRefreshFixture(t)
		f.backend.orgData = &refreshOIDCOrg{teams: &refreshOIDCTeams{}}
		f.pa = NewPlatformAuth(config.PlatformAuthConfig{Mode: config.AuthModeOIDC}, f.backend, config.StorageConfig{Backend: "sqlite"})
		goodKey, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		wrongKey, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		goodSigner, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: goodKey}, (&jose.SignerOptions{}).WithHeader("kid", "good-key"))
		if err != nil {
			t.Fatal(err)
		}
		wrongSigner, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: wrongKey}, (&jose.SignerOptions{}).WithHeader("kid", "good-key"))
		if err != nil {
			t.Fatal(err)
		}
		var issuer string
		var mu sync.Mutex
		var signedIDToken string
		var onTokenExchange func()
		idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/.well-known/openid-configuration":
				_ = json.NewEncoder(w).Encode(map[string]any{"issuer": issuer, "authorization_endpoint": issuer + "/authorize", "token_endpoint": issuer + "/token", "jwks_uri": issuer + "/jwks", "id_token_signing_alg_values_supported": []string{"RS256"}})
			case "/jwks":
				_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &goodKey.PublicKey, KeyID: "good-key", Algorithm: "RS256", Use: "sig"}}})
			case "/token":
				mu.Lock()
				hook := onTokenExchange
				tok := signedIDToken
				mu.Unlock()
				if hook != nil {
					hook()
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "idp-access", "token_type": "Bearer", "id_token": tok})
			default:
				http.NotFound(w, r)
			}
		}))
		defer idp.Close()
		issuer = idp.URL
		f.user.OIDCIssuer, f.user.OIDCSubject = issuer, "neg-subject"
		if err := f.db.Users().Update(context.Background(), f.user); err != nil {
			t.Fatal(err)
		}
		provider := &store.OIDCProvider{ID: uuid.NewString(), Name: "NegIdP", IssuerURL: issuer, ClientID: "neg-client", ClientSecret: "secret", Enabled: true, Scopes: []string{"openid"}}
		if err := f.db.OIDCProviders().Create(context.Background(), provider); err != nil {
			t.Fatal(err)
		}
		old := platformBackendInstance
		platformBackendInstance = f.backend
		defer func() { platformBackendInstance = old }()
		backend := DeviceSessionBackendFromStore(f.db)
		router := mux.NewRouter()
		RegisterSSORoutes(router, NewSSOHandlerWithPG(f.pa, backend))
		server := httptest.NewServer(PlatformAuthMiddleware(f.pa, router))
		defer server.Close()

		startApprovedSession := func(kind string) (*http.Client, ssoInitResponse, url.Values) {
			t.Helper()
			jar, _ := cookiejar.New(nil)
			c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			resp, e := c.Post(server.URL+"/api/auth/sso/init", "application/json", strings.NewReader(`{"client_type":"`+kind+`","provider_id":"`+provider.ID+`"}`))
			if e != nil {
				t.Fatal(e)
			}
			var init ssoInitResponse
			_ = json.NewDecoder(resp.Body).Decode(&init)
			resp.Body.Close()
			resp, e = c.Get(init.VerifyURL)
			if e != nil {
				t.Fatal(e)
			}
			resp.Body.Close()
			if kind == "cli" {
				vu, _ := url.Parse(init.VerifyURL)
				var csrf string
				for _, ck := range jar.Cookies(vu) {
					if ck.Name == ssoBrowserCookieName(init.DeviceCode) {
						csrf = ck.Value
					}
				}
				resp, e = c.PostForm(init.VerifyURL, url.Values{"user_code": {init.UserCode}, "csrf": {csrf}})
				if e != nil {
					t.Fatal(e)
				}
				resp.Body.Close()
			}
			loc, _ := url.Parse(resp.Header.Get("Location"))
			return c, init, loc.Query()
		}

		// 1. Negative OIDC ID-token checks: wrong signature, wrong issuer, wrong audience, wrong nonce, expired token, unverified email.
		cases := []struct {
			name   string
			signer jose.Signer
			claims func(nonce string) map[string]any
		}{
			{
				name:   "wrong_signature",
				signer: wrongSigner,
				claims: func(nonce string) map[string]any {
					return map[string]any{"iss": issuer, "sub": f.user.OIDCSubject, "aud": provider.ClientID, "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "nonce": nonce, "email": f.user.Email, "email_verified": true}
				},
			},
			{
				name:   "wrong_issuer",
				signer: goodSigner,
				claims: func(nonce string) map[string]any {
					return map[string]any{"iss": "https://wrong.issuer.invalid", "sub": f.user.OIDCSubject, "aud": provider.ClientID, "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "nonce": nonce, "email": f.user.Email, "email_verified": true}
				},
			},
			{
				name:   "wrong_audience",
				signer: goodSigner,
				claims: func(nonce string) map[string]any {
					return map[string]any{"iss": issuer, "sub": f.user.OIDCSubject, "aud": "wrong-client", "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "nonce": nonce, "email": f.user.Email, "email_verified": true}
				},
			},
			{
				name:   "wrong_nonce",
				signer: goodSigner,
				claims: func(string) map[string]any {
					return map[string]any{"iss": issuer, "sub": f.user.OIDCSubject, "aud": provider.ClientID, "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "nonce": "wrong-nonce", "email": f.user.Email, "email_verified": true}
				},
			},
			{
				name:   "expired_id_token",
				signer: goodSigner,
				claims: func(nonce string) map[string]any {
					return map[string]any{"iss": issuer, "sub": f.user.OIDCSubject, "aud": provider.ClientID, "exp": time.Now().Add(-time.Hour).Unix(), "iat": time.Now().Add(-2 * time.Hour).Unix(), "nonce": nonce, "email": f.user.Email, "email_verified": true}
				},
			},
			{
				name:   "unverified_email_autolink",
				signer: goodSigner,
				claims: func(nonce string) map[string]any {
					return map[string]any{"iss": issuer, "sub": "unlinked-subject", "aud": provider.ClientID, "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "nonce": nonce, "email": f.user.Email, "email_verified": false}
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				c, init, q := startApprovedSession("cli")
				tok, e := josejwt.Signed(tc.signer).Claims(tc.claims(q.Get("nonce"))).Serialize()
				if e != nil {
					t.Fatal(e)
				}
				mu.Lock()
				signedIDToken = tok
				onTokenExchange = nil
				mu.Unlock()
				resp, e := c.Get(server.URL + "/api/auth/sso/callback?state=" + q.Get("state") + "&code=idp-code")
				if e != nil {
					t.Fatal(e)
				}
				resp.Body.Close()
				if resp.StatusCode != http.StatusBadRequest {
					t.Fatalf("%s callback status = %d, want 400", tc.name, resp.StatusCode)
				}
				assertNoIssuedTokens(t, authResponse{}, resp.Cookies())
				if row := backend.GetByCode(context.Background(), init.DeviceCode); row == nil || row.Status != deviceStatusFailed || row.AccessToken != "" {
					t.Fatalf("%s session state = %+v, want failed without token", tc.name, row)
				}
			})
		}

		// 2. Expiry during upstream token exchange fails closed on Complete and does not render success.
		t.Run("expiry_during_upstream_exchange", func(t *testing.T) {
			c, init, q := startApprovedSession("cli")
			tok, e := josejwt.Signed(goodSigner).Claims(map[string]any{
				"iss": issuer, "sub": f.user.OIDCSubject, "aud": provider.ClientID,
				"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(),
				"nonce": q.Get("nonce"), "email": f.user.Email, "email_verified": true,
			}).Serialize()
			if e != nil {
				t.Fatal(e)
			}
			mu.Lock()
			signedIDToken = tok
			onTokenExchange = func() {
				_, _ = f.db.PlatformDB().ExecContext(context.Background(), `UPDATE device_sessions SET expires_at = ? WHERE device_code = ?`, time.Now().Add(-time.Minute), init.DeviceCode)
			}
			mu.Unlock()
			defer func() {
				mu.Lock()
				onTokenExchange = nil
				mu.Unlock()
			}()
			resp, e := c.Get(server.URL + "/api/auth/sso/callback?state=" + q.Get("state") + "&code=idp-code")
			if e != nil {
				t.Fatal(e)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest || strings.Contains(string(body), "Login Successful") {
				t.Fatalf("expired callback rendered success: status=%d body=%s", resp.StatusCode, body)
			}
			resp, e = c.Post(server.URL+"/api/auth/sso/poll", "application/json", strings.NewReader(`{"device_code":"`+init.DeviceCode+`"}`))
			if e != nil {
				t.Fatal(e)
			}
			pollBody, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusGone || strings.Contains(string(pollBody), "access_token") {
				t.Fatalf("expired poll returned credentials: status=%d body=%s", resp.StatusCode, pollBody)
			}
		})

		// 3. Injected Complete failure after refresh persistence, and injected web Consume failure after Complete.
		t.Run("complete_and_web_consume_sql_failures", func(t *testing.T) {
			c, init, q := startApprovedSession("cli")
			tok, e := josejwt.Signed(goodSigner).Claims(map[string]any{
				"iss": issuer, "sub": f.user.OIDCSubject, "aud": provider.ClientID,
				"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(),
				"nonce": q.Get("nonce"), "email": f.user.Email, "email_verified": true,
			}).Serialize()
			if e != nil {
				t.Fatal(e)
			}
			mu.Lock()
			signedIDToken = tok
			onTokenExchange = nil
			mu.Unlock()
			if _, err := f.db.PlatformDB().ExecContext(context.Background(), `CREATE TRIGGER reject_device_session_complete BEFORE UPDATE ON device_sessions WHEN NEW.status = 'complete' BEGIN SELECT RAISE(ABORT, 'injected complete failure'); END`); err != nil {
				t.Fatal(err)
			}
			resp, e := c.Get(server.URL + "/api/auth/sso/callback?state=" + q.Get("state") + "&code=idp-code")
			if e != nil {
				t.Fatal(e)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			_, _ = f.db.PlatformDB().ExecContext(context.Background(), `DROP TRIGGER reject_device_session_complete`)
			if resp.StatusCode != http.StatusBadRequest || strings.Contains(string(body), "Login Successful") {
				t.Fatalf("failed Complete rendered success: status=%d body=%s", resp.StatusCode, body)
			}
			resp, e = c.Post(server.URL+"/api/auth/sso/poll", "application/json", strings.NewReader(`{"device_code":"`+init.DeviceCode+`"}`))
			if e != nil {
				t.Fatal(e)
			}
			pollBody, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if strings.Contains(string(pollBody), "access_token") {
				t.Fatalf("failed Complete published credentials: %s", pollBody)
			}

			// Web Consume failure after Complete must not issue auth cookies.
			webClient, _, webQuery := startApprovedSession("web")
			tok, e = josejwt.Signed(goodSigner).Claims(map[string]any{
				"iss": issuer, "sub": f.user.OIDCSubject, "aud": provider.ClientID,
				"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(),
				"nonce": webQuery.Get("nonce"), "email": f.user.Email, "email_verified": true,
			}).Serialize()
			if e != nil {
				t.Fatal(e)
			}
			mu.Lock()
			signedIDToken = tok
			mu.Unlock()
			if _, err := f.db.PlatformDB().ExecContext(context.Background(), `CREATE TRIGGER reject_web_device_session_delete BEFORE DELETE ON device_sessions BEGIN SELECT RAISE(ABORT, 'injected web consume failure'); END`); err != nil {
				t.Fatal(err)
			}
			resp, e = webClient.Get(server.URL + "/api/auth/sso/callback?state=" + webQuery.Get("state") + "&code=idp-code")
			if e != nil {
				t.Fatal(e)
			}
			webCookies := resp.Cookies()
			resp.Body.Close()
			_, _ = f.db.PlatformDB().ExecContext(context.Background(), `DROP TRIGGER reject_web_device_session_delete`)
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("failed web Consume status = %d, want 400", resp.StatusCode)
			}
			assertNoIssuedTokens(t, authResponse{}, webCookies)
		})
	})
}
