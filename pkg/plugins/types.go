// Package plugins implements the client side of the Agent Plugins
// specification (agent-plugins.org) plus adapters for the Codex, Copilot and
// Claude marketplace/manifest formats. Shared types live here; behaviour lives
// in the spec, catalog, manifest, fetch and pkgarchive subpackages.
package plugins

import (
	"fmt"
	"strings"
)

// ManifestFormat identifies which manifest flavour a plugin was loaded from.
type ManifestFormat string

const (
	// FormatAgentPlugins is a root plugin.json carrying an Agent Plugins $schema.
	FormatAgentPlugins ManifestFormat = "agent-plugins"
	// FormatCodex is .codex-plugin/plugin.json.
	FormatCodex ManifestFormat = "codex"
	// FormatClaude is .claude-plugin/plugin.json.
	FormatClaude ManifestFormat = "claude"
	// FormatCopilotLegacy is a root plugin.json without $schema.
	FormatCopilotLegacy ManifestFormat = "copilot"
)

// CatalogFormat identifies a marketplace catalog flavour.
type CatalogFormat string

const (
	CatalogCodex   CatalogFormat = "codex"
	CatalogCopilot CatalogFormat = "copilot"
	CatalogClaude  CatalogFormat = "claude"
)

// CatalogPath returns the repository-relative path of the catalog file for f.
func CatalogPath(f CatalogFormat) string {
	switch f {
	case CatalogCodex:
		return ".agents/plugins/marketplace.json"
	case CatalogCopilot:
		return ".github/plugin/marketplace.json"
	case CatalogClaude:
		return ".claude-plugin/marketplace.json"
	}
	return ""
}

// SourceKind says where a catalog entry's plugin content lives.
type SourceKind string

const (
	// SourceLocal is a directory inside the marketplace repository.
	SourceLocal SourceKind = "local"
	// SourceGitHub is a (sub)directory of another github.com repository.
	SourceGitHub SourceKind = "github"
)

// TransportKind is an MCP server transport.
type TransportKind string

const (
	TransportStdio          TransportKind = "stdio"
	TransportStreamableHTTP TransportKind = "streamable-http"
	TransportSSE            TransportKind = "sse"
)

// SourceRef locates plugin content.
type SourceRef struct {
	Kind SourceKind `json:"kind"`
	// Path is the plugin directory relative to the repository root (local
	// marketplace repo, or Repo for GitHub sources). Empty means repo root.
	Path string `json:"path,omitempty"`
	// Repo is "owner/name" for GitHub sources.
	Repo string `json:"repo,omitempty"`
	Ref  string `json:"ref,omitempty"`
	SHA  string `json:"sha,omitempty"`
}

// CatalogEntry is one plugin listed in a marketplace catalog.
type CatalogEntry struct {
	Name        string    `json:"name"`
	DisplayName string    `json:"displayName,omitempty"`
	Category    string    `json:"category,omitempty"`
	Version     string    `json:"version,omitempty"`
	Description string    `json:"description,omitempty"`
	Source      SourceRef `json:"source"`
}

// Interface is the normalised presentation metadata of a plugin.
type Interface struct {
	DisplayName      string   `json:"displayName,omitempty"`
	ShortDescription string   `json:"shortDescription,omitempty"`
	LongDescription  string   `json:"longDescription,omitempty"`
	Developer        string   `json:"developer,omitempty"`
	Category         string   `json:"category,omitempty"`
	Capabilities     []string `json:"capabilities,omitempty"`
	DefaultPrompts   []string `json:"defaultPrompts,omitempty"`
	Keywords         []string `json:"keywords,omitempty"`
	BrandColor       string   `json:"brandColor,omitempty"`
	IconDataURI      string   `json:"iconDataUri,omitempty"`
	WebsiteURL       string   `json:"websiteUrl,omitempty"`
	PrivacyURL       string   `json:"privacyUrl,omitempty"`
	TermsURL         string   `json:"termsUrl,omitempty"`
	License          string   `json:"license,omitempty"`
	Homepage         string   `json:"homepage,omitempty"`
	Repository       string   `json:"repository,omitempty"`
}

// SkillInfo describes one skill provided by a plugin.
type SkillInfo struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// RelDir is the skill directory relative to the plugin root (slash separated).
	RelDir string `json:"relDir"`
}

// MCPServerSpec is a normalised MCP server declaration.
type MCPServerSpec struct {
	Name       string            `json:"name"`
	Transport  TransportKind     `json:"transport"`
	Command    string            `json:"command,omitempty"`
	Args       []string          `json:"args,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	Cwd        string            `json:"cwd,omitempty"`
	URL        string            `json:"url,omitempty"`
	HasHeaders bool              `json:"hasHeaders,omitempty"`
	NeedsOAuth bool              `json:"needsOAuth,omitempty"`
	Variables  []string          `json:"variables,omitempty"`
	// OAuthResource is the declared OAuth protected resource (Codex
	// oauth_resource), when any.
	OAuthResource string `json:"oauthResource,omitempty"`
	// OAuthScopes are the scopes declared in the server's oauth object.
	OAuthScopes []string `json:"oauthScopes,omitempty"`
	// SignInDetected is set when the manifest did not declare OAuth but the
	// server answered an unauthenticated MCP initialize with a 401 Bearer
	// challenge; NeedsOAuth is then true as well.
	SignInDetected bool `json:"signInDetected,omitempty"`
}

// Plugin is the normalised result of loading a plugin directory.
type Plugin struct {
	Name            string          `json:"name"`
	Version         string          `json:"version,omitempty"`
	Format          ManifestFormat  `json:"format"`
	Interface       Interface       `json:"interface"`
	Skills          []SkillInfo     `json:"skills,omitempty"`
	MCPServers      []MCPServerSpec `json:"mcpServers,omitempty"`
	Unsupported     []string        `json:"unsupported,omitempty"`
	Warnings        []string        `json:"warnings,omitempty"`
	ExecFingerprint string          `json:"execFingerprint"`
}

// PluginKey returns the stable key "name@marketplace".
func PluginKey(name, marketplace string) string {
	return name + "@" + marketplace
}

// ParsePluginKey splits a key produced by PluginKey.
func ParsePluginKey(key string) (name, marketplace string, err error) {
	i := strings.LastIndex(key, "@")
	if i <= 0 || i == len(key)-1 {
		return "", "", fmt.Errorf("invalid plugin key %q: want name@marketplace", key)
	}
	return key[:i], key[i+1:], nil
}
