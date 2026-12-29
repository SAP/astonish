package service

import (
	"github.com/SAP/astonish/pkg/plugins"
	"github.com/SAP/astonish/pkg/store"
)

// OAuthVariablePrefix prefixes the enablement variable that records which
// personal credential holds a plugin MCP server's OAuth tokens.
const OAuthVariablePrefix = "oauth:"

// OAuthVariable returns the enablement variable name for one server's OAuth
// credential reference ("oauth:<server>").
func OAuthVariable(server string) string { return OAuthVariablePrefix + server }

// OAuthURLVariablePrefix prefixes the enablement variable recording the
// remote server URL a sign-in was granted for.
const OAuthURLVariablePrefix = "oauth-url:"

// OAuthURLVariable returns the enablement variable name holding the server
// URL bound to server's sign-in ("oauth-url:<server>").
func OAuthURLVariable(server string) string { return OAuthURLVariablePrefix + server }

// OAuthConnected reports whether en holds a sign-in for s that was granted
// for s's current URL. A plugin update that moves the server to another URL
// invalidates the connection, so the token is never sent to the new host.
// A sign-in without a URL binding (recorded before binding existed) counts
// as missing, so the user signs in again rather than the token following an
// unverified URL. URL changes are also held for admin review by
// ExecFingerprint.
func OAuthConnected(s plugins.MCPServerSpec, en *store.PluginEnablement) bool {
	if en == nil || en.Variables[OAuthVariable(s.Name)] == "" {
		return false
	}
	return en.Variables[OAuthURLVariable(s.Name)] == s.URL
}

// OAuthClientsFor returns the plugin OAuth client config store of a scope
// (nil when unavailable).
func OAuthClientsFor(svc *store.Services, scope store.PluginScope) store.PluginOAuthClientStore {
	if svc == nil {
		return nil
	}
	switch scope {
	case store.PluginScopePlatform:
		return svc.PlatformPluginOAuthClients
	case store.PluginScopeOrg:
		return svc.OrgPluginOAuthClients
	}
	return nil
}

// IsOAuthServer reports whether s is a remote MCP server that needs OAuth
// sign-in and declares no other headers (the only OAuth shape supported).
func IsOAuthServer(s plugins.MCPServerSpec) bool {
	if !s.NeedsOAuth || s.HasHeaders || s.URL == "" {
		return false
	}
	return s.Transport == plugins.TransportStreamableHTTP || s.Transport == plugins.TransportSSE
}

// OAuthServers returns p's remote MCP servers that need OAuth sign-in and
// declare no other headers, in declaration order.
func OAuthServers(p plugins.Plugin) []plugins.MCPServerSpec {
	var out []plugins.MCPServerSpec
	for _, s := range p.MCPServers {
		if IsOAuthServer(s) {
			out = append(out, s)
		}
	}
	return out
}
