package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/gorilla/mux"
)

func withOAuthPrincipal(t *testing.T, r *http.Request, scopes ...string) *http.Request {
	t.Helper()
	ctx, err := execution.WithPrincipal(r.Context(), execution.Principal{
		Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodOAuth, Surface: execution.SurfaceStudio,
		Subject: "user-owner", OrgSlug: "acme", TeamSlug: "general", Scopes: scopes, Authenticated: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return r.WithContext(ctx)
}

// An OAuth principal may open only its own Bot computers through the VNC
// proxy; a cookie session is unaffected.
func TestVNCOAuthOnlyBotSessions(t *testing.T) {
	fix := newOwnershipFixture(t)
	original := vncBotSession
	t.Cleanup(func() { vncBotSession = original })

	// A non-Bot (Code Cloud / chat) session is refused to OAuth, before any dial.
	vncBotSession = func(context.Context, string) bool { return false }
	req := withOAuthPrincipal(t, withSandboxRegistry(fix.ownerReq, fix.registry), "chat", "bots")
	req = mux.SetURLVars(req, map[string]string{"container": "astonish-session-owner", "path": "vnc.html"})
	rec := httptest.NewRecorder()
	BrowserVNCProxyHandler(rec, req)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "this sign-in may open only Bot computers") {
		t.Fatalf("non-Bot session: status=%d body=%s", rec.Code, rec.Body.String())
	}

	// The same session as a Bot session passes the gate.
	var asked string
	vncBotSession = func(_ context.Context, id string) bool { asked = id; return true }
	rec = httptest.NewRecorder()
	if !vncOAuthBotGate(rec, req, "chat-owner") || asked != "chat-owner" {
		t.Fatalf("Bot session refused: asked=%q status=%d", asked, rec.Code)
	}

	// A cookie session (no OAuth principal) never consults the Bot check.
	vncBotSession = func(context.Context, string) bool { t.Fatal("cookie request consulted the Bot gate"); return false }
	rec = httptest.NewRecorder()
	if !vncOAuthBotGate(rec, withSandboxRegistry(fix.ownerReq, fix.registry), "chat-owner") {
		t.Fatal("cookie session refused")
	}
}

// Without stubs, the real Bot lookup fails closed for a session that is no
// Bot's.
func TestVNCOAuthRealLookupFailsClosed(t *testing.T) {
	fix := newOwnershipFixture(t)
	req := withOAuthPrincipal(t, withSandboxRegistry(fix.ownerReq, fix.registry), "bots")
	rec := httptest.NewRecorder()
	if vncOAuthBotGate(rec, req, "chat-owner") || rec.Code != http.StatusForbidden {
		t.Fatalf("non-Bot session passed: status=%d", rec.Code)
	}
}
