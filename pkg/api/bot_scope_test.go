package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
)

func botScopeChatRequest(t *testing.T, body string, scopes ...string) *http.Request {
	t.Helper()
	sessions := &memSessionStore{metas: map[string]*store.SessionMeta{
		"bot-sess":   {ID: "bot-sess", UserID: "user-1", AppName: BotAppName},
		"chat-sess":  {ID: "chat-sess", UserID: "user-1", AppName: "astonish"},
		"cloud-sess": {ID: "cloud-sess", UserID: "user-1", AppName: CodeCloudAppName},
	}}
	ctx := store.WithTenantContext(context.Background(), &store.TenantContext{OrgSlug: "acme", TeamSlug: "general", UserID: "user-1"})
	ctx = WithPlatformUser(ctx, &PlatformUser{ID: "user-1", OrgSlug: "acme", TeamSlug: "general"})
	ctx = store.WithServices(ctx, &store.Services{Mode: store.ModePlatform, Sessions: sessions})
	ctx, err := execution.WithPrincipal(ctx, execution.Principal{
		Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodOAuth, Surface: execution.SurfaceStudio,
		Subject: "user-1", OrgSlug: "acme", TeamSlug: "general", Scopes: scopes, Authenticated: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return httptest.NewRequest(http.MethodPost, "/api/studio/chat", strings.NewReader(body)).WithContext(ctx)
}

// A chat-only OAuth token cannot run a Bot turn, whether the request names
// the Bot app or only the Bot's session.
func TestStudioChatBotTurnNeedsBotsScope(t *testing.T) {
	for _, body := range []string{
		`{"message":"hi","sessionId":"bot-sess","appName":"` + BotAppName + `"}`,
		`{"message":"hi","sessionId":"bot-sess"}`,
	} {
		rec := httptest.NewRecorder()
		StudioChatHandler(rec, botScopeChatRequest(t, body, "chat", "chat:tools"))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s: status=%d body=%s", body, rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("WWW-Authenticate"); got != `Bearer error="insufficient_scope", scope="bots"` {
			t.Fatalf("%s: WWW-Authenticate = %q", body, got)
		}
		if b := rec.Body.String(); !strings.Contains(b, `"error":"insufficient_scope"`) || !strings.Contains(b, `"scope":"bots"`) {
			t.Fatalf("%s: body = %s", body, b)
		}
	}
}

// The chat-turn gate (missingTurnScope) for Bots: by app name and by
// session id, only for Bot turns, and a code-only token (chat+code) is
// refused on a Bot session with scope bots.
func TestStudioChatBotTurnGateScope(t *testing.T) {
	chatOnly := botScopeChatRequest(t, "{}", "chat")
	withBots := botScopeChatRequest(t, "{}", "chat", "bots")
	withCode := botScopeChatRequest(t, "{}", "chat", "code")
	for name, tc := range map[string]struct {
		r            *http.Request
		app, session string
		want         execution.Capability
	}{
		"non-Bot session":          {chatOnly, "astonish", "chat-sess", ""},
		"new non-Bot chat":         {chatOnly, "astonish", "", ""},
		"Bot by session id":        {chatOnly, "astonish", "bot-sess", execution.CapabilityBots},
		"Bot by app name":          {chatOnly, BotAppName, "", execution.CapabilityBots},
		"Bot app, other session":   {chatOnly, BotAppName, "chat-sess", execution.CapabilityBots},
		"Bot with bots by id":      {withBots, "astonish", "bot-sess", ""},
		"Bot with bots by app":     {withBots, BotAppName, "", ""},
		"Bot session, code only":   {withCode, "astonish", "bot-sess", execution.CapabilityBots},
		"Bot app, code only":       {withCode, BotAppName, "", execution.CapabilityBots},
		"Code session, bots only":  {withBots, "astonish", "cloud-sess", execution.CapabilityCode},
		"chat session, bots token": {withBots, "astonish", "chat-sess", ""},
	} {
		if got := missingTurnScope(tc.r, tc.app, tc.session); got != tc.want {
			t.Errorf("%s: missingTurnScope = %q, want %q", name, got, tc.want)
		}
	}
}

// One table (scopedApps) drives appScope and the fail-closed set.
func TestScopedAppsTable(t *testing.T) {
	if appScope(BotAppName) != execution.CapabilityBots || appScope(CodeCloudAppName) != execution.CapabilityCode || appScope("astonish") != "" {
		t.Fatal("appScope does not follow scopedApps")
	}
	if len(scopedAppScopes) != len(scopedApps) {
		t.Fatalf("scopedAppScopes = %v", scopedAppScopes)
	}
	for i, entry := range scopedApps {
		if scopedAppScopes[i] != entry.scope {
			t.Fatalf("scopedAppScopes[%d] = %q, want %q", i, scopedAppScopes[i], entry.scope)
		}
	}
}

// A chat-only (or chat+bots) OAuth token cannot run a Code Cloud turn,
// whether the request names the Code Cloud app or only its session; an
// inconclusive session lookup fails closed.
func TestStudioChatCodeTurnNeedsCodeScope(t *testing.T) {
	for _, body := range []string{
		`{"message":"hi","sessionId":"cloud-sess","appName":"` + CodeCloudAppName + `"}`,
		`{"message":"hi","sessionId":"cloud-sess"}`,
	} {
		for _, scopes := range [][]string{{"chat", "chat:tools"}, {"chat", "chat:tools", "bots"}} {
			rec := httptest.NewRecorder()
			StudioChatHandler(rec, botScopeChatRequest(t, body, scopes...))
			if rec.Code != http.StatusForbidden {
				t.Fatalf("%s %v: status=%d body=%s", body, scopes, rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get("WWW-Authenticate"); got != `Bearer error="insufficient_scope", scope="code"` {
				t.Fatalf("%s %v: WWW-Authenticate = %q", body, scopes, got)
			}
			if b := rec.Body.String(); !strings.Contains(b, `"error":"insufficient_scope"`) || !strings.Contains(b, `"scope":"code"`) {
				t.Fatalf("%s %v: body = %s", body, scopes, b)
			}
		}
	}

	// By app name and by session id.
	chatOnly := botScopeChatRequest(t, "{}", "chat")
	withCode := botScopeChatRequest(t, "{}", "chat", "code")
	if got := missingTurnScope(chatOnly, CodeCloudAppName, ""); got != execution.CapabilityCode {
		t.Fatalf("by app name: %q", got)
	}
	if got := missingTurnScope(chatOnly, "astonish", "cloud-sess"); got != execution.CapabilityCode {
		t.Fatalf("by session id: %q", got)
	}
	if got := missingTurnScope(withCode, "astonish", "cloud-sess"); got != "" {
		t.Fatalf("with code: %q", got)
	}
	if got := missingTurnScope(withCode, "astonish", "bot-sess"); got != execution.CapabilityBots {
		t.Fatalf("Bot session with code only: %q", got)
	}
	if got := missingTurnScope(chatOnly, "astonish", "chat-sess"); got != "" {
		t.Fatalf("chat session: %q", got)
	}

	// Inconclusive lookups (no store, unknown session) fail closed for
	// OAuth: every scoped app scope is required.
	noStore := func(auth execution.AuthMethod, scopes ...string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/api/studio/chat", nil)
		if auth == "" {
			return r
		}
		ctx, err := execution.WithPrincipal(r.Context(), execution.Principal{
			Kind: execution.PrincipalKindUser, Authentication: auth, Surface: execution.SurfaceStudio,
			Subject: "user-1", OrgSlug: "acme", TeamSlug: "general", Scopes: scopes, Authenticated: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		return r.WithContext(ctx)
	}
	if got := missingTurnScope(noStore(execution.AuthMethodOAuth, "chat", "bots"), "astonish", "s1"); got != execution.CapabilityCode {
		t.Fatalf("no store, chat+bots: %q", got)
	}
	if got := missingTurnScope(botScopeChatRequest(t, "{}", "chat", "bots"), "astonish", "missing"); got != execution.CapabilityCode {
		t.Fatalf("unknown session, chat+bots: %q", got)
	}
	for name, r := range map[string]*http.Request{
		"all scopes": noStore(execution.AuthMethodOAuth, "chat", "bots", "code"),
		"cookie":     noStore(execution.AuthMethodPlatformJWT),
		"none":       noStore(""),
	} {
		if got := missingTurnScope(r, "astonish", "s1"); got != "" {
			t.Fatalf("%s: inconclusive lookup refused for %q", name, got)
		}
	}
}
