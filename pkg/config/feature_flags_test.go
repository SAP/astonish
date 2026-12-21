package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestFeatureFlagsBotsUIRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		name     string
		yaml     string
		override *bool
	}{
		{"omitted", "{}", nil},
		{"empty", "feature_flags: {}", nil},
		{"true", "feature_flags:\n  bots_ui: true", boolPtrForFeatureFlags(true)},
		{"false", "feature_flags:\n  bots_ui: false", boolPtrForFeatureFlags(false)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cfg AppConfig
			if err := yaml.Unmarshal([]byte(tc.yaml), &cfg); err != nil {
				t.Fatal(err)
			}
			want := DefaultBotsUIEnabled
			if tc.override != nil {
				want = *tc.override
			}
			if got := cfg.Features.IsBotsUIEnabled(); got != want {
				t.Fatalf("got %v, want %v", got, want)
			}
			data, err := yaml.Marshal(&cfg)
			if err != nil {
				t.Fatal(err)
			}
			if tc.override == nil && strings.Contains(string(data), "feature_flags:") {
				t.Fatalf("omitted override was materialized: %s", data)
			}
			base := t.TempDir()
			if err := SaveAppConfigTo(base, &cfg); err != nil {
				t.Fatal(err)
			}
			loaded, err := LoadAppConfigFromBase(base)
			if err != nil {
				t.Fatal(err)
			}
			if (loaded.Features.BotsUI == nil) != (tc.override == nil) {
				t.Fatal("override presence changed")
			}
			if got := loaded.Features.IsBotsUIEnabled(); got != want {
				t.Fatalf("roundtrip got %v, want %v", got, want)
			}
			for _, futureDefault := range []bool{false, true} {
				futureWant := futureDefault
				if tc.override != nil {
					futureWant = *tc.override
				}
				if got := loaded.Features.botsUIEnabledWithDefault(futureDefault); got != futureWant {
					t.Fatalf("default %v: got %v, want %v", futureDefault, got, futureWant)
				}
			}
		})
	}
}

func TestFeatureFlagsBotsUIMissingConfig(t *testing.T) {
	cfg, err := LoadAppConfigFromBase(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Features.BotsUI != nil || cfg.Features.IsBotsUIEnabled() != DefaultBotsUIEnabled {
		t.Fatal("missing config must use rollout default without materializing override")
	}
}

func boolPtrForFeatureFlags(v bool) *bool { return &v }

func TestFeatureFlagsCodeCloud(t *testing.T) {
	on, off := true, false
	for _, tc := range []struct {
		name string
		yaml *bool
		env  string
		want bool
	}{
		{"default off", nil, "", DefaultCodeCloudEnabled},
		{"yaml on", &on, "", true},
		{"yaml off", &off, "", false},
		{"env on beats default", nil, "1", true},
		{"env off beats yaml", &on, "false", false},
		{"bad env ignored", &on, "maybe", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := FeatureFlagsConfig{CodeCloud: tc.yaml}
			if got := c.codeCloudEnabledWithDefault(tc.env, DefaultCodeCloudEnabled); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
	if DefaultCodeCloudEnabled {
		t.Fatal("Code Cloud must stay off by default until released")
	}
	var cfg AppConfig
	if err := yaml.Unmarshal([]byte("feature_flags:\n  code_cloud: true"), &cfg); err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvCodeCloud, "")
	if !cfg.Features.IsCodeCloudEnabled() {
		t.Fatal("yaml code_cloud: true must enable Code Cloud")
	}
}
