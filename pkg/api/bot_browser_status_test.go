package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/gorilla/mux"
)

func botBrowserStatus(f *botFixture, reg *sandbox.SessionRegistry, user, botID string) *httptest.ResponseRecorder {
	base := withSandboxRegistry(f.request(user), reg)
	r := httptest.NewRequest(http.MethodGet, "/api/studio/bots/"+botID+"/browser", nil).WithContext(base.Context())
	r = mux.SetURLVars(r, map[string]string{"id": botID})
	w := httptest.NewRecorder()
	BotBrowserStatusHandler(w, r)
	return w
}

// GET /api/studio/bots/{id}/browser answers the Bot computer's browser
// status to its owner only; another user's Bot is 404.
func TestBotBrowserStatusOwnerOnly(t *testing.T) {
	f := newBotFixture(t)
	bt := f.newBot(store.BotScopePersonal, "Scout", false, nil)
	st, err := sandbox.NewLocalSessionStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	reg := sandbox.NewSessionRegistryFromStore(st)
	if err := reg.PutSession(&store.SandboxSession{
		SessionID:     bt.bot.SessionID,
		ChatSessionID: bt.bot.SessionID,
		Backend:       "docker",
		ContainerName: "astonish-session-" + bt.bot.SessionID,
		TemplateID:    sandbox.BaseTemplateID,
		State:         store.SandboxSessionStateRunning,
		CreatedBy:     f.user,
	}); err != nil {
		t.Fatal(err)
	}

	w := botBrowserStatus(f, reg, f.user, bt.bot.ID)
	if w.Code != http.StatusOK {
		t.Fatalf("owner status %d %s", w.Code, w.Body.String())
	}
	var resp SessionBrowserStatusResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.ProxyURL != "/api/browser/vnc/"+bt.bot.SessionID+"/" || resp.State == "" {
		t.Fatalf("status %+v", resp)
	}

	if w := botBrowserStatus(f, reg, f.other, bt.bot.ID); w.Code != http.StatusNotFound {
		t.Fatalf("other user status %d %s", w.Code, w.Body.String())
	}
	if w := botBrowserStatus(f, reg, f.user, "no-such-bot"); w.Code != http.StatusNotFound {
		t.Fatalf("unknown Bot status %d", w.Code)
	}
}
