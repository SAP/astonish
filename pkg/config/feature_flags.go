package config

import (
	"os"
	"strconv"
	"strings"
)

// DefaultBotsUIEnabled is the rollout default for Studio's Bots entry points.
// Changing this constant enables the UI by default without overriding explicit YAML values.
const DefaultBotsUIEnabled = false

// DefaultCodeCloudEnabled is the rollout default for Astonish Code Cloud
// (Studio's Code area, /api/code/* and its daemon loops). Off until it is
// released; operators opt in with feature_flags.code_cloud or
// ASTONISH_CODE_CLOUD.
const DefaultCodeCloudEnabled = false

// EnvCodeCloud overrides feature_flags.code_cloud ("1"/"true" or "0"/"false").
const EnvCodeCloud = "ASTONISH_CODE_CLOUD"

// FeatureFlagsConfig contains installation-wide presentation flags, not runtime policy.
type FeatureFlagsConfig struct {
	BotsUI    *bool `yaml:"bots_ui,omitempty" json:"bots_ui,omitempty"`
	CodeCloud *bool `yaml:"code_cloud,omitempty" json:"code_cloud,omitempty"`
}

// IsBotsUIEnabled resolves the optional operator override without mutating it.
func (c FeatureFlagsConfig) IsBotsUIEnabled() bool {
	return c.botsUIEnabledWithDefault(DefaultBotsUIEnabled)
}

func (c FeatureFlagsConfig) botsUIEnabledWithDefault(defaultEnabled bool) bool {
	if c.BotsUI == nil {
		return defaultEnabled
	}
	return *c.BotsUI
}

// IsCodeCloudEnabled resolves ASTONISH_CODE_CLOUD, then the YAML override,
// then the rollout default. An unparsable env value is ignored.
func (c FeatureFlagsConfig) IsCodeCloudEnabled() bool {
	return c.codeCloudEnabledWithDefault(os.Getenv(EnvCodeCloud), DefaultCodeCloudEnabled)
}

func (c FeatureFlagsConfig) codeCloudEnabledWithDefault(env string, defaultEnabled bool) bool {
	if v, err := strconv.ParseBool(strings.TrimSpace(env)); err == nil {
		return v
	}
	if c.CodeCloud == nil {
		return defaultEnabled
	}
	return *c.CodeCloud
}
