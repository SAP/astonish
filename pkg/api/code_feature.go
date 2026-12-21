package api

import "github.com/SAP/astonish/pkg/config"

// codeCloudEnabledFn resolves the Code Cloud feature flag (config.yaml
// feature_flags.code_cloud or ASTONISH_CODE_CLOUD; off by default).
// Replaceable in tests.
var codeCloudEnabledFn = func() bool {
	cfg, err := config.LoadAppConfig()
	if err != nil || cfg == nil {
		return config.FeatureFlagsConfig{}.IsCodeCloudEnabled()
	}
	return cfg.Features.IsCodeCloudEnabled()
}

// CodeCloudEnabled reports whether Astonish Code Cloud is enabled for this
// installation: its routes, preview hosts and daemon loops exist only then.
func CodeCloudEnabled() bool { return codeCloudEnabledFn() }
