package engine

import (
	"errors"
	"os"
	"sort"
	"strings"

	"github.com/SAP/astonish/pkg/config"
)

// ConfigSummary is a read-only, secret-free view of the shared Astonish
// configuration (the same config.yaml `astonish code` uses).
type ConfigSummary struct {
	ConfigDir       string   `json:"configDir"`
	ConfigFile      string   `json:"configFile"`
	ConfigExists    bool     `json:"configExists"`
	DefaultProvider string   `json:"defaultProvider"`
	DefaultModel    string   `json:"defaultModel"`
	Configured      bool     `json:"configured"`
	Providers       []string `json:"providers"`
	// NeedsSetup is true when no usable default model is configured: the
	// app opens its guided setup.
	NeedsSetup bool `json:"needsSetup"`
	// DefaultProviderType is the type of the default provider ("" if none).
	DefaultProviderType string `json:"defaultProviderType"`
}

// LoadConfigSummary resolves and summarizes the shared config. base == ""
// uses the user's real config directory.
func LoadConfigSummary(base string) (ConfigSummary, error) {
	dir, err := config.ConfigDirFromBase(base)
	if err != nil {
		return ConfigSummary{}, err
	}
	file, err := config.ConfigPathFromBase(base)
	if err != nil {
		return ConfigSummary{}, err
	}
	s := ConfigSummary{ConfigDir: dir, ConfigFile: file, Providers: []string{}}
	if _, err := os.Stat(file); err == nil {
		s.ConfigExists = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return s, errors.New("cannot read the Astonish configuration file")
	}
	cfg, err := config.LoadAppConfigFromBase(base)
	if err != nil {
		return s, errors.New("the Astonish configuration file could not be parsed")
	}
	for name := range cfg.Providers {
		s.Providers = append(s.Providers, name)
	}
	sort.Strings(s.Providers)
	s.DefaultProvider = strings.TrimSpace(cfg.General.DefaultProvider)
	s.DefaultModel = strings.TrimSpace(cfg.General.DefaultModel)
	if s.DefaultProvider != "" {
		var inst config.ProviderConfig
		inst, s.Configured = cfg.Providers[s.DefaultProvider]
		if s.Configured {
			s.DefaultProviderType = config.GetProviderType(s.DefaultProvider, inst)
		}
	}
	s.NeedsSetup = !s.Configured
	return s, nil
}
