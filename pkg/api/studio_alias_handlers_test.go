package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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

// stubStudioModels swaps the config and listing seams, restoring them (and an
// empty cache) on cleanup. It returns a pointer to the listing call count.
func stubStudioModels(t *testing.T, cfg *config.AppConfig, list func() (map[string]any, error)) *int {
	t.Helper()
	oldCfg, oldList, oldTTL := studioAppConfig, listStudioModels, studioModelsTTL
	resetCache := func() {
		studioModelsCache.Lock()
		studioModelsCache.m = map[string]studioModelsEntry{}
		studioModelsCache.Unlock()
	}
	resetCache()
	t.Cleanup(func() {
		studioAppConfig, listStudioModels, studioModelsTTL = oldCfg, oldList, oldTTL
		resetCache()
	})
	calls := 0
	studioAppConfig = func(*http.Request) *config.AppConfig { return cfg }
	listStudioModels = func(context.Context, string, config.ProviderConfig, *config.AppConfig) (map[string]any, error) {
		calls++
		return list()
	}
	return &calls
}

func studioModelsRequest(provider string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/api/studio/providers/"+provider+"/models-metadata", nil)
	req = mux.SetURLVars(req, map[string]string{"providerId": provider})
	rec := httptest.NewRecorder()
	StudioProviderModelsHandler(rec, req)
	return rec
}

func TestStudioProviderModelsUnknown(t *testing.T) {
	cfg := &config.AppConfig{Providers: map[string]config.ProviderConfig{"openai": {"api_key": "k"}}}
	calls := stubStudioModels(t, cfg, func() (map[string]any, error) { return map[string]any{}, nil })
	if rec := studioModelsRequest("anthropic"); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown provider: %d %s, want 404", rec.Code, rec.Body)
	}
	studioAppConfig = func(*http.Request) *config.AppConfig { return nil }
	if rec := studioModelsRequest("openai"); rec.Code != http.StatusNotFound {
		t.Fatalf("nil config: %d, want 404", rec.Code)
	}
	if *calls != 0 {
		t.Fatalf("listing called %d times, want 0", *calls)
	}
}

func TestStudioProviderModelsCached(t *testing.T) {
	cfg := &config.AppConfig{Providers: map[string]config.ProviderConfig{"openai": {"api_key": "k"}}}
	calls := stubStudioModels(t, cfg, func() (map[string]any, error) {
		return map[string]any{"provider": "openai", "has_metadata": true, "models": []string{"gpt"}}, nil
	})
	first := studioModelsRequest("openai")
	second := studioModelsRequest("openai")
	if first.Code != http.StatusOK || second.Code != http.StatusOK {
		t.Fatalf("codes %d %d", first.Code, second.Code)
	}
	if *calls != 1 {
		t.Fatalf("listing called %d times, want 1", *calls)
	}
	if first.Body.String() != second.Body.String() {
		t.Fatalf("bodies differ: %s vs %s", first.Body, second.Body)
	}
	studioModelsTTL = 0
	if rec := studioModelsRequest("openai"); rec.Code != http.StatusOK || *calls != 2 {
		t.Fatalf("expired: %d, calls %d, want a fresh call", rec.Code, *calls)
	}
}

func TestStudioProviderModelsError(t *testing.T) {
	cfg := &config.AppConfig{Providers: map[string]config.ProviderConfig{"openai": {"api_key": "k"}}}
	calls := stubStudioModels(t, cfg, func() (map[string]any, error) {
		return nil, errors.New("secret upstream detail")
	})
	rec := studioModelsRequest("openai")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("code %d, want 502", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "secret upstream detail") || !strings.Contains(rec.Body.String(), "could not list the models of this provider") {
		t.Fatalf("body %s", rec.Body)
	}
	studioModelsTTL = time.Hour
	studioModelsRequest("openai")
	if *calls != 2 {
		t.Fatalf("listing called %d times, want 2 (errors are not cached)", *calls)
	}
}
