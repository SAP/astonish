package config

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// MCPServerConfig represents the configuration for a single MCP server
type MCPServerConfig struct {
	Command   string            `json:"command" yaml:"command"`
	Args      []string          `json:"args" yaml:"args,omitempty"`
	Env       map[string]string `json:"env" yaml:"env,omitempty"`
	Transport string            `json:"transport" yaml:"transport,omitempty"`       // "stdio" or "sse"
	URL       string            `json:"url,omitempty" yaml:"url,omitempty"`         // For SSE transport
	Enabled   *bool             `json:"enabled,omitempty" yaml:"enabled,omitempty"` // nil defaults to true
	// Bundle is set only for runtime-contributed plugin stdio servers. It is
	// never persisted: the sandbox transport materialises the package before
	// starting the command.
	Bundle *PluginBundle `json:"-" yaml:"-"`
}

// PluginBundle describes the package a plugin stdio MCP server runs from.
type PluginBundle struct {
	// Digest is the package digest ("sha256:<hex>").
	Digest string
	// Root is the in-sandbox directory the package is unpacked into.
	Root string
	// DataDir is the per-user writable plugin data directory.
	DataDir string
	// Cwd is the working directory of the server process.
	Cwd string
	// Load returns the package archive bytes (tar.gz).
	Load func(ctx context.Context) ([]byte, error)
}

// IsEnabled returns true if the server is enabled (defaults to true if not set)
func (c *MCPServerConfig) IsEnabled() bool {
	return c.Enabled == nil || *c.Enabled
}

// MCPConfig represents the entire MCP configuration
type MCPConfig struct {
	MCPServers map[string]MCPServerConfig `json:"mcpServers"`
}

// LoadMCPConfig loads the MCP configuration from the config directory.
// It merges standard web servers from config.yaml into the result so that
// the MCP manager can start them alongside custom servers. Standard server
// entries from config.yaml take precedence over same-name entries in mcp_config.json.
func LoadMCPConfig() (*MCPConfig, error) {
	cfg, err := LoadMCPConfigRaw()
	if err != nil {
		return nil, err
	}

	// Merge standard web servers from config.yaml.
	// These are stored separately so they survive mcp_config.json resets.
	mergeStandardServers(cfg)

	return cfg, nil
}

// LoadMCPConfigRaw loads the MCP configuration from mcp_config.json only,
// without merging standard web servers from config.yaml.
// Use this when you need the raw file contents (e.g. for the Settings UI Source view).
func LoadMCPConfigRaw() (*MCPConfig, error) {
	configDir, err := GetConfigDir()
	if err != nil {
		return nil, fmt.Errorf("failed to get config directory: %w", err)
	}

	mcpConfigPath := filepath.Join(configDir, "mcp_config.json")

	var config MCPConfig

	if _, err := os.Stat(mcpConfigPath); os.IsNotExist(err) {
		config.MCPServers = make(map[string]MCPServerConfig)
	} else {
		data, err := os.ReadFile(mcpConfigPath)
		if err != nil {
			return nil, fmt.Errorf("failed to read MCP config file: %w", err)
		}

		if err := json.Unmarshal(data, &config); err != nil {
			return nil, fmt.Errorf("failed to parse MCP config: %w", err)
		}

		if config.MCPServers == nil {
			config.MCPServers = make(map[string]MCPServerConfig)
		}
	}

	return &config, nil
}

// FileMCPServers returns the MCP servers declared in the local mcp_config.json
// file, WITHOUT the standard web/model servers that MergeStandardServers* injects.
//
// This is the platform-mode "base layer" for MCP servers, mirroring how
// config.LoadAppConfig() provides the base layer for providers: servers declared
// in the config file are available to Astonish Code (personal mode) AND become
// the cascade root in platform mode, where platform/org/team DB entries override
// them by name (see loadMCPConfigForRequest / loadMCPConfig).
//
// Standard servers are intentionally excluded here because platform-mode callers
// layer them separately via MergeStandardServersWithConfig using the effective
// (DB-resolved) AppConfig. Returns an empty map (never nil) on read errors so
// callers can seed a merge map unconditionally.
func FileMCPServers() map[string]MCPServerConfig {
	cfg, err := LoadMCPConfigRaw()
	if err != nil || cfg == nil || cfg.MCPServers == nil {
		return map[string]MCPServerConfig{}
	}
	// Copy so callers can freely mutate their merge map without touching the
	// loaded config. Drop any standard-server IDs — those are layered on top
	// by MergeStandardServersWithConfig, not treated as generic file servers.
	standardIDs := GetStandardServerIDs()
	out := make(map[string]MCPServerConfig, len(cfg.MCPServers))
	for name, srv := range cfg.MCPServers {
		if standardIDs[name] {
			continue
		}
		out[name] = srv
	}
	return out
}

// mergeStandardServers injects configured standard servers into the MCPConfig.
// It delegates to mergeStandardServersWithConfig using the file-based AppConfig.
func mergeStandardServers(cfg *MCPConfig) {
	mergeStandardServersWithConfig(cfg, nil)
}

// mergeStandardServersWithConfig injects configured standard servers into the MCPConfig.
// If appCfg is nil, it falls back to LoadAppConfig() (file-based config.yaml).
// Callers in platform mode should pass the request-scoped effective config so that
// team-level WebSearchTool settings are respected.
//
// Key-based servers (Tavily, Brave, Firecrawl) require an API key — resolved from
// the credential store first, then config.yaml.
// Keyless servers are always injected — they need no setup.
func mergeStandardServersWithConfig(cfg *MCPConfig, appCfg *AppConfig) {
	if appCfg == nil {
		// In platform mode, callers must pass the effective AppConfig (from DB).
		// We no longer fall back to loading file-based config.yaml here.
		// Only keyless standard servers will be injected.
		appCfg = &AppConfig{}
	}
	getter := getInstalledSecretGetter()

	// First: inject key-based servers that have credentials.
	// For web-category servers (Tavily, Brave, Firecrawl), only load the one
	// selected in General → Web Search Tool (appCfg.General.WebSearchTool).
	// Credentials can be stored for multiple providers; only the selected tool
	// is registered for the agent. That is what General settings controls.
	if appCfg != nil {
		activeWebServerID := ""
		if appCfg.General.WebSearchTool != "" {
			if parts := strings.SplitN(appCfg.General.WebSearchTool, ":", 2); len(parts) >= 1 {
				activeWebServerID = parts[0]
			}
		}

		for _, srv := range GetStandardServers() {
			if srv.Kind == "model" {
				continue
			}
			if len(srv.EnvVars) == 0 {
				continue // keyless handled below
			}

			// For web-category servers, only load the General-selected provider.
			if srv.Category == "web" && srv.ID != activeWebServerID {
				continue
			}

			// Resolve API key: credential store first, then config.yaml
			apiKey := ""
			if getter != nil {
				apiKey = getter("web_servers." + srv.ID + ".api_key")
			}
			if apiKey == "" && appCfg.WebServers != nil {
				if ws, ok := appCfg.WebServers[srv.ID]; ok {
					apiKey = ws.APIKey
				}
			}
			if apiKey == "" {
				continue
			}

			newCfg := BuildMCPServerConfig(&srv, apiKey)
			// Preserve explicit Enabled flag from existing entry (user may have disabled it)
			if existing, ok := cfg.MCPServers[srv.ID]; ok && existing.Enabled != nil {
				newCfg.Enabled = existing.Enabled
			}
			cfg.MCPServers[srv.ID] = newCfg
		}
	}

	// Second: always inject keyless servers — no config entry needed.
	// Refresh command/args but preserve any explicit Enabled flag.
	for _, srv := range GetStandardServers() {
		if srv.Kind == "model" {
			continue
		}
		if len(srv.EnvVars) > 0 {
			continue // needs API key, handled above
		}
		newCfg := BuildMCPServerConfig(&srv, "")
		if existing, ok := cfg.MCPServers[srv.ID]; ok && existing.Enabled != nil {
			newCfg.Enabled = existing.Enabled
		}
		cfg.MCPServers[srv.ID] = newCfg
	}

	// Third: drop standard web providers that are not the General selection.
	// Platform/team MCP stores may still hold every installed provider; only the
	// selected WebSearchTool should be exposed to the agent.
	filterInactiveStandardWebServers(cfg, appCfg)
}

// filterInactiveStandardWebServers removes standard web-category MCP servers that
// are not selected via General.WebSearchTool. Credentials remain installed so the
// user can switch providers in General without re-entering API keys.
//
// When WebSearchTool is empty, all standard web MCP servers are removed so the
// agent has no web-search MCP tool (General "None").
func filterInactiveStandardWebServers(cfg *MCPConfig, appCfg *AppConfig) {
	if cfg == nil || cfg.MCPServers == nil {
		return
	}
	activeWebServerID := ""
	if appCfg != nil && appCfg.General.WebSearchTool != "" {
		if parts := strings.SplitN(appCfg.General.WebSearchTool, ":", 2); len(parts) >= 1 {
			activeWebServerID = parts[0]
		}
	}
	for _, srv := range GetStandardServers() {
		if srv.Category != "web" || srv.Kind == "model" {
			continue
		}
		if activeWebServerID != "" && srv.ID == activeWebServerID {
			continue
		}
		delete(cfg.MCPServers, srv.ID)
	}
}

// MergeStandardServers is the exported version of mergeStandardServers.
// It injects configured standard servers (Tavily, Brave, Firecrawl, etc.)
// into the given MCPConfig. Call this after building an MCPConfig from
// database stores in platform mode, so that standard/embedded servers
// are visible alongside user-configured servers.
// NOTE: In platform mode, prefer MergeStandardServersWithConfig to pass
// the request-scoped effective AppConfig (with team settings applied).
func MergeStandardServers(cfg *MCPConfig) {
	mergeStandardServersWithConfig(cfg, nil)
}

// MergeStandardServersWithConfig is like MergeStandardServers but accepts an
// explicit AppConfig. In platform mode, callers should pass the effective config
// (with team settings applied) so that WebSearchTool/WebExtractTool are resolved
// from the database rather than from the on-disk config.yaml.
func MergeStandardServersWithConfig(cfg *MCPConfig, appCfg *AppConfig) {
	mergeStandardServersWithConfig(cfg, appCfg)
}

// SaveMCPConfig saves the MCP configuration to the config directory.
// Standard web servers (from config.yaml) are stripped before writing
// since they are managed separately and merged at load time.
// Exception: disabled standard servers are preserved — the user explicitly
// chose to disable them, and that choice must survive save/load cycles.
func SaveMCPConfig(config *MCPConfig) error {
	configDir, err := GetConfigDir()
	if err != nil {
		return fmt.Errorf("failed to get config directory: %w", err)
	}

	mcpConfigPath := filepath.Join(configDir, "mcp_config.json")

	// Strip standard server entries — they live in config.yaml, not here.
	// But keep any that were explicitly disabled (Enabled == false) since
	// that's a deliberate user choice we need to persist.
	filtered := &MCPConfig{
		MCPServers: make(map[string]MCPServerConfig, len(config.MCPServers)),
	}
	standardIDs := GetStandardServerIDs()
	for name, srv := range config.MCPServers {
		if !standardIDs[name] || (srv.Enabled != nil && !*srv.Enabled) {
			filtered.MCPServers[name] = srv
		}
	}

	// Marshal to JSON with indentation
	data, err := json.MarshalIndent(filtered, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal MCP config: %w", err)
	}

	// Write to file
	if err := WriteFileAtomic(mcpConfigPath, data, 0600); err != nil {
		return fmt.Errorf("failed to write MCP config file: %w", err)
	}

	return nil
}

// GetMCPConfigPath returns the path to the MCP config file
func GetMCPConfigPath() (string, error) {
	configDir, err := GetConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(configDir, "mcp_config.json"), nil
}

// SetMCPServerEnabled sets the enabled status for a specific MCP server
func SetMCPServerEnabled(serverName string, enabled bool) error {
	config, err := LoadMCPConfig()
	if err != nil {
		return fmt.Errorf("failed to load MCP config: %w", err)
	}

	server, exists := config.MCPServers[serverName]
	if !exists {
		return fmt.Errorf("server '%s' not found", serverName)
	}

	server.Enabled = &enabled
	config.MCPServers[serverName] = server

	if err := SaveMCPConfig(config); err != nil {
		return fmt.Errorf("failed to save MCP config: %w", err)
	}

	return nil
}

// GetMCPServerNames returns all server names from the config
func GetMCPServerNames() ([]string, error) {
	config, err := LoadMCPConfig()
	if err != nil {
		return nil, err
	}

	names := make([]string, 0, len(config.MCPServers))
	for name := range config.MCPServers {
		names = append(names, name)
	}
	return names, nil
}

// DeleteMCPServer removes serverName from mcp_config.json. It returns an
// error wrapping os.ErrNotExist when the server is not in the file.
func DeleteMCPServer(serverName string) error {
	cfg, err := LoadMCPConfigRaw()
	if err != nil {
		return fmt.Errorf("failed to load MCP config: %w", err)
	}
	if _, ok := cfg.MCPServers[serverName]; !ok {
		return fmt.Errorf("server '%s': %w", serverName, os.ErrNotExist)
	}
	delete(cfg.MCPServers, serverName)
	if err := SaveMCPConfig(cfg); err != nil {
		return fmt.Errorf("failed to save MCP config: %w", err)
	}
	return nil
}
