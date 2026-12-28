package oauthclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Metadata is the discovered authorization server configuration for one
// protected MCP resource.
type Metadata struct {
	Issuer                string   `json:"issuer,omitempty"`
	AuthorizationEndpoint string   `json:"authorization_endpoint,omitempty"`
	TokenEndpoint         string   `json:"token_endpoint,omitempty"`
	RegistrationEndpoint  string   `json:"registration_endpoint,omitempty"`
	ScopesSupported       []string `json:"scopes_supported,omitempty"`
	CodeChallengeMethods  []string `json:"code_challenge_methods_supported,omitempty"`
	// Resource is the protected resource identifier (RFC 8707 resource
	// parameter); the declared resource, the protected-resource metadata
	// value, or the server URL.
	Resource string `json:"resource,omitempty"`
	// ChallengeScopes are the scopes the server named in its 401
	// WWW-Authenticate challenge (scope parameter), when any.
	ChallengeScopes []string `json:"-"`
}

// protectedResource is the RFC 9728 protected resource metadata document.
type protectedResource struct {
	Resource             string   `json:"resource"`
	AuthorizationServers []string `json:"authorization_servers"`
	ScopesSupported      []string `json:"scopes_supported"`
}

// initializeBody is a minimal MCP initialize request used to provoke the
// server's 401 challenge.
const initializeBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"astonish","version":"1"}}}`

// Discover finds the authorization server of the MCP server at serverURL.
//
//  1. An unauthenticated MCP initialize POST; a 401 WWW-Authenticate
//     resource_metadata parameter names the protected resource metadata.
//  2. Otherwise <origin>/.well-known/oauth-protected-resource<path>, then
//     the same without the path.
//  3. authorization_servers[0] (or the server origin) is the issuer; its
//     RFC 8414 metadata (path-insert form), then OpenID configuration, is
//     fetched.
//
// The authorization and token endpoints are required, and S256 must be
// supported (or the advertised method list empty).
func Discover(ctx context.Context, hc *http.Client, serverURL, declaredResource string) (*Metadata, error) {
	su, err := url.Parse(serverURL)
	if err != nil || su.Host == "" {
		return nil, fmt.Errorf("oauthclient: invalid server URL %q", serverURL)
	}
	origin := su.Scheme + "://" + su.Host

	var prm *protectedResource
	rm, challengeScope := challengeParams(ctx, hc, serverURL)
	if rm != "" {
		if p, err := fetchProtectedResource(ctx, hc, resolveRef(su, rm)); err == nil {
			prm = p
		}
	}
	if prm == nil {
		path := strings.TrimSuffix(su.EscapedPath(), "/")
		candidates := []string{}
		if path != "" {
			candidates = append(candidates, origin+"/.well-known/oauth-protected-resource"+path)
		}
		candidates = append(candidates, origin+"/.well-known/oauth-protected-resource")
		for _, c := range candidates {
			if p, err := fetchProtectedResource(ctx, hc, c); err == nil {
				prm = p
				break
			}
		}
	}

	issuer := origin
	resource := declaredResource
	if prm != nil {
		// RFC 9728 §3.3: the metadata must describe this server, so a
		// hostile document cannot redirect sign-in to another resource.
		if prm.Resource != "" && !resourceCovers(prm.Resource, su) {
			return nil, fmt.Errorf("oauthclient: protected resource metadata is for %q, not %q", prm.Resource, serverURL)
		}
		if len(prm.AuthorizationServers) > 0 && prm.AuthorizationServers[0] != "" {
			issuer = prm.AuthorizationServers[0]
		}
		if resource == "" {
			resource = prm.Resource
		}
	}
	if err := checkEndpoint("authorization server", issuer); err != nil {
		return nil, err
	}
	if resource == "" {
		resource = serverURL
	}

	md, err := fetchAuthServerMetadata(ctx, hc, issuer)
	if err != nil {
		return nil, err
	}
	if md.AuthorizationEndpoint == "" || md.TokenEndpoint == "" {
		return nil, errors.New("oauthclient: authorization server metadata lacks authorization or token endpoint")
	}
	// RFC 8414 §3.3: the issuer in the metadata must be the one it was
	// fetched for (OAuth mix-up protection).
	if md.Issuer != "" && !sameIssuer(md.Issuer, issuer) {
		return nil, fmt.Errorf("oauthclient: authorization server metadata issuer %q does not match %q", md.Issuer, issuer)
	}
	// Discovered endpoints must be https (http only on loopback): the
	// authorize URL is opened in the user's browser.
	for label, u := range map[string]string{"authorization endpoint": md.AuthorizationEndpoint, "token endpoint": md.TokenEndpoint, "registration endpoint": md.RegistrationEndpoint} {
		if u == "" {
			continue
		}
		if err := checkEndpoint(label, u); err != nil {
			return nil, err
		}
	}
	if len(md.CodeChallengeMethods) > 0 && !contains(md.CodeChallengeMethods, "S256") {
		return nil, errors.New("oauthclient: authorization server does not support PKCE S256")
	}
	if md.Issuer == "" {
		md.Issuer = issuer
	}
	if len(md.ScopesSupported) == 0 && prm != nil {
		md.ScopesSupported = prm.ScopesSupported
	}
	md.Resource = resource
	md.ChallengeScopes = strings.Fields(challengeScope)
	return md, nil
}

// challengeParams POSTs an MCP initialize and returns the resource_metadata
// URL and scope parameter of a 401 Bearer challenge ("" when absent).
func challengeParams(ctx context.Context, hc *http.Client, serverURL string) (resourceMetadata, scope string) {
	challenges, err := initializeChallenges(ctx, hc, serverURL)
	if err != nil {
		return "", ""
	}
	for _, h := range challenges {
		if resourceMetadata == "" {
			resourceMetadata = authParam(h, "resource_metadata")
		}
		if scope == "" {
			scope = authParam(h, "scope")
		}
	}
	return resourceMetadata, scope
}

// RequestScopes picks the scopes to request: configured, then declared, then
// the server's challenge scopes. offline_access is added when the
// authorization server advertises it, so a refresh token is issued.
func RequestScopes(md *Metadata, configured, declared []string) []string {
	var out []string
	switch {
	case len(configured) > 0:
		out = append(out, configured...)
	case len(declared) > 0:
		out = append(out, declared...)
	case md != nil:
		out = append(out, md.ChallengeScopes...)
	}
	if md != nil && len(out) > 0 && contains(md.ScopesSupported, "offline_access") && !contains(out, "offline_access") {
		out = append(out, "offline_access")
	}
	return out
}

// initializeChallenges sends an unauthenticated MCP initialize POST and
// returns the WWW-Authenticate values of a 401 answer (nil for any other
// status).
func initializeChallenges(ctx context.Context, hc *http.Client, serverURL string) ([]string, error) {
	req, err := http.NewRequest(http.MethodPost, serverURL, bytes.NewBufferString(initializeBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := do(ctx, hc, req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusUnauthorized {
		return nil, nil
	}
	return resp.Header.Values("WWW-Authenticate"), nil
}

// RequiresSignIn reports whether the MCP server at serverURL demands OAuth:
// an unauthenticated MCP initialize is answered with 401 and a Bearer
// WWW-Authenticate challenge (MCP authorization spec). Many plugin manifests
// do not declare OAuth, so this is how sign-in is detected for them. A
// network error is returned as is; callers treat it as "unknown".
func RequiresSignIn(ctx context.Context, hc *http.Client, serverURL string) (bool, error) {
	challenges, err := initializeChallenges(ctx, hc, serverURL)
	if err != nil {
		return false, err
	}
	for _, h := range challenges {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(h)), "bearer") {
			return true, nil
		}
	}
	return false, nil
}

// authParam extracts a parameter value from a WWW-Authenticate header.
func authParam(header, name string) string {
	lower := strings.ToLower(header)
	key := strings.ToLower(name) + "="
	for i := 0; ; {
		j := strings.Index(lower[i:], key)
		if j < 0 {
			return ""
		}
		pos := i + j
		// Must start a parameter (start, space or comma before it).
		if pos > 0 && !strings.ContainsRune(" ,\t", rune(lower[pos-1])) {
			i = pos + len(key)
			continue
		}
		rest := header[pos+len(key):]
		if strings.HasPrefix(rest, `"`) {
			rest = rest[1:]
			if k := strings.IndexByte(rest, '"'); k >= 0 {
				return rest[:k]
			}
			return rest
		}
		if k := strings.IndexAny(rest, ", "); k >= 0 {
			return rest[:k]
		}
		return rest
	}
}

func resolveRef(base *url.URL, ref string) string {
	u, err := url.Parse(ref)
	if err != nil {
		return ref
	}
	return base.ResolveReference(u).String()
}

func fetchProtectedResource(ctx context.Context, hc *http.Client, u string) (*protectedResource, error) {
	var p protectedResource
	if err := getJSON(ctx, hc, u, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// fetchAuthServerMetadata fetches RFC 8414 metadata (path-insert form for
// issuers with a path), then the OpenID configuration.
func fetchAuthServerMetadata(ctx context.Context, hc *http.Client, issuer string) (*Metadata, error) {
	iu, err := url.Parse(issuer)
	if err != nil || iu.Host == "" {
		return nil, fmt.Errorf("oauthclient: invalid issuer %q", issuer)
	}
	origin := iu.Scheme + "://" + iu.Host
	path := strings.TrimSuffix(iu.EscapedPath(), "/")
	candidates := []string{origin + "/.well-known/oauth-authorization-server" + path}
	if path != "" {
		candidates = append(candidates,
			origin+"/.well-known/openid-configuration"+path,
			origin+path+"/.well-known/openid-configuration")
	} else {
		candidates = append(candidates, origin+"/.well-known/openid-configuration")
	}
	var lastErr error
	for _, c := range candidates {
		var md Metadata
		if err := getJSON(ctx, hc, c, &md); err != nil {
			lastErr = err
			continue
		}
		if md.AuthorizationEndpoint == "" && md.TokenEndpoint == "" {
			lastErr = fmt.Errorf("oauthclient: %s has no endpoints", c)
			continue
		}
		return &md, nil
	}
	return nil, fmt.Errorf("oauthclient: authorization server metadata not found for %s: %w", issuer, lastErr)
}

func getJSON(ctx context.Context, hc *http.Client, u string, v any) error {
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := do(ctx, hc, req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, resp.Body)
		return fmt.Errorf("oauthclient: GET %s: status %d", u, resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
		return fmt.Errorf("oauthclient: decode %s: %w", u, err)
	}
	return nil
}

func contains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

// checkEndpoint requires an absolute https URL without credentials (plain
// http only for loopback hosts, which the production HTTP client refuses to
// dial anyway).
func checkEndpoint(label, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil {
		return fmt.Errorf("oauthclient: invalid %s %q", label, raw)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if isLoopbackName(u.Hostname()) {
			return nil
		}
	}
	return fmt.Errorf("oauthclient: %s must use https: %q", label, raw)
}

func sameIssuer(a, b string) bool {
	return strings.TrimSuffix(a, "/") == strings.TrimSuffix(b, "/")
}

// resourceCovers reports whether resource identifies server: same origin, and
// the server path is the resource path or below it.
func resourceCovers(resource string, server *url.URL) bool {
	r, err := url.Parse(resource)
	if err != nil || r.Host == "" {
		return false
	}
	if !strings.EqualFold(r.Scheme, server.Scheme) || !strings.EqualFold(r.Host, server.Host) {
		return false
	}
	rp := strings.TrimSuffix(r.EscapedPath(), "/")
	sp := strings.TrimSuffix(server.EscapedPath(), "/")
	return rp == "" || sp == rp || strings.HasPrefix(sp, rp+"/")
}
