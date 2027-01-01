package execution

import "fmt"

// Capability is a typed execution permission. OAuth scope strings are mapped to
// these values by protocol adapters rather than being consumed by tools directly.
type Capability string

const (
	CapabilityA2A         Capability = "a2a"
	CapabilityChat        Capability = "chat"
	CapabilityMemoryRead  Capability = "memory:read"
	CapabilityMemoryWrite Capability = "memory:write"
	CapabilityIntegration Capability = "integration:use"
	CapabilityToolExecute Capability = "tool:execute"
	// CapabilityChatTools lets the agent of a chat turn run its own tools
	// for the caller. Unlike tool:execute it grants no MCP endpoint access.
	CapabilityChatTools Capability = "chat:tools"
	// CapabilityApps lets OAuth clients list, run, edit and share Apps
	// (/api/apps). It grants no tool use by itself: data sources that run
	// MCP tools or A2A agents also need tool permission.
	CapabilityApps Capability = "apps"
	// CapabilityBots lets OAuth clients create and run the user's Bots,
	// their computer (browser) and routines (/api/studio/bots,
	// /api/browser/vnc and Bot chat turns). Bot tools also need chat:tools.
	CapabilityBots Capability = "bots"
	// CapabilityCode lets OAuth clients use the user's Code Cloud projects
	// and sessions (/api/code and Code Cloud sessions on the generic Studio
	// session routes and chat turns), including a shell in their containers
	// where the project's secrets are available. GitHub connections and
	// secrets (declarations and values) are managed in the browser only.
	CapabilityCode Capability = "code"
)

// Authorizer makes a capability decision for a principal at the execution
// boundary. Implementations may incorporate live membership and policy checks.
type Authorizer interface {
	Authorize(Principal, Capability) error
}

// CapabilityAuthorizer is the baseline fail-closed authorizer. It is deliberately
// conservative for service identities: they can never access personal memory.
type CapabilityAuthorizer struct{}

// Authorize checks authentication, tenant completeness, identity constraints,
// and scope grants. Legacy platform and linked-channel users use their active
// membership-derived role until OAuth scopes replace the legacy JWT model.
func (CapabilityAuthorizer) Authorize(principal Principal, capability Capability) error {
	if err := principal.Validate(); err != nil {
		return err
	}
	if principal.Kind == PrincipalKindService && (capability == CapabilityMemoryRead || capability == CapabilityMemoryWrite) {
		return fmt.Errorf("service principals cannot access personal memory")
	}
	if (principal.Authentication == AuthMethodOAuth || principal.Authentication == AuthMethodBotMandate) && !principal.HasScope(string(capability)) {
		return fmt.Errorf("principal lacks required scope %q", capability)
	}
	return nil
}

// AuthorizeAgentToolUse decides whether the agent may run a tool for the
// principal. tool:execute always allows it. chat:tools allows it on every
// surface except MCP: it is the narrower grant first-party chat clients
// hold, and must never open the MCP tool endpoint.
func (a CapabilityAuthorizer) AuthorizeAgentToolUse(principal Principal) error {
	err := a.Authorize(principal, CapabilityToolExecute)
	if err == nil || principal.Surface == SurfaceMCP {
		return err
	}
	if a.Authorize(principal, CapabilityChatTools) == nil {
		return nil
	}
	return err
}
