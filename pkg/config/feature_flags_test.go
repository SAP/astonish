package config

import (
	"testing"

	"gopkg.in/yaml.v3"
)

func TestFeatureFlagsCodeCloud(t *testing.T) {
	on, off := true, false
	for _, tc := range []struct {
		name string
		yaml *bool
		env  string
		want bool
	}{
		{"default on", nil, "", true},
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
	if !DefaultCodeCloudEnabled {
		t.Fatal("Code Cloud must be on by default")
	}
	var cfg AppConfig
	if err := yaml.Unmarshal([]byte("feature_flags:\n  code_cloud: true"), &cfg); err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvCodeCloud, "")
	if !cfg.Features.IsCodeCloudEnabled() {
		t.Fatal("yaml code_cloud: true must enable Code Cloud")
	}
	var offCfg AppConfig
	if err := yaml.Unmarshal([]byte("feature_flags:\n  code_cloud: false"), &offCfg); err != nil {
		t.Fatal(err)
	}
	if offCfg.Features.IsCodeCloudEnabled() {
		t.Fatal("yaml code_cloud: false must disable Code Cloud")
	}
	if !(AppConfig{}).Features.IsCodeCloudEnabled() {
		t.Fatal("no setting must leave Code Cloud on")
	}
}
