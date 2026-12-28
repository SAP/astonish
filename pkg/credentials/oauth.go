package credentials

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// tokenExpiryBuffer is subtracted from the token's actual expiry time
	// to ensure we refresh before it becomes invalid.
	tokenExpiryBuffer = 30 * time.Second

	// oauthTimeout is the HTTP timeout for OAuth token requests.
	oauthTimeout = 15 * time.Second

	// maxTokenResponseBytes is the maximum size of an OAuth token response.
	maxTokenResponseBytes = 64 * 1024
)

// cachedToken holds an in-memory OAuth access token with its expiry time.
type cachedToken struct {
	accessToken string
	expiresAt   time.Time
}

// tokenCache manages cached OAuth access tokens keyed by credential name.
type tokenCache struct {
	mu     sync.RWMutex
	tokens map[string]*cachedToken
}

func newTokenCache() *tokenCache {
	return &tokenCache{
		tokens: make(map[string]*cachedToken),
	}
}

// Invalidate removes the cached token for the given name, forcing the next
// call to GetOrRefresh to acquire a fresh token. This is used when a downstream
// service rejects a token (e.g., 401 Unauthorized) before the cached expiry time.
func (tc *tokenCache) Invalidate(name string) {
	tc.mu.Lock()
	delete(tc.tokens, name)
	tc.mu.Unlock()
}

// GetOrRefresh returns a valid access token for the named OAuth credential.
// If the cached token is still valid, it is returned immediately.
// Otherwise, a new token is acquired via the client_credentials flow.
func (tc *tokenCache) GetOrRefresh(name string, cred *Credential, redactor *Redactor) (string, error) {
	tc.mu.RLock()
	if cached, ok := tc.tokens[name]; ok {
		if time.Now().Before(cached.expiresAt) {
			tc.mu.RUnlock()
			return cached.accessToken, nil
		}
	}
	tc.mu.RUnlock()

	// Token expired or not cached — acquire a new one
	token, expiresIn, err := FetchOAuthToken(cred)
	if err != nil {
		return "", err
	}

	expiresAt := time.Now().Add(time.Duration(expiresIn)*time.Second - tokenExpiryBuffer)
	if expiresAt.Before(time.Now()) {
		// Token has a very short lifetime, cache for at least 10 seconds
		expiresAt = time.Now().Add(10 * time.Second)
	}

	tc.mu.Lock()
	tc.tokens[name] = &cachedToken{
		accessToken: token,
		expiresAt:   expiresAt,
	}
	tc.mu.Unlock()

	// Register the token for redaction so it can't leak through tool outputs
	if redactor != nil {
		redactor.AddSecret(name+"/token", token)
	}

	return token, nil
}

// oauthTokenResponse is the JSON response from an OAuth token endpoint.
type oauthTokenResponse struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	ExpiresIn   int    `json:"expires_in"`
	Error       string `json:"error"`
	ErrorDesc   string `json:"error_description"`
}

// FetchOAuthToken performs the OAuth2 client_credentials flow.
// Client credentials are sent via HTTP Basic Auth (RFC 6749 §2.3.1), which is
// more widely supported than sending them in the POST body. Many providers
// (e.g., SAP XSUAA/UAA, some Okta configs) reject POST-body credentials.
func FetchOAuthToken(cred *Credential) (token string, expiresIn int, err error) {
	if cred.AuthURL == "" {
		return "", 0, fmt.Errorf("auth_url is required for OAuth credentials")
	}
	if cred.ClientID == "" {
		return "", 0, fmt.Errorf("client_id is required for OAuth credentials")
	}
	if cred.ClientSecret == "" {
		return "", 0, fmt.Errorf("client_secret is required for OAuth credentials")
	}

	// Build form-encoded body (credentials sent via Basic Auth, not in body)
	form := url.Values{
		"grant_type": {"client_credentials"},
	}
	if cred.Scope != "" {
		form.Set("scope", cred.Scope)
	}

	req, err := http.NewRequest("POST", cred.AuthURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, fmt.Errorf("build token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(cred.ClientID, cred.ClientSecret)

	client := &http.Client{Timeout: oauthTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("token request: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTokenResponseBytes))
	if err != nil {
		return "", 0, fmt.Errorf("read token response: %w", err)
	}

	var tokenResp oauthTokenResponse
	if err := json.Unmarshal(body, &tokenResp); err != nil {
		return "", 0, fmt.Errorf("parse token response: %w", err)
	}

	if tokenResp.Error != "" {
		return "", 0, fmt.Errorf("OAuth error: %s (%s)", tokenResp.Error, tokenResp.ErrorDesc)
	}

	if tokenResp.AccessToken == "" {
		return "", 0, fmt.Errorf("token response missing access_token (status %d)", resp.StatusCode)
	}

	expiresIn = tokenResp.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = 3600 // Default 1 hour if not specified
	}

	return tokenResp.AccessToken, expiresIn, nil
}

// authCodeTokenResponse extends the standard token response with refresh_token.
// Some providers rotate refresh tokens on each use (Google does not by default,
// but may in certain configurations).
type authCodeTokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	RefreshToken string `json:"refresh_token,omitempty"`
	Scope        string `json:"scope,omitempty"`
	Error        string `json:"error"`
	ErrorDesc    string `json:"error_description"`
}

// refreshAuthCodeToken is the package-internal alias kept for the local file
// store caller.
func refreshAuthCodeToken(cred *Credential) (accessToken, newRefreshToken string, expiresIn int, err error) {
	return RefreshAuthCodeToken(cred)
}

// RefreshAuthCodeToken uses a refresh_token to obtain a new access_token.
// Returns the new access token, an optional new refresh token (for providers
// that rotate refresh tokens), and the expiry time in seconds.
//
// Confidential clients (with a client secret) authenticate with HTTP Basic
// auth (RFC 6749 §2.3.1). Public clients (no secret, e.g. dynamically
// registered PKCE clients) send client_id in the form body instead
// (RFC 6749 §3.2.1).
func RefreshAuthCodeToken(cred *Credential) (accessToken, newRefreshToken string, expiresIn int, err error) {
	return RefreshAuthCodeTokenWithClient(cred, nil)
}

// RefreshAuthCodeTokenWithClient is RefreshAuthCodeToken with an explicit
// HTTP client (nil = a plain client with the OAuth timeout). Plugin sign-ins
// pass the SSRF-guarded OAuth client.
func RefreshAuthCodeTokenWithClient(cred *Credential, client *http.Client) (accessToken, newRefreshToken string, expiresIn int, err error) {
	if cred == nil {
		return "", "", 0, fmt.Errorf("credential is required")
	}
	if cred.TokenURL == "" {
		return "", "", 0, fmt.Errorf("token_url is required for oauth_authorization_code credentials")
	}
	if cred.RefreshToken == "" {
		return "", "", 0, fmt.Errorf("refresh_token is required to refresh an authorization code credential")
	}
	if cred.ClientID == "" {
		return "", "", 0, fmt.Errorf("client_id is required for oauth_authorization_code credentials")
	}

	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {cred.RefreshToken},
	}
	if cred.ClientSecret == "" {
		form.Set("client_id", cred.ClientID)
	}

	req, err := http.NewRequest("POST", cred.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", "", 0, fmt.Errorf("build refresh token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if cred.ClientSecret != "" {
		req.SetBasicAuth(cred.ClientID, cred.ClientSecret)
	}

	if client == nil {
		client = &http.Client{Timeout: oauthTimeout}
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", "", 0, fmt.Errorf("refresh token request: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTokenResponseBytes))
	if err != nil {
		return "", "", 0, fmt.Errorf("read refresh token response: %w", err)
	}

	var tokenResp authCodeTokenResponse
	if err := json.Unmarshal(body, &tokenResp); err != nil {
		return "", "", 0, fmt.Errorf("parse refresh token response: %w", err)
	}

	if tokenResp.Error != "" {
		return "", "", 0, fmt.Errorf("OAuth refresh error: %s (%s)", truncateProviderText(tokenResp.Error, 80), truncateProviderText(tokenResp.ErrorDesc, 200))
	}

	if tokenResp.AccessToken == "" {
		return "", "", 0, fmt.Errorf("refresh token response missing access_token (status %d)", resp.StatusCode)
	}

	expiresIn = tokenResp.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = 3600
	}

	return tokenResp.AccessToken, tokenResp.RefreshToken, expiresIn, nil
}

// TokenPlaceholderCredentialNames returns the unique credential names
// referenced as {{CREDENTIAL:<name>:token}} placeholders in values, sorted.
// Callers use it to refresh OAuth tokens on the daemon before the credential
// vault is synced to a sandbox; the placeholders themselves stay unexpanded.
func TokenPlaceholderCredentialNames(values map[string]string) []string {
	seen := map[string]bool{}
	for _, v := range values {
		for _, m := range credentialPlaceholderRe.FindAllStringSubmatch(normalizeCredentialPlaceholderText(v), -1) {
			if len(m) >= 3 && m[2] == "token" {
				seen[m[1]] = true
			}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	names := make([]string, 0, len(seen))
	for n := range seen {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// truncateProviderText bounds provider-supplied error text in messages.
func truncateProviderText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
