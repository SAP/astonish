package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gorilla/mux"

	"github.com/SAP/astonish/pkg/config"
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
