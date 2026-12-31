package execution

import "testing"

func TestCapabilityAuthorizerRejectsServicePersonalMemory(t *testing.T) {
	t.Parallel()

	principal := Principal{
		Kind:           PrincipalKindService,
		Authentication: AuthMethodOAuth,
		Surface:        SurfaceMCP,
		ClientID:       "workload-1",
		OrgSlug:        "org-1",
		TeamSlug:       "team-1",
		Scopes:         []string{string(CapabilityMemoryRead)},
		Authenticated:  true,
	}
	if err := (CapabilityAuthorizer{}).Authorize(principal, CapabilityMemoryRead); err == nil {
		t.Fatal("Authorize() allowed a service principal to read personal memory")
	}
}

func TestCapabilityAuthorizerRequiresOAuthScope(t *testing.T) {
	t.Parallel()

	principal := Principal{
		Kind:           PrincipalKindUser,
		Authentication: AuthMethodOAuth,
		Surface:        SurfaceMCP,
		Subject:        "user-1",
		OrgSlug:        "org-1",
		TeamSlug:       "team-1",
		Authenticated:  true,
	}
	if err := (CapabilityAuthorizer{}).Authorize(principal, CapabilityChat); err == nil {
		t.Fatal("Authorize() allowed an OAuth principal without chat scope")
	}
}

func TestAuthorizeAgentToolUse(t *testing.T) {
	t.Parallel()

	base := Principal{Kind: PrincipalKindUser, Authentication: AuthMethodOAuth, Subject: "user-1", OrgSlug: "org-1", TeamSlug: "team-1", Authenticated: true}
	for _, tc := range []struct {
		name    string
		surface Surface
		scopes  []string
		allowed bool
	}{
		{"studio with tool:execute", SurfaceStudio, []string{"chat", "tool:execute"}, true},
		{"studio with chat:tools", SurfaceStudio, []string{"chat", "chat:tools"}, true},
		{"studio chat only", SurfaceStudio, []string{"chat"}, false},
		{"mcp with tool:execute", SurfaceMCP, []string{"tool:execute"}, true},
		// chat:tools must never open MCP tool execution.
		{"mcp with chat:tools only", SurfaceMCP, []string{"chat", "chat:tools"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := base
			p.Surface, p.Scopes = tc.surface, tc.scopes
			err := (CapabilityAuthorizer{}).AuthorizeAgentToolUse(p)
			if (err == nil) != tc.allowed {
				t.Fatalf("allowed = %v, want %v (err %v)", err == nil, tc.allowed, err)
			}
		})
	}
	// Non-OAuth principals (platform sessions) keep their existing policy.
	p := base
	p.Authentication, p.Surface = AuthMethodPlatformJWT, SurfaceStudio
	if err := (CapabilityAuthorizer{}).AuthorizeAgentToolUse(p); err != nil {
		t.Fatalf("platform session: %v", err)
	}
}

func TestAuthorizeApps(t *testing.T) {
	t.Parallel()

	p := Principal{Kind: PrincipalKindUser, Authentication: AuthMethodOAuth, Surface: SurfaceStudio, Subject: "user-1", OrgSlug: "org-1", TeamSlug: "team-1", Authenticated: true}
	p.Scopes = []string{"chat", "apps"}
	if err := (CapabilityAuthorizer{}).Authorize(p, CapabilityApps); err != nil {
		t.Fatalf("Authorize(apps) with apps scope: %v", err)
	}
	p.Scopes = []string{"chat", "chat:tools"}
	if err := (CapabilityAuthorizer{}).Authorize(p, CapabilityApps); err == nil {
		t.Fatal("Authorize(apps) allowed an OAuth principal without apps scope")
	}
}
