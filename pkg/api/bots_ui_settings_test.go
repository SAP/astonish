package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/mux"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/store"
)

// TestBotsUISettingsHTTP hits the registered settings route over loopback HTTP.
// The platform store middleware exercises scoped resolution, which must retain
// only this non-secret installation flag while providers continue to be masked.
func TestBotsUISettingsHTTP(t *testing.T) {
	t.Setenv("SUDO_USER", "")
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "APPDATA"} {
		t.Setenv(key, t.TempDir())
	}
	for _, mode := range []store.DeploymentMode{"local", store.ModePlatform} {
		t.Run(string(mode), func(t *testing.T) {
			svc := &store.Services{Mode: mode}
			router := mux.NewRouter()
			RegisterRoutes(router, svc, nil, nil)
			server := httptest.NewServer(router)
			defer server.Close()
			for _, tc := range []struct {
				name     string
				override *bool
			}{
				{"omitted", nil}, {"enabled", botsUISettingsBool(true)}, {"disabled", botsUISettingsBool(false)},
			} {
				t.Run(tc.name, func(t *testing.T) {
					cfg := &config.AppConfig{Features: config.FeatureFlagsConfig{BotsUI: tc.override}, Providers: map[string]config.ProviderConfig{"test-provider": {"type": "openai", "api_key": "bots-ui-test-secret"}}}
					if err := config.SaveAppConfig(cfg); err != nil {
						t.Fatal(err)
					}
					response, err := server.Client().Get(server.URL + "/api/settings/config")
					if err != nil {
						t.Fatal(err)
					}
					body, err := io.ReadAll(response.Body)
					response.Body.Close()
					if err != nil {
						t.Fatal(err)
					}
					if response.StatusCode != http.StatusOK {
						t.Fatalf("status %d: %s", response.StatusCode, body)
					}
					var fields map[string]json.RawMessage
					if err := json.Unmarshal(body, &fields); err != nil {
						t.Fatal(err)
					}
					flag, present := fields["bots_ui_enabled"]
					if !present {
						t.Fatal("resolved flag must be present even when false")
					}
					var enabled bool
					if err := json.Unmarshal(flag, &enabled); err != nil {
						t.Fatal(err)
					}
					want := config.DefaultBotsUIEnabled
					if tc.override != nil {
						want = *tc.override
					}
					if enabled != want {
						t.Fatalf("got %v, want %v", enabled, want)
					}
					if len(fields) != 4 || fields["general"] == nil || fields["providers"] == nil || fields["code_cloud_enabled"] == nil {
						t.Fatalf("unexpected safe DTO fields: %s", body)
					}
					if strings.Contains(string(body), "bots-ui-test-secret") || fields["feature_flags"] != nil {
						t.Fatalf("raw config leaked: %s", body)
					}
					loaded, err := config.LoadAppConfig()
					if err != nil {
						t.Fatal(err)
					}
					if (loaded.Features.BotsUI == nil) != (tc.override == nil) {
						t.Fatal("GET materialized omitted override")
					}
				})
			}
		})
	}
}

func botsUISettingsBool(v bool) *bool { return &v }
