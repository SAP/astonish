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

// The gate applies only to Bot turns, and only to OAuth principals without
// bots.
func TestStudioChatBotTurnGateScope(t *testing.T) {
	chatOnly := botScopeChatRequest(t, "{}", "chat")
	if isBotChatTurn(chatOnly, "astonish", "chat-sess") {
		t.Fatal("a non-Bot session was treated as a Bot turn")
	}
	if isBotChatTurn(chatOnly, "astonish", "") {
		t.Fatal("a new non-Bot chat was treated as a Bot turn")
	}
	if !isBotChatTurn(chatOnly, "astonish", "bot-sess") || !isBotChatTurn(chatOnly, BotAppName, "") {
		t.Fatal("a Bot turn was not recognised")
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
