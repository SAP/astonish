package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/mux"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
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
	for _, path := range []string{"/api/studio/providers/effective", "/api/studio/providers/openai/models-metadata", "/api/studio/channels"} {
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

// GET /api/studio/channels lists the caller's linked channel types and link
// state, never the external IDs (chat IDs, email addresses).
func TestStudioChannelsAliasNoSecrets(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	_, es, err := entstore.NewPlatformServices(ctx, entstore.Config{DSN: "file:" + filepath.Join(dir, "platform.db"), DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = es.Close() })
	owner, other := uuid.NewString(), uuid.NewString()
	for _, u := range []string{owner, other} {
		if err := es.Users().Create(ctx, &store.User{ID: u, Email: u + "@example.test", DisplayName: "U", Status: "active"}); err != nil {
			t.Fatal(err)
		}
	}
	channels := es.UserChannels()
	if err := channels.Link(ctx, &store.UserChannel{UserID: owner, ChannelType: "telegram", ExternalID: "987654321", DisplayName: "@owner"}); err != nil {
		t.Fatal(err)
	}
	if err := channels.Link(ctx, &store.UserChannel{UserID: other, ChannelType: "email", ExternalID: "other-secret@example.test", DisplayName: "Other"}); err != nil {
		t.Fatal(err)
	}
	old := platformBackendInstance
	platformBackendInstance = es
	t.Cleanup(func() { platformBackendInstance = old })

	req := httptest.NewRequest(http.MethodGet, "/api/studio/channels", nil)
	req = req.WithContext(WithPlatformUser(req.Context(), &PlatformUser{ID: owner}))
	rec := httptest.NewRecorder()
	StudioChannelsHandler(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Channels []map[string]any `json:"channels"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Channels) != 1 || body.Channels[0]["channel_type"] != "telegram" || body.Channels[0]["display_name"] != "@owner" {
		t.Fatalf("channels = %v", body.Channels)
	}
	for key := range body.Channels[0] {
		switch key {
		case "channel_type", "display_name", "enabled", "verified":
		default:
			t.Fatalf("unexpected field %q in %v", key, body.Channels[0])
		}
	}
	if raw := rec.Body.String(); strings.Contains(raw, "987654321") || strings.Contains(raw, "other-secret") || strings.Contains(raw, owner) {
		t.Fatalf("secret leaked: %s", raw)
	}

	// Without a user there is nothing to list.
	rec = httptest.NewRecorder()
	StudioChannelsHandler(rec, httptest.NewRequest(http.MethodGet, "/api/studio/channels", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous status=%d", rec.Code)
	}
}
