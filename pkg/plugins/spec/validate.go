// Package spec implements Agent Plugins manifest and MCP validation. The
// closed-schema rules are hand coded; the official JSON schemas are embedded
// for reference and are never fetched at runtime.
package spec

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/SAP/astonish/pkg/plugins"
)

// Schemas holds the bundled plugin schemas (schemas/<version>/plugin.schema.json).
//
//go:embed schemas
var Schemas embed.FS

const (
	schemaPrefix = "https://agent-plugins.org/schemas/"
	// PluginSchema100 is the 1.0.0 plugin manifest schema URL.
	PluginSchema100 = schemaPrefix + "1.0.0/plugin.schema.json"
	// PluginSchema110 is the 1.1.0 plugin manifest schema URL.
	PluginSchema110 = schemaPrefix + "1.1.0/plugin.schema.json"
	// MCPSchema100 is the 1.0.0 MCP schema URL.
	MCPSchema100 = schemaPrefix + "1.0.0/mcp.schema.json"
	// MCPSchema110 is the 1.1.0 MCP schema URL.
	MCPSchema110 = schemaPrefix + "1.1.0/mcp.schema.json"
)

// SupportedVersions lists the bundled spec versions.
var SupportedVersions = []string{"1.0.0", "1.1.0"}

// SchemaJSON returns the embedded plugin schema for version.
func SchemaJSON(version string) ([]byte, error) {
	b, err := Schemas.ReadFile("schemas/" + version + "/plugin.schema.json")
	if err != nil {
		return nil, fmt.Errorf("no bundled plugin schema for version %q: %w", version, err)
	}
	return b, nil
}

// SchemaVersionFromURL returns the version for a known plugin or MCP schema
// URL, or "" if the URL is not recognised.
func SchemaVersionFromURL(u, kind string) string {
	for _, v := range SupportedVersions {
		if u == schemaPrefix+v+"/"+kind+".schema.json" {
			return v
		}
	}
	return ""
}

var (
	nameStart = regexp.MustCompile(`^[a-z0-9]`)
	nameBad   = regexp.MustCompile(`[^a-z0-9.-]|[.-]$|--|[.][.]`)
)

// ValidName reports whether name satisfies the Agent Plugins name rule.
func ValidName(name string) bool {
	if len(name) < 1 || len(name) > 64 {
		return false
	}
	return nameStart.MatchString(name) && !nameBad.MatchString(name)
}

// Author is the manifest author object.
type Author struct {
	Name  string `json:"name,omitempty"`
	Email string `json:"email,omitempty"`
	URL   string `json:"url,omitempty"`
}

// AgentManifest is a validated Agent Plugins plugin.json.
type AgentManifest struct {
	Schema            string                     `json:"$schema"`
	SchemaVersion     string                     `json:"-"`
	Name              string                     `json:"name"`
	DisplayName       string                     `json:"displayName,omitempty"`
	Version           string                     `json:"version,omitempty"`
	Description       string                     `json:"description,omitempty"`
	Author            *Author                    `json:"author,omitempty"`
	Homepage          string                     `json:"homepage,omitempty"`
	Repository        string                     `json:"repository,omitempty"`
	License           string                     `json:"license,omitempty"`
	PrivacyPolicyURL  string                     `json:"privacyPolicyUrl,omitempty"`
	TermsOfServiceURL string                     `json:"termsOfServiceUrl,omitempty"`
	Keywords          []string                   `json:"keywords,omitempty"`
	Extensions        map[string]json.RawMessage `json:"extensions,omitempty"`
}

var manifestFields = map[string]map[string]bool{
	"1.0.0": setOf("$schema", "name", "version", "description", "author", "homepage", "repository", "license", "privacyPolicyUrl", "keywords", "extensions"),
	"1.1.0": setOf("$schema", "name", "displayName", "version", "description", "author", "homepage", "repository", "license", "privacyPolicyUrl", "termsOfServiceUrl", "keywords", "extensions"),
}

func setOf(xs ...string) map[string]bool {
	m := make(map[string]bool, len(xs))
	for _, x := range xs {
		m[x] = true
	}
	return m
}

// ValidateAgentManifest validates an Agent Plugins plugin.json. Unknown
// top-level fields are reported as warnings; every other violation is fatal.
func ValidateAgentManifest(raw []byte) (*AgentManifest, []string, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, nil, fmt.Errorf("plugin.json: invalid JSON object: %w", err)
	}
	var schemaURL string
	if err := unmarshalField(top, "$schema", &schemaURL); err != nil {
		return nil, nil, err
	}
	version := SchemaVersionFromURL(schemaURL, "plugin")
	if version == "" {
		return nil, nil, fmt.Errorf("plugin.json: unsupported $schema %q", schemaURL)
	}
	var warnings []string
	allowed := manifestFields[version]
	keys := make([]string, 0, len(top))
	for k := range top {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !allowed[k] {
			warnings = append(warnings, fmt.Sprintf("plugin.json: unknown field %q ignored", k))
			delete(top, k)
		}
	}

	m := &AgentManifest{Schema: schemaURL, SchemaVersion: version}
	strFields := []struct {
		key string
		dst *string
	}{
		{"name", &m.Name}, {"displayName", &m.DisplayName}, {"version", &m.Version},
		{"description", &m.Description}, {"homepage", &m.Homepage}, {"repository", &m.Repository},
		{"license", &m.License}, {"privacyPolicyUrl", &m.PrivacyPolicyURL}, {"termsOfServiceUrl", &m.TermsOfServiceURL},
	}
	for _, f := range strFields {
		if err := unmarshalField(top, f.key, f.dst); err != nil {
			return nil, warnings, err
		}
	}
	if !ValidName(m.Name) {
		return nil, warnings, fmt.Errorf("plugin.json: invalid plugin name %q", m.Name)
	}
	if err := unmarshalField(top, "keywords", &m.Keywords); err != nil {
		return nil, warnings, err
	}
	if err := unmarshalField(top, "extensions", &m.Extensions); err != nil {
		return nil, warnings, err
	}
	if rawAuthor, ok := top["author"]; ok {
		var am map[string]json.RawMessage
		if err := json.Unmarshal(rawAuthor, &am); err != nil {
			return nil, warnings, fmt.Errorf("plugin.json: author must be an object: %w", err)
		}
		for k := range am {
			if k != "name" && k != "email" && k != "url" {
				return nil, warnings, fmt.Errorf("plugin.json: author has unknown field %q", k)
			}
		}
		var a Author
		if err := json.Unmarshal(rawAuthor, &a); err != nil {
			return nil, warnings, fmt.Errorf("plugin.json: author fields must be strings: %w", err)
		}
		m.Author = &a
	}
	return m, warnings, nil
}

func unmarshalField(top map[string]json.RawMessage, key string, dst any) error {
	v, ok := top[key]
	if !ok {
		return nil
	}
	if err := json.Unmarshal(v, dst); err != nil {
		return fmt.Errorf("plugin.json: field %q has wrong type: %w", key, err)
	}
	return nil
}

// rawServer is the union of server fields across formats.
type rawServer struct {
	Type              string            `json:"type"`
	Command           string            `json:"command"`
	Args              []string          `json:"args"`
	Env               map[string]string `json:"env"`
	Cwd               string            `json:"cwd"`
	URL               string            `json:"url"`
	Headers           json.RawMessage   `json:"headers"`
	EnvVars           []string          `json:"env_vars"`
	OAuthResource     string            `json:"oauth_resource"`
	BearerTokenEnvVar string            `json:"bearer_token_env_var"`
	HTTPHeaders       json.RawMessage   `json:"http_headers"`
	EnvHTTPHeaders    json.RawMessage   `json:"env_http_headers"`
	OAuth             json.RawMessage   `json:"oauth"`
	// Scopes is the Codex top-level OAuth scope list (sibling of oauth).
	Scopes []string `json:"scopes"`
}

// ParseMCP parses an MCP declaration file. For FormatAgentPlugins the file
// must carry an Agent Plugins MCP $schema whose version equals
// pluginSchemaVersion; otherwise MCP is disabled for the plugin (nil result,
// warning, nil error). Invalid individual servers are skipped with a warning.
func ParseMCP(raw []byte, format plugins.ManifestFormat, pluginSchemaVersion string) ([]plugins.MCPServerSpec, []string, error) {
	var doc struct {
		Schema     string                     `json:"$schema"`
		MCPServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, nil, fmt.Errorf("mcp: invalid JSON: %w", err)
	}
	var warnings []string
	agent := format == plugins.FormatAgentPlugins
	if agent {
		if doc.Schema == "" {
			return nil, nil, errors.New("mcp.json: $schema is required")
		}
		v := SchemaVersionFromURL(doc.Schema, "mcp")
		if v == "" {
			return nil, nil, fmt.Errorf("mcp.json: unsupported $schema %q", doc.Schema)
		}
		if pluginSchemaVersion != "" && v != pluginSchemaVersion {
			return nil, []string{fmt.Sprintf("mcp.json: schema version %s differs from plugin manifest version %s; MCP disabled", v, pluginSchemaVersion)}, nil
		}
	}
	names := make([]string, 0, len(doc.MCPServers))
	for n := range doc.MCPServers {
		names = append(names, n)
	}
	sort.Strings(names)
	var out []plugins.MCPServerSpec
	for _, name := range names {
		var rs rawServer
		if err := json.Unmarshal(doc.MCPServers[name], &rs); err != nil {
			warnings = append(warnings, fmt.Sprintf("mcp server %q skipped: %v", name, err))
			continue
		}
		spec, err := normaliseServer(name, rs, agent)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("mcp server %q skipped: %v", name, err))
			continue
		}
		out = append(out, spec)
	}
	return out, warnings, nil
}

func hasJSON(r json.RawMessage) bool {
	s := strings.TrimSpace(string(r))
	return s != "" && s != "null" && s != "{}" && s != "[]"
}

// oauthScopes extracts declared scopes from an oauth object
// ({"scopes": [...]} or {"scope": "a b"}) plus a top-level scopes list;
// anything else yields nil.
func oauthScopes(raw json.RawMessage, top []string) []string {
	var o struct {
		Scopes []string `json:"scopes"`
		Scope  string   `json:"scope"`
	}
	if hasJSON(raw) {
		if err := json.Unmarshal(raw, &o); err != nil {
			o.Scopes, o.Scope = nil, ""
		}
	}
	var out []string
	seen := map[string]bool{}
	all := append(append(append([]string(nil), o.Scopes...), strings.Fields(o.Scope)...), top...)
	for _, s := range all {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func normaliseServer(name string, rs rawServer, agent bool) (plugins.MCPServerSpec, error) {
	spec := plugins.MCPServerSpec{Name: name}
	if name == "" {
		return spec, errors.New("empty server name")
	}
	var transport plugins.TransportKind
	switch rs.Type {
	case "stdio":
		transport = plugins.TransportStdio
	case "streamable-http":
		transport = plugins.TransportStreamableHTTP
	case "sse":
		transport = plugins.TransportSSE
	case "":
		if agent {
			return spec, errors.New("type is required")
		}
		switch {
		case rs.URL != "":
			transport = plugins.TransportStreamableHTTP
		case rs.Command != "":
			transport = plugins.TransportStdio
		default:
			return spec, errors.New("neither command nor url")
		}
	case "http", "streamableHttp", "streamable_http":
		if agent {
			return spec, fmt.Errorf("unsupported type %q", rs.Type)
		}
		transport = plugins.TransportStreamableHTTP
	case "local":
		if agent {
			return spec, fmt.Errorf("unsupported type %q", rs.Type)
		}
		transport = plugins.TransportStdio
	default:
		return spec, fmt.Errorf("unsupported type %q", rs.Type)
	}
	spec.Transport = transport
	spec.HasHeaders = hasJSON(rs.Headers) || hasJSON(rs.HTTPHeaders) || hasJSON(rs.EnvHTTPHeaders) || rs.BearerTokenEnvVar != ""
	spec.NeedsOAuth = rs.OAuthResource != "" || hasJSON(rs.OAuth)
	spec.OAuthResource = rs.OAuthResource
	spec.OAuthScopes = oauthScopes(rs.OAuth, rs.Scopes)
	if len(rs.EnvVars) > 0 {
		spec.Variables = append([]string(nil), rs.EnvVars...)
	}
	switch transport {
	case plugins.TransportStdio:
		if err := checkCommand(rs.Command, agent); err != nil {
			return spec, err
		}
		spec.Command = rs.Command
		spec.Args = rs.Args
		spec.Env = rs.Env
		spec.Cwd = rs.Cwd
		if rs.Cwd != "" && (filepath.IsAbs(rs.Cwd) || strings.HasPrefix(rs.Cwd, "/") || escapes(rs.Cwd)) {
			return spec, fmt.Errorf("cwd %q must stay inside the plugin root", rs.Cwd)
		}
	default:
		if err := checkURL(rs.URL); err != nil {
			return spec, err
		}
		spec.URL = rs.URL
	}
	return spec, nil
}

func escapes(rel string) bool {
	c := filepath.ToSlash(filepath.Clean(filepath.FromSlash(rel)))
	return c == ".." || strings.HasPrefix(c, "../")
}

func checkCommand(cmd string, strict bool) error {
	if cmd == "" {
		return errors.New("stdio server needs a command")
	}
	if strings.ContainsAny(cmd, " \t\r\n") {
		return fmt.Errorf("command %q must be a single token", cmd)
	}
	if !strict {
		return nil
	}
	if strings.HasPrefix(cmd, "./") {
		if escapes(cmd[2:]) || len(cmd) == 2 {
			return fmt.Errorf("command %q escapes the plugin root", cmd)
		}
		return nil
	}
	if strings.ContainsAny(cmd, `/\`) {
		return fmt.Errorf("command %q must be a bare name or ./relative path", cmd)
	}
	return nil
}

func checkURL(raw string) error {
	if raw == "" {
		return errors.New("remote server needs a url")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid url %q: %w", raw, err)
	}
	if !u.IsAbs() || u.Host == "" {
		return fmt.Errorf("url %q must be absolute", raw)
	}
	if u.User != nil {
		return fmt.Errorf("url %q must not contain userinfo", raw)
	}
	if u.Fragment != "" || strings.Contains(raw, "#") {
		return fmt.Errorf("url %q must not contain a fragment", raw)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !isLoopback(u.Hostname()) {
			return fmt.Errorf("url %q must use https", raw)
		}
	default:
		return fmt.Errorf("url %q must be http(s)", raw)
	}
	return nil
}

func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// ExpandPlaceholders replaces ${PLUGIN_ROOT} and ${PLUGIN_DATA} (and, for
// FormatClaude, ${CLAUDE_PLUGIN_ROOT}) in a single non-recursive pass. It must
// never be applied to commands, URLs or headers.
func ExpandPlaceholders(s, root, data string, format plugins.ManifestFormat) string {
	pairs := []string{"${PLUGIN_ROOT}", root, "${PLUGIN_DATA}", data}
	if format == plugins.FormatClaude {
		pairs = append(pairs, "${CLAUDE_PLUGIN_ROOT}", root)
	}
	return strings.NewReplacer(pairs...).Replace(s)
}

// ContainedPath joins rel onto root and verifies the result (after resolving
// symlinks of the deepest existing ancestor) stays inside root. It returns the
// resolved absolute path.
func ContainedPath(root, rel string) (string, error) {
	if rel == "" {
		rel = "."
	}
	if filepath.IsAbs(rel) || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, `\`) || filepath.VolumeName(rel) != "" {
		return "", fmt.Errorf("path %q must be relative", rel)
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resolve root %q: %w", root, err)
	}
	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return "", fmt.Errorf("resolve root %q: %w", root, err)
	}
	joined := filepath.Join(absRoot, filepath.FromSlash(rel))
	if err := within(absRoot, joined); err != nil {
		return "", fmt.Errorf("path %q: %w", rel, err)
	}
	// Resolve the deepest existing ancestor.
	existing, rest := joined, ""
	for {
		if _, err := os.Lstat(existing); err == nil {
			break
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			break
		}
		rest = filepath.Join(filepath.Base(existing), rest)
		existing = parent
	}
	resolved, err := filepath.EvalSymlinks(existing)
	if err != nil {
		return "", fmt.Errorf("path %q: resolve symlinks: %w", rel, err)
	}
	final := resolved
	if rest != "" {
		final = filepath.Join(resolved, rest)
	}
	if err := within(realRoot, final); err != nil {
		return "", fmt.Errorf("path %q: %w", rel, err)
	}
	return final, nil
}

func within(root, p string) error {
	r, err := filepath.Rel(root, p)
	if err != nil {
		return fmt.Errorf("not inside root: %w", err)
	}
	if r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) || filepath.IsAbs(r) {
		return errors.New("escapes plugin root")
	}
	return nil
}
