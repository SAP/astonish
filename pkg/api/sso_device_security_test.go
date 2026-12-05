package api

import (
	"context"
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

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
)

// Real HTTP requests exercise the public handlers and both production backends.
func TestSSODeviceSecurityHTTP(t *testing.T) {
	for _, db := range []bool{false, true} {
		t.Run(map[bool]string{false: "memory", true: "sqlite"}[db], func(t *testing.T) {
			f := newRefreshFixture(t)
			f.pa = NewPlatformAuth(config.PlatformAuthConfig{Mode: config.AuthModeOIDC}, f.backend, config.StorageConfig{Backend: "sqlite"})
			var exchanges atomic.Int32
			idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/token" {
					exchanges.Add(1)
					http.Error(w, "unexpected token exchange", http.StatusBadRequest)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"issuer": "http://idp.invalid", "authorization_endpoint": "http://idp.invalid/authorize", "token_endpoint": "http://" + r.Host + "/token"})
			}))
			defer idp.Close()
			provider := &store.OIDCProvider{ID: uuid.NewString(), Name: "Test", IssuerURL: "http://idp.invalid", DiscoveryURL: idp.URL, ClientID: "client", ClientSecret: "secret", Enabled: true, Scopes: []string{"openid"}}
			if err := f.db.OIDCProviders().Create(context.Background(), provider); err != nil {
				t.Fatal(err)
			}
			old := platformBackendInstance
			platformBackendInstance = f.backend
			defer func() { platformBackendInstance = old }()
			var backend DeviceSessionBackend = &memoryDeviceSessionStore{sessions: map[string]*deviceSession{}, byState: map[string]string{}}
			if db {
				backend = DeviceSessionBackendFromStore(f.db)
			}
			h := NewSSOHandlerWithPG(f.pa, backend)
			router := mux.NewRouter()
			RegisterSSORoutes(router, h)
			server := httptest.NewServer(PlatformAuthMiddleware(f.pa, router))
			defer server.Close()
			jar, _ := cookiejar.New(nil)
			browser := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			attacker := &http.Client{CheckRedirect: browser.CheckRedirect}
			initFlow := func(kind string, client *http.Client) ssoInitResponse {
				t.Helper()
				resp, err := client.Post(server.URL+"/api/auth/sso/init", "application/json", strings.NewReader(`{"client_type":"`+kind+`"}`))
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				var result ssoInitResponse
				if err = json.NewDecoder(resp.Body).Decode(&result); err != nil || resp.StatusCode != 200 {
					t.Fatalf("init %d %v", resp.StatusCode, err)
				}
				if strings.Contains(result.VerifyURL, result.DeviceCode) || (result.UserCode != "" && strings.Contains(result.VerifyURL, result.UserCode)) {
					t.Fatal("secret in URL")
				}
				return result
			}
			cli := initFlow("cli", attacker)
			resp, err := browser.Get(cli.VerifyURL)
			if err != nil {
				t.Fatal(err)
			}
			page, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 200 || resp.Header.Get("Location") != "" || strings.Contains(string(page), cli.UserCode) || strings.Contains(string(page), cli.DeviceCode) {
				t.Fatal("phishing link starts auth or leaks code")
			}
			// Query parameters must never substitute for explicit POST approval.
			resp, err = browser.Get(cli.VerifyURL + "?user_code=" + url.QueryEscape(cli.UserCode))
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK || resp.Header.Get("Location") != "" {
				t.Fatal("GET user_code approved login")
			}
			u, _ := url.Parse(cli.VerifyURL)
			locator := u.Path[strings.LastIndex(u.Path, "/")+1:]
			unapproved := backend.GetByState(context.Background(), locator)
			if unapproved == nil || unapproved.Security.Authorized || unapproved.Status != deviceStatusPending {
				t.Fatal("GET user_code changed approval state")
			}
			cookies := jar.Cookies(u)
			if len(cookies) != 1 {
				t.Fatalf("cookies %v", cookies)
			}
			// Even a matching browser and valid PKCE cannot bypass authorization.
			unapproved.Security.BrowserHash = ssoSecretHash(cookies[0].Value)
			if err := backend.Complete(context.Background(), cli.DeviceCode, unapproved); err != nil {
				t.Fatal(err)
			}
			resp, err = browser.Get(server.URL + "/api/auth/sso/callback?state=" + locator + "&code=unused")
			if err != nil {
				t.Fatal(err)
			}
			callbackBody, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil || !strings.Contains(string(callbackBody), "unconfirmed") || exchanges.Load() != 0 {
				t.Fatalf("unapproved callback exchanged code: body=%s exchanges=%d err=%v", callbackBody, exchanges.Load(), err)
			}
			unapproved = backend.GetByState(context.Background(), locator)
			if unapproved == nil || unapproved.Security.Authorized || unapproved.Status != deviceStatusPending {
				t.Fatal("unapproved callback consumed or changed pending session")
			}
			post := func(code, csrf string) *http.Response {
				t.Helper()
				res, e := browser.PostForm(cli.VerifyURL, url.Values{"user_code": {code}, "csrf": {csrf}})
				if e != nil {
					t.Fatal(e)
				}
				return res
			}
			resp = post(cli.UserCode, "wrong")
			resp.Body.Close()
			if resp.StatusCode != 403 {
				t.Fatal("CSRF accepted")
			}
			// Ambiguous duplicate binding cookies on POST approval must be rejected.
			dupVerifyReq, err := http.NewRequest(http.MethodPost, cli.VerifyURL, strings.NewReader(url.Values{"user_code": {cli.UserCode}, "csrf": {cookies[0].Value}}.Encode()))
			if err != nil {
				t.Fatal(err)
			}
			dupVerifyReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			dupVerifyReq.Header.Set("Cookie", ssoBrowserCookieName(cli.DeviceCode)+"=planted; "+ssoBrowserCookieName(cli.DeviceCode)+"="+cookies[0].Value)
			resp, err = attacker.Do(dupVerifyReq)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusForbidden {
				t.Fatalf("duplicate cookie on verify accepted: %d", resp.StatusCode)
			}
			resp = post(cli.UserCode, cookies[0].Value)
			resp.Body.Close()
			if resp.StatusCode != 302 {
				t.Fatalf("approval %d", resp.StatusCode)
			}
			authURL, _ := url.Parse(resp.Header.Get("Location"))
			state := authURL.Query().Get("state")
			sess := backend.GetByState(context.Background(), state)
			if sess == nil || !sess.Security.Authorized || sess.Security.PKCEVerifier == cli.DeviceCode {
				t.Fatal("authorization/PKCE missing")
			}
			resp = post(cli.UserCode, cookies[0].Value)
			resp.Body.Close()
			if resp.StatusCode == 302 {
				t.Fatal("approval replay")
			}
			// A callback from another browser cannot exchange the IdP code.
			resp, _ = attacker.Get(server.URL + "/api/auth/sso/callback?state=" + state + "&code=unused")
			data, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if !strings.Contains(string(data), "unconfirmed") {
				t.Fatal("foreign callback accepted")
			}
			// Ambiguous duplicate binding cookies on callback must also be rejected without consuming state.
			dupCallbackReq, err := http.NewRequest(http.MethodGet, server.URL+"/api/auth/sso/callback?state="+state+"&code=unused", nil)
			if err != nil {
				t.Fatal(err)
			}
			dupCallbackReq.Header.Set("Cookie", ssoBrowserCookieName(cli.DeviceCode)+"="+cookies[0].Value+"; "+ssoHostBrowserCookieName(cli.DeviceCode)+"="+cookies[0].Value)
			resp, err = attacker.Do(dupCallbackReq)
			if err != nil {
				t.Fatal(err)
			}
			dupData, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if !strings.Contains(string(dupData), "unconfirmed") || exchanges.Load() != 0 {
				t.Fatalf("duplicate cookie callback accepted: %s", dupData)
			}
			sess.Status = deviceStatusComplete
			sess.AccessToken = "access"
			sess.RefreshToken = "refresh"
			if err := backend.Complete(context.Background(), sess.DeviceCode, sess); err != nil {
				t.Fatal(err)
			}
			// Public locator and human code cannot redeem credentials.
			for _, code := range []string{u.Path[strings.LastIndex(u.Path, "/")+1:], cli.UserCode} {
				resp, _ = attacker.Post(server.URL+"/api/auth/sso/poll", "application/json", strings.NewReader(`{"device_code":"`+code+`"}`))
				resp.Body.Close()
				if resp.StatusCode != 410 {
					t.Fatal("public code redeemed tokens")
				}
			}
			var wins atomic.Int32
			var wg sync.WaitGroup
			for i := 0; i < 8; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					res, e := attacker.Post(server.URL+"/api/auth/sso/poll", "application/json", strings.NewReader(`{"device_code":"`+cli.DeviceCode+`"}`))
					if e != nil {
						return
					}
					defer res.Body.Close()
					if res.StatusCode == 200 {
						wins.Add(1)
					}
				}()
			}
			wg.Wait()
			if wins.Load() != 1 {
				t.Fatalf("redemption winners %d", wins.Load())
			}
			// One wrong human code with valid CSRF permanently invalidates the attempt.
			wrongFlow := initFlow("cli", attacker)
			resp, err = browser.Get(wrongFlow.VerifyURL)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			wrongURL, _ := url.Parse(wrongFlow.VerifyURL)
			wrongCookies := jar.Cookies(wrongURL)
			var csrf string
			for _, cookie := range wrongCookies {
				if cookie.Name == ssoBrowserCookieName(wrongFlow.DeviceCode) {
					csrf = cookie.Value
				}
			}
			if csrf == "" {
				t.Fatal("missing wrong-code flow CSRF cookie")
			}
			resp, err = attacker.Post(server.URL+"/api/auth/sso/poll", "application/json", strings.NewReader(`{"device_code":"`+wrongFlow.DeviceCode+`"}`))
			if err != nil {
				t.Fatal(err)
			}
			var poll struct {
				Status       string `json:"status"`
				Error        string `json:"error"`
				AccessToken  string `json:"access_token"`
				RefreshToken string `json:"refresh_token"`
			}
			err = json.NewDecoder(resp.Body).Decode(&poll)
			resp.Body.Close()
			if err != nil || resp.StatusCode != http.StatusAccepted || poll.Status != string(deviceStatusPending) {
				t.Fatalf("initial poll %d %+v %v", resp.StatusCode, poll, err)
			}
			resp, err = browser.PostForm(wrongFlow.VerifyURL, url.Values{"user_code": {wrongFlow.UserCode + "X"}, "csrf": {csrf}})
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusForbidden {
				t.Fatalf("wrong human code accepted: %d", resp.StatusCode)
			}
			failed := backend.GetByCode(context.Background(), wrongFlow.DeviceCode)
			if failed == nil || failed.Status != deviceStatusFailed || failed.Security.Authorized {
				t.Fatalf("wrong-code session not failed: %+v", failed)
			}
			for _, method := range []string{http.MethodGet, http.MethodPost} {
				if method == http.MethodGet {
					resp, err = browser.Get(wrongFlow.VerifyURL)
				} else {
					resp, err = browser.PostForm(wrongFlow.VerifyURL, url.Values{"user_code": {wrongFlow.UserCode}, "csrf": {csrf}})
				}
				if err != nil {
					t.Fatal(err)
				}
				resp.Body.Close()
				if resp.StatusCode != http.StatusBadRequest || resp.Header.Get("Location") != "" {
					t.Fatalf("invalidated URL resumed login via %s: %d", method, resp.StatusCode)
				}
			}
			resp, err = attacker.Post(server.URL+"/api/auth/sso/poll", "application/json", strings.NewReader(`{"device_code":"`+wrongFlow.DeviceCode+`"}`))
			if err != nil {
				t.Fatal(err)
			}
			err = json.NewDecoder(resp.Body).Decode(&poll)
			resp.Body.Close()
			if err != nil || resp.StatusCode != http.StatusOK || poll.Status != string(deviceStatusFailed) || poll.AccessToken != "" || poll.RefreshToken != "" {
				t.Fatalf("invalidated poll %d %+v %v", resp.StatusCode, poll, err)
			}
			// IdP error callback: foreign browser cannot fail a pending session, while the bound browser does.
			denyFlow := initFlow("cli", attacker)
			resp, err = browser.Get(denyFlow.VerifyURL)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			denyURL, _ := url.Parse(denyFlow.VerifyURL)
			var denyCSRF string
			for _, cookie := range jar.Cookies(denyURL) {
				if cookie.Name == ssoBrowserCookieName(denyFlow.DeviceCode) {
					denyCSRF = cookie.Value
				}
			}
			resp, err = browser.PostForm(denyFlow.VerifyURL, url.Values{"user_code": {denyFlow.UserCode}, "csrf": {denyCSRF}})
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusFound {
				t.Fatalf("denyFlow approval: %d", resp.StatusCode)
			}
			denyAuthURL, _ := url.Parse(resp.Header.Get("Location"))
			denyState := denyAuthURL.Query().Get("state")
			resp, err = attacker.Get(server.URL + "/api/auth/sso/callback?error=access_denied&state=" + denyState)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if cur := backend.GetByCode(context.Background(), denyFlow.DeviceCode); cur == nil || cur.Status != deviceStatusPending {
				t.Fatalf("foreign error callback invalidated pending session: %+v", cur)
			}
			resp, err = browser.Get(server.URL + "/api/auth/sso/callback?error=access_denied&state=" + denyState)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			resp, err = attacker.Post(server.URL+"/api/auth/sso/poll", "application/json", strings.NewReader(`{"device_code":"`+denyFlow.DeviceCode+`"}`))
			if err != nil {
				t.Fatal(err)
			}
			poll = struct {
				Status       string `json:"status"`
				Error        string `json:"error"`
				AccessToken  string `json:"access_token"`
				RefreshToken string `json:"refresh_token"`
			}{}
			_ = json.NewDecoder(resp.Body).Decode(&poll)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK || poll.Status != string(deviceStatusFailed) || !strings.Contains(poll.Error, "access_denied") {
				t.Fatalf("authorized IdP denial did not mark CLI session failed: status=%d poll=%+v", resp.StatusCode, poll)
			}

			web := initFlow("web", browser)
			resp, _ = attacker.Get(web.VerifyURL)
			resp.Body.Close()
			if resp.StatusCode != 403 {
				t.Fatal("foreign browser login")
			}
			resp, _ = browser.Get(web.VerifyURL)
			resp.Body.Close()
			if resp.StatusCode != 302 {
				t.Fatalf("own browser %d", resp.StatusCode)
			}
			resp, _ = attacker.Post(server.URL+"/api/auth/sso/poll", "application/json", strings.NewReader(`{"device_code":"`+web.DeviceCode+`"}`))
			resp.Body.Close()
			if resp.StatusCode != 403 {
				t.Fatal("web poll accepted")
			}

			// HTTPS / __Host- cookie protection and non-loopback HTTP rejection.
			tlsServer := httptest.NewTLSServer(PlatformAuthMiddleware(f.pa, router))
			defer tlsServer.Close()
			tlsClient := tlsServer.Client()
			tlsClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
			// Plain HTTP on non-loopback host must be refused for browser cookie setting.
			nonLoopbackInit, _ := http.NewRequest(http.MethodPost, server.URL+"/api/auth/sso/init", strings.NewReader(`{"client_type":"web"}`))
			nonLoopbackInit.Host = "app.example.com"
			nonLoopbackInit.Header.Set("Content-Type", "application/json")
			resp, err = attacker.Do(nonLoopbackInit)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusForbidden || len(resp.Cookies()) != 0 {
				t.Fatalf("non-loopback plain HTTP init allowed cookie: status=%d cookies=%v", resp.StatusCode, resp.Cookies())
			}

			// Proxied HTTPS on app.example.com and direct TLS must issue __Host- cookie with Secure; Path=/; HttpOnly; SameSite=Lax; Domain="".
			proxiedInit, _ := http.NewRequest(http.MethodPost, server.URL+"/api/auth/sso/init", strings.NewReader(`{"client_type":"cli"}`))
			proxiedInit.Host = "app.example.com"
			proxiedInit.Header.Set("X-Forwarded-Proto", "https")
			proxiedInit.Header.Set("Content-Type", "application/json")
			resp, err = attacker.Do(proxiedInit)
			if err != nil {
				t.Fatal(err)
			}
			var httpsCLI ssoInitResponse
			if err := json.NewDecoder(resp.Body).Decode(&httpsCLI); err != nil || resp.StatusCode != http.StatusOK {
				t.Fatalf("https init: %d %v", resp.StatusCode, err)
			}
			resp.Body.Close()
			if !strings.HasPrefix(httpsCLI.VerifyURL, "https://app.example.com/api/auth/sso/verify/") {
				t.Fatalf("unexpected https verify URL: %s", httpsCLI.VerifyURL)
			}
			httpsLocator := httpsCLI.VerifyURL[strings.LastIndex(httpsCLI.VerifyURL, "/")+1:]
			tlsGet, _ := http.NewRequest(http.MethodGet, tlsServer.URL+"/api/auth/sso/verify/"+httpsLocator, nil)
			tlsGet.Host = "app.example.com"
			resp, err = tlsClient.Do(tlsGet)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			var hostCookie *http.Cookie
			for _, c := range resp.Cookies() {
				if c.Name == ssoHostBrowserCookieName(httpsCLI.DeviceCode) {
					hostCookie = c
				}
			}
			if hostCookie == nil || !hostCookie.Secure || !hostCookie.HttpOnly || hostCookie.Path != "/" || hostCookie.Domain != "" || hostCookie.SameSite != http.SameSiteLaxMode {
				t.Fatalf("invalid __Host- cookie attributes: %+v", hostCookie)
			}
			// Sibling-domain planted unprefixed cookie must be rejected on HTTPS verify POST.
			siblingPost, _ := http.NewRequest(http.MethodPost, tlsServer.URL+"/api/auth/sso/verify/"+httpsLocator, strings.NewReader(url.Values{"user_code": {httpsCLI.UserCode}, "csrf": {hostCookie.Value}}.Encode()))
			siblingPost.Host = "app.example.com"
			siblingPost.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			siblingPost.AddCookie(&http.Cookie{Name: ssoBrowserCookieName(httpsCLI.DeviceCode), Value: hostCookie.Value})
			resp, err = tlsClient.Do(siblingPost)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusForbidden {
				t.Fatalf("unprefixed sibling cookie accepted on HTTPS verify: %d", resp.StatusCode)
			}
			// Valid __Host- cookie succeeds on HTTPS verify POST.
			validHTTPSPost, _ := http.NewRequest(http.MethodPost, tlsServer.URL+"/api/auth/sso/verify/"+httpsLocator, strings.NewReader(url.Values{"user_code": {httpsCLI.UserCode}, "csrf": {hostCookie.Value}}.Encode()))
			validHTTPSPost.Host = "app.example.com"
			validHTTPSPost.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			validHTTPSPost.AddCookie(&http.Cookie{Name: hostCookie.Name, Value: hostCookie.Value})
			resp, err = tlsClient.Do(validHTTPSPost)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusFound {
				t.Fatalf("valid __Host- cookie rejected on HTTPS verify: %d", resp.StatusCode)
			}
			httpsAuthURL, _ := url.Parse(resp.Header.Get("Location"))
			httpsState := httpsAuthURL.Query().Get("state")
			// Sibling-planted unprefixed cookie (or duplicate cookie) on HTTPS callback must be rejected.
			for _, cookieHeader := range []string{
				ssoBrowserCookieName(httpsCLI.DeviceCode) + "=" + hostCookie.Value,
				ssoBrowserCookieName(httpsCLI.DeviceCode) + "=" + hostCookie.Value + "; " + hostCookie.Name + "=" + hostCookie.Value,
				hostCookie.Name + "=planted; " + hostCookie.Name + "=" + hostCookie.Value,
			} {
				cbReq, _ := http.NewRequest(http.MethodGet, tlsServer.URL+"/api/auth/sso/callback?state="+httpsState+"&code=unused", nil)
				cbReq.Host = "app.example.com"
				cbReq.Header.Set("Cookie", cookieHeader)
				resp, err = tlsClient.Do(cbReq)
				if err != nil {
					t.Fatal(err)
				}
				cbBody, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				if !strings.Contains(string(cbBody), "unconfirmed") || exchanges.Load() != 0 {
					t.Fatalf("HTTPS callback accepted invalid cookie header %q: body=%s exchanges=%d", cookieHeader, cbBody, exchanges.Load())
				}
			}
		})
	}
}

func TestSSODeviceSQLConsumeDeleteFailure(t *testing.T) {
	f := newRefreshFixture(t)
	f.pa = NewPlatformAuth(config.PlatformAuthConfig{Mode: config.AuthModeOIDC}, f.backend, config.StorageConfig{Backend: "sqlite"})
	ctx := context.Background()
	backend := DeviceSessionBackendFromStore(f.db)
	sess := &deviceSession{
		DeviceCode: uuid.NewString(), State: uuid.NewString(), Nonce: uuid.NewString(),
		ProviderID: uuid.NewString(), ClientType: "cli", Status: deviceStatusPending,
		CreatedAt: time.Now(), Security: deviceSecurity{PKCEVerifier: "pkce", Authorized: true},
	}
	if err := backend.Create(ctx, sess); err != nil {
		t.Fatal(err)
	}
	sess.Status = deviceStatusComplete
	sess.AccessToken = "must-not-deliver-access"
	sess.RefreshToken = "must-not-deliver-refresh"
	if err := backend.Complete(ctx, sess.DeviceCode, sess); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.PlatformDB().ExecContext(ctx, `CREATE TRIGGER reject_device_session_delete BEFORE DELETE ON device_sessions BEGIN SELECT RAISE(ABORT, 'injected consume delete failure'); END`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := f.db.PlatformDB().ExecContext(ctx, `DROP TRIGGER reject_device_session_delete`); err != nil {
			t.Error(err)
		}
	}()
	for i := 0; i < 2; i++ {
		if got := backend.Consume(ctx, sess.DeviceCode); got != nil {
			t.Fatalf("consume delivered credentials despite delete failure: %+v", got)
		}
		remaining := backend.GetByCode(ctx, sess.DeviceCode)
		if remaining == nil || remaining.Status != deviceStatusComplete || remaining.AccessToken != sess.AccessToken || remaining.RefreshToken != sess.RefreshToken {
			t.Fatalf("delete failure lost or changed stored credentials: %+v", remaining)
		}
	}
	router := mux.NewRouter()
	RegisterSSORoutes(router, NewSSOHandlerWithPG(f.pa, backend))
	server := httptest.NewServer(PlatformAuthMiddleware(f.pa, router))
	defer server.Close()
	resp, err := http.Post(server.URL+"/api/auth/sso/poll", "application/json", strings.NewReader(`{"device_code":"`+sess.DeviceCode+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusGone || strings.Contains(string(body), sess.AccessToken) || strings.Contains(string(body), sess.RefreshToken) {
		t.Fatalf("failed consumption poll delivered tokens: %d %s %v", resp.StatusCode, body, err)
	}
	var count int
	if err := f.db.PlatformDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM device_sessions WHERE device_code = ?`, sess.DeviceCode).Scan(&count); err != nil || count != 1 {
		t.Fatalf("failed consumption removed row: count=%d err=%v", count, err)
	}
}

func TestSSODeviceExpiredAndLegacy(t *testing.T) {
	for _, db := range []bool{false, true} {
		t.Run(map[bool]string{false: "memory", true: "sqlite"}[db], func(t *testing.T) {
			f := newRefreshFixture(t)
			f.pa = NewPlatformAuth(config.PlatformAuthConfig{Mode: config.AuthModeOIDC}, f.backend, config.StorageConfig{Backend: "sqlite"})
			ctx := context.Background()
			var backend DeviceSessionBackend = &memoryDeviceSessionStore{sessions: map[string]*deviceSession{}, byState: map[string]string{}}
			if db {
				backend = DeviceSessionBackendFromStore(f.db)
			}
			// Expired completed session cannot be consumed.
			expiredComplete := &deviceSession{
				DeviceCode: "expired-complete-" + uuid.NewString(),
				State:      "expired-state-" + uuid.NewString(),
				Nonce:      "nonce",
				ProviderID: "provider",
				ClientType: "cli",
				Status:     deviceStatusPending,
				CreatedAt:  time.Now().Add(-time.Hour),
				Security:   deviceSecurity{PKCEVerifier: "pkce", Authorized: true},
			}
			if err := backend.Create(ctx, expiredComplete); err != nil {
				t.Fatal(err)
			}
			expiredComplete.Status = deviceStatusComplete
			expiredComplete.AccessToken = "expired-access"
			if err := backend.Complete(ctx, expiredComplete.DeviceCode, expiredComplete); err == nil {
				t.Fatal("Complete succeeded on expired session")
			}
			if backend.Consume(ctx, expiredComplete.DeviceCode) != nil {
				t.Fatal("expired redemption succeeded")
			}

			// Legacy pending/complete sessions without PKCEVerifier fail closed on verify, callback, and poll.
			legacy := &deviceSession{
				DeviceCode: "legacy-" + uuid.NewString(),
				State:      "legacy-state-" + uuid.NewString(),
				Nonce:      "nonce",
				ProviderID: "provider",
				ClientType: "cli",
				Status:     deviceStatusPending,
				CreatedAt:  time.Now(),
			}
			if err := backend.Create(ctx, legacy); err != nil {
				t.Fatal(err)
			}
			h := NewSSOHandlerWithPG(f.pa, backend)
			r := httptest.NewRequest(http.MethodGet, "/api/auth/sso/verify/"+legacy.State, nil)
			r = mux.SetURLVars(r, map[string]string{"device_code": legacy.State})
			w := httptest.NewRecorder()
			h.handleVerify(w, r)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("legacy verify status = %d, want 400", w.Code)
			}
			cbReq := httptest.NewRequest(http.MethodGet, "/api/auth/sso/callback?state="+legacy.State+"&code=unused", nil)
			cbRec := httptest.NewRecorder()
			h.handleCallback(cbRec, cbReq)
			if cbRec.Code != http.StatusBadRequest || !strings.Contains(cbRec.Body.String(), "unconfirmed") {
				t.Fatalf("legacy callback accepted: code=%d body=%s", cbRec.Code, cbRec.Body.String())
			}
			pollReq := httptest.NewRequest(http.MethodPost, "/api/auth/sso/poll", strings.NewReader(`{"device_code":"`+legacy.DeviceCode+`"}`))
			pollRec := httptest.NewRecorder()
			h.handlePoll(pollRec, pollReq)
			if pollRec.Code != http.StatusForbidden {
				t.Fatalf("legacy poll status = %d, want 403", pollRec.Code)
			}
		})
	}
}
