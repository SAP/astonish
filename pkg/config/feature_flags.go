package config

// DefaultBotsUIEnabled is the rollout default for Studio's Bots entry points.
// Changing this constant enables the UI by default without overriding explicit YAML values.
const DefaultBotsUIEnabled = false

// FeatureFlagsConfig contains installation-wide presentation flags, not runtime policy.
type FeatureFlagsConfig struct {
	BotsUI *bool `yaml:"bots_ui,omitempty" json:"bots_ui,omitempty"`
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
