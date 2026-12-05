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
	backend := &memoryDeviceSessionStore{sessions: map[string]*deviceSession{}, byState: map[string]string{}}
	sess := &deviceSession{DeviceCode: "secret", State: "public", Status: deviceStatusComplete, CreatedAt: time.Now().Add(-time.Hour)}
	_ = backend.Create(context.Background(), sess)
	if backend.Consume(context.Background(), sess.DeviceCode) != nil {
		t.Fatal("expired redemption")
	}
	sess.CreatedAt = time.Now()
	sess.Status = deviceStatusPending
	_ = backend.Create(context.Background(), sess)
	h := NewSSOHandlerWithPG(nil, backend)
	r := httptest.NewRequest("GET", "/", nil)
	r = mux.SetURLVars(r, map[string]string{"device_code": "public"})
	w := httptest.NewRecorder()
	h.handleVerify(w, r)
	if w.Code != 400 {
		t.Fatal("legacy flow authorized")
	}
}
