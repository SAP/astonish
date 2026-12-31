package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
)

type studioOAuthValidatorStub struct {
	principal execution.Principal
	err       error
}

func (s studioOAuthValidatorStub) ValidateBearer(_ context.Context, _ string, _ string, scopes []string, surface execution.Surface) (execution.Principal, error) {
	if s.err != nil {
		return execution.Principal{}, s.err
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
