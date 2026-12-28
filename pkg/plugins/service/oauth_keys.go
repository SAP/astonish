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
