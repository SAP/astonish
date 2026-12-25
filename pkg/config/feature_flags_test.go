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
