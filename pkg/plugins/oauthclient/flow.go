package oauthclient

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Client is a registered OAuth client.
type Client struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret,omitempty"`
}

// Register performs RFC 7591 dynamic client registration of a public
// client (token_endpoint_auth_method "none") for the authorization-code and
// refresh-token grants. A secret returned by the server is kept.
func Register(ctx context.Context, hc *http.Client, md *Metadata, redirectURI, clientName string) (*Client, error) {
	if md == nil || md.RegistrationEndpoint == "" {
		return nil, errors.New("oauthclient: authorization server does not support dynamic client registration")
	}
	body, _ := json.Marshal(map[string]any{
		"client_name":                clientName,
		"redirect_uris":              []string{redirectURI},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	})
	req, err := http.NewRequest(http.MethodPost, md.RegistrationEndpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := do(ctx, hc, req)
	if err != nil {
		return nil, fmt.Errorf("oauthclient: register client: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("oauthclient: register client: status %d: %s", resp.StatusCode, oauthErrorText(data))
	}
	var c Client
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("oauthclient: decode registration: %w", err)
	}
	if c.ClientID == "" {
		return nil, errors.New("oauthclient: registration response has no client_id")
	}
	return &c, nil
}

// NewPKCE returns a random S256 PKCE verifier and its challenge.
func NewPKCE() (verifier, challenge string) {
	verifier = RandomString(32)
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:])
}

// RandomString returns n random bytes, base64url-encoded without padding.
func RandomString(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("oauthclient: crypto/rand failed: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// AuthorizeURL builds the authorization request URL (authorization code
// with PKCE S256, plus the RFC 8707 resource parameter when set).
func AuthorizeURL(md *Metadata, clientID, redirectURI, state, challenge string, scopes []string, resource string) (string, error) {
	if md == nil || md.AuthorizationEndpoint == "" {
		return "", errors.New("oauthclient: no authorization endpoint")
	}
	if err := checkEndpoint("authorization endpoint", md.AuthorizationEndpoint); err != nil {
		return "", err
	}
	u, err := url.Parse(md.AuthorizationEndpoint)
	if err != nil {
		return "", fmt.Errorf("oauthclient: invalid authorization endpoint: %w", err)
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", clientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("state", state)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	if len(scopes) > 0 {
		q.Set("scope", strings.Join(scopes, " "))
	}
	if resource != "" {
		q.Set("resource", resource)
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// Token is the result of a token request.
type Token struct {
	AccessToken  string
	RefreshToken string
	TokenType    string
	Scope        string
	// ExpiresAt is zero when the server did not report expires_in.
	ExpiresAt time.Time
}

// tokenResponse is the RFC 6749 token response.
type tokenResponse struct {
	AccessToken      string          `json:"access_token"`
	RefreshToken     string          `json:"refresh_token"`
	TokenType        string          `json:"token_type"`
	Scope            string          `json:"scope"`
	ExpiresIn        json.RawMessage `json:"expires_in"`
	Error            string          `json:"error"`
	ErrorDescription string          `json:"error_description"`
}

// now is the clock used for ExpiresAt (test seam).
var now = time.Now

// Exchange redeems an authorization code. With a client secret the client
// authenticates with HTTP Basic; otherwise client_id is sent in the form.
func Exchange(ctx context.Context, hc *http.Client, tokenURL, clientID, clientSecret, code, verifier, redirectURI, resource string) (*Token, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", redirectURI)
	form.Set("code_verifier", verifier)
	if resource != "" {
		form.Set("resource", resource)
	}
	if clientSecret == "" {
		form.Set("client_id", clientID)
	}
	req, err := http.NewRequest(http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if clientSecret != "" {
		req.SetBasicAuth(url.QueryEscape(clientID), url.QueryEscape(clientSecret))
	}
	resp, err := do(ctx, hc, req)
	if err != nil {
		return nil, fmt.Errorf("oauthclient: token request: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	var tr tokenResponse
	_ = json.Unmarshal(data, &tr)
	if resp.StatusCode != http.StatusOK || tr.Error != "" {
		return nil, fmt.Errorf("oauthclient: token request: status %d: %s", resp.StatusCode, oauthErrorText(data))
	}
	if tr.AccessToken == "" {
		return nil, errors.New("oauthclient: token response has no access_token")
	}
	t := &Token{AccessToken: tr.AccessToken, RefreshToken: tr.RefreshToken, TokenType: tr.TokenType, Scope: tr.Scope}
	if secs := parseExpiresIn(tr.ExpiresIn); secs > 0 {
		t.ExpiresAt = now().Add(time.Duration(secs) * time.Second).UTC()
	}
	return t, nil
}

func parseExpiresIn(raw json.RawMessage) int64 {
	if len(raw) == 0 {
		return 0
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err == nil {
		return n
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err == nil {
		return int64(f)
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		var v int64
		_, _ = fmt.Sscan(s, &v)
		return v
	}
	return 0
}

// oauthErrorText summarises an OAuth error body without echoing large or
// sensitive payloads.
func oauthErrorText(data []byte) string {
	var e struct {
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	if json.Unmarshal(data, &e) == nil && e.Error != "" {
		if e.ErrorDescription != "" {
			return e.Error + ": " + truncate(e.ErrorDescription, 200)
		}
		return e.Error
	}
	return "unexpected response"
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
