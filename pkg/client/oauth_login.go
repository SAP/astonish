package client

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/SAP/astonish/pkg/oauthserver"
)

const (
	oauthLoginTimeout = 10 * time.Minute
	// cliOAuthScopes is what the first-party CLI client asks for from a
	// server that does not advertise more (older servers grant it only chat).
	cliOAuthScopes = "openid offline_access chat"
	// cliOAuthToolScopes adds chat:tools, which the agent of a chat turn needs
	// to run any tool for an OAuth caller (it grants no MCP access). Optional
	// scopes (chat:tools, apps, bots; code for the desktop app) are requested
	// only when the caller wants them and the server lists them
	// in astonish_cli_scopes: an older server answers invalid_scope to them.
	// See buildCLIScopes.
	cliOAuthToolScopes = cliOAuthScopes + " chat:tools"
)

type oauthTokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
	Scope        string `json:"scope"`
	Error        string `json:"error"`
	Description  string `json:"error_description"`
}

type pkcePair struct {
	verifier  string
	challenge string
}

func newPKCEPair() (pkcePair, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return pkcePair{}, err
	}
	verifier := base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(verifier))
	return pkcePair{
		verifier:  verifier,
		challenge: base64.RawURLEncoding.EncodeToString(sum[:]),
	}, nil
}

func randomOAuthState() (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// Sentinel errors returned by PendingOAuthLogin.Wait.
var (
	// ErrOAuthDenied is wrapped with the server's error_description when the
	// user cancels or the authorization server denies the request.
	ErrOAuthDenied = errors.New("authorization failed")
	// ErrOAuthStateMismatch is returned when the callback state does not match.
	ErrOAuthStateMismatch = errors.New("OAuth state mismatch")
	// ErrOAuthTimeout is returned when no callback arrives in time.
	ErrOAuthTimeout = errors.New("OAuth login timed out")
)

const cliLoginSuccessHTML = "<html><body><p>Astonish CLI login complete. You can close this window.</p></body></html>"

// OAuthLoginOptions customizes StartOAuthLogin.
type OAuthLoginOptions struct {
	// SuccessHTML is written to the browser after a successful callback.
	// Empty means the CLI text.
	SuccessHTML string
	// Timeout bounds Wait. Zero means oauthLoginTimeout (10 minutes).
	Timeout time.Duration
	// OptionalScopes are the optional scopes this caller wants, each
	// requested only when the server advertises it for the first-party
	// client. Nil means CLIOptionalScopes (the `astonish login` set).
	OptionalScopes []string
}

// CLIOptionalScopes are the optional scopes `astonish login` requests. It
// does not ask for code: the CLI does not use Code Cloud, and a token kept
// on disk should not carry a shell into Code Cloud containers it never uses.
var CLIOptionalScopes = []string{oauthserver.ScopeChatTools, oauthserver.ScopeApps, oauthserver.ScopeBots}

// DesktopOptionalScopes are the optional scopes the desktop app requests:
// the CLI set plus code for its Code tab.
var DesktopOptionalScopes = []string{oauthserver.ScopeChatTools, oauthserver.ScopeApps, oauthserver.ScopeBots, oauthserver.ScopeCode}

// ErrScopeLookup reports that the server's OAuth metadata could not be read,
// so the sign-in asks only for chat (tools stay off until the next sign-in).
var ErrScopeLookup = errors.New("could not read the server's OAuth metadata")

// PendingOAuthLogin is a started first-party Authorization Code + PKCE flow
// waiting for the browser to redirect to its loopback listener. It never
// prints, opens a browser or persists anything.
type PendingOAuthLogin struct {
	AuthorizeURL string
	RedirectURI  string
	// Scope is the scope requested in AuthorizeURL.
	Scope string
	// ScopeWarning is set (wrapping ErrScopeLookup) when the server's
	// metadata could not be read and the sign-in fell back to chat only.
	ScopeWarning error

	serverURL string
	verifier  string
	state     string
	listener  net.Listener
	server    *http.Server
	codeCh    chan string
	errCh     chan error
	timeout   time.Duration
	once      sync.Once
}

// StartOAuthLogin prepares PKCE and state, starts a loopback callback listener
// on 127.0.0.1 and returns the authorize URL to open. Call Wait to obtain the
// tokens, or Close to abandon the flow.
func StartOAuthLogin(serverURL string, opts OAuthLoginOptions) (*PendingOAuthLogin, error) {
	serverURL = strings.TrimRight(serverURL, "/")
	pkce, err := newPKCEPair()
	if err != nil {
		return nil, fmt.Errorf("generate PKCE: %w", err)
	}
	state, err := randomOAuthState()
	if err != nil {
		return nil, fmt.Errorf("generate OAuth state: %w", err)
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen for OAuth callback: %w", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	redirectURI := fmt.Sprintf("http://127.0.0.1:%d%s", port, oauthserver.CLIRedirectPath)

	successHTML := opts.SuccessHTML
	if successHTML == "" {
		successHTML = cliLoginSuccessHTML
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = oauthLoginTimeout
	}

	optional := opts.OptionalScopes
	if optional == nil {
		optional = CLIOptionalScopes
	}
	scope, scopeErr := cliScopesFor(serverURL, optional)
	p := &PendingOAuthLogin{
		AuthorizeURL: buildCLIAuthorizeURL(serverURL, redirectURI, state, pkce.challenge, scope),
		RedirectURI:  redirectURI,
		Scope:        scope,
		ScopeWarning: scopeErr,
		serverURL:    serverURL,
		verifier:     pkce.verifier,
		state:        state,
		listener:     listener,
		codeCh:       make(chan string, 1),
		errCh:        make(chan error, 1),
		timeout:      timeout,
	}

	mux := http.NewServeMux()
	mux.HandleFunc(oauthserver.CLIRedirectPath, func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if query.Get("error") != "" {
			desc := query.Get("error_description")
			if desc == "" {
				desc = query.Get("error")
			}
			http.Error(w, "Astonish login failed: "+desc, http.StatusBadRequest)
			p.sendErr(fmt.Errorf("%w: %s", ErrOAuthDenied, desc))
			return
		}
		if query.Get("state") != state {
			http.Error(w, "OAuth state mismatch", http.StatusBadRequest)
			p.sendErr(ErrOAuthStateMismatch)
			return
		}
		code := query.Get("code")
		if code == "" {
			http.Error(w, "missing authorization code", http.StatusBadRequest)
			p.sendErr(fmt.Errorf("authorization code is missing"))
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, successHTML)
		select {
		case p.codeCh <- code:
		default:
		}
	})
	p.server = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = p.server.Serve(listener) }()
	return p, nil
}

func (p *PendingOAuthLogin) sendErr(err error) {
	select {
	case p.errCh <- err:
	default:
	}
}

// Wait blocks until the browser callback delivers a code (which is then
// exchanged for tokens), the callback reports an error, ctx is done, or the
// timeout elapses. The loopback listener is always closed before returning.
func (p *PendingOAuthLogin) Wait(ctx context.Context) (*Tokens, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	timer := time.NewTimer(p.timeout)
	defer timer.Stop()

	var code string
	select {
	case code = <-p.codeCh:
	case err := <-p.errCh:
		p.Close()
		return nil, err
	case <-ctx.Done():
		p.Close()
		return nil, ctx.Err()
	case <-timer.C:
		p.Close()
		return nil, ErrOAuthTimeout
	}
	p.Close()
	return exchangeCLIAuthorizationCode(p.serverURL, p.RedirectURI, code, p.verifier)
}

// Close stops the loopback listener. It is safe to call more than once. It
// shuts the server down gracefully (bounded), so a callback whose handler has
// just delivered the code still finishes writing its page to the browser.
func (p *PendingOAuthLogin) Close() {
	p.once.Do(func() {
		if p.server != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			if err := p.server.Shutdown(ctx); err != nil {
				_ = p.server.Close()
			}
			cancel()
		}
		if p.listener != nil {
			_ = p.listener.Close()
		}
	})
}

// LoginWithOAuth starts a first-party Authorization Code + PKCE flow for the CLI.
// It opens the browser at /oauth/authorize. Studio authenticates the user (SSO or
// password) and redirects the code to a loopback listener.
func LoginWithOAuth(serverURL string, onStatus func(status string)) (*LoginResult, error) {
	serverURL = strings.TrimRight(serverURL, "/")
	pending, err := StartOAuthLogin(serverURL, OAuthLoginOptions{})
	if err != nil {
		return nil, err
	}
	defer pending.Close()

	authorizeURL := pending.AuthorizeURL
	if pending.ScopeWarning != nil {
		fmt.Printf("Note: %v. Signing in for chat only; tools stay off until you run astonish login again.\n", pending.ScopeWarning)
	}
	if onStatus != nil {
		onStatus("opening_browser")
	}
	fmt.Printf("Open this URL if the browser does not launch:\n%s\n\n", authorizeURL)
	if err := openBrowser(authorizeURL); err != nil && onStatus != nil {
		onStatus("browser_failed")
	}
	if onStatus != nil {
		onStatus("polling")
	}

	tokens, err := pending.Wait(context.Background())
	if err != nil {
		return nil, err
	}
	return PersistOAuthLogin(serverURL, tokens)
}

// cliScopeLookupAttempts and cliScopeLookupTimeout bound the metadata read.
var (
	cliScopeLookupAttempts = 2
	cliScopeLookupTimeout  = 5 * time.Second
	cliScopeLookupBackoff  = 500 * time.Millisecond
)

// cliScopesFor returns the scopes to request from serverURL: chat, plus
// each of optional (in the order given) that its authorization server
// metadata lists for the first-party client, else the chat-only set older
// servers accept. A server that answered without listing them is an older server (nil
// error). A metadata read that failed (network error, non-200, unreadable
// JSON) is retried once and then reported as ErrScopeLookup, so callers can
// say that tools stay off for this sign-in instead of downgrading silently.
func cliScopesFor(serverURL string, optional []string) (string, error) {
	var lastErr error
	for attempt := 0; attempt < cliScopeLookupAttempts; attempt++ {
		if attempt > 0 {
			time.Sleep(cliScopeLookupBackoff)
		}
		scopes, err := readCLIScopes(context.Background(), serverURL)
		if err != nil {
			lastErr = err
			continue
		}
		return buildCLIScopes(scopes, optional), nil
	}
	return cliOAuthScopes, fmt.Errorf("%w: %v", ErrScopeLookup, lastErr)
}

// buildCLIScopes returns cliOAuthScopes plus each scope of optional (the
// caller's wanted scopes, in their order) that the server advertises for
// the first-party client. An advertised scope the caller did not ask for is
// never requested.
func buildCLIScopes(advertised, optional []string) string {
	scope := cliOAuthScopes
	for _, want := range optional {
		if slices.Contains(advertised, want) {
			scope += " " + want
		}
	}
	return scope
}

// AdvertisedCLIScopes returns the scopes serverURL offers the first-party
// CLI/desktop client (astonish_cli_scopes in its authorization server
// metadata). An older server without the field answers (nil, nil).
func AdvertisedCLIScopes(ctx context.Context, serverURL string) ([]string, error) {
	return readCLIScopes(ctx, serverURL)
}

// readCLIScopes reads astonish_cli_scopes from the server metadata; an
// answer without the field is an older server (nil, nil).
func readCLIScopes(ctx context.Context, serverURL string) ([]string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(serverURL, "/")+"/.well-known/oauth-authorization-server", nil)
	if err != nil {
		return nil, err
	}
	resp, err := (&http.Client{Timeout: cliScopeLookupTimeout}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("metadata answered %d", resp.StatusCode)
	}
	var meta map[string]json.RawMessage
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&meta); err != nil {
		return nil, fmt.Errorf("metadata is not JSON: %w", err)
	}
	raw, ok := meta[oauthserver.CLIScopesMetadataKey]
	if !ok {
		return nil, nil
	}
	var scopes []string
	if err := json.Unmarshal(raw, &scopes); err != nil {
		return nil, fmt.Errorf("%s is not a list: %w", oauthserver.CLIScopesMetadataKey, err)
	}
	return scopes, nil
}

func buildCLIAuthorizeURL(serverURL, redirectURI, state, challenge, scope string) string {
	values := url.Values{}
	values.Set("response_type", "code")
	values.Set("client_id", oauthserver.CLIClientID)
	values.Set("redirect_uri", redirectURI)
	values.Set("scope", scope)
	values.Set("state", state)
	values.Set("code_challenge_method", "S256")
	values.Set("code_challenge", challenge)
	return serverURL + "/oauth/authorize?" + values.Encode()
}

func exchangeCLIAuthorizationCode(serverURL, redirectURI, code, verifier string) (*Tokens, error) {
	form := url.Values{}
	form.Set("grant_type", oauthserver.GrantAuthorizationCode)
	form.Set("client_id", oauthserver.CLIClientID)
	form.Set("code", code)
	form.Set("redirect_uri", redirectURI)
	form.Set("code_verifier", verifier)
	return requestOAuthToken(context.Background(), serverURL, form)
}

func refreshOAuthToken(serverURL, refreshToken string) (*Tokens, error) {
	return refreshOAuthTokenContext(context.Background(), serverURL, refreshToken)
}

func refreshOAuthTokenContext(ctx context.Context, serverURL, refreshToken string) (*Tokens, error) {
	form := url.Values{}
	form.Set("grant_type", oauthserver.GrantRefreshToken)
	form.Set("client_id", oauthserver.CLIClientID)
	form.Set("refresh_token", refreshToken)
	return requestOAuthToken(ctx, serverURL, form)
}

// RefreshOAuthToken exchanges a refresh token for a new token pair. Refresh
// tokens rotate: the returned RefreshToken replaces the one passed in.
func RefreshOAuthToken(serverURL, refreshToken string) (*Tokens, error) {
	return refreshOAuthToken(serverURL, refreshToken)
}

// RefreshOAuthTokenContext is RefreshOAuthToken bounded by ctx: cancelling
// ctx aborts the token request.
func RefreshOAuthTokenContext(ctx context.Context, serverURL, refreshToken string) (*Tokens, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	return refreshOAuthTokenContext(ctx, serverURL, refreshToken)
}

// RevokeOAuthToken revokes a refresh token (and its token family) at
// serverURL/oauth/revoke.
func RevokeOAuthToken(ctx context.Context, serverURL, refreshToken string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	form := url.Values{}
	form.Set("token", refreshToken)
	form.Set("token_type_hint", "refresh_token")
	form.Set("client_id", oauthserver.CLIClientID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(serverURL, "/")+"/oauth/revoke", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return fmt.Errorf("OAuth revoke request: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("OAuth revoke failed: status %d", resp.StatusCode)
	}
	return nil
}

// OAuthTokenError is returned when the token endpoint rejects a request.
type OAuthTokenError struct {
	Code        string
	Description string
	Status      int
}

func (e *OAuthTokenError) Error() string {
	msg := e.Description
	if msg == "" {
		msg = e.Code
	}
	if msg == "" {
		msg = fmt.Sprintf("status %d", e.Status)
	}
	return "OAuth token exchange failed: " + msg
}

// IsOAuthInvalidGrant reports whether err is a token endpoint invalid_grant
// rejection (for example an expired, revoked or replayed refresh token).
func IsOAuthInvalidGrant(err error) bool {
	var tokenErr *OAuthTokenError
	return errors.As(err, &tokenErr) && tokenErr.Code == "invalid_grant"
}

func requestOAuthToken(ctx context.Context, serverURL string, form url.Values) (*Tokens, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(serverURL, "/")+"/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return nil, fmt.Errorf("OAuth token request: %w", err)
	}
	defer resp.Body.Close()
	var payload oauthTokenResponse
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, fmt.Errorf("decode OAuth token response: %w", err)
	}
	if resp.StatusCode != http.StatusOK || payload.AccessToken == "" {
		return nil, &OAuthTokenError{Code: payload.Error, Description: payload.Description, Status: resp.StatusCode}
	}
	expiresIn := payload.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = 900
	}
	return &Tokens{
		AccessToken:      payload.AccessToken,
		RefreshToken:     payload.RefreshToken,
		AccessExpiresAt:  time.Now().Add(time.Duration(expiresIn) * time.Second),
		RefreshExpiresAt: time.Now().Add(30 * 24 * time.Hour),
		Kind:             TokenKindOAuth,
		ClientID:         oauthserver.CLIClientID,
		Scopes:           strings.Fields(payload.Scope),
	}, nil
}

func PersistOAuthLogin(serverURL string, tokens *Tokens) (*LoginResult, error) {
	ts, err := NewTokenStore()
	if err != nil {
		return nil, fmt.Errorf("init token store: %w", err)
	}
	if err := ts.Save(tokens); err != nil {
		return nil, fmt.Errorf("save tokens: %w", err)
	}
	identity := identityFromAccessToken(tokens.AccessToken)
	cfg := &RemoteConfig{
		URL:       serverURL,
		Org:       identity.OrgSlug,
		Team:      identity.TeamSlug,
		UserEmail: identity.UserEmail,
	}
	if err := SaveRemoteConfig(cfg); err != nil {
		return nil, fmt.Errorf("save remote config: %w", err)
	}
	return &LoginResult{
		UserEmail:   identity.UserEmail,
		DisplayName: identity.DisplayName,
		OrgSlug:     identity.OrgSlug,
		TeamSlug:    identity.TeamSlug,
	}, nil
}

type tokenIdentity struct {
	UserEmail   string
	DisplayName string
	OrgSlug     string
	TeamSlug    string
}

func identityFromAccessToken(accessToken string) tokenIdentity {
	claims := jwt.MapClaims{}
	// This is a presentation-only decode used to populate optional CLI labels.
	// It is never used for authorization; every protected request is validated
	// server-side against the signed OAuth bearer.
	_, _, err := jwt.NewParser().ParseUnverified(accessToken, claims)
	if err != nil {
		return tokenIdentity{}
	}
	email, _ := claims["email"].(string)
	name, _ := claims["name"].(string)
	org, _ := claims["org"].(string)
	team, _ := claims["team"].(string)
	return tokenIdentity{UserEmail: email, DisplayName: name, OrgSlug: org, TeamSlug: team}
}

func ExchangePlatformSessionForOAuth(serverURL, platformAccessToken string) (*Tokens, error) {
	pkce, err := newPKCEPair()
	if err != nil {
		return nil, fmt.Errorf("generate PKCE: %w", err)
	}
	state, err := randomOAuthState()
	if err != nil {
		return nil, fmt.Errorf("generate OAuth state: %w", err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen for OAuth callback: %w", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	redirectURI := fmt.Sprintf("http://127.0.0.1:%d%s", port, oauthserver.CLIRedirectPath)

	codeCh := make(chan string, 1)
	errCh := make(chan error, 1)
	mux := http.NewServeMux()
	mux.HandleFunc(oauthserver.CLIRedirectPath, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("state") != state || r.URL.Query().Get("code") == "" {
			http.Error(w, "invalid OAuth callback", http.StatusBadRequest)
			errCh <- fmt.Errorf("invalid OAuth callback")
			return
		}
		w.WriteHeader(http.StatusNoContent)
		codeCh <- r.URL.Query().Get("code")
	})
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = server.Serve(listener) }()
	defer func() {
		_ = server.Close()
		_ = listener.Close()
	}()

	scope, scopeErr := cliScopesFor(serverURL, CLIOptionalScopes)
	if scopeErr != nil {
		log.Printf("astonish login: %v; signing in for chat only (tools stay off until you sign in again)", scopeErr)
	}
	req, err := http.NewRequest(http.MethodGet, buildCLIAuthorizeURL(serverURL, redirectURI, state, pkce.challenge, scope), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+platformAccessToken)
	httpClient := &http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if strings.HasPrefix(req.URL.String(), redirectURI) {
				return http.ErrUseLastResponse
			}
			if len(via) >= 5 {
				return fmt.Errorf("too many redirects")
			}
			return nil
		},
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("OAuth authorize: %w", err)
	}
	resp.Body.Close()
	if loc := resp.Header.Get("Location"); strings.HasPrefix(loc, redirectURI) {
		u, err := url.Parse(loc)
		if err != nil {
			return nil, fmt.Errorf("parse OAuth redirect: %w", err)
		}
		if u.Query().Get("state") != state {
			return nil, fmt.Errorf("OAuth state mismatch")
		}
		code := u.Query().Get("code")
		if code == "" {
			return nil, fmt.Errorf("authorization code is missing")
		}
		return exchangeCLIAuthorizationCode(serverURL, redirectURI, code, pkce.verifier)
	}
	select {
	case code := <-codeCh:
		return exchangeCLIAuthorizationCode(serverURL, redirectURI, code, pkce.verifier)
	case err := <-errCh:
		return nil, err
	case <-time.After(15 * time.Second):
		return nil, fmt.Errorf("password login succeeded but OAuth authorization did not return a code")
	}
}
