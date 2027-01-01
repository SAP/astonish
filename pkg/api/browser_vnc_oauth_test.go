package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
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

// An OAuth principal may open only its own Bot and Code Cloud computers
// through the VNC proxy; a cookie session is unaffected.
func TestVNCOAuthOnlyBotSessions(t *testing.T) {
	fix := newOwnershipFixture(t)
	original := vncBotSession
	t.Cleanup(func() { vncBotSession = original })

	// A chat session (neither Bot nor Code Cloud) is refused to OAuth, before
	// any dial.
	vncBotSession = func(context.Context, string) bool { return false }
	req := withOAuthPrincipal(t, withSandboxRegistry(fix.ownerReq, fix.registry), "chat", "bots")
	req = mux.SetURLVars(req, map[string]string{"container": "astonish-session-owner", "path": "vnc.html"})
	rec := httptest.NewRecorder()
	BrowserVNCProxyHandler(rec, req)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "this sign-in may open only its own Bot and Code Cloud computers") {
		t.Fatalf("non-Bot session: status=%d body=%s", rec.Code, rec.Body.String())
	}

	// The same session as a Bot session passes the gate.
	var asked string
	vncBotSession = func(_ context.Context, id string) bool { asked = id; return true }
	rec = httptest.NewRecorder()
	if !vncOAuthSessionGate(rec, req, "chat-owner") || asked != "chat-owner" {
		t.Fatalf("Bot session refused: asked=%q status=%d", asked, rec.Code)
	}

	// A cookie session (no OAuth principal) never consults the Bot check.
	vncBotSession = func(context.Context, string) bool { t.Fatal("cookie request consulted the Bot gate"); return false }
	rec = httptest.NewRecorder()
	if !vncOAuthSessionGate(rec, withSandboxRegistry(fix.ownerReq, fix.registry), "chat-owner") {
		t.Fatal("cookie session refused")
	}
}

// Without stubs, the real Bot lookup fails closed for a session that is no
// Bot's.
func TestVNCOAuthRealLookupFailsClosed(t *testing.T) {
	fix := newOwnershipFixture(t)
	req := withOAuthPrincipal(t, withSandboxRegistry(fix.ownerReq, fix.registry), "bots")
	rec := httptest.NewRecorder()
	if vncOAuthSessionGate(rec, req, "chat-owner") || rec.Code != http.StatusForbidden {
		t.Fatalf("non-Bot session passed: status=%d", rec.Code)
	}
}

// With the real Bot stores, user B's OAuth token cannot open user A's Bot
// computer (personal or team Bot); A's own token can.
func TestVNCOAuthRealBotOwnerOnly(t *testing.T) {
	f := newBotFixture(t)
	personal := f.newBot(store.BotScopePersonal, "Mine", false, nil)
	team := f.newBot(store.BotScopeTeam, "Team bot", false, nil)
	as := func(user string) *http.Request {
		r := f.request(user)
		ctx, err := execution.WithPrincipal(r.Context(), execution.Principal{
			Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodOAuth, Surface: execution.SurfaceStudio,
			Subject: user, OrgSlug: "bots", TeamSlug: "general", Scopes: []string{"chat", "bots"}, Authenticated: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		return r.WithContext(ctx)
	}
	for _, bt := range []*botTeam{personal, team} {
		rec := httptest.NewRecorder()
		if vncOAuthSessionGate(rec, as(f.other), bt.bot.SessionID) || rec.Code != http.StatusForbidden {
			t.Fatalf("%s: another user opened the Bot computer: status=%d", bt.bot.Name, rec.Code)
		}
		rec = httptest.NewRecorder()
		if !vncOAuthSessionGate(rec, as(f.user), bt.bot.SessionID) {
			t.Fatalf("%s: the owner was refused: status=%d body=%s", bt.bot.Name, rec.Code, rec.Body.String())
		}
	}
}

// An OAuth principal opens its own Code Cloud session's computer with the
// code scope; a bots-only token is told it needs code, another user's or an
// unknown session is refused, and a Bot session still needs bots.
func TestVNCOAuthCodeSessionNeedsCode(t *testing.T) {
	original := vncBotSession
	t.Cleanup(func() { vncBotSession = original })
	vncBotSession = func(_ context.Context, id string) bool { return id == "bot-owner" }
	sessions := &memSessionStore{metas: map[string]*store.SessionMeta{
		"cloud-owner": {ID: "cloud-owner", UserID: "user-owner", AppName: CodeCloudAppName},
		"cloud-mate":  {ID: "cloud-mate", UserID: "user-mate", AppName: CodeCloudAppName},
		"chat-owner":  {ID: "chat-owner", UserID: "user-owner", AppName: "astonish"},
	}}
	base := platformSandboxRequest(t, "user-owner", "member", sessions)
	as := func(scopes ...string) *http.Request { return withOAuthPrincipal(t, base, scopes...) }

	rec := httptest.NewRecorder()
	if !vncOAuthSessionGate(rec, as("code"), "cloud-owner") {
		t.Fatalf("own Code Cloud session with code refused: status=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	if vncOAuthSessionGate(rec, as("chat", "bots"), "cloud-owner") || rec.Code != http.StatusForbidden ||
		!strings.Contains(rec.Body.String(), `"error":"insufficient_scope"`) || !strings.Contains(rec.Body.String(), `"scope":"code"`) {
		t.Fatalf("bots-only token on a Code Cloud session: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("WWW-Authenticate"); got != `Bearer error="insufficient_scope", scope="code"` {
		t.Fatalf("WWW-Authenticate = %q", got)
	}

	for _, id := range []string{"cloud-mate", "unknown-session", "chat-owner"} {
		rec = httptest.NewRecorder()
		if vncOAuthSessionGate(rec, as("chat", "bots", "code"), id) || rec.Code != http.StatusForbidden ||
			!strings.Contains(rec.Body.String(), "this sign-in may open only its own Bot and Code Cloud computers") {
			t.Fatalf("%s: status=%d body=%s", id, rec.Code, rec.Body.String())
		}
	}

	rec = httptest.NewRecorder()
	if vncOAuthSessionGate(rec, as("code"), "bot-owner") || rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"scope":"bots"`) {
		t.Fatalf("code-only token on a Bot session: status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	if !vncOAuthSessionGate(rec, as("bots"), "bot-owner") {
		t.Fatalf("Bot session with bots refused: status=%d", rec.Code)
	}
}
