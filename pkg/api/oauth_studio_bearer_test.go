package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/mux"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
)

type studioOAuthValidatorStub struct {
	principal execution.Principal
	err       error
	// tokens, when set, maps a raw bearer token to the principal (and its
	// scopes) it validates as; required scopes are then enforced.
	tokens map[string]execution.Principal
	// oauth lists the raw tokens IsOAuthAccessToken recognises (valid or not).
	oauth map[string]bool
}

func (s studioOAuthValidatorStub) IsOAuthAccessToken(bearer string) bool {
	return s.oauth[strings.TrimPrefix(bearer, "Bearer ")]
}

func (s studioOAuthValidatorStub) ValidateBearer(_ context.Context, bearer string, _ string, scopes []string, surface execution.Surface) (execution.Principal, error) {
	if s.err != nil {
		return execution.Principal{}, s.err
	}
	if s.tokens != nil {
		p, ok := s.tokens[strings.TrimPrefix(bearer, "Bearer ")]
		if !ok || surface != execution.SurfaceStudio {
			return execution.Principal{}, errors.New("invalid token")
		}
		for _, required := range scopes {
			if !p.HasScope(required) {
				return execution.Principal{}, errors.New("missing scope")
			}
		}
		return p, nil
	}
	if surface != execution.SurfaceStudio || len(scopes) != 1 || scopes[0] != string(execution.CapabilityChat) {
		return execution.Principal{}, errors.New("unexpected Studio OAuth validation request")
	}
	return s.principal, nil
}

func TestOAuthStudioBearerMiddlewareInstallsScopedStudioPrincipal(t *testing.T) {
	principal := execution.Principal{
		Kind:           execution.PrincipalKindUser,
		Authentication: execution.AuthMethodOAuth,
		Surface:        execution.SurfaceStudio,
		Subject:        "user-1",
		OrgSlug:        "org-id",
		TeamSlug:       "team-id",
		Scopes:         []string{string(execution.CapabilityChat)},
		Authenticated:  true,
	}
	called := false
	handler := OAuthStudioBearerMiddleware(studioOAuthValidatorStub{principal: principal}, func(_ context.Context, orgID, teamID string) (string, string, error) {
		if orgID != "org-id" || teamID != "team-id" {
			t.Fatalf("tenant IDs = %q, %q", orgID, teamID)
		}
		return "acme", "platform", nil
	}, nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		got, ok := execution.PrincipalFromContext(r.Context())
		if !ok || got.OrgSlug != "acme" || got.TeamSlug != "platform" {
			t.Fatalf("principal = %#v, present=%v", got, ok)
		}
		if user := GetPlatformUser(r); user == nil || user.ID != "user-1" || user.OrgSlug != "acme" || user.TeamSlug != "platform" {
			t.Fatalf("platform user = %#v", user)
		}
		if gotID := effectiveUserID(r); gotID != "user-1" {
			t.Fatalf("effectiveUserID = %q", gotID)
		}
		w.WriteHeader(http.StatusNoContent)
	}))

	req := httptest.NewRequest(http.MethodGet, "/api/studio/sessions", nil)
	req.Header.Set("Authorization", "Bearer astonish-oauth-token")
	result := httptest.NewRecorder()
	handler.ServeHTTP(result, req)

	if !called || result.Code != http.StatusNoContent {
		t.Fatalf("called=%v status=%d body=%s", called, result.Code, result.Body.String())
	}
}

func TestOAuthStudioBearerMiddlewareRejectsInvalidToken(t *testing.T) {
	handler := OAuthStudioBearerMiddleware(studioOAuthValidatorStub{err: errors.New("invalid token")}, nil, nil, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Fatal("next handler must not be reached")
	}))
	req := httptest.NewRequest(http.MethodGet, "/api/studio/sessions", nil)
	req.Header.Set("Authorization", "Bearer invalid")
	result := httptest.NewRecorder()
	handler.ServeHTTP(result, req)

	if result.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d body=%s", result.Code, result.Body.String())
	}
	if got := result.Header().Get("WWW-Authenticate"); got == "" {
		t.Fatal("expected WWW-Authenticate header")
	}
}

func teamOverridePrincipal() execution.Principal {
	return execution.Principal{
		Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodOAuth, Surface: execution.SurfaceStudio,
		Subject: "user-1", OrgSlug: "acme", TeamSlug: "core",
		Scopes: []string{string(execution.CapabilityChat)}, Authenticated: true,
	}
}

func serveTeamOverride(t *testing.T, access OAuthTeamAccess, team string, next http.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	handler := OAuthStudioBearerMiddleware(studioOAuthValidatorStub{principal: teamOverridePrincipal()}, nil, access, next)
	req := httptest.NewRequest(http.MethodGet, "/api/studio/sessions", nil)
	req.Header.Set("Authorization", "Bearer astonish-oauth-token")
	if team != "" {
		req.Header.Set("X-Astonish-Team", team)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestOAuthStudioBearerTeamHeaderMember(t *testing.T) {
	var asked [3]string
	access := func(_ context.Context, org, user, team string) (bool, error) {
		asked = [3]string{org, user, team}
		return true, nil
	}
	rec := serveTeamOverride(t, access, "research", func(w http.ResponseWriter, r *http.Request) {
		p, _ := execution.PrincipalFromContext(r.Context())
		tc := store.TenantContextFrom(r.Context())
		u := GetPlatformUser(r)
		if p.TeamSlug != "research" || tc == nil || tc.TeamSlug != "research" || u == nil || u.TeamSlug != "research" {
			t.Fatalf("team not overridden: principal %q tenant %+v user %+v", p.TeamSlug, tc, u)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if asked != [3]string{"acme", "user-1", "research"} {
		t.Fatalf("membership asked for %v", asked)
	}
}

func TestOAuthStudioBearerTeamHeaderNonMember(t *testing.T) {
	access := func(context.Context, string, string, string) (bool, error) { return false, nil }
	rec := serveTeamOverride(t, access, "other", func(http.ResponseWriter, *http.Request) {
		t.Fatal("next handler must not be reached")
	})
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "not a member of this team") {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
}

func TestOAuthStudioBearerTeamHeaderNilAccess(t *testing.T) {
	rec := serveTeamOverride(t, nil, "research", func(w http.ResponseWriter, r *http.Request) {
		if p, _ := execution.PrincipalFromContext(r.Context()); p.TeamSlug != "core" {
			t.Fatalf("team = %q, want the token's", p.TeamSlug)
		}
		if got := r.Header.Get("X-Astonish-Team"); got != "core" {
			t.Fatalf("team header = %q, want it normalised to the token's team", got)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status %d", rec.Code)
	}
}

func TestOAuthStudioBearerTeamHeaderServicePrincipalIgnored(t *testing.T) {
	principal := teamOverridePrincipal()
	principal.Kind = execution.PrincipalKindService
	principal.ClientID = "svc-client"
	access := func(context.Context, string, string, string) (bool, error) {
		t.Fatal("no membership check for a non-user principal")
		return false, nil
	}
	handler := OAuthStudioBearerMiddleware(studioOAuthValidatorStub{principal: principal}, nil, access, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p, _ := execution.PrincipalFromContext(r.Context()); p.TeamSlug != "core" {
			t.Fatalf("team = %q, want the token's", p.TeamSlug)
		}
		if got := r.Header.Get("X-Astonish-Team"); got != "core" {
			t.Fatalf("team header = %q, want it normalised to the token's team", got)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	req := httptest.NewRequest(http.MethodGet, "/api/studio/sessions", nil)
	req.Header.Set("Authorization", "Bearer astonish-oauth-token")
	req.Header.Set("X-Astonish-Team", "other")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if got := req.Header.Get("X-Astonish-Team"); got != "other" {
		t.Fatalf("caller's request was mutated: header = %q", got)
	}
}

func TestOAuthStudioBearerTeamHeaderTrimmed(t *testing.T) {
	var asked string
	access := func(_ context.Context, _, _, team string) (bool, error) {
		asked = team
		return true, nil
	}
	rec := serveTeamOverride(t, access, "  research  ", func(w http.ResponseWriter, r *http.Request) {
		if p, _ := execution.PrincipalFromContext(r.Context()); p.TeamSlug != "research" {
			t.Fatalf("team = %q, want research", p.TeamSlug)
		}
		if got := r.Header.Get("X-Astonish-Team"); got != "research" {
			t.Fatalf("team header = %q, want research", got)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if asked != "research" {
		t.Fatalf("membership asked for %q", asked)
	}
}

func TestOAuthStudioBearerTeamAccessError(t *testing.T) {
	access := func(context.Context, string, string, string) (bool, error) { return false, errors.New("db down") }
	rec := serveTeamOverride(t, access, "research", func(http.ResponseWriter, *http.Request) {
		t.Fatal("next handler must not be reached")
	})
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status %d", rec.Code)
	}
}

func TestOAuthStudioBearerTeamHeaderSameTeamSkipsCheck(t *testing.T) {
	access := func(context.Context, string, string, string) (bool, error) {
		t.Fatal("no membership check for the token's own team")
		return false, nil
	}
	rec := serveTeamOverride(t, access, "core", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status %d", rec.Code)
	}
}

func appsPrincipal(scopes ...string) execution.Principal {
	return execution.Principal{
		Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodOAuth, Surface: execution.SurfaceStudio,
		Subject: "user-1", OrgSlug: "org-id", TeamSlug: "team-id", Scopes: scopes, Authenticated: true,
	}
}

func appsValidator() studioOAuthValidatorStub {
	return studioOAuthValidatorStub{
		tokens: map[string]execution.Principal{
			"apps-token": appsPrincipal("chat", "chat:tools", "apps"),
			"chat-token": appsPrincipal("chat", "chat:tools"),
		},
		oauth: map[string]bool{"apps-token": true, "chat-token": true, "expired-token": true},
	}
}

func serveApps(t *testing.T, v studioOAuthValidatorStub, access OAuthTeamAccess, method, path, token, team string, next http.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	handler := OAuthStudioBearerMiddleware(v, func(_ context.Context, org, team string) (string, string, error) {
		return org + "-slug", team + "-slug", nil
	}, access, next)
	req := httptest.NewRequest(method, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if team != "" {
		req.Header.Set("X-Astonish-Team", team)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestOAuthAppsBearerWithScope(t *testing.T) {
	called := false
	rec := serveApps(t, appsValidator(), nil, http.MethodGet, "/api/apps/my-app", "apps-token", "", func(w http.ResponseWriter, r *http.Request) {
		called = true
		p, ok := execution.PrincipalFromContext(r.Context())
		if !ok || !p.HasScope("apps") || p.OrgSlug != "org-id-slug" || p.TeamSlug != "team-id-slug" {
			t.Fatalf("principal = %#v present=%v", p, ok)
		}
		if tc := store.TenantContextFrom(r.Context()); tc == nil || tc.OrgSlug != "org-id-slug" || tc.TeamSlug != "team-id-slug" || tc.UserID != "user-1" {
			t.Fatalf("tenant = %+v", tc)
		}
		if u := GetPlatformUser(r); u == nil || u.ID != "user-1" || u.TeamSlug != "team-id-slug" {
			t.Fatalf("platform user = %+v", u)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	if !called || rec.Code != http.StatusNoContent {
		t.Fatalf("called=%v status=%d body=%s", called, rec.Code, rec.Body.String())
	}
}

func TestOAuthAppsBearerExactRoot(t *testing.T) {
	called := false
	rec := serveApps(t, appsValidator(), nil, http.MethodGet, "/api/apps", "apps-token", "", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := execution.PrincipalFromContext(r.Context()); !ok {
			t.Fatal("no principal on /api/apps")
		}
		called = true
		w.WriteHeader(http.StatusNoContent)
	})
	if !called || rec.Code != http.StatusNoContent {
		t.Fatalf("called=%v status=%d", called, rec.Code)
	}
	// A path that merely shares the prefix is not an Apps route.
	rec = serveApps(t, appsValidator(), nil, http.MethodGet, "/api/appsx", "chat-token", "", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := execution.PrincipalFromContext(r.Context()); ok {
			t.Fatal("principal installed on /api/appsx")
		}
		w.WriteHeader(http.StatusNoContent)
	})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("/api/appsx status=%d", rec.Code)
	}
}

func TestOAuthAppsBearerMissingScope(t *testing.T) {
	rec := serveApps(t, appsValidator(), nil, http.MethodGet, "/api/apps", "chat-token", "", func(http.ResponseWriter, *http.Request) {
		t.Fatal("next handler must not be reached")
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("WWW-Authenticate"); got != `Bearer error="insufficient_scope", scope="apps"` {
		t.Fatalf("WWW-Authenticate = %q", got)
	}
	if body := rec.Body.String(); !strings.Contains(body, `"error":"insufficient_scope"`) || !strings.Contains(body, `"scope":"apps"`) {
		t.Fatalf("body = %s", body)
	}
}

func TestOAuthAppsBearerSessionOnlyRoutes(t *testing.T) {
	for _, path := range []string{"/api/apps/org", "/api/apps/org/x", "/api/apps/promote", "/api/apps//org", "/api/apps/org/", "/api/apps/./promote"} {
		for _, token := range []string{"apps-token", "chat-token", "expired-token"} {
			rec := serveApps(t, appsValidator(), nil, http.MethodGet, path, token, "", func(http.ResponseWriter, *http.Request) {
				t.Fatalf("next handler reached for %s with %s", path, token)
			})
			if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "this route needs a Studio session") {
				t.Fatalf("%s with %s: status=%d body=%s", path, token, rec.Code, rec.Body.String())
			}
		}
	}
	// A route that only starts like a session-only one is an ordinary app.
	called := false
	serveApps(t, appsValidator(), nil, http.MethodGet, "/api/apps/organizer", "apps-token", "", func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusNoContent)
	})
	if !called {
		t.Fatal("/api/apps/organizer was refused")
	}
}

func TestOAuthAppsBearerServicePrincipalRefused(t *testing.T) {
	principal := appsPrincipal("chat", "chat:tools", "apps")
	principal.Kind = execution.PrincipalKindService
	principal.ClientID = "svc-client"
	v := studioOAuthValidatorStub{
		tokens: map[string]execution.Principal{"svc-token": principal},
		oauth:  map[string]bool{"svc-token": true},
	}
	rec := serveApps(t, v, nil, http.MethodGet, "/api/apps/my-app", "svc-token", "", func(http.ResponseWriter, *http.Request) {
		t.Fatal("next handler must not be reached for a service principal")
	})
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "Apps needs a user sign-in") {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestOAuthAppsBearerInstallsUserTenant(t *testing.T) {
	called := false
	rec := serveApps(t, appsValidator(), nil, http.MethodPost, "/api/apps/data", "apps-token", "", func(w http.ResponseWriter, r *http.Request) {
		called = true
		if tc := store.TenantContextFrom(r.Context()); tc == nil || tc.UserID != "user-1" {
			t.Fatalf("tenant = %+v, want UserID user-1 (personal store)", tc)
		}
		if u := GetPlatformUser(r); u == nil || u.ID != "user-1" {
			t.Fatalf("platform user = %+v, want user-1", u)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	if !called || rec.Code != http.StatusNoContent {
		t.Fatalf("called=%v status=%d body=%s", called, rec.Code, rec.Body.String())
	}
}

func TestOAuthAppsBearerLegacyFallsThrough(t *testing.T) {
	for _, path := range []string{"/api/apps", "/api/apps/my-app", "/api/apps/org", "/api/apps/promote"} {
		called := false
		rec := serveApps(t, appsValidator(), nil, http.MethodGet, path, "legacy-platform-jwt", "", func(w http.ResponseWriter, r *http.Request) {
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
			t.Fatalf("%s: called=%v status=%d", path, called, rec.Code)
		}
	}
	// No bearer at all (cookie session) also falls through.
	called := false
	serveApps(t, appsValidator(), nil, http.MethodGet, "/api/apps", "", "", func(w http.ResponseWriter, _ *http.Request) { called = true })
	if !called {
		t.Fatal("cookie request did not fall through")
	}
}

func TestOAuthAppsBearerExpiredOAuthToken(t *testing.T) {
	rec := serveApps(t, appsValidator(), nil, http.MethodGet, "/api/apps", "expired-token", "", func(http.ResponseWriter, *http.Request) {
		t.Fatal("next handler must not be reached")
	})
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "Studio OAuth authentication required") {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("WWW-Authenticate"); got != `Bearer error="invalid_token"` {
		t.Fatalf("WWW-Authenticate = %q", got)
	}
}

func TestOAuthAppsBearerTeamOverride(t *testing.T) {
	access := func(_ context.Context, org, user, team string) (bool, error) {
		return org == "org-id-slug" && user == "user-1" && team == "research", nil
	}
	rec := serveApps(t, appsValidator(), access, http.MethodGet, "/api/apps", "apps-token", "research", func(w http.ResponseWriter, r *http.Request) {
		p, _ := execution.PrincipalFromContext(r.Context())
		tc := store.TenantContextFrom(r.Context())
		if p.TeamSlug != "research" || tc == nil || tc.TeamSlug != "research" || r.Header.Get("X-Astonish-Team") != "research" {
			t.Fatalf("team not overridden: principal %q tenant %+v", p.TeamSlug, tc)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("member: status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = serveApps(t, appsValidator(), access, http.MethodGet, "/api/apps", "apps-token", "other", func(http.ResponseWriter, *http.Request) {
		t.Fatal("next handler must not be reached")
	})
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "not a member of this team") {
		t.Fatalf("non-member: status=%d body=%s", rec.Code, rec.Body.String())
	}
}

// /api/studio keeps requiring chat: an apps-only token is not enough there,
// and any non-OAuth bearer is still rejected rather than passed on.
func TestOAuthStudioBearerUnchangedWithRouteTable(t *testing.T) {
	v := appsValidator()
	v.tokens["apps-only"] = appsPrincipal("apps")
	for _, token := range []string{"apps-only", "legacy-platform-jwt"} {
		rec := serveApps(t, v, nil, http.MethodGet, "/api/studio/sessions", token, "", func(http.ResponseWriter, *http.Request) {
			t.Fatalf("next reached with %s", token)
		})
		if rec.Code != http.StatusUnauthorized || rec.Header().Get("WWW-Authenticate") != `Bearer error="invalid_token"` {
			t.Fatalf("%s: status=%d", token, rec.Code)
		}
	}
	// Other routes are untouched by the middleware.
	called := false
	serveApps(t, v, nil, http.MethodGet, "/api/flows", "apps-token", "", func(w http.ResponseWriter, r *http.Request) {
		called = true
		if _, ok := execution.PrincipalFromContext(r.Context()); ok {
			t.Fatal("principal installed on an unlisted route")
		}
	})
	if !called {
		t.Fatal("unlisted route not passed on")
	}
}

func botsValidator() studioOAuthValidatorStub {
	return studioOAuthValidatorStub{
		tokens: map[string]execution.Principal{
			"bots-token": appsPrincipal("chat", "chat:tools", "apps", "bots"),
			"chat-token": appsPrincipal("chat", "chat:tools"),
		},
		oauth: map[string]bool{"bots-token": true, "chat-token": true, "expired-token": true},
	}
}

func TestOAuthBotsBearerWithScope(t *testing.T) {
	for _, path := range []string{"/api/studio/bots", "/api/studio/bots/bot-1", "/api/studio/bots/bot-1/files", "/api/browser/vnc/sess-1/vnc.html"} {
		called := false
		rec := serveApps(t, botsValidator(), nil, http.MethodGet, path, "bots-token", "", func(w http.ResponseWriter, r *http.Request) {
			called = true
			p, ok := execution.PrincipalFromContext(r.Context())
			if !ok || !p.HasScope("bots") || p.TeamSlug != "team-id-slug" {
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
	// A path that merely shares the prefix stays on the chat route.
	called := false
	serveApps(t, botsValidator(), nil, http.MethodGet, "/api/studio/botsx", "chat-token", "", func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusNoContent)
	})
	if !called {
		t.Fatal("/api/studio/botsx was refused to a chat token")
	}
}

func TestOAuthBotsBearerChatOnlyRefused(t *testing.T) {
	for _, path := range []string{"/api/studio/bots", "/api/studio/bots/bot-1/routines"} {
		rec := serveApps(t, botsValidator(), nil, http.MethodPost, path, "chat-token", "", func(http.ResponseWriter, *http.Request) {
			t.Fatalf("next handler reached for %s", path)
		})
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s: status=%d body=%s", path, rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("WWW-Authenticate"); got != `Bearer error="insufficient_scope", scope="bots"` {
			t.Fatalf("%s: WWW-Authenticate = %q", path, got)
		}
		if body := rec.Body.String(); !strings.Contains(body, `"error":"insufficient_scope"`) || !strings.Contains(body, `"scope":"bots"`) {
			t.Fatalf("%s: body = %s", path, body)
		}
	}
}

func TestOAuthBotsBearerLegacyRefused(t *testing.T) {
	for _, token := range []string{"legacy-platform-jwt", "expired-token"} {
		rec := serveApps(t, botsValidator(), nil, http.MethodGet, "/api/studio/bots", token, "", func(http.ResponseWriter, *http.Request) {
			t.Fatalf("next handler reached with %s", token)
		})
		if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "Studio OAuth authentication required") {
			t.Fatalf("%s: status=%d body=%s", token, rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("WWW-Authenticate"); got != `Bearer error="invalid_token"` {
			t.Fatalf("%s: WWW-Authenticate = %q", token, got)
		}
	}
	// A cookie session (no bearer) is unchanged.
	called := false
	serveApps(t, botsValidator(), nil, http.MethodGet, "/api/studio/bots", "", "", func(http.ResponseWriter, *http.Request) { called = true })
	if !called {
		t.Fatal("cookie request did not fall through")
	}
}

func TestOAuthBotsBearerServicePrincipalRefused(t *testing.T) {
	principal := appsPrincipal("chat", "chat:tools", "bots")
	principal.Kind = execution.PrincipalKindService
	principal.ClientID = "svc-client"
	v := studioOAuthValidatorStub{
		tokens: map[string]execution.Principal{"svc-token": principal},
		oauth:  map[string]bool{"svc-token": true},
	}
	// The computer viewer serves Bots and Code Cloud: its refusal names
	// neither.
	for path, want := range map[string]string{"/api/studio/bots": "Bots needs a user sign-in", "/api/browser/vnc/sess-1/": "The Computer view needs a user sign-in"} {
		rec := serveApps(t, v, nil, http.MethodGet, path, "svc-token", "", func(http.ResponseWriter, *http.Request) {
			t.Fatalf("next handler reached for a service principal on %s", path)
		})
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("%s: status=%d body=%s", path, rec.Code, rec.Body.String())
		}
	}
}

// A service principal holding only code is refused on the computer viewer
// with the neutral text, not a Bots one.
func TestOAuthVNCBearerCodeServicePrincipalRefused(t *testing.T) {
	principal := appsPrincipal("chat", "chat:tools", "code")
	principal.Kind = execution.PrincipalKindService
	principal.ClientID = "svc-client"
	v := studioOAuthValidatorStub{
		tokens: map[string]execution.Principal{"svc-token": principal},
		oauth:  map[string]bool{"svc-token": true},
	}
	rec := serveApps(t, v, nil, http.MethodGet, "/api/browser/vnc/sess-1/vnc.html", "svc-token", "", func(http.ResponseWriter, *http.Request) {
		t.Fatal("next handler reached for a service principal")
	})
	body := rec.Body.String()
	if rec.Code != http.StatusForbidden || !strings.Contains(body, "The Computer view needs a user sign-in") || strings.Contains(body, "Bots") || strings.Contains(body, "Code") {
		t.Fatalf("status=%d body=%s", rec.Code, body)
	}
}

func TestOAuthVNCBearerLegacyFallsThrough(t *testing.T) {
	called := false
	rec := serveApps(t, botsValidator(), nil, http.MethodGet, "/api/browser/vnc/sess-1/vnc.html", "legacy-platform-jwt", "", func(w http.ResponseWriter, r *http.Request) {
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
		t.Fatalf("called=%v status=%d", called, rec.Code)
	}
	// An expired Astonish OAuth token gets invalid_token so clients refresh.
	rec = serveApps(t, botsValidator(), nil, http.MethodGet, "/api/browser/vnc/sess-1/", "expired-token", "", func(http.ResponseWriter, *http.Request) {
		t.Fatal("next handler reached with an expired token")
	})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expired: status=%d", rec.Code)
	}
}

func TestOAuthVNCBearerChatOnlyRefused(t *testing.T) {
	rec := serveApps(t, botsValidator(), nil, http.MethodGet, "/api/browser/vnc/sess-1/websockify", "chat-token", "", func(http.ResponseWriter, *http.Request) {
		t.Fatal("next handler must not be reached")
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("WWW-Authenticate"); got != `Bearer error="insufficient_scope", scope="bots code"` {
		t.Fatalf("WWW-Authenticate = %q", got)
	}
	if body := rec.Body.String(); !strings.Contains(body, `"error":"insufficient_scope"`) || !strings.Contains(body, `"scope":"bots"`) {
		t.Fatalf("body = %s", body)
	}
}

// The VNC route accepts either the bots or the code scope: the handler's
// session gate decides which one the session needs.
func TestOAuthVNCBearerBotsOrCode(t *testing.T) {
	v := studioOAuthValidatorStub{
		tokens: map[string]execution.Principal{
			"code-token": appsPrincipal("code"),
			"bots-token": appsPrincipal("bots"),
			"chat-token": appsPrincipal("chat", "chat:tools"),
		},
		oauth: map[string]bool{"code-token": true, "bots-token": true, "chat-token": true},
	}
	for _, token := range []string{"code-token", "bots-token"} {
		called := false
		rec := serveApps(t, v, nil, http.MethodGet, "/api/browser/vnc/sess-1/vnc.html", token, "", func(w http.ResponseWriter, r *http.Request) {
			called = true
			if p, ok := execution.PrincipalFromContext(r.Context()); !ok || p.Authentication != execution.AuthMethodOAuth {
				t.Fatalf("%s: principal = %#v present=%v", token, p, ok)
			}
			w.WriteHeader(http.StatusNoContent)
		})
		if !called || rec.Code != http.StatusNoContent {
			t.Fatalf("%s: called=%v status=%d body=%s", token, called, rec.Code, rec.Body.String())
		}
	}
	rec := serveApps(t, v, nil, http.MethodGet, "/api/browser/vnc/sess-1/vnc.html", "chat-token", "", func(http.ResponseWriter, *http.Request) {
		t.Fatal("next handler reached with a chat-only token")
	})
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"error":"insufficient_scope"`) {
		t.Fatalf("chat-only: status=%d body=%s", rec.Code, rec.Body.String())
	}
}

// Path variants of /api/studio/bots never reach a Bot handler with a
// chat-only token: oauthRouteFor maps them to the chat entry, and the gorilla
// router then redirects unclean paths (to the cleaned path, which the bots
// entry guards) and matches case-sensitively.
func TestOAuthBotsPathVariants(t *testing.T) {
	for _, tc := range []struct {
		path   string
		status int
	}{
		{"/api/studio//bots", http.StatusMovedPermanently},
		{"/api/studio/./bots", http.StatusMovedPermanently},
		{"/api/studio//bots/bot-1", http.StatusMovedPermanently},
		{"/api/studio/x/../bots", http.StatusMovedPermanently},
		{"/api/studio/Bots", http.StatusNotFound},
		{"/api/studio/BOTS/bot-1", http.StatusNotFound},
	} {
		if route, ok := oauthRouteFor(tc.path); !ok || route.capability != execution.CapabilityChat {
			t.Fatalf("%s: route = %+v %v", tc.path, route, ok)
		}
		router := mux.NewRouter()
		reached := false
		botHandler := func(w http.ResponseWriter, _ *http.Request) { reached = true; w.WriteHeader(http.StatusNoContent) }
		router.HandleFunc("/api/studio/bots", botHandler)
		router.HandleFunc("/api/studio/bots/{id}", botHandler)
		handler := OAuthStudioBearerMiddleware(botsValidator(), func(_ context.Context, org, team string) (string, string, error) {
			return org + "-slug", team + "-slug", nil
		}, nil, router)
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.Header.Set("Authorization", "Bearer chat-token")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if reached || rec.Code != tc.status {
			t.Fatalf("%s: reached=%v status=%d location=%q", tc.path, reached, rec.Code, rec.Header().Get("Location"))
		}
		if loc := rec.Header().Get("Location"); tc.status == http.StatusMovedPermanently {
			if route, _ := oauthRouteFor(loc); route.capability != execution.CapabilityBots {
				t.Fatalf("%s: redirect to %q is not guarded by bots", tc.path, loc)
			}
		}
	}
}
