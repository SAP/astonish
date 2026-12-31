package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gorilla/mux"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/store"
)

func TestStudioAliasProviderNames(t *testing.T) {
	cfg := &config.AppConfig{Providers: map[string]config.ProviderConfig{
		"Work OpenAI": {"type": "openai", "api_key": "sk-secret", "base_url": "https://x.example"},
		"anthropic":   {"api_key": "sk-ant"},
	}}
	got := studioProviderNames(cfg)
	if len(got) != 2 {
		t.Fatalf("providers = %v", got)
	}
	for name, fields := range got {
		if len(fields) != 1 || fields["type"] == "" {
			t.Fatalf("%s: fields %v, want only a type", name, fields)
		}
	}
	if got["Work OpenAI"]["type"] != "openai" || got["anthropic"]["type"] != "anthropic" {
		t.Fatalf("types: %v", got)
	}
	if len(studioProviderNames(nil)) != 0 {
		t.Fatal("nil config should list nothing")
	}
}

func TestStudioAliasRoutesRegistered(t *testing.T) {
	r := mux.NewRouter()
	RegisterRoutes(r, nil, nil, nil)
	for _, path := range []string{"/api/studio/providers/effective", "/api/studio/providers/openai/models-metadata"} {
		var m mux.RouteMatch
		if !r.Match(httptest.NewRequest(http.MethodGet, path, nil), &m) || m.MatchErr != nil {
			t.Fatalf("GET %s is not routed (%v)", path, m.MatchErr)
		}
	}
}

func TestStudioAliasTeams(t *testing.T) {
	user := &PlatformUser{ID: "u1", OrgSlug: "acme", TeamSlug: "core"}
	teams := []*store.Team{{Slug: "core", Name: "Core"}, {Slug: "research", Name: "Research"}}
	got := studioTeamsAnswer(context.Background(), user, teams)
	list, _ := got["teams"].([]studioTeam)
	if len(list) != 2 || list[1] != (studioTeam{Slug: "research", Name: "Research"}) || got["current"] != "core" {
		t.Fatalf("answer %+v", got)
	}
	ctx := store.WithTenantContext(context.Background(), &store.TenantContext{OrgSlug: "acme", TeamSlug: "research", UserID: "u1"})
	if got := studioTeamsAnswer(ctx, user, teams); got["current"] != "research" {
		t.Fatalf("current = %v, want the request's team", got["current"])
	}
}

func TestStudioAliasTeamsRouteRegistered(t *testing.T) {
	r := mux.NewRouter()
	RegisterTeamRoutes(r, &PlatformAuth{})
	var m mux.RouteMatch
	if !r.Match(httptest.NewRequest(http.MethodGet, "/api/studio/teams", nil), &m) || m.MatchErr != nil {
		t.Fatalf("GET /api/studio/teams is not routed (%v)", m.MatchErr)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/studio/teams", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("without a user: %d, want 401", rec.Code)
	}
}
