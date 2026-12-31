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
		"bot-sess":  {ID: "bot-sess", UserID: "user-1", AppName: BotAppName},
		"chat-sess": {ID: "chat-sess", UserID: "user-1", AppName: "astonish"},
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
