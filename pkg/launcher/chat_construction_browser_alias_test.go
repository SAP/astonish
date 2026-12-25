package launcher

import (
	"testing"

	"github.com/SAP/astonish/pkg/browser"
)

func TestScopedBrowserAliasesRoleToOwner(t *testing.T) {
	mgr := browser.NewManager(browser.DefaultConfig())
	if got := aliasScopedBrowserOwner(mgr, "main-session", "role-session"); got != "main-session" {
		t.Fatalf("owner = %q, want main-session", got)
	}
	if got := mgr.ResolveSessionID("role-session"); got != "main-session" {
		t.Fatalf("role session resolves to %q, want main-session", got)
	}

	plain := browser.NewManager(browser.DefaultConfig())
	for _, owner := range []string{"", "same"} {
		if got := aliasScopedBrowserOwner(plain, owner, "same"); got != "same" {
			t.Fatalf("owner %q: got %q, want the session itself", owner, got)
		}
	}
	if got := plain.ResolveSessionID("same"); got != "same" {
		t.Fatalf("no alias expected, resolved to %q", got)
	}
}
