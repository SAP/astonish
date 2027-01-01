package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/mux"
	adksession "google.golang.org/adk/session"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
)

// botRouteSessionStore is an in-memory session store for the generic
// session routes: metadata, an (unsupported) ADK Get and empty transcripts.
type botRouteSessionStore struct {
	memSessionStore
	listed []store.SessionMeta
}

func (s *botRouteSessionStore) ListSessionMetas(context.Context, string, string) ([]store.SessionMeta, error) {
	return s.listed, nil
}

func (s *botRouteSessionStore) Get(context.Context, *adksession.GetRequest) (*adksession.GetResponse, error) {
	return nil, errors.New("no transcript in this test")
}

func (s *botRouteSessionStore) ReadTranscriptEvents(context.Context, string, string, string) ([]*adksession.Event, error) {
	return nil, nil
}

func (s *botRouteSessionStore) ListChildren(context.Context, string) ([]store.SessionMeta, error) {
	return nil, nil
}

// botRouteRequest builds a request of user-1 with both session stores set
// and, unless auth is empty, an execution principal authenticated by auth.
func botRouteRequest(t *testing.T, method, target string, auth execution.AuthMethod, scopes ...string) *http.Request {
	t.Helper()
	metas := map[string]*store.SessionMeta{
		"bot-sess":   {ID: "bot-sess", UserID: "user-1", AppName: BotAppName},
		"chat-sess":  {ID: "chat-sess", UserID: "user-1", AppName: studioChatAppName},
		"cloud-sess": {ID: "cloud-sess", UserID: "user-1", AppName: CodeCloudAppName},
	}
	ss := &botRouteSessionStore{
		memSessionStore: memSessionStore{metas: metas},
		listed:          []store.SessionMeta{*metas["chat-sess"], *metas["bot-sess"], *metas["cloud-sess"]},
	}
	ctx := store.WithTenantContext(context.Background(), &store.TenantContext{OrgSlug: "acme", TeamSlug: "general", UserID: "user-1"})
	ctx = WithPlatformUser(ctx, &PlatformUser{ID: "user-1", OrgSlug: "acme", TeamSlug: "general"})
	ctx = store.WithServices(ctx, &store.Services{Mode: store.ModePlatform, PersonalSessions: ss, Sessions: ss})
	if auth != "" {
		var err error
		ctx, err = execution.WithPrincipal(ctx, execution.Principal{
			Kind: execution.PrincipalKindUser, Authentication: auth, Surface: execution.SurfaceStudio,
			Subject: "user-1", OrgSlug: "acme", TeamSlug: "general", Scopes: scopes, Authenticated: true,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return httptest.NewRequest(method, target, strings.NewReader("")).WithContext(ctx)
}

// botSessionRouter wires the generic Studio session routes as handlers.go does.
func botSessionRouter() *mux.Router {
	r := mux.NewRouter()
	r.HandleFunc("/api/studio/sessions", StudioSessionsHandler).Methods("GET")
	r.HandleFunc("/api/studio/sessions/{id}/files", StudioSessionFilesHandler).Methods("GET")
	r.HandleFunc("/api/studio/sessions/{id}", StudioSessionHandler).Methods("GET")
	r.HandleFunc("/api/studio/sessions/{id}", StudioDeleteSessionHandler).Methods("DELETE")
	r.HandleFunc("/api/studio/sessions/{id}/trace", StudioSessionTraceHandler).Methods("GET")
	r.HandleFunc("/api/studio/sessions/{id}/subtask-events", StudioSubtaskEventsHandler).Methods("GET")
	r.HandleFunc("/api/studio/sessions/{id}/stop", StudioStopHandler).Methods("POST")
	r.HandleFunc("/api/studio/sessions/{id}/stream", StudioChatStreamHandler).Methods("GET")
	r.HandleFunc("/api/studio/sessions/{id}/status", StudioChatStatusHandler).Methods("GET")
	r.HandleFunc("/api/studio/sessions/{id}/model-status", GetSessionModelStatusHandler).Methods("GET")
	r.HandleFunc("/api/studio/sessions/{id}/network-grants/approve", NetworkGrantApproveHandler).Methods("POST")
	r.HandleFunc("/api/studio/sessions/{id}/network-grants/deny", NetworkGrantDenyHandler).Methods("POST")
	r.HandleFunc("/api/studio/sessions/{id}/network-denials", NetworkDenialCheckHandler).Methods("GET")
	r.HandleFunc("/api/studio/artifacts", StudioArtifactDownloadHandler).Methods("GET")
	r.HandleFunc("/api/studio/artifacts/content", StudioArtifactContentHandler).Methods("GET")
	r.HandleFunc("/api/studio/artifacts/pdf", StudioArtifactPDFHandler).Methods("GET")
	return r
}

func isBotsScopeRefusal(rec *httptest.ResponseRecorder) bool {
	return rec.Code == http.StatusForbidden &&
		rec.Header().Get("WWW-Authenticate") == `Bearer error="insufficient_scope", scope="bots"` &&
		strings.Contains(rec.Body.String(), `"error":"insufficient_scope"`) &&
		strings.Contains(rec.Body.String(), `"scope":"bots"`)
}

// TestBotSessionRoutesNeedBotsScope: a chat-only OAuth token reaches no Bot
// session through the generic /api/studio/sessions routes; with bots, for a
// non-Bot session, or for a cookie session, nothing changes.
func TestBotSessionRoutesNeedBotsScope(t *testing.T) {
	routes := []struct{ method, path string }{
		{http.MethodGet, "/api/studio/sessions?app=" + BotAppName},
		{http.MethodGet, "/api/studio/sessions/{id}?app=" + BotAppName},
		{http.MethodGet, "/api/studio/sessions/{id}/stream"},
		{http.MethodPost, "/api/studio/sessions/{id}/stop"},
		{http.MethodGet, "/api/studio/sessions/{id}/status"},
		{http.MethodGet, "/api/studio/sessions/{id}/model-status"},
		{http.MethodGet, "/api/studio/sessions/{id}/trace"},
		{http.MethodGet, "/api/studio/sessions/{id}/subtask-events?task_name=x"},
		{http.MethodGet, "/api/studio/sessions/{id}/files"},
		{http.MethodPost, "/api/studio/sessions/{id}/network-grants/approve"},
		{http.MethodPost, "/api/studio/sessions/{id}/network-grants/deny"},
		{http.MethodGet, "/api/studio/sessions/{id}/network-denials"},
		{http.MethodGet, "/api/studio/artifacts?path=/tmp/x.md&session={id}"},
		{http.MethodGet, "/api/studio/artifacts/content?path=/tmp/x.md&session={id}"},
		{http.MethodGet, "/api/studio/artifacts/pdf?path=/tmp/x.md&session={id}"},
	}
	router := botSessionRouter()
	serve := func(method, path string, auth execution.AuthMethod, scopes ...string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, botRouteRequest(t, method, path, auth, scopes...))
		return rec
	}
	for _, rt := range routes {
		bot := strings.ReplaceAll(rt.path, "{id}", "bot-sess")
		chat := strings.ReplaceAll(strings.ReplaceAll(rt.path, "{id}", "chat-sess"), "app="+BotAppName, "app="+studioChatAppName)
		if rec := serve(rt.method, bot, execution.AuthMethodOAuth, "chat", "chat:tools"); !isBotsScopeRefusal(rec) {
			t.Errorf("chat-only %s %s: status=%d www=%q body=%s", rt.method, bot, rec.Code, rec.Header().Get("WWW-Authenticate"), rec.Body.String())
		}
		for name, rec := range map[string]*httptest.ResponseRecorder{
			"bots scope":     serve(rt.method, bot, execution.AuthMethodOAuth, "chat", "chat:tools", "bots"),
			"non-Bot":        serve(rt.method, chat, execution.AuthMethodOAuth, "chat", "chat:tools"),
			"cookie":         serve(rt.method, bot, execution.AuthMethodPlatformJWT),
			"no principal":   serve(rt.method, bot, ""),
			"cookie non-Bot": serve(rt.method, chat, execution.AuthMethodPlatformJWT),
		} {
			if isBotsScopeRefusal(rec) || strings.Contains(rec.Body.String(), "insufficient_scope") {
				t.Errorf("%s %s %s: refused for bots scope: %d %s", name, rt.method, rt.path, rec.Code, rec.Body.String())
			}
		}
	}

	// Deleting a Bot session by id (never allowed here; the Bot owns it) is
	// refused for scope before anything else for a chat-only token.
	if rec := serve(http.MethodDelete, "/api/studio/sessions/bot-sess?app="+BotAppName, execution.AuthMethodOAuth, "chat"); !isBotsScopeRefusal(rec) {
		t.Fatalf("chat-only delete: %d %s", rec.Code, rec.Body.String())
	}
	if rec := serve(http.MethodDelete, "/api/studio/sessions/bot-sess?app="+BotAppName, execution.AuthMethodPlatformJWT); rec.Code != http.StatusConflict {
		t.Fatalf("cookie delete: %d %s", rec.Code, rec.Body.String())
	}

	// The default listing never shows a Bot session to a chat-only token,
	// even when the store returns one; with bots or a cookie it is listed.
	rec := serve(http.MethodGet, "/api/studio/sessions", execution.AuthMethodOAuth, "chat")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "bot-sess") || !strings.Contains(rec.Body.String(), "chat-sess") {
		t.Fatalf("chat-only default list: %d %s", rec.Code, rec.Body.String())
	}
	for _, rec := range []*httptest.ResponseRecorder{
		serve(http.MethodGet, "/api/studio/sessions", execution.AuthMethodOAuth, "chat", "bots"),
		serve(http.MethodGet, "/api/studio/sessions", execution.AuthMethodPlatformJWT),
	} {
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "bot-sess") {
			t.Fatalf("list with bots / cookie: %d %s", rec.Code, rec.Body.String())
		}
	}
}

// requireSessionIDOwner fails closed for a chat-only token: a session the
// lookup cannot find is not found (never a pass).
func TestRequireSessionIDOwnerBotsScope(t *testing.T) {
	for id, want := range map[string]int{"bot-sess": http.StatusForbidden, "missing": http.StatusNotFound} {
		rec := httptest.NewRecorder()
		if requireSessionIDOwner(rec, botRouteRequest(t, http.MethodGet, "/", execution.AuthMethodOAuth, "chat"), id) || rec.Code != want {
			t.Fatalf("%s: status=%d", id, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	if !requireSessionIDOwner(rec, botRouteRequest(t, http.MethodGet, "/", execution.AuthMethodOAuth, "chat"), "chat-sess") {
		t.Fatalf("chat session refused: %d", rec.Code)
	}
}

// missingTurnScope fails closed for an OAuth token when the session lookup
// is inconclusive (no store, unknown session): every scoped app scope is
// needed, so a chat-only or code-only token is refused with bots and a
// chat+bots token with code. A known chat session passes; cookie and
// unauthenticated callers are never refused here.
func TestMissingTurnScopeFailsClosed(t *testing.T) {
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
	for name, tc := range map[string]struct {
		r       *http.Request
		session string
		want    execution.Capability
	}{
		"chat-only, no store":          {noStore(execution.AuthMethodOAuth, "chat"), "s1", execution.CapabilityBots},
		"code-only, no store":          {noStore(execution.AuthMethodOAuth, "chat", "code"), "s1", execution.CapabilityBots},
		"chat+bots, no store":          {noStore(execution.AuthMethodOAuth, "chat", "bots"), "s1", execution.CapabilityCode},
		"chat-only, unknown session":   {botRouteRequest(t, http.MethodPost, "/", execution.AuthMethodOAuth, "chat"), "missing", execution.CapabilityBots},
		"chat-only, known chat":        {botRouteRequest(t, http.MethodPost, "/", execution.AuthMethodOAuth, "chat"), "chat-sess", ""},
		"chat-only, Bot session":       {botRouteRequest(t, http.MethodPost, "/", execution.AuthMethodOAuth, "chat"), "bot-sess", execution.CapabilityBots},
		"all scopes, no store":         {noStore(execution.AuthMethodOAuth, "chat", "bots", "code"), "s1", ""},
		"cookie, no store":             {noStore(execution.AuthMethodPlatformJWT), "s1", ""},
		"unauthenticated, no store":    {noStore(""), "s1", ""},
		"chat-only, new chat no store": {noStore(execution.AuthMethodOAuth, "chat"), "", ""},
	} {
		if got := missingTurnScope(tc.r, "astonish", tc.session); got != tc.want {
			t.Errorf("%s: missingTurnScope = %q, want %q", name, got, tc.want)
		}
	}
}

func isCodeScopeRefusal(rec *httptest.ResponseRecorder) bool {
	return rec.Code == http.StatusForbidden &&
		rec.Header().Get("WWW-Authenticate") == `Bearer error="insufficient_scope", scope="code"` &&
		strings.Contains(rec.Body.String(), `"error":"insufficient_scope"`) &&
		strings.Contains(rec.Body.String(), `"scope":"code"`)
}

// TestCodeSessionRoutesNeedCodeScope: a chat-only OAuth token reaches no Code
// Cloud session through the generic /api/studio/sessions routes; with code,
// for a chat session, or for a cookie session, nothing changes.
func TestCodeSessionRoutesNeedCodeScope(t *testing.T) {
	routes := []struct{ method, path string }{
		{http.MethodGet, "/api/studio/sessions?app=" + CodeCloudAppName},
		{http.MethodGet, "/api/studio/sessions/{id}?app=" + CodeCloudAppName},
		{http.MethodGet, "/api/studio/sessions/{id}/stream"},
		{http.MethodPost, "/api/studio/sessions/{id}/stop"},
		{http.MethodGet, "/api/studio/sessions/{id}/status"},
		{http.MethodGet, "/api/studio/sessions/{id}/model-status"},
		{http.MethodGet, "/api/studio/sessions/{id}/trace"},
		{http.MethodGet, "/api/studio/sessions/{id}/subtask-events?task_name=x"},
		{http.MethodGet, "/api/studio/sessions/{id}/files"},
		{http.MethodPost, "/api/studio/sessions/{id}/network-grants/approve"},
		{http.MethodPost, "/api/studio/sessions/{id}/network-grants/deny"},
		{http.MethodGet, "/api/studio/sessions/{id}/network-denials"},
		{http.MethodGet, "/api/studio/artifacts?path=/tmp/x.md&session={id}"},
		{http.MethodGet, "/api/studio/artifacts/content?path=/tmp/x.md&session={id}"},
		{http.MethodGet, "/api/studio/artifacts/pdf?path=/tmp/x.md&session={id}"},
	}
	router := botSessionRouter()
	serve := func(method, path string, auth execution.AuthMethod, scopes ...string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, botRouteRequest(t, method, path, auth, scopes...))
		return rec
	}
	for _, rt := range routes {
		cloud := strings.ReplaceAll(rt.path, "{id}", "cloud-sess")
		chat := strings.ReplaceAll(strings.ReplaceAll(rt.path, "{id}", "chat-sess"), "app="+CodeCloudAppName, "app="+studioChatAppName)
		for name, scopes := range map[string][]string{
			"chat-only": {"chat", "chat:tools"},
			"with bots": {"chat", "chat:tools", "bots"},
		} {
			if rec := serve(rt.method, cloud, execution.AuthMethodOAuth, scopes...); !isCodeScopeRefusal(rec) {
				t.Errorf("%s %s %s: status=%d www=%q body=%s", name, rt.method, cloud, rec.Code, rec.Header().Get("WWW-Authenticate"), rec.Body.String())
			}
		}
		for name, rec := range map[string]*httptest.ResponseRecorder{
			"code scope":      serve(rt.method, cloud, execution.AuthMethodOAuth, "chat", "chat:tools", "code"),
			"non-Code":        serve(rt.method, chat, execution.AuthMethodOAuth, "chat", "chat:tools"),
			"cookie":          serve(rt.method, cloud, execution.AuthMethodPlatformJWT),
			"no principal":    serve(rt.method, cloud, ""),
			"cookie non-Code": serve(rt.method, chat, execution.AuthMethodPlatformJWT),
		} {
			if strings.Contains(rec.Body.String(), "insufficient_scope") {
				t.Errorf("%s %s %s: refused for scope: %d %s", name, rt.method, rt.path, rec.Code, rec.Body.String())
			}
		}
	}

	// Deleting a Code Cloud session is refused for scope before the Code
	// Cloud delete path runs.
	if rec := serve(http.MethodDelete, "/api/studio/sessions/cloud-sess?app="+CodeCloudAppName, execution.AuthMethodOAuth, "chat"); !isCodeScopeRefusal(rec) {
		t.Fatalf("chat-only delete: %d %s", rec.Code, rec.Body.String())
	}

	// The default listing never shows a Code Cloud session to a token
	// without code; with code or a cookie it is listed.
	rec := serve(http.MethodGet, "/api/studio/sessions", execution.AuthMethodOAuth, "chat", "bots")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "cloud-sess") || !strings.Contains(rec.Body.String(), "chat-sess") {
		t.Fatalf("chat-only default list: %d %s", rec.Code, rec.Body.String())
	}
	for _, rec := range []*httptest.ResponseRecorder{
		serve(http.MethodGet, "/api/studio/sessions", execution.AuthMethodOAuth, "chat", "code"),
		serve(http.MethodGet, "/api/studio/sessions", execution.AuthMethodPlatformJWT),
	} {
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "cloud-sess") {
			t.Fatalf("list with code / cookie: %d %s", rec.Code, rec.Body.String())
		}
	}

	// requireSessionIDOwner refuses a Code Cloud session to a token
	// without code.
	rec = httptest.NewRecorder()
	if requireSessionIDOwner(rec, botRouteRequest(t, http.MethodGet, "/", execution.AuthMethodOAuth, "chat", "bots"), "cloud-sess") || !isCodeScopeRefusal(rec) {
		t.Fatalf("requireSessionIDOwner: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	if !requireSessionIDOwner(rec, botRouteRequest(t, http.MethodGet, "/", execution.AuthMethodOAuth, "chat", "code"), "cloud-sess") {
		t.Fatalf("requireSessionIDOwner with code: %d %s", rec.Code, rec.Body.String())
	}
}
