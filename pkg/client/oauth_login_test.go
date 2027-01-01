package client

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/oauthserver"
)

func TestBuildCLIAuthorizeURLUsesFirstPartyClientAndPKCE(t *testing.T) {
	got := buildCLIAuthorizeURL("https://astonish.example", "http://127.0.0.1:54321/oauth/callback", "state-1", "challenge-1", cliOAuthToolScopes)
	parsed, err := url.Parse(got)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Path != "/oauth/authorize" {
		t.Fatalf("path = %q", parsed.Path)
	}
	query := parsed.Query()
	if query.Get("client_id") != oauthserver.CLIClientID {
		t.Fatalf("client_id = %q", query.Get("client_id"))
	}
	if query.Get("response_type") != "code" || query.Get("code_challenge_method") != "S256" {
		t.Fatalf("query = %s", parsed.RawQuery)
	}
	if query.Get("redirect_uri") != "http://127.0.0.1:54321/oauth/callback" {
		t.Fatalf("redirect_uri = %q", query.Get("redirect_uri"))
	}
	if got := query.Get("scope"); got != "openid offline_access chat chat:tools" {
		t.Fatalf("scope = %q, want chat and chat:tools plus protocol scopes", got)
	}
}

func TestIdentityFromAccessTokenReadsDisplayClaimsOnly(t *testing.T) {
	token := "eyJhbGciOiJub25lIn0.eyJzdWIiOiJ1c2VyLTEiLCJvcmdfaWQiOiJvcmdfaWQiLCJ0ZWFtX2lkIjoidGVhbV9pZCIsImVtYWlsIjoidXNlckBleGFtcGxlLmNvbSIsIm5hbWUiOiJBbGljZSIsIm9yZyI6ImFjbWUiLCJ0ZWFtIjoib3BzIn0."
	got := identityFromAccessToken(token)
	if got.UserEmail != "user@example.com" || got.DisplayName != "Alice" || got.OrgSlug != "acme" || got.TeamSlug != "ops" {
		t.Fatalf("identity = %#v", got)
	}
}

func TestIdentityFromAccessTokenDoesNotTreatIDsAsDisplayFields(t *testing.T) {
	token := "eyJhbGciOiJub25lIn0.eyJzdWIiOiJ1c2VyLTEiLCJvcmdfaWQiOiJvcmdfaWQiLCJ0ZWFtX2lkIjoidGVhbV9pZCJ9."
	got := identityFromAccessToken(token)
	if got.UserEmail != "" || got.DisplayName != "" || got.OrgSlug != "" || got.TeamSlug != "" {
		t.Fatalf("opaque IDs were exposed as display identity: %#v", got)
	}
}

func authorizeQuery(t *testing.T, p *PendingOAuthLogin) url.Values {
	t.Helper()
	u, err := url.Parse(p.AuthorizeURL)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query()
}

func hitCallback(t *testing.T, redirectURI string, query url.Values) (int, string) {
	t.Helper()
	resp, err := http.Get(redirectURI + "?" + query.Encode())
	if err != nil {
		t.Fatalf("callback request: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func writeTokenJSON(w http.ResponseWriter, status int, payload map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func TestStartOAuthLoginCompletes(t *testing.T) {
	var (
		mu        sync.Mutex
		challenge string
		gotForm   url.Values
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/token" {
			http.NotFound(w, r)
			return
		}
		_ = r.ParseForm()
		mu.Lock()
		gotForm = r.PostForm
		want := challenge
		mu.Unlock()
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if base64.RawURLEncoding.EncodeToString(sum[:]) != want {
			writeTokenJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant", "error_description": "PKCE mismatch"})
			return
		}
		if r.PostForm.Get("code") != "c" {
			writeTokenJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant", "error_description": "bad code"})
			return
		}
		writeTokenJSON(w, http.StatusOK, map[string]any{"access_token": "at", "refresh_token": "rt", "expires_in": 900})
	}))
	defer srv.Close()

	p, err := StartOAuthLogin(srv.URL+"/", OAuthLoginOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	q := authorizeQuery(t, p)
	if !strings.HasPrefix(p.AuthorizeURL, srv.URL+"/oauth/authorize?") {
		t.Fatalf("authorize URL = %q", p.AuthorizeURL)
	}
	if q.Get("redirect_uri") != p.RedirectURI {
		t.Fatalf("redirect_uri = %q, want %q", q.Get("redirect_uri"), p.RedirectURI)
	}
	mu.Lock()
	challenge = q.Get("code_challenge")
	mu.Unlock()

	status, body := hitCallback(t, p.RedirectURI, url.Values{"code": {"c"}, "state": {q.Get("state")}})
	if status != http.StatusOK || !strings.Contains(body, "Astonish CLI login complete") {
		t.Fatalf("callback = %d %q", status, body)
	}
	tokens, err := p.Wait(context.Background())
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if tokens.AccessToken != "at" || tokens.RefreshToken != "rt" || tokens.Kind != TokenKindOAuth {
		t.Fatalf("tokens = %#v", tokens)
	}
	mu.Lock()
	defer mu.Unlock()
	if gotForm.Get("redirect_uri") != p.RedirectURI || gotForm.Get("client_id") != oauthserver.CLIClientID || gotForm.Get("grant_type") != oauthserver.GrantAuthorizationCode {
		t.Fatalf("token form = %v", gotForm)
	}
}

func TestStartOAuthLoginDenied(t *testing.T) {
	p, err := StartOAuthLogin("http://127.0.0.1:1", OAuthLoginOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	status, _ := hitCallback(t, p.RedirectURI, url.Values{"error": {"access_denied"}, "error_description": {"user cancelled"}})
	if status != http.StatusBadRequest {
		t.Fatalf("status = %d", status)
	}
	_, err = p.Wait(context.Background())
	if !errors.Is(err, ErrOAuthDenied) {
		t.Fatalf("err = %v, want ErrOAuthDenied", err)
	}
	if err.Error() != "authorization failed: user cancelled" {
		t.Fatalf("message = %q", err.Error())
	}
}

func TestStartOAuthLoginStateMismatch(t *testing.T) {
	p, err := StartOAuthLogin("http://127.0.0.1:1", OAuthLoginOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	status, _ := hitCallback(t, p.RedirectURI, url.Values{"code": {"c"}, "state": {"wrong"}})
	if status != http.StatusBadRequest {
		t.Fatalf("status = %d", status)
	}
	if _, err := p.Wait(context.Background()); !errors.Is(err, ErrOAuthStateMismatch) {
		t.Fatalf("err = %v, want ErrOAuthStateMismatch", err)
	}
}

func TestStartOAuthLoginContextCancel(t *testing.T) {
	p, err := StartOAuthLogin("http://127.0.0.1:1", OAuthLoginOptions{})
	if err != nil {
		t.Fatal(err)
	}
	addr := p.listener.Addr().String()
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	if _, err := p.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	p.Close() // idempotent
	conn, err := net.DialTimeout("tcp", addr, time.Second)
	if err == nil {
		conn.Close()
		t.Fatalf("listener %s still accepting connections after Wait", addr)
	}
}

func TestStartOAuthLoginTimeout(t *testing.T) {
	p, err := StartOAuthLogin("http://127.0.0.1:1", OAuthLoginOptions{Timeout: 20 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.Wait(context.Background())
	if !errors.Is(err, ErrOAuthTimeout) || err.Error() != "OAuth login timed out" {
		t.Fatalf("err = %v, want ErrOAuthTimeout", err)
	}
}

func TestStartOAuthLoginSuccessHTML(t *testing.T) {
	p, err := StartOAuthLogin("http://127.0.0.1:1", OAuthLoginOptions{SuccessHTML: "<p>Desktop signed in</p>"})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	q := authorizeQuery(t, p)
	resp, err := http.Get(p.RedirectURI + "?" + url.Values{"code": {"c"}, "state": {q.Get("state")}}.Encode())
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "<p>Desktop signed in</p>" {
		t.Fatalf("body = %q", body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("content-type = %q", ct)
	}
}

func TestRefreshOAuthTokenInvalidGrant(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.URL.Path != "/oauth/token" || r.PostForm.Get("grant_type") != oauthserver.GrantRefreshToken || r.PostForm.Get("refresh_token") != "old" {
			writeTokenJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_request"})
			return
		}
		writeTokenJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant", "error_description": "refresh token revoked"})
	}))
	defer srv.Close()

	_, err := RefreshOAuthToken(srv.URL, "old")
	if !IsOAuthInvalidGrant(err) {
		t.Fatalf("err = %v, want invalid_grant", err)
	}
	if err.Error() != "OAuth token exchange failed: refresh token revoked" {
		t.Fatalf("message = %q", err.Error())
	}
	var tokenErr *OAuthTokenError
	if !errors.As(err, &tokenErr) || tokenErr.Status != http.StatusBadRequest {
		t.Fatalf("token error = %#v", tokenErr)
	}
	if IsOAuthInvalidGrant(errors.New("other")) || IsOAuthInvalidGrant(nil) {
		t.Fatal("IsOAuthInvalidGrant matched unrelated error")
	}
}

func TestRevokeOAuthToken(t *testing.T) {
	var form url.Values
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_ = r.ParseForm()
		form = r.PostForm
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	if err := RevokeOAuthToken(context.Background(), srv.URL+"/", "rt-1"); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if path != "/oauth/revoke" {
		t.Fatalf("path = %q", path)
	}
	if form.Get("token") != "rt-1" || form.Get("token_type_hint") != "refresh_token" || form.Get("client_id") != oauthserver.CLIClientID {
		t.Fatalf("form = %v", form)
	}

	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer failing.Close()
	if err := RevokeOAuthToken(context.Background(), failing.URL, "rt-1"); err == nil || !strings.Contains(err.Error(), "400") {
		t.Fatalf("err = %v, want status error", err)
	}
}

func TestRefreshOAuthTokenContextCancel(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	_, err := RefreshOAuthTokenContext(ctx, srv.URL, "refresh-1")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("cancelled refresh took %v", d)
	}
}

// chat:tools is requested only from a server that lists it for the CLI
// client; an older server (which answers invalid_scope to it) gets the
// chat-only set. A failed lookup is reported, not silent. The CLI never
// requests code, even when the server offers it; the desktop set does.
func TestCLIScopesForFollowsServerMetadata(t *testing.T) {
	cliScopeLookupBackoff = time.Millisecond
	for _, tc := range []struct {
		name    string
		status  int
		meta    string
		want    string
		desktop string // "" means the same as want
		wantErr bool
	}{
		{"current server", 200, `{"authorization_endpoint":"x","astonish_cli_scopes":["chat","chat:tools"]}`, cliOAuthToolScopes, "", false},
		{"apps server", 200, `{"astonish_cli_scopes":["chat","chat:tools","apps"]}`, "openid offline_access chat chat:tools apps", "", false},
		{"apps listed first", 200, `{"astonish_cli_scopes":["apps","chat:tools","chat"]}`, "openid offline_access chat chat:tools apps", "", false},
		{"apps without tools", 200, `{"astonish_cli_scopes":["chat","apps"]}`, "openid offline_access chat apps", "", false},
		{"bots server", 200, `{"astonish_cli_scopes":["chat","chat:tools","apps","bots"]}`, "openid offline_access chat chat:tools apps bots", "", false},
		{"bots listed first", 200, `{"astonish_cli_scopes":["bots","apps","chat:tools","chat"]}`, "openid offline_access chat chat:tools apps bots", "", false},
		{"bots without apps", 200, `{"astonish_cli_scopes":["chat","chat:tools","bots"]}`, "openid offline_access chat chat:tools bots", "", false},
		{"code server", 200, `{"astonish_cli_scopes":["chat","chat:tools","apps","bots","code"]}`, "openid offline_access chat chat:tools apps bots", "openid offline_access chat chat:tools apps bots code", false},
		{"code listed first", 200, `{"astonish_cli_scopes":["code","bots","apps","chat:tools","chat"]}`, "openid offline_access chat chat:tools apps bots", "openid offline_access chat chat:tools apps bots code", false},
		{"code without bots", 200, `{"astonish_cli_scopes":["chat","chat:tools","code"]}`, "openid offline_access chat chat:tools", "openid offline_access chat chat:tools code", false},
		{"older server", 200, `{"authorization_endpoint":"x","scopes_supported":["openid","offline_access","tool:execute","chat"]}`, cliOAuthScopes, "", false},
		{"chat only", 200, `{"astonish_cli_scopes":["chat"]}`, cliOAuthScopes, "", false},
		{"tool:execute is not chat:tools", 200, `{"astonish_cli_scopes":["chat","tool:execute"]}`, cliOAuthScopes, "", false},
		{"not json", 200, `nope`, cliOAuthScopes, "", true},
		{"proxy error", 502, `bad gateway`, cliOAuthScopes, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hits := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/.well-known/oauth-authorization-server" {
					http.NotFound(w, r)
					return
				}
				hits++
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.meta)
			}))
			defer srv.Close()
			got, err := cliScopesFor(srv.URL+"/", CLIOptionalScopes)
			if got != tc.want || (err != nil) != tc.wantErr {
				t.Fatalf("scopes = %q err = %v, want %q err %v", got, err, tc.want, tc.wantErr)
			}
			if tc.wantErr && (!errors.Is(err, ErrScopeLookup) || hits != 2) {
				t.Fatalf("failed lookup: err %v hits %d, want ErrScopeLookup after 2 tries", err, hits)
			}
			if strings.Contains(got, oauthserver.ScopeCode) {
				t.Fatalf("CLI requested code: %q", got)
			}
			wantDesktop := tc.desktop
			if wantDesktop == "" {
				wantDesktop = tc.want
			}
			if got, _ := cliScopesFor(srv.URL+"/", DesktopOptionalScopes); got != wantDesktop {
				t.Fatalf("desktop scopes = %q, want %q", got, wantDesktop)
			}
		})
	}
	if got, err := cliScopesFor("http://127.0.0.1:1", CLIOptionalScopes); got != cliOAuthScopes || !errors.Is(err, ErrScopeLookup) {
		t.Fatalf("unreachable server: %q %v", got, err)
	}
}

// A transient failure is retried: the second read succeeds.
func TestCLIScopesForRetriesOnce(t *testing.T) {
	cliScopeLookupBackoff = time.Millisecond
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if hits == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, `{"astonish_cli_scopes":["chat","chat:tools"]}`)
	}))
	defer srv.Close()
	if got, err := cliScopesFor(srv.URL, CLIOptionalScopes); got != cliOAuthToolScopes || err != nil || hits != 2 {
		t.Fatalf("scopes %q err %v hits %d", got, err, hits)
	}
}
