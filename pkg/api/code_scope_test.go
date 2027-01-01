package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/execution"
)

func codeValidator() studioOAuthValidatorStub {
	return studioOAuthValidatorStub{
		tokens: map[string]execution.Principal{
			"code-token": appsPrincipal("chat", "chat:tools", "apps", "bots", "code"),
			"chat-token": appsPrincipal("chat", "chat:tools", "apps", "bots"),
		},
		oauth: map[string]bool{"code-token": true, "chat-token": true, "expired-token": true},
	}
}

func TestOAuthCodeBearerWithScope(t *testing.T) {
	for _, path := range []string{"/api/code", "/api/code/sessions", "/api/code/projects/p1/files", "/api/code/github/status"} {
		called := false
		rec := serveApps(t, codeValidator(), nil, http.MethodGet, path, "code-token", "", func(w http.ResponseWriter, r *http.Request) {
			called = true
			p, ok := execution.PrincipalFromContext(r.Context())
			if !ok || !p.HasScope("code") || p.TeamSlug != "team-id-slug" {
				t.Fatalf("%s: principal = %#v present=%v", path, p, ok)
			}
			if u := GetPlatformUser(r); u == nil || u.ID != "user-1" {
				t.Fatalf("%s: platform user = %+v", path, u)
			}
			w.WriteHeader(http.StatusNoContent)
		})
		if !called || rec.Code != http.StatusNoContent {
			t.Fatalf("%s: called=%v status=%d body=%s", path, called, rec.Code, rec.Body.String())
		}
	}
	// A path that merely shares the prefix is not the Code route.
	if _, ok := oauthRouteFor("/api/codex"); ok {
		t.Fatal("/api/codex matched an OAuth route")
	}
}

func TestOAuthCodeBearerChatOnlyRefused(t *testing.T) {
	for _, path := range []string{"/api/code", "/api/code/sessions", "/api/code/projects"} {
		rec := serveApps(t, codeValidator(), nil, http.MethodGet, path, "chat-token", "", func(http.ResponseWriter, *http.Request) {
			t.Fatalf("%s: next handler reached without the code scope", path)
		})
		if rec.Code != http.StatusForbidden ||
			rec.Header().Get("WWW-Authenticate") != `Bearer error="insufficient_scope", scope="code"` ||
			!strings.Contains(rec.Body.String(), `"scope":"code"`) {
			t.Fatalf("%s: status=%d www=%q body=%s", path, rec.Code, rec.Header().Get("WWW-Authenticate"), rec.Body.String())
		}
	}
	// An expired Astonish OAuth token gets invalid_token so clients refresh.
	rec := serveApps(t, codeValidator(), nil, http.MethodGet, "/api/code/sessions", "expired-token", "", func(http.ResponseWriter, *http.Request) {
		t.Fatal("next handler reached with an expired token")
	})
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Header().Get("WWW-Authenticate"), "invalid_token") {
		t.Fatalf("expired: status=%d www=%q", rec.Code, rec.Header().Get("WWW-Authenticate"))
	}
}

func TestOAuthCodeBearerServicePrincipalRefused(t *testing.T) {
	principal := appsPrincipal("chat", "chat:tools", "code")
	principal.Kind = execution.PrincipalKindService
	principal.ClientID = "svc-client"
	v := studioOAuthValidatorStub{
		tokens: map[string]execution.Principal{"svc-token": principal},
		oauth:  map[string]bool{"svc-token": true},
	}
	rec := serveApps(t, v, nil, http.MethodGet, "/api/code/sessions", "svc-token", "", func(http.ResponseWriter, *http.Request) {
		t.Fatal("next handler must not be reached for a service principal")
	})
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "Code needs a user sign-in") {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestOAuthCodeBearerLegacyFallsThrough(t *testing.T) {
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/code"},
		{http.MethodGet, "/api/code/sessions"},
		{http.MethodPost, "/api/code/github/oauth/start"},
		{http.MethodPost, "/api/code/github/connections"},
		{http.MethodDelete, "/api/code/github"},
		{http.MethodPut, "/api/code/projects/p1/secrets/API_KEY/value"},
		{http.MethodPut, "/api/code/projects/p1/secrets"},
	} {
		called := false
		rec := serveApps(t, codeValidator(), nil, tc.method, tc.path, "legacy-platform-jwt", "", func(w http.ResponseWriter, r *http.Request) {
			called = true
			if _, ok := execution.PrincipalFromContext(r.Context()); ok {
				t.Fatal("principal installed for a legacy bearer")
			}
			if r.Header.Get("Authorization") != "Bearer legacy-platform-jwt" {
				t.Fatal("legacy bearer was not passed on")
			}
			w.WriteHeader(http.StatusNoContent)
		})
		if !called || rec.Code != http.StatusNoContent {
			t.Fatalf("%s %s: called=%v status=%d", tc.method, tc.path, called, rec.Code)
		}
		// No bearer at all (cookie session) also falls through.
		called = false
		serveApps(t, codeValidator(), nil, tc.method, tc.path, "", "", func(w http.ResponseWriter, _ *http.Request) { called = true })
		if !called {
			t.Fatalf("%s %s: cookie request did not fall through", tc.method, tc.path)
		}
	}
}

// The credential routes need a Studio session: OAuth bearers are refused
// even with the code scope. The rest of /api/code passes.
func TestOAuthCodeCredentialRoutesRefused(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		refused      bool
	}{
		{http.MethodPost, "/api/code/github/oauth/start", true},
		{http.MethodPost, "/api/code/github/oauth/complete", true},
		{http.MethodPost, "/api/code/github/connections", true},
		{http.MethodDelete, "/api/code/github", true},
		{http.MethodPut, "/api/code/projects/p1/secrets/API_KEY/value", true},
		{http.MethodGet, "/api/code/github", false},
		{http.MethodGet, "/api/code/github/status", false},
		{http.MethodGet, "/api/code/github/owners", false},
		{http.MethodGet, "/api/code/github/repos", false},
		{http.MethodGet, "/api/code/github/connections", false},
		// Declarations name which stored credentials the project's
		// containers receive, so they are browser-only too.
		{http.MethodPut, "/api/code/projects/p1/secrets", true},
		{http.MethodGet, "/api/code/projects/p1/secrets", false},
		{http.MethodGet, "/api/code/projects/p1/secrets/API_KEY/value", false},
		{http.MethodPost, "/api/code/sessions/s1/publish", false},
		{http.MethodPost, "/api/code/projects/import", false},
	} {
		for _, token := range []string{"code-token", "expired-token"} {
			if !tc.refused && token == "expired-token" {
				continue
			}
			called := false
			rec := serveApps(t, codeValidator(), nil, tc.method, tc.path, token, "", func(w http.ResponseWriter, _ *http.Request) {
				called = true
				w.WriteHeader(http.StatusNoContent)
			})
			if tc.refused {
				if called || rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "this route needs a Studio session") {
					t.Errorf("%s %s (%s): called=%v status=%d body=%s", tc.method, tc.path, token, called, rec.Code, rec.Body.String())
				}
			} else if !called || rec.Code != http.StatusNoContent {
				t.Errorf("%s %s: called=%v status=%d body=%s", tc.method, tc.path, called, rec.Code, rec.Body.String())
			}
		}
	}
}

// Path variants of the credential routes are refused too: the match runs on
// the cleaned path.
func TestOAuthCodePathVariants(t *testing.T) {
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/api/code//github/oauth/start"},
		{http.MethodPost, "/api/code/./github/oauth/complete"},
		{http.MethodPost, "/api/code/github/oauth/"},
		{http.MethodPost, "/api/code/github/connections/"},
		{http.MethodPost, "/api/code/x/../github/connections"},
		{http.MethodDelete, "/api/code/github/"},
		{http.MethodDelete, "/api/code//github"},
		{http.MethodPut, "/api/code/projects/p1//secrets/API_KEY/value"},
		{http.MethodPut, "/api/code/projects/p1/secrets/API_KEY/value/"},
		{http.MethodPut, "/api/code/projects/p1/secrets/"},
		{http.MethodPut, "/api/code/projects//p1/secrets"},
		{http.MethodPut, "/api/code/projects/x/../p1/secrets"},
	} {
		if route, ok := oauthRouteFor(tc.path); !ok || route.capability != execution.CapabilityCode {
			t.Fatalf("%s: route = %+v %v", tc.path, route, ok)
		}
		rec := serveApps(t, codeValidator(), nil, tc.method, tc.path, "code-token", "", func(http.ResponseWriter, *http.Request) {
			t.Fatalf("%s %s: next handler reached", tc.method, tc.path)
		})
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "this route needs a Studio session") {
			t.Fatalf("%s %s: status=%d body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
	// Other casing is not the Code route (the router does not serve it).
	if _, ok := oauthRouteFor("/api/Code/sessions"); ok {
		t.Fatal("/api/Code matched an OAuth route")
	}
}
