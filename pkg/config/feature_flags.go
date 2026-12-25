package config

import (
	"os"
	"strconv"
	"strings"
)

// DefaultCodeCloudEnabled is the rollout default for Astonish Code Cloud
// (Studio's Code area, /api/code/* and its daemon loops). Off until it is
// released; operators opt in with feature_flags.code_cloud or
// ASTONISH_CODE_CLOUD.
const DefaultCodeCloudEnabled = false

// EnvCodeCloud overrides feature_flags.code_cloud ("1"/"true" or "0"/"false").
const EnvCodeCloud = "ASTONISH_CODE_CLOUD"

// FeatureFlagsConfig contains installation-wide presentation flags, not runtime policy.
type FeatureFlagsConfig struct {
	CodeCloud *bool `yaml:"code_cloud,omitempty" json:"code_cloud,omitempty"`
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
