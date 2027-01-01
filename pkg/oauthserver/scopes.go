package oauthserver

import "fmt"

const (
	// ScopeToolExecute grants access to the protected MCP endpoint.
	ScopeToolExecute = "tool:execute"
	// ScopeA2A grants access to the inbound A2A protocol endpoint.
	ScopeA2A = "a2a"
	// ScopeChat grants access to the conversational chat capability.
	ScopeChat = "chat"
	// ScopeChatTools lets the agent of a chat turn run its tools for the
	// caller. It grants no access to the MCP endpoint (that is tool:execute).
	ScopeChatTools = "chat:tools"
	// ScopeApps grants access to the Apps API (/api/apps). Data sources that
	// run tools also need chat:tools.
	ScopeApps = "apps"
	// ScopeBots grants access to the Bots API (/api/studio/bots), the Bot's
	// computer (/api/browser/vnc) and Bot chat turns.
	ScopeBots = "bots"
	// ScopeCode grants access to Code Cloud (/api/code) and Code Cloud
	// sessions, including a shell in their containers where the project's
	// secrets are available. GitHub connections and secrets (declarations
	// and values) are managed in the browser only.
	ScopeCode = "code"
)

// ScopeDefinition is a capability administrators can grant to an OAuth client.
type ScopeDefinition struct {
	Value       string `json:"value"`
	Label       string `json:"label"`
	Description string `json:"description"`
}

var capabilityScopes = []ScopeDefinition{
	{Value: ScopeToolExecute, Label: "MCP access", Description: "Allows access to the protected MCP tool endpoint."},
	{Value: ScopeA2A, Label: "A2A access", Description: "Allows access to the inbound A2A protocol endpoint."},
	{Value: ScopeChat, Label: "Chat access", Description: "Allows conversational access to Astonish chat."},
	{Value: ScopeChatTools, Label: "Chat tools", Description: "Allows the agent to use tools in chat turns. Does not grant MCP access."},
	{Value: ScopeApps, Label: "Apps access", Description: "Lets the client list, run, edit and share your Apps, including app data sources that call public HTTP APIs. Data sources that run tools or use stored credentials also need Chat tools."},
	{Value: ScopeBots, Label: "Bots access", Description: "Lets the client create and run your Bots, their computer and routines. Bot tools also need Chat tools."},
	{Value: ScopeCode, Label: "Code Cloud access", Description: "Lets the client use your Code Cloud projects and sessions, including a shell in their containers where the project's secrets are available. GitHub connections and secrets are managed in the browser only."},
}

// ScopeDefinitions returns the supported client-grant catalog in display and
// token-claim order.
func ScopeDefinitions() []ScopeDefinition {
	return append([]ScopeDefinition(nil), capabilityScopes...)
}

func normalizeClientScopes(scopes []string) ([]string, error) {
	selected := make(map[string]bool, len(scopes))
	for _, scope := range scopes {
		if !isCapabilityScope(scope) {
			return nil, fmt.Errorf("unsupported OAuth permission %q", scope)
		}
		selected[scope] = true
	}
	if len(selected) == 0 {
		return nil, fmt.Errorf("at least one OAuth permission is required")
	}
	out := make([]string, 0, len(selected))
	for _, definition := range capabilityScopes {
		if selected[definition.Value] {
			out = append(out, definition.Value)
		}
	}
	return out, nil
}

func isCapabilityScope(scope string) bool {
	for _, definition := range capabilityScopes {
		if definition.Value == scope {
			return true
		}
	}
	return false
}
