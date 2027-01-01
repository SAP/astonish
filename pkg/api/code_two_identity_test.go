package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gorilla/mux"
	adksession "google.golang.org/adk/session"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
)

// deleteCountingStore records every destructive call, so a test can prove
// nothing of another user's session was deleted.
type deleteCountingStore struct {
	botRouteSessionStore
	mu      sync.Mutex
	deletes []string
}

func (s *deleteCountingStore) Delete(_ context.Context, req *adksession.DeleteRequest) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deletes = append(s.deletes, req.SessionID)
	return nil
}

func (s *deleteCountingStore) RemoveSessionMeta(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deletes = append(s.deletes, "meta:"+id)
	return nil
}

func (s *deleteCountingStore) deleted() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.deletes...)
}

// twoIdentityRequest is a request of userID against a store holding user A's
// (user-a) Code Cloud session. auth "" is a cookie session without an
// execution principal; otherwise the principal is authenticated by auth with
// scopes.
func twoIdentityRequest(t *testing.T, ss store.SessionStore, method, target, userID string, auth execution.AuthMethod, scopes ...string) *http.Request {
	t.Helper()
	ctx := store.WithTenantContext(context.Background(), &store.TenantContext{OrgSlug: "acme", TeamSlug: "general", UserID: userID})
	ctx = WithPlatformUser(ctx, &PlatformUser{ID: userID, OrgSlug: "acme", TeamSlug: "general"})
	ctx = store.WithServices(ctx, &store.Services{Mode: store.ModePlatform, PersonalSessions: ss, Sessions: ss})
	if auth != "" {
		var err error
		ctx, err = execution.WithPrincipal(ctx, execution.Principal{
			Kind: execution.PrincipalKindUser, Authentication: auth, Surface: execution.SurfaceStudio,
			Subject: userID, OrgSlug: "acme", TeamSlug: "general", Scopes: scopes, Authenticated: true,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return httptest.NewRequest(method, target, strings.NewReader("")).WithContext(ctx)
}

// TestCodeSessionOtherUserRefused: user B, with a code-scoped OAuth token or
// a cookie session, cannot delete, list the files of, read the trace of, or
// otherwise reach user A's Code Cloud session through the generic Studio
// session routes or /api/code/sessions/{id}. Every answer is 404 (the id
// cannot be probed) and nothing is deleted.
func TestCodeSessionOtherUserRefused(t *testing.T) {
	metas := map[string]*store.SessionMeta{
		"cloud-a": {ID: "cloud-a", UserID: "user-a", AppName: CodeCloudAppName},
	}
	ss := &deleteCountingStore{botRouteSessionStore: botRouteSessionStore{
		memSessionStore: memSessionStore{metas: metas},
		listed:          []store.SessionMeta{*metas["cloud-a"]},
	}}
	router := botSessionRouter()
	router.HandleFunc("/api/studio/sessions/{id}/files/{action:stat|preview|download}", StudioSessionFilesHandler).Methods("GET")
	codeRouter := mux.NewRouter()
	registerCodeRoutes(codeRouter)

	studio := []struct{ method, path string }{
		{http.MethodDelete, "/api/studio/sessions/cloud-a?app=" + CodeCloudAppName},
		{http.MethodDelete, "/api/studio/sessions/cloud-a"},
		{http.MethodGet, "/api/studio/sessions/cloud-a?app=" + CodeCloudAppName},
		{http.MethodGet, "/api/studio/sessions/cloud-a/files"},
		{http.MethodGet, "/api/studio/sessions/cloud-a/files/download?path=README.md"},
		{http.MethodGet, "/api/studio/sessions/cloud-a/trace"},
		{http.MethodGet, "/api/studio/sessions/cloud-a/stream"},
		{http.MethodPost, "/api/studio/sessions/cloud-a/stop"},
		{http.MethodGet, "/api/studio/sessions/cloud-a/status"},
		{http.MethodPost, "/api/studio/sessions/cloud-a/network-grants/approve"},
		{http.MethodGet, "/api/studio/artifacts?path=/tmp/x.md&session=cloud-a"},
		{http.MethodGet, "/api/studio/artifacts/content?path=/tmp/x.md&session=cloud-a"},
		{http.MethodGet, "/api/studio/artifacts/pdf?path=/tmp/x.md&session=cloud-a"},
	}
	code := []struct{ method, path string }{
		{http.MethodGet, "/api/code/sessions/cloud-a"},
		{http.MethodDelete, "/api/code/sessions/cloud-a"},
		{http.MethodGet, "/api/code/sessions/cloud-a/files"},
		{http.MethodGet, "/api/code/sessions/cloud-a/files/content?path=README.md"},
		{http.MethodGet, "/api/code/sessions/cloud-a/terminal"},
		{http.MethodPost, "/api/code/sessions/cloud-a/pause"},
	}
	identities := map[string]struct {
		auth   execution.AuthMethod
		scopes []string
	}{
		"user B with code":  {execution.AuthMethodOAuth, []string{"chat", "chat:tools", "apps", "bots", "code"}},
		"user B cookie":     {"", nil},
		"user B legacy JWT": {execution.AuthMethodPlatformJWT, nil},
	}
	for name, id := range identities {
		for _, rt := range studio {
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, twoIdentityRequest(t, ss, rt.method, rt.path, "user-b", id.auth, id.scopes...))
			// The default-app delete (no ?app=) sees no chat session of
			// user B and answers 204 "already deleted" without touching
			// anything; every other route answers 404.
			wantNoContent := rt.method == http.MethodDelete && !strings.Contains(rt.path, "app=")
			if (wantNoContent && rec.Code != http.StatusNoContent) || (!wantNoContent && rec.Code != http.StatusNotFound) {
				t.Errorf("%s %s %s: status=%d body=%s", name, rt.method, rt.path, rec.Code, rec.Body.String())
			}
		}
		for _, rt := range code {
			rec := httptest.NewRecorder()
			codeRouter.ServeHTTP(rec, twoIdentityRequest(t, ss, rt.method, rt.path, "user-b", id.auth, id.scopes...))
			if rec.Code != http.StatusNotFound {
				t.Errorf("%s %s %s: status=%d body=%s", name, rt.method, rt.path, rec.Code, rec.Body.String())
			}
		}
	}
	if got := ss.deleted(); len(got) != 0 {
		t.Fatalf("user B deleted user A's session: %v", got)
	}
	// Control: user A with code passes the owner and scope gates.
	rec := httptest.NewRecorder()
	if !requireSessionIDOwner(rec, twoIdentityRequest(t, ss, http.MethodGet, "/", "user-a", execution.AuthMethodOAuth, "chat", "code"), "cloud-a") {
		t.Fatalf("owner refused: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	if requireSessionIDOwner(rec, twoIdentityRequest(t, ss, http.MethodGet, "/", "user-b", execution.AuthMethodOAuth, "chat", "code"), "cloud-a") || rec.Code != http.StatusNotFound {
		t.Fatalf("user B passed requireSessionIDOwner: %d %s", rec.Code, rec.Body.String())
	}
}

// The shell and service routes are Code Cloud routes: a token without code
// is refused by the middleware; with code it passes on to the handler.
func TestOAuthCodeShellRoutesNeedCode(t *testing.T) {
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/code/sessions/s1/terminal"},
		{http.MethodPost, "/api/code/sessions/s1/services"},
		{http.MethodPost, "/api/code/sessions/s1/services/web/restart"},
	} {
		rec := serveApps(t, codeValidator(), nil, tc.method, tc.path, "chat-token", "", func(http.ResponseWriter, *http.Request) {
			t.Fatalf("%s %s: next handler reached without the code scope", tc.method, tc.path)
		})
		if rec.Code != http.StatusForbidden ||
			rec.Header().Get("WWW-Authenticate") != `Bearer error="insufficient_scope", scope="code"` ||
			!strings.Contains(rec.Body.String(), `"error":"insufficient_scope"`) || !strings.Contains(rec.Body.String(), `"scope":"code"`) {
			t.Fatalf("%s %s chat-only: status=%d www=%q body=%s", tc.method, tc.path, rec.Code, rec.Header().Get("WWW-Authenticate"), rec.Body.String())
		}
		called := false
		rec = serveApps(t, codeValidator(), nil, tc.method, tc.path, "code-token", "", func(w http.ResponseWriter, _ *http.Request) {
			called = true
			w.WriteHeader(http.StatusNoContent)
		})
		if !called || rec.Code != http.StatusNoContent {
			t.Fatalf("%s %s with code: called=%v status=%d body=%s", tc.method, tc.path, called, rec.Code, rec.Body.String())
		}
	}
}
