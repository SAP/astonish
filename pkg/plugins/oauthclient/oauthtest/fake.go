// Package oauthtest provides a fake OAuth-protected MCP server and
// authorization server for tests of the plugin sign-in flow.
package oauthtest

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
)

// Provider is a fake authorization server that also hosts a protected MCP
// endpoint at /mcp answering 401 with a resource_metadata challenge.
type Provider struct {
	Server *httptest.Server
	// DCR enables the /register endpoint (advertised in metadata).
	DCR bool
	// Challenge401 makes /mcp answer 401 with WWW-Authenticate; when false
	// /mcp answers 405 and clients must fall back to well-known discovery.
	Challenge401 bool
	// StaticClientID/StaticClientSecret are accepted at the token endpoint
	// in addition to dynamically registered clients.
	StaticClientID     string
	StaticClientSecret string

	mu          sync.Mutex
	clients     map[string]string // client_id -> secret
	codes       map[string]grant
	Registered  int
	TokenCalls  int
	LastToken   url.Values
	LastAuthHdr string
	n           int
}

type grant struct {
	clientID, redirectURI, challenge, resource, scope string
}

// New starts a provider; it is closed when the test server is closed.
func New(dcr bool) *Provider {
	p := &Provider{DCR: dcr, Challenge401: true, clients: map[string]string{}, codes: map[string]grant{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", p.mcp)
	mux.HandleFunc("/.well-known/oauth-protected-resource/mcp", p.prm)
	mux.HandleFunc("/.well-known/oauth-protected-resource", p.prm)
	mux.HandleFunc("/.well-known/oauth-authorization-server", p.asm)
	mux.HandleFunc("/register", p.register)
	mux.HandleFunc("/token", p.token)
	p.Server = httptest.NewServer(mux)
	return p
}

// Close stops the server.
func (p *Provider) Close() { p.Server.Close() }

// URL is the base URL of the provider.
func (p *Provider) URL() string { return p.Server.URL }

// MCPURL is the protected MCP endpoint.
func (p *Provider) MCPURL() string { return p.Server.URL + "/mcp" }

func (p *Provider) mcp(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
		return
	}
	if !p.Challenge401 {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="mcp", resource_metadata="%s/.well-known/oauth-protected-resource/mcp"`, p.Server.URL))
	w.WriteHeader(http.StatusUnauthorized)
}

func (p *Provider) prm(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"resource":              p.Server.URL + "/mcp",
		"authorization_servers": []string{p.Server.URL},
		"scopes_supported":      []string{"read", "write"},
	})
}

func (p *Provider) asm(w http.ResponseWriter, _ *http.Request) {
	md := map[string]any{
		"issuer":                           p.Server.URL,
		"authorization_endpoint":           p.Server.URL + "/authorize",
		"token_endpoint":                   p.Server.URL + "/token",
		"code_challenge_methods_supported": []string{"S256"},
	}
	if p.DCR {
		md["registration_endpoint"] = p.Server.URL + "/register"
	}
	writeJSON(w, http.StatusOK, md)
}

func (p *Provider) register(w http.ResponseWriter, r *http.Request) {
	if !p.DCR || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	var req map[string]any
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_client_metadata"})
		return
	}
	p.mu.Lock()
	p.n++
	p.Registered++
	id := fmt.Sprintf("dyn-client-%d", p.n)
	p.clients[id] = ""
	p.mu.Unlock()
	writeJSON(w, http.StatusCreated, map[string]any{"client_id": id, "redirect_uris": req["redirect_uris"]})
}

// Approve simulates the user consenting at authorizeURL: it validates the
// request and returns the code and state the provider would redirect with.
func (p *Provider) Approve(authorizeURL string) (code, state string, err error) {
	u, err := url.Parse(authorizeURL)
	if err != nil {
		return "", "", err
	}
	q := u.Query()
	if q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
		return "", "", fmt.Errorf("bad authorize request: %s", u.RawQuery)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	cid := q.Get("client_id")
	if _, ok := p.clients[cid]; !ok && cid != p.StaticClientID {
		return "", "", fmt.Errorf("unknown client %q", cid)
	}
	p.n++
	code = fmt.Sprintf("code-%d", p.n)
	p.codes[code] = grant{clientID: cid, redirectURI: q.Get("redirect_uri"), challenge: q.Get("code_challenge"), resource: q.Get("resource"), scope: q.Get("scope")}
	return code, q.Get("state"), nil
}

func (p *Provider) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.TokenCalls++
	p.LastToken = r.PostForm
	p.LastAuthHdr = r.Header.Get("Authorization")
	clientID := r.PostForm.Get("client_id")
	secret := ""
	if id, s, ok := r.BasicAuth(); ok {
		clientID, _ = url.QueryUnescape(id)
		secret, _ = url.QueryUnescape(s)
	}
	switch {
	case clientID != "" && clientID == p.StaticClientID:
		if p.StaticClientSecret != "" && secret != p.StaticClientSecret {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client"})
			return
		}
	default:
		if _, ok := p.clients[clientID]; !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client"})
			return
		}
	}
	if r.PostForm.Get("grant_type") != "authorization_code" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported_grant_type"})
		return
	}
	g, ok := p.codes[r.PostForm.Get("code")]
	if !ok || g.clientID != clientID || g.redirectURI != r.PostForm.Get("redirect_uri") || g.resource != r.PostForm.Get("resource") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
		return
	}
	sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	if base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": "PKCE verification failed"})
		return
	}
	delete(p.codes, r.PostForm.Get("code"))
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": "at-" + strings.TrimPrefix(r.PostForm.Get("code"), "code-"), "refresh_token": "rt-1",
		"token_type": "Bearer", "expires_in": 3600, "scope": g.scope,
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
