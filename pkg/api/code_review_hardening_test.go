package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Terminal WebSocket upgrades must come from the Studio origin: preview
// hosts (untrusted code, same site) and foreign origins are refused.
func TestTerminalOriginAllowed(t *testing.T) {
	cases := []struct {
		name, host, origin string
		want               bool
	}{
		{"no origin (CLI)", "studio.example.com", "", true},
		{"same origin", "studio.example.com", "https://studio.example.com", true},
		{"same origin with port", "localhost:9393", "http://localhost:9393", true},
		{"preview host on same site", "studio.example.com", "https://astonish-session-abc-5173.preview.studio.example.com", false},
		{"localhost preview", "localhost:9393", "http://astonish-session-abc-5173.localhost:9393", false},
		{"foreign origin", "studio.example.com", "https://evil.example", false},
		{"garbage", "studio.example.com", "::", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "http://"+tc.host+"/api/code/sessions/x/terminal", nil)
			r.Host = tc.host
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			if got := terminalOriginAllowed(r); got != tc.want {
				t.Fatalf("terminalOriginAllowed = %v, want %v", got, tc.want)
			}
		})
	}
}

// Pause/delete revoke outstanding URL tokens and cookies.
func TestPreviewRevocationInvalidatesTokens(t *testing.T) {
	sid := "sess-revoke-" + time.Now().Format("150405.000000000")
	tok := issuePreviewToken(sid, testPreviewHost, "u1", time.Hour)
	if _, ok := verifyPreviewToken(tok, testPreviewHost); !ok {
		t.Fatal("fresh token rejected")
	}
	RevokeCodePreviews(sid)
	if _, ok := verifyPreviewToken(tok, testPreviewHost); ok {
		t.Fatal("token valid after revocation")
	}
	if _, ok := verifyPreviewToken(issuePreviewToken(sid, testPreviewHost, "u1", time.Hour), testPreviewHost); !ok {
		t.Fatal("token issued after revocation rejected")
	}
}

// The exchanged cookie keeps the issuing user and the exchange response
// never leaks the bearer URL through Referer.
func TestPreviewExchangeCarriesUserAndNoReferrer(t *testing.T) {
	tok := issuePreviewToken("sess-1", testPreviewHost, "user-7", time.Minute)
	req := httptest.NewRequest(http.MethodGet, "http://"+testPreviewHost+previewExchangePath+"?t="+tok, nil)
	rr := httptest.NewRecorder()
	ServeCodePreview(rr, req, previewTarget("sess-1"))
	if rr.Code != http.StatusFound {
		t.Fatalf("exchange = %d", rr.Code)
	}
	if rr.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatal("exchange missing Referrer-Policy: no-referrer")
	}
	c, ok := parsePreviewToken(rr.Result().Cookies()[0].Value, testPreviewHost)
	if !ok || c.User != "user-7" || c.Session != "sess-1" {
		t.Fatalf("cookie claims = %+v, %v", c, ok)
	}
}

// Ports that stop listening are unregistered; legacy routes are untouched.
func TestPruneCodePreviewsRemovesVanishedPorts(t *testing.T) {
	router := GetSubdomainRouter()
	const container = "astonish-session-prune"
	keep := SubdomainHostname(container, 5173, "localhost")
	gone := SubdomainHostname(container, 8080, "localhost")
	legacy := SubdomainHostname(container, 3000, "localhost")
	router.RegisterTokenHost(keep, container, "sess-prune", 5173)
	router.RegisterTokenHost(gone, container, "sess-prune", 8080)
	router.RegisterHost(legacy, container, "sess-prune", 3000)
	t.Cleanup(func() { router.UnregisterAllForContainer(container) })

	pruneCodePreviews(httptest.NewRequest(http.MethodGet, "/", nil), container, "sess-prune", []int{5173})
	if _, ok := router.LookupTarget(keep); !ok {
		t.Fatal("listening port unregistered")
	}
	if _, ok := router.LookupTarget(gone); ok {
		t.Fatal("vanished port still routable")
	}
	if _, _, _, ok := router.Lookup(legacy); !ok {
		t.Fatal("legacy route removed by Code Cloud pruning")
	}
}

// Preview host classification follows the label shape, not the Docker
// container prefix, and honours a configured dedicated preview domain.
func TestIsCodePreviewHostBackendAgnostic(t *testing.T) {
	t.Setenv(codePreviewEnvDomain, "astonish-preview.example")
	for host, want := range map[string]bool{
		"astonish-session-abc-5173.localhost:9393": true,
		"sbx-pod-1234-8080.preview.studio.example": true,
		"sess-abc-3000.astonish-preview.example":   true,
		"studio.example":                           false,
		"localhost:9393":                           false,
		"noport.localhost":                         false,
		"sess-abc-3000.other.example":              false,
	} {
		if got := IsCodePreviewHost(host); got != want {
			t.Errorf("IsCodePreviewHost(%q) = %v, want %v", host, got, want)
		}
	}
	r := httptest.NewRequest(http.MethodGet, "http://studio.example/", nil)
	if d := previewDomain(r); d != "astonish-preview.example" {
		t.Fatalf("previewDomain = %q", d)
	}
}

// The file browser resolves symlinks and refuses targets outside the workspace.
func TestCodeConfinedPathScriptChecksRealpath(t *testing.T) {
	s := codeConfinedPathScript("/root/workspace", "/root/workspace/link", `cat "$P"`)
	for _, want := range []string{"realpath -e '/root/workspace'", "realpath -e '/root/workspace/link'", `"$W"|"$W"/*`, "exit 3"} {
		if !strings.Contains(s, want) {
			t.Fatalf("script %q missing %q", s, want)
		}
	}
}
