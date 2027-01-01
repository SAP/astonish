package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/mux"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// GET /api/code/sessions/{id}/browser answers the Computer pane's browser
// status to the Code Cloud session's owner only: another user gets 404 and
// a chat-only OAuth token gets 403 insufficient_scope code.
func TestCodeSessionBrowserStatusOwnerOnly(t *testing.T) {
	metas := map[string]*store.SessionMeta{
		"cloud-a": {ID: "cloud-a", UserID: "user-a", AppName: CodeCloudAppName},
	}
	ss := &botRouteSessionStore{
		memSessionStore: memSessionStore{metas: metas},
		listed:          []store.SessionMeta{*metas["cloud-a"]},
	}
	st, err := sandbox.NewLocalSessionStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	reg := sandbox.NewSessionRegistryFromStore(st)
	if err := reg.PutSession(&store.SandboxSession{
		SessionID: "cloud-a", ChatSessionID: "cloud-a", Backend: "docker",
		ContainerName: "astonish-session-cloud-a", TemplateID: sandbox.BaseTemplateID,
		State: store.SandboxSessionStateRunning,
	}); err != nil {
		t.Fatal(err)
	}
	router := mux.NewRouter()
	registerCodeRoutes(router)
	serve := func(userID string, auth execution.AuthMethod, scopes ...string) *httptest.ResponseRecorder {
		req := withSandboxRegistry(twoIdentityRequest(t, ss, http.MethodGet, "/api/code/sessions/cloud-a/browser", userID, auth, scopes...), reg)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	for name, rec := range map[string]*httptest.ResponseRecorder{
		"owner cookie": serve("user-a", ""),
		"owner code":   serve("user-a", execution.AuthMethodOAuth, "code"),
	} {
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", name, rec.Code, rec.Body.String())
		}
		var out SessionBrowserStatusResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.State != sessionBrowserStateUnavailable || out.ProxyURL != "/api/browser/vnc/cloud-a/" {
			t.Fatalf("%s: status = %+v", name, out)
		}
	}

	for name, rec := range map[string]*httptest.ResponseRecorder{
		"other cookie": serve("user-b", ""),
		"other code":   serve("user-b", execution.AuthMethodOAuth, "code"),
	} {
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s: status=%d body=%s", name, rec.Code, rec.Body.String())
		}
	}

	rec := serve("user-a", execution.AuthMethodOAuth, "chat", "chat:tools")
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"error":"insufficient_scope"`) || !strings.Contains(rec.Body.String(), `"scope":"code"`) {
		t.Fatalf("chat-only: status=%d body=%s", rec.Code, rec.Body.String())
	}
}
