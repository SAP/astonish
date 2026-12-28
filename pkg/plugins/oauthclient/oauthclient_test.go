package oauthclient_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/plugins/oauthclient"
	"github.com/SAP/astonish/pkg/plugins/oauthclient/oauthtest"
)

func TestDiscoverViaWWWAuthenticate(t *testing.T) {
	p := oauthtest.New(true)
	defer p.Close()
	md, err := oauthclient.Discover(context.Background(), oauthclient.NewHTTPClient(true), p.MCPURL(), "")
	if err != nil {
		t.Fatal(err)
	}
	if md.AuthorizationEndpoint != p.URL()+"/authorize" || md.TokenEndpoint != p.URL()+"/token" || md.RegistrationEndpoint != p.URL()+"/register" {
		t.Fatalf("metadata = %+v", md)
	}
	if md.Resource != p.MCPURL() {
		t.Errorf("resource = %q", md.Resource)
	}
}

func TestDiscoverWellKnownFallback(t *testing.T) {
	p := oauthtest.New(false)
	p.Challenge401 = false
	defer p.Close()
	md, err := oauthclient.Discover(context.Background(), oauthclient.NewHTTPClient(true), p.MCPURL(), "https://declared.example")
	if err != nil {
		t.Fatal(err)
	}
	if md.TokenEndpoint != p.URL()+"/token" || md.RegistrationEndpoint != "" {
		t.Fatalf("metadata = %+v", md)
	}
	if md.Resource != "https://declared.example" {
		t.Errorf("declared resource not kept: %q", md.Resource)
	}
}

func TestDiscoverRequiresS256(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.well-known/oauth-authorization-server" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"authorization_endpoint":"http://127.0.0.1/a","token_endpoint":"http://127.0.0.1/t","code_challenge_methods_supported":["plain"]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	if _, err := oauthclient.Discover(context.Background(), oauthclient.NewHTTPClient(true), srv.URL+"/mcp", ""); err == nil || !strings.Contains(err.Error(), "S256") {
		t.Fatalf("err = %v", err)
	}
}

func TestRegisterDynamicClient(t *testing.T) {
	p := oauthtest.New(true)
	defer p.Close()
	hc := oauthclient.NewHTTPClient(true)
	md, err := oauthclient.Discover(context.Background(), hc, p.MCPURL(), "")
	if err != nil {
		t.Fatal(err)
	}
	c, err := oauthclient.Register(context.Background(), hc, md, "https://studio.example/api/plugins/oauth/callback", "Astonish")
	if err != nil {
		t.Fatal(err)
	}
	if c.ClientID == "" || p.Registered != 1 {
		t.Fatalf("client = %+v registered=%d", c, p.Registered)
	}
	if _, err := oauthclient.Register(context.Background(), hc, &oauthclient.Metadata{}, "x", "y"); err == nil {
		t.Fatal("register without endpoint should fail")
	}
}

func TestExchangeSendsVerifierAndResource(t *testing.T) {
	p := oauthtest.New(true)
	defer p.Close()
	hc := oauthclient.NewHTTPClient(true)
	ctx := context.Background()
	md, err := oauthclient.Discover(ctx, hc, p.MCPURL(), "")
	if err != nil {
		t.Fatal(err)
	}
	const redirect = "https://studio.example/cb"
	c, err := oauthclient.Register(ctx, hc, md, redirect, "Astonish")
	if err != nil {
		t.Fatal(err)
	}
	verifier, challenge := oauthclient.NewPKCE()
	authURL, err := oauthclient.AuthorizeURL(md, c.ClientID, redirect, "st", challenge, []string{"read", "write"}, md.Resource)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(authURL)
	if q := u.Query(); q.Get("resource") != md.Resource || q.Get("scope") != "read write" || q.Get("code_challenge") != challenge || q.Get("state") != "st" {
		t.Fatalf("authorize url = %s", authURL)
	}
	code, _, err := p.Approve(authURL)
	if err != nil {
		t.Fatal(err)
	}
	// Wrong verifier is rejected.
	if _, err := oauthclient.Exchange(ctx, hc, md.TokenEndpoint, c.ClientID, "", code, "wrong", redirect, md.Resource); err == nil {
		t.Fatal("wrong verifier accepted")
	}
	code, _, _ = p.Approve(authURL)
	tok, err := oauthclient.Exchange(ctx, hc, md.TokenEndpoint, c.ClientID, "", code, verifier, redirect, md.Resource)
	if err != nil {
		t.Fatal(err)
	}
	if tok.AccessToken == "" || tok.RefreshToken != "rt-1" || tok.ExpiresAt.IsZero() {
		t.Fatalf("token = %+v", tok)
	}
	if p.LastToken.Get("code_verifier") != verifier || p.LastToken.Get("resource") != md.Resource || p.LastToken.Get("client_id") != c.ClientID || p.LastAuthHdr != "" {
		t.Errorf("token form = %v auth=%q", p.LastToken, p.LastAuthHdr)
	}

	// Confidential client authenticates with Basic.
	p.StaticClientID, p.StaticClientSecret = "static", "s3cret"
	authURL, _ = oauthclient.AuthorizeURL(md, "static", redirect, "st", challenge, nil, "")
	code, _, _ = p.Approve(authURL)
	if _, err := oauthclient.Exchange(ctx, hc, md.TokenEndpoint, "static", "s3cret", code, verifier, redirect, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(p.LastAuthHdr, "Basic ") || p.LastToken.Get("client_id") != "" {
		t.Errorf("basic auth not used: form=%v auth=%q", p.LastToken, p.LastAuthHdr)
	}
}

func TestRejectsPrivateAddressByDefault(t *testing.T) {
	p := oauthtest.New(true)
	defer p.Close()
	hc := oauthclient.NewHTTPClient(false)
	if _, err := oauthclient.Discover(context.Background(), hc, p.MCPURL(), ""); err == nil {
		t.Fatal("loopback discovery allowed by default")
	}
	for _, raw := range []string{"https://127.0.0.1/x", "https://10.0.0.1/x", "https://169.254.169.254/latest", "https://[::1]/x", "https://0.0.0.0/x", "https://localhost/x"} {
		u, _ := url.Parse(raw)
		if err := oauthclient.CheckURL(u, false); !errors.Is(err, oauthclient.ErrBlockedAddress) {
			t.Errorf("%s: err = %v", raw, err)
		}
		req, _ := http.NewRequest(http.MethodGet, raw, nil)
		if _, err := hc.Do(req); err == nil {
			t.Errorf("%s: request allowed", raw)
		}
	}
	u, _ := url.Parse("https://mcp.example.com/mcp")
	if err := oauthclient.CheckURL(u, false); err != nil {
		t.Errorf("public https rejected: %v", err)
	}
}

func TestRejectsNonHTTPS(t *testing.T) {
	for _, raw := range []string{"http://mcp.example.com/mcp", "ftp://mcp.example.com/", "http://127.0.0.1:1/x"} {
		u, _ := url.Parse(raw)
		if err := oauthclient.CheckURL(u, false); err == nil {
			t.Errorf("%s accepted", raw)
		}
	}
	u, _ := url.Parse("http://mcp.example.com/mcp")
	if err := oauthclient.CheckURL(u, true); err == nil {
		t.Error("plain http to a public host accepted with allowLoopback")
	}
	u, _ = url.Parse("http://127.0.0.1:8080/mcp")
	if err := oauthclient.CheckURL(u, true); err != nil {
		t.Errorf("loopback http rejected with allowLoopback: %v", err)
	}
	// Redirects to non-https are refused.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://mcp.example.com/evil", http.StatusFound)
	}))
	defer srv.Close()
	if _, err := oauthclient.NewHTTPClient(true).Get(srv.URL); err == nil {
		t.Error("redirect to non-https followed")
	}
}

func TestRequiresSignIn(t *testing.T) {
	bearer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="OAuth", resource_metadata="https://x/.well-known/oauth-protected-resource/mcp"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer bearer.Close()
	open := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
	}))
	defer open.Close()
	basic := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Basic realm="x"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer basic.Close()
	hc := oauthclient.NewHTTPClient(true)
	for _, c := range []struct {
		url  string
		want bool
	}{{bearer.URL + "/mcp", true}, {open.URL + "/mcp", false}, {basic.URL + "/mcp", false}} {
		got, err := oauthclient.RequiresSignIn(context.Background(), hc, c.url)
		if err != nil || got != c.want {
			t.Errorf("%s: got %v, %v; want %v", c.url, got, err, c.want)
		}
	}
	// The default client never probes loopback addresses.
	if _, err := oauthclient.RequiresSignIn(context.Background(), oauthclient.NewHTTPClient(false), bearer.URL+"/mcp"); err == nil {
		t.Error("loopback probe allowed without allowLoopback")
	}
}

func TestRequestScopes(t *testing.T) {
	md := &oauthclient.Metadata{ChallengeScopes: []string{"user:read", "account:read"}, ScopesSupported: []string{"offline_access", "user:read"}}
	if got := strings.Join(oauthclient.RequestScopes(md, nil, nil), " "); got != "user:read account:read offline_access" {
		t.Errorf("challenge scopes = %q", got)
	}
	if got := strings.Join(oauthclient.RequestScopes(md, nil, []string{"a"}), " "); got != "a offline_access" {
		t.Errorf("declared scopes = %q", got)
	}
	if got := strings.Join(oauthclient.RequestScopes(md, []string{"x", "offline_access"}, []string{"a"}), " "); got != "x offline_access" {
		t.Errorf("configured scopes = %q", got)
	}
	if got := oauthclient.RequestScopes(&oauthclient.Metadata{ScopesSupported: []string{"offline_access"}}, nil, nil); len(got) != 0 {
		t.Errorf("no scopes = %v", got)
	}
}

// metadataServer serves a protected MCP server whose discovery documents are
// produced by prm/asm (nil = defaults pointing at the server itself).
func metadataServer(t *testing.T, prm func(base string) string, asm func(base string) string) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base := srv.URL
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/mcp":
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+base+`/.well-known/oauth-protected-resource/mcp"`)
			w.WriteHeader(http.StatusUnauthorized)
		case "/.well-known/oauth-protected-resource/mcp":
			if prm != nil {
				_, _ = w.Write([]byte(prm(base)))
				return
			}
			_, _ = w.Write([]byte(`{"resource":"` + base + `/mcp","authorization_servers":["` + base + `"]}`))
		case "/.well-known/oauth-authorization-server":
			if asm != nil {
				_, _ = w.Write([]byte(asm(base)))
				return
			}
			_, _ = w.Write([]byte(`{"issuer":"` + base + `","authorization_endpoint":"` + base + `/authorize","token_endpoint":"` + base + `/token","code_challenge_methods_supported":["S256"]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestDiscoverRejectsUnsafeEndpoints(t *testing.T) {
	for name, ep := range map[string]string{
		"javascript": "javascript:alert(document.domain)",
		"data":       "data:text/html,hi",
		"plain http": "http://evil.example/authorize",
	} {
		t.Run(name, func(t *testing.T) {
			srv := metadataServer(t, nil, func(base string) string {
				return `{"issuer":"` + base + `","authorization_endpoint":"` + ep + `","token_endpoint":"` + base + `/token"}`
			})
			if _, err := oauthclient.Discover(context.Background(), oauthclient.NewHTTPClient(true), srv.URL+"/mcp", ""); err == nil || !strings.Contains(err.Error(), "authorization endpoint") {
				t.Fatalf("unsafe authorization endpoint accepted: %v", err)
			}
		})
	}
	if _, err := oauthclient.AuthorizeURL(&oauthclient.Metadata{AuthorizationEndpoint: "javascript:alert(1)"}, "c", "https://s/cb", "st", "ch", nil, ""); err == nil {
		t.Fatal("AuthorizeURL accepted a javascript: endpoint")
	}
}

func TestDiscoverRejectsIssuerMismatch(t *testing.T) {
	srv := metadataServer(t, nil, func(base string) string {
		return `{"issuer":"https://other.example","authorization_endpoint":"` + base + `/authorize","token_endpoint":"https://other.example/token"}`
	})
	if _, err := oauthclient.Discover(context.Background(), oauthclient.NewHTTPClient(true), srv.URL+"/mcp", ""); err == nil || !strings.Contains(err.Error(), "issuer") {
		t.Fatalf("issuer mismatch accepted: %v", err)
	}
}

func TestDiscoverRejectsResourceMismatch(t *testing.T) {
	srv := metadataServer(t, func(base string) string {
		return `{"resource":"https://other.example/mcp","authorization_servers":["` + base + `"]}`
	}, nil)
	if _, err := oauthclient.Discover(context.Background(), oauthclient.NewHTTPClient(true), srv.URL+"/mcp", ""); err == nil || !strings.Contains(err.Error(), "protected resource") {
		t.Fatalf("resource mismatch accepted: %v", err)
	}
	// A resource that is the origin (covers the /mcp path) is fine.
	ok := metadataServer(t, func(base string) string {
		return `{"resource":"` + base + `","authorization_servers":["` + base + `"]}`
	}, nil)
	if _, err := oauthclient.Discover(context.Background(), oauthclient.NewHTTPClient(true), ok.URL+"/mcp", ""); err != nil {
		t.Fatalf("origin resource rejected: %v", err)
	}
}

func TestBlockedSpecialRanges(t *testing.T) {
	for _, h := range []string{"192.0.0.10", "198.18.0.1", "[64:ff9b::a00:1]"} {
		u, _ := url.Parse("https://" + h + "/x")
		if err := oauthclient.CheckURL(u, false); err == nil {
			t.Errorf("%s not blocked", h)
		}
	}
}
