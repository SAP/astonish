package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/store"
	"github.com/gorilla/mux"
)

func credentialAccessRequest(path string, scope string) *http.Request {
	if scope != "" {
		path += "?scope=" + scope
	}
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req = mux.SetURLVars(req, map[string]string{"name": "team-secret"})
	req = req.WithContext(WithPlatformUser(req.Context(), &PlatformUser{
		ID:       "member-1",
		OrgSlug:  "test-org",
		TeamSlug: "test-team",
		Role:     "member",
	}))
	return req
}

func TestGetCredential_OmittedScopeRequiresTeamAdmin(t *testing.T) {
	req := credentialAccessRequest("/api/credentials/team-secret", "")
	svc := &store.Services{Mode: store.ModePlatform, Credentials: &mockCredentialStore{}}
	req = req.WithContext(store.WithServices(req.Context(), svc))

	w := httptest.NewRecorder()
	GetCredentialHandler(w, req)

	if w.Code != http.StatusForbidden {
		t.Fatalf("expected omitted scope to require team admin, got %d: %s", w.Code, w.Body.String())
	}
}

func TestGetSecret_OmittedOrUnknownScopeRequiresTeamAdmin(t *testing.T) {
	for _, scope := range []string{"", "unknown"} {
		t.Run(scope, func(t *testing.T) {
			req := credentialAccessRequest("/api/secrets/team-secret", scope)
			req = mux.SetURLVars(req, map[string]string{"key": "team-secret"})
			svc := &store.Services{Mode: store.ModePlatform, Credentials: &mockCredentialStore{}}
			req = req.WithContext(store.WithServices(req.Context(), svc))

			w := httptest.NewRecorder()
			GetSecretHandler(w, req)

			if w.Code != http.StatusForbidden {
				t.Fatalf("expected %q scope to require team admin, got %d: %s", scope, w.Code, w.Body.String())
			}
		})
	}
}

func TestDeleteCredential_OmittedScopeAllowsPersonalDeletion(t *testing.T) {
	personal := &mockCredentialStore{}
	personal.Set(context.Background(), "personal-secret", &store.Credential{Type: store.CredBearer, Token: "personal-token"})
	req := credentialAccessRequest("/api/credentials/personal-secret", "")
	req.Method = http.MethodDelete
	svc := &store.Services{Mode: store.ModePlatform, PersonalCredentials: personal}
	req = req.WithContext(store.WithServices(req.Context(), svc))

	w := httptest.NewRecorder()
	DeleteCredentialHandler(w, req)

	if w.Code == http.StatusForbidden {
		t.Fatalf("omitted scope incorrectly required team admin: %s", w.Body.String())
	}
}

func TestGetCredential_ExplicitPersonalScopeDoesNotRequireTeamAdmin(t *testing.T) {
	req := credentialAccessRequest("/api/credentials/team-secret", "personal")
	svc := &store.Services{Mode: store.ModePlatform, PersonalCredentials: &mockCredentialStore{}}
	req = req.WithContext(store.WithServices(req.Context(), svc))

	w := httptest.NewRecorder()
	GetCredentialHandler(w, req)

	if w.Code == http.StatusForbidden {
		t.Fatalf("explicit personal scope was incorrectly treated as team access: %s", w.Body.String())
	}
}

// listingCredStore lists and returns fixed credentials for internal-name tests.
type listingCredStore struct {
	memCodeCredStore
}

func (l *listingCredStore) List(_ context.Context) map[string]store.CredentialType {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := map[string]store.CredentialType{}
	for k, v := range l.creds {
		out[k] = v.Type
	}
	return out
}

func TestInternalCredentialHiddenFromAPI(t *testing.T) {
	const internal = store.InternalCredentialPrefix + "code-cloud-github"
	cs := &listingCredStore{memCodeCredStore{creds: map[string]*store.Credential{
		internal: {Type: store.CredBearer, Token: "gho_must_not_leak"},
		"normal": {Type: store.CredBearer, Token: "visible"},
	}}}
	withSvc := func(req *http.Request) *http.Request {
		svc := &store.Services{Mode: store.ModePlatform, PersonalCredentials: cs, Credentials: cs}
		return req.WithContext(store.WithServices(req.Context(), svc))
	}
	for _, scope := range []string{"personal", ""} {
		req := withSvc(credentialAccessRequest("/api/credentials", scope))
		w := httptest.NewRecorder()
		ListCredentialsHandler(w, req)
		if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "code-cloud-github") || !strings.Contains(w.Body.String(), "normal") {
			t.Fatalf("list scope=%q exposed internal credential: %d %s", scope, w.Code, w.Body.String())
		}
	}

	req := withSvc(credentialAccessRequest("/api/credentials/x", "personal"))
	req = mux.SetURLVars(req, map[string]string{"name": internal})
	w := httptest.NewRecorder()
	GetCredentialHandler(w, req)
	if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "gho_must_not_leak") {
		t.Fatalf("get internal = %d %s", w.Code, w.Body.String())
	}

	req = withSvc(httptest.NewRequest(http.MethodPost, "/api/credentials?scope=personal", strings.NewReader(`{"name":"`+internal+`","type":"bearer","token":"x"}`)))
	w = httptest.NewRecorder()
	SaveCredentialHandler(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("save internal = %d %s", w.Code, w.Body.String())
	}

	req = withSvc(credentialAccessRequest("/api/credentials/x", "personal"))
	req.Method = http.MethodDelete
	req = mux.SetURLVars(req, map[string]string{"name": internal})
	w = httptest.NewRecorder()
	DeleteCredentialHandler(w, req)
	if w.Code != http.StatusNotFound || cs.Get(context.Background(), internal) == nil {
		t.Fatalf("delete internal = %d (still present: %v)", w.Code, cs.Get(context.Background(), internal) != nil)
	}
}
