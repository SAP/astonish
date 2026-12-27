package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
)

// memSessionStore is a SessionStore that only answers GetSessionMeta.
// Ownership tests do not need transcripts or the ADK runner.
type memSessionStore struct {
	store.SessionStore
	metas map[string]*store.SessionMeta
}

func (m *memSessionStore) GetSessionMeta(_ context.Context, sessionID string) (*store.SessionMeta, error) {
	if m == nil || m.metas == nil {
		return nil, nil
	}
	meta := m.metas[sessionID]
	if meta == nil {
		return nil, nil
	}
	cp := *meta
	return &cp, nil
}

type ownershipFixture struct {
	registry *sandbox.SessionRegistry
	ownerReq *http.Request
	mateReq  *http.Request
}

func newOwnershipFixture(t *testing.T) ownershipFixture {
	t.Helper()
	st, err := sandbox.NewLocalSessionStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewLocalSessionStore: %v", err)
	}
	reg := sandbox.NewSessionRegistryFromStore(st)
	if err := reg.PutSession(&store.SandboxSession{
		SessionID:     "chat-owner",
		ChatSessionID: "chat-owner",
		Backend:       "docker",
		ContainerName: "astonish-session-owner",
		TemplateID:    sandbox.BaseTemplateID,
		State:         store.SandboxSessionStateRunning,
	}); err != nil {
		t.Fatalf("PutSession: %v", err)
	}
	sessions := &memSessionStore{metas: map[string]*store.SessionMeta{
		"chat-owner": {ID: "chat-owner", UserID: "user-owner", AppName: "astonish"},
	}}
	return ownershipFixture{
		registry: reg,
		ownerReq: platformSandboxRequest(t, "user-owner", "member", sessions),
		mateReq:  platformSandboxRequest(t, "user-mate", "member", sessions),
	}
}

func platformSandboxRequest(t *testing.T, userID, role string, sessions *memSessionStore) *http.Request {
	t.Helper()
	svc := &store.Services{Mode: store.ModePlatform}
	ctx := store.WithTenantContext(context.Background(), &store.TenantContext{
		OrgSlug:  "acme",
		TeamSlug: "general",
		UserID:   userID,
	})
	ctx = WithPlatformUser(ctx, &PlatformUser{
		ID:       userID,
		OrgSlug:  "acme",
		TeamSlug: "general",
		Role:     role,
	})
	if sessions != nil {
		svc.Sessions = sessions
		lookup := sessions.GetSessionMeta
		ctx = context.WithValue(ctx, sandboxAccessMetaKey{}, lookup)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/sandbox/containers", nil)
	return req.WithContext(store.WithServices(ctx, svc))
}

func TestSandboxPrune_NonAdmin403(t *testing.T) {
	req := platformSandboxRequest(t, "user-member", "member", &memSessionStore{})
	rec := httptest.NewRecorder()
	SandboxPruneHandler(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("prune status = %d, want 403; body %s", rec.Code, rec.Body.String())
	}
}

func TestSandboxTemplatePromote_NonAdmin403(t *testing.T) {
	req := platformSandboxRequest(t, "user-member", "member", &memSessionStore{})
	rec := httptest.NewRecorder()
	SandboxTemplatePromoteHandler(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("promote status = %d, want 403; body %s", rec.Code, rec.Body.String())
	}
}

func TestSandboxContainerList_HidesTeammate(t *testing.T) {
	fix := newOwnershipFixture(t)
	if err := fix.registry.PutSession(&store.SandboxSession{
		SessionID:     "chat-mate",
		ChatSessionID: "chat-mate",
		Backend:       "docker",
		ContainerName: "astonish-session-mate",
		TemplateID:    sandbox.BaseTemplateID,
		State:         store.SandboxSessionStateRunning,
	}); err != nil {
		t.Fatalf("PutSession: %v", err)
	}
	visible := map[string]bool{}
	for _, e := range fix.registry.List() {
		if sandboxSessionVisible(fix.ownerReq, fix.registry, e.SessionID) {
			visible[e.SessionID] = true
		}
	}
	if !visible["chat-owner"] {
		t.Fatal("owner list omitted their own sandbox")
	}
	if visible["chat-mate"] {
		t.Fatal("owner list included a teammate sandbox from the same team registry")
	}
}

func TestSandboxContainerDelete_Foreign404(t *testing.T) {
	fix := newOwnershipFixture(t)
	rec := httptest.NewRecorder()
	if authorizeSandboxSession(rec, fix.mateReq, fix.registry, "chat-owner") != nil {
		t.Fatal("foreign delete must not resolve the container")
	}
	if rec.Code != http.StatusNotFound {
		t.Fatalf("foreign delete status = %d, want 404", rec.Code)
	}
}

func TestStudioArtifact_ForeignSession404(t *testing.T) {
	fix := newOwnershipFixture(t)
	req := withSandboxRegistry(fix.mateReq, fix.registry)
	rec := httptest.NewRecorder()
	if artifactSessionVisible(rec, req, "chat-owner") {
		t.Fatal("foreign artifact read must be denied")
	}
	if rec.Code != http.StatusNotFound {
		t.Fatalf("foreign artifact status = %d, want 404; body %s", rec.Code, rec.Body.String())
	}
}

func TestSandboxProxy_ForeignContainerNotDialed(t *testing.T) {
	fix := newOwnershipFixture(t)
	req := withSandboxRegistry(fix.mateReq, fix.registry)
	if sessionIDForProxyContainer(req, "astonish-session-owner") == "" && sessionIDForProxyContainer(req, "chat-owner") == "" {
		t.Fatal("owner container should resolve inside the team registry before the ownership check")
	}
	rec := httptest.NewRecorder()
	if authorizeSandboxSession(rec, req, fix.registry, "chat-owner") != nil {
		t.Fatal("proxy must not authorize a teammate")
	}
	if rec.Code != http.StatusNotFound {
		t.Fatalf("proxy foreign status = %d, want 404", rec.Code)
	}
	if sessionIDForProxyContainer(httptest.NewRequest(http.MethodGet, "/", nil), "chat-owner") != "" {
		t.Fatal("unscoped lookup must not fall back to treating the URL as a session ID")
	}
}

func TestBrowserVNC_ForeignContainerNotDialed(t *testing.T) {
	fix := newOwnershipFixture(t)
	req := withSandboxRegistry(fix.mateReq, fix.registry)
	rec := httptest.NewRecorder()
	sessionID, ok := authorizeVNCContainer(rec, req, "chat-owner")
	if ok || sessionID != "" {
		t.Fatal("VNC must not authorize a teammate container")
	}
	if rec.Code != http.StatusNotFound {
		t.Fatalf("VNC foreign status = %d, want 404", rec.Code)
	}
}
func TestAuthorizeSandboxSession(t *testing.T) {
	fix := newOwnershipFixture(t)

	t.Run("owner allowed", func(t *testing.T) {
		rec := httptest.NewRecorder()
		got := authorizeSandboxSession(rec, fix.ownerReq, fix.registry, "chat-owner")
		if got == nil {
			t.Fatalf("owner denied: status %d body %s", rec.Code, rec.Body.String())
		}
		if rec.Code != 0 && rec.Code != http.StatusOK {
			t.Fatalf("owner status = %d, want no error", rec.Code)
		}
	})

	t.Run("teammate denied as not found", func(t *testing.T) {
		rec := httptest.NewRecorder()
		got := authorizeSandboxSession(rec, fix.mateReq, fix.registry, "chat-owner")
		if got != nil {
			t.Fatal("teammate must not receive the sandbox row")
		}
		if rec.Code != http.StatusNotFound {
			t.Fatalf("teammate status = %d, want 404 (403 would confirm the container exists)", rec.Code)
		}
	})

	t.Run("missing session is 404", func(t *testing.T) {
		rec := httptest.NewRecorder()
		got := authorizeSandboxSession(rec, fix.ownerReq, fix.registry, "does-not-exist")
		if got != nil {
			t.Fatal("missing session must not resolve")
		}
		if rec.Code != http.StatusNotFound {
			t.Fatalf("missing status = %d, want 404", rec.Code)
		}
	})

	t.Run("personal mode allows the only user", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/sandbox/containers", nil)
		rec := httptest.NewRecorder()
		if got := authorizeSandboxSession(rec, req, fix.registry, "chat-owner"); got == nil {
			t.Fatalf("personal mode denied the only user: %d %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("created-by fallback when chat row is gone", func(t *testing.T) {
		st, err := sandbox.NewLocalSessionStore(t.TempDir())
		if err != nil {
			t.Fatalf("store: %v", err)
		}
		reg := sandbox.NewSessionRegistryFromStore(st)
		if err := reg.PutSession(&store.SandboxSession{
			SessionID:     "orphan-chat",
			ChatSessionID: "orphan-chat",
			Backend:       "docker",
			ContainerName: "astonish-session-orphan",
			TemplateID:    sandbox.BaseTemplateID,
			State:         store.SandboxSessionStateRunning,
			CreatedBy:     "user-owner",
		}); err != nil {
			t.Fatalf("PutSession: %v", err)
		}
		empty := &memSessionStore{metas: map[string]*store.SessionMeta{}}
		owner := platformSandboxRequest(t, "user-owner", "member", empty)
		mate := platformSandboxRequest(t, "user-mate", "member", empty)
		if authorizeSandboxSession(httptest.NewRecorder(), owner, reg, "orphan-chat") == nil {
			t.Fatal("owner with CreatedBy must still delete a container whose chat row is gone")
		}
		rec := httptest.NewRecorder()
		if authorizeSandboxSession(rec, mate, reg, "orphan-chat") != nil || rec.Code != http.StatusNotFound {
			t.Fatalf("teammate CreatedBy mismatch must be 404, got row/status %d", rec.Code)
		}
	})

	t.Run("fleet teammate allowed and other team denied", func(t *testing.T) {
		st, err := sandbox.NewLocalSessionStore(t.TempDir())
		if err != nil {
			t.Fatalf("store: %v", err)
		}
		reg := sandbox.NewSessionRegistryFromStore(st)
		if err := reg.PutSession(&store.SandboxSession{
			SessionID:     "fleet-1",
			ChatSessionID: "fleet-1",
			Backend:       "docker",
			ContainerName: "astonish-session-fleet",
			TemplateID:    sandbox.BaseTemplateID,
			State:         store.SandboxSessionStateRunning,
		}); err != nil {
			t.Fatalf("PutSession: %v", err)
		}
		sessions := &memSessionStore{metas: map[string]*store.SessionMeta{
			"fleet-1": {ID: "fleet-1", UserID: "user-owner", FleetKey: "bugs", AppName: "astonish"},
		}}
		sameTeam := platformSandboxRequest(t, "user-mate", "member", sessions)
		if !sandboxSessionVisible(sameTeam, reg, "fleet-1") {
			t.Fatal("fleet teammate must see the fleet sandbox")
		}
		// Org admin may act on a fleet sandbox even when the request team differs.
		admin := platformSandboxRequest(t, "user-admin", "admin", sessions)
		admin = admin.WithContext(WithPlatformUser(store.WithTenantContext(admin.Context(), &store.TenantContext{
			OrgSlug: "acme", TeamSlug: "other-team", UserID: "user-admin",
		}), &PlatformUser{
			ID: "user-admin", OrgSlug: "acme", TeamSlug: "other-team", Role: "admin",
		}))
		if !sandboxSessionVisible(admin, reg, "fleet-1") {
			t.Fatal("org admin must see a fleet sandbox")
		}
	})
}

// portRouteRequest builds a request for one of the
// /api/sandbox/containers/{id}/expose or /pin routes, carrying the tenant
// context and the injected session registry of an ownershipFixture request.
func portRouteRequest(src *http.Request, method, target, body string, vars map[string]string) *http.Request {
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, target, nil)
	} else {
		r = httptest.NewRequest(method, target, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	}
	return mux.SetURLVars(r.WithContext(src.Context()), vars)
}

// TestSandboxPublishedPortRoutesEnforceOwnership is the HTTP-level proof that
// all three methods on /api/sandbox/containers/{id}/expose agree about who owns
// a container: the owner may read, add and remove a published port, and a
// caller who is not the owner is refused on every one of them, whether the
// identifier is the full container name or a prefix of it.
func TestSandboxPublishedPortRoutesEnforceOwnership(t *testing.T) {
	const ownerContainer = "astonish-session-owner"
	const publishedPort = "3000"

	type call struct {
		name          string
		method        string
		target        string
		body          string
		vars          map[string]string
		handler       func(http.ResponseWriter, *http.Request)
		asOwner       bool
		want          int
		ensureExposed bool
	}

	calls := []call{
		{
			name:    "owner reads the published ports",
			method:  http.MethodGet,
			target:  "/api/sandbox/containers/" + ownerContainer + "/expose",
			vars:    map[string]string{"id": ownerContainer},
			handler: SandboxListExposedPortsHandler,
			asOwner: true,
			want:    http.StatusOK,
		},
		{
			name:    "owner adds a published port",
			method:  http.MethodPost,
			target:  "/api/sandbox/containers/" + ownerContainer + "/expose",
			body:    `{"port":` + publishedPort + `}`,
			vars:    map[string]string{"id": ownerContainer},
			handler: SandboxExposePortHandler,
			asOwner: true,
			want:    http.StatusOK,
		},
		{
			name:    "mate reads the published ports",
			method:  http.MethodGet,
			target:  "/api/sandbox/containers/" + ownerContainer + "/expose",
			vars:    map[string]string{"id": ownerContainer},
			handler: SandboxListExposedPortsHandler,
			want:    http.StatusNotFound,
		},
		{
			name:    "mate adds a published port",
			method:  http.MethodPost,
			target:  "/api/sandbox/containers/" + ownerContainer + "/expose",
			body:    `{"port":9999}`,
			vars:    map[string]string{"id": ownerContainer},
			handler: SandboxExposePortHandler,
			want:    http.StatusNotFound,
		},
		{
			name:          "mate removes by name",
			method:        http.MethodDelete,
			target:        "/api/sandbox/containers/" + ownerContainer + "/expose/" + publishedPort,
			vars:          map[string]string{"id": ownerContainer, "port": publishedPort},
			handler:       SandboxUnexposePortHandler,
			want:          http.StatusNotFound,
			ensureExposed: true,
		},
		{
			name:          "mate removes by prefix",
			method:        http.MethodDelete,
			target:        "/api/sandbox/containers/astonish/expose/" + publishedPort,
			vars:          map[string]string{"id": "astonish", "port": publishedPort},
			handler:       SandboxUnexposePortHandler,
			want:          http.StatusNotFound,
			ensureExposed: true,
		},
		{
			name:          "mate removes by session id prefix",
			method:        http.MethodDelete,
			target:        "/api/sandbox/containers/chat/expose/" + publishedPort,
			vars:          map[string]string{"id": "chat", "port": publishedPort},
			handler:       SandboxUnexposePortHandler,
			want:          http.StatusNotFound,
			ensureExposed: true,
		},
	}

	fix := newOwnershipFixture(t)
	ownerSrc := withSandboxRegistry(fix.ownerReq, fix.registry)
	mateSrc := withSandboxRegistry(fix.mateReq, fix.registry)

	for _, c := range calls {
		t.Run(c.name, func(t *testing.T) {
			src := mateSrc
			if c.asOwner {
				src = ownerSrc
			}
			if c.ensureExposed {
				if _, err := fix.registry.ExposePort(ownerContainer, 3000); err != nil {
					t.Fatalf("ExposePort: %v", err)
				}
			}
			rec := httptest.NewRecorder()
			c.handler(rec, portRouteRequest(src, c.method, c.target, c.body, c.vars))
			if rec.Code != c.want {
				t.Errorf("status = %d, want %d; body %s", rec.Code, c.want, rec.Body.String())
			}
			if c.ensureExposed && !fix.registry.IsPortExposed(ownerContainer, 3000) {
				t.Errorf("the owner published port is gone, so this caller removed it; body %s", rec.Body.String())
			}
		})
	}

	t.Run("owner can still remove the port", func(t *testing.T) {
		if _, err := fix.registry.ExposePort(ownerContainer, 3000); err != nil {
			t.Fatalf("ExposePort: %v", err)
		}
		rec := httptest.NewRecorder()
		SandboxUnexposePortHandler(rec, portRouteRequest(ownerSrc, http.MethodDelete,
			"/api/sandbox/containers/"+ownerContainer+"/expose/"+publishedPort,
			"", map[string]string{"id": ownerContainer, "port": publishedPort}))
		if rec.Code != http.StatusOK {
			t.Fatalf("owner removal status = %d, want 200; body %s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), `"removed":true`) {
			t.Fatalf("owner removal did not report a removal; body %s", rec.Body.String())
		}
		if fix.registry.IsPortExposed(ownerContainer, 3000) {
			t.Fatal("the port is still exposed after the owner removed it")
		}
	})

	t.Run("owner can still remove by prefix", func(t *testing.T) {
		if _, err := fix.registry.ExposePort(ownerContainer, 3000); err != nil {
			t.Fatalf("ExposePort: %v", err)
		}
		rec := httptest.NewRecorder()
		SandboxUnexposePortHandler(rec, portRouteRequest(ownerSrc, http.MethodDelete,
			"/api/sandbox/containers/astonish/expose/"+publishedPort,
			"", map[string]string{"id": "astonish", "port": publishedPort}))
		if rec.Code != http.StatusOK {
			t.Fatalf("owner prefix removal status = %d, want 200; body %s", rec.Code, rec.Body.String())
		}
		if fix.registry.IsPortExposed(ownerContainer, 3000) {
			t.Fatal("the port is still exposed after the owner removed it by prefix")
		}
	})

	t.Run("a missing container is still not found", func(t *testing.T) {
		rec := httptest.NewRecorder()
		SandboxUnexposePortHandler(rec, portRouteRequest(ownerSrc, http.MethodDelete,
			"/api/sandbox/containers/no-such-container/expose/"+publishedPort,
			"", map[string]string{"id": "no-such-container", "port": publishedPort}))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("missing container status = %d, want 404; body %s", rec.Code, rec.Body.String())
		}
	})
}

func TestSandboxPinRouteEnforcesOwnership(t *testing.T) {
	const ownerContainer = "astonish-session-owner"
	fix := newOwnershipFixture(t)
	ownerSrc := withSandboxRegistry(fix.ownerReq, fix.registry)
	mateSrc := withSandboxRegistry(fix.mateReq, fix.registry)

	t.Run("mate cannot pin by name or prefix", func(t *testing.T) {
		for _, id := range []string{ownerContainer, "astonish", "chat"} {
			rec := httptest.NewRecorder()
			SandboxPinContainerHandler(rec, portRouteRequest(mateSrc, http.MethodPost,
				"/api/sandbox/containers/"+id+"/pin",
				`{"pinned":true}`, map[string]string{"id": id}))
			if rec.Code != http.StatusNotFound {
				t.Errorf("mate pin(%q) status = %d, want 404; body %s", id, rec.Code, rec.Body.String())
			}
			entry := fix.registry.GetByContainerName(ownerContainer)
			if entry == nil {
				t.Fatalf("owner container entry disappeared after mate pin(%q)", id)
			}
			if entry.Pinned {
				t.Errorf("mate pin(%q) mutated owner Pinned state", id)
			}
		}
	})

	t.Run("owner can pin and unpin", func(t *testing.T) {
		rec := httptest.NewRecorder()
		SandboxPinContainerHandler(rec, portRouteRequest(ownerSrc, http.MethodPost,
			"/api/sandbox/containers/"+ownerContainer+"/pin",
			`{"pinned":true}`, map[string]string{"id": ownerContainer}))
		if rec.Code != http.StatusOK {
			t.Fatalf("owner pin status = %d, want 200; body %s", rec.Code, rec.Body.String())
		}
		if entry := fix.registry.GetByContainerName(ownerContainer); entry == nil || !entry.Pinned {
			t.Fatal("owner pin did not set Pinned=true")
		}

		// Mate cannot unpin the owner's pinned container
		rec = httptest.NewRecorder()
		SandboxPinContainerHandler(rec, portRouteRequest(mateSrc, http.MethodPost,
			"/api/sandbox/containers/astonish/pin",
			`{"pinned":false}`, map[string]string{"id": "astonish"}))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("mate unpin status = %d, want 404; body %s", rec.Code, rec.Body.String())
		}
		if entry := fix.registry.GetByContainerName(ownerContainer); entry == nil || !entry.Pinned {
			t.Fatal("mate unpin cleared owner's Pinned=true")
		}

		// Owner can unpin their own container
		rec = httptest.NewRecorder()
		SandboxPinContainerHandler(rec, portRouteRequest(ownerSrc, http.MethodPost,
			"/api/sandbox/containers/"+ownerContainer+"/pin",
			`{"pinned":false}`, map[string]string{"id": ownerContainer}))
		if rec.Code != http.StatusOK {
			t.Fatalf("owner unpin status = %d, want 200; body %s", rec.Code, rec.Body.String())
		}
		if entry := fix.registry.GetByContainerName(ownerContainer); entry == nil || entry.Pinned {
			t.Fatal("owner unpin did not clear Pinned to false")
		}
	})
}

func TestSandboxTemplateDelete_NonAdmin403(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", dir)
	tplReg, err := sandbox.NewTemplateRegistry()
	if err != nil {
		t.Fatalf("NewTemplateRegistry: %v", err)
	}
	if err := tplReg.Add(&sandbox.TemplateMeta{Name: "custom", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatalf("Add template: %v", err)
	}

	router := mux.NewRouter()
	router.HandleFunc("/api/sandbox/templates/{name}", SandboxTemplateDeleteHandler).Methods(http.MethodDelete)

	for _, role := range []string{"member", "admin", "owner"} {
		req := platformSandboxRequest(t, "user-"+role, role, &memSessionStore{})
		delReq := httptest.NewRequest(http.MethodDelete, "/api/sandbox/templates/custom", nil).WithContext(req.Context())
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, delReq)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("role %s template delete status = %d, want 403; body %s", role, rec.Code, rec.Body.String())
		}
		if !tplReg.Exists("custom") {
			t.Fatalf("role %s deleted template from registry despite 403", role)
		}
	}
}

func TestSandboxCanonicalResolutionAndPrefixAmbiguity(t *testing.T) {
	st, err := sandbox.NewLocalSessionStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewLocalSessionStore: %v", err)
	}
	reg := sandbox.NewSessionRegistryFromStore(st)

	// Older session: exact container name "astonish-session-owner"
	// Younger session: container name "astonish-session-owner-2" (sorts first in List() because CreatedAt is newer)
	t1 := time.Now().Add(-2 * time.Minute)
	t2 := time.Now().Add(-1 * time.Minute)
	if err := reg.PutSession(&store.SandboxSession{
		SessionID:     "chat-owner",
		ChatSessionID: "chat-owner",
		Backend:       "docker",
		ContainerName: "astonish-session-owner",
		State:         store.SandboxSessionStateRunning,
		ExposedPorts:  []int{3000},
		CreatedAt:     t1,
	}); err != nil {
		t.Fatal(err)
	}
	if err := reg.PutSession(&store.SandboxSession{
		SessionID:     "chat-owner-2",
		ChatSessionID: "chat-owner-2",
		Backend:       "docker",
		ContainerName: "astonish-session-owner-2",
		State:         store.SandboxSessionStateRunning,
		ExposedPorts:  []int{3000},
		CreatedAt:     t2,
	}); err != nil {
		t.Fatal(err)
	}

	sessions := &memSessionStore{metas: map[string]*store.SessionMeta{
		"chat-owner":   {ID: "chat-owner", UserID: "user-owner", AppName: "astonish"},
		"chat-owner-2": {ID: "chat-owner-2", UserID: "user-mate", AppName: "astonish"},
	}}
	ownerReq := withSandboxRegistry(platformSandboxRequest(t, "user-owner", "member", sessions), reg)
	mateReq := withSandboxRegistry(platformSandboxRequest(t, "user-mate", "member", sessions), reg)

	// 1. Ambiguous prefix "astonish-session-" matches both sessions -> must fail closed (404) and mutate neither
	// across GET .../expose, POST .../expose, DELETE .../expose/{port}, POST .../pin, and DELETE /containers/{id}.
	for _, caller := range []*http.Request{ownerReq, mateReq} {
		for _, tc := range []struct {
			name    string
			method  string
			target  string
			body    string
			vars    map[string]string
			handler func(http.ResponseWriter, *http.Request)
		}{
			{
				name:    "GET expose",
				method:  http.MethodGet,
				target:  "/api/sandbox/containers/astonish-session-/expose",
				vars:    map[string]string{"id": "astonish-session-"},
				handler: SandboxListExposedPortsHandler,
			},
			{
				name:    "POST expose",
				method:  http.MethodPost,
				target:  "/api/sandbox/containers/astonish-session-/expose",
				body:    `{"port":4000}`,
				vars:    map[string]string{"id": "astonish-session-"},
				handler: SandboxExposePortHandler,
			},
			{
				name:    "DELETE expose",
				method:  http.MethodDelete,
				target:  "/api/sandbox/containers/astonish-session-/expose/3000",
				vars:    map[string]string{"id": "astonish-session-", "port": "3000"},
				handler: SandboxUnexposePortHandler,
			},
			{
				name:    "POST pin",
				method:  http.MethodPost,
				target:  "/api/sandbox/containers/astonish-session-/pin",
				body:    `{"pinned":true}`,
				vars:    map[string]string{"id": "astonish-session-"},
				handler: SandboxPinContainerHandler,
			},
			{
				name:    "DELETE container",
				method:  http.MethodDelete,
				target:  "/api/sandbox/containers/astonish-session-",
				vars:    map[string]string{"id": "astonish-session-"},
				handler: SandboxContainerDeleteHandler,
			},
		} {
			rec := httptest.NewRecorder()
			tc.handler(rec, portRouteRequest(caller, tc.method, tc.target, tc.body, tc.vars))
			if rec.Code != http.StatusNotFound {
				t.Fatalf("ambiguous prefix %s status = %d, want 404; body %s", tc.name, rec.Code, rec.Body.String())
			}
		}
	}
	if !reg.IsPortExposed("astonish-session-owner", 3000) || !reg.IsPortExposed("astonish-session-owner-2", 3000) {
		t.Fatal("ambiguous prefix mutated an exposed port")
	}
	if e1, e2 := reg.GetByContainerName("astonish-session-owner"), reg.GetByContainerName("astonish-session-owner-2"); e1 == nil || e2 == nil || e1.Pinned || e2.Pinned {
		t.Fatalf("ambiguous prefix mutated pin state: e1=%+v e2=%+v", e1, e2)
	}

	// 2. Exact match on "astonish-session-owner" (even though it is also a prefix of "astonish-session-owner-2")
	// must resolve to "chat-owner": denied for mate, allowed for owner, and never mutating "astonish-session-owner-2".
	rec := httptest.NewRecorder()
	SandboxUnexposePortHandler(rec, portRouteRequest(mateReq, http.MethodDelete,
		"/api/sandbox/containers/astonish-session-owner/expose/3000", "",
		map[string]string{"id": "astonish-session-owner", "port": "3000"}))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("mate exact name status = %d, want 404", rec.Code)
	}
	if !reg.IsPortExposed("astonish-session-owner", 3000) {
		t.Fatal("mate removed owner's port")
	}

	rec = httptest.NewRecorder()
	SandboxListExposedPortsHandler(rec, portRouteRequest(ownerReq, http.MethodGet,
		"/api/sandbox/containers/astonish-session-owner/expose", "",
		map[string]string{"id": "astonish-session-owner"}))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"container":"astonish-session-owner"`) {
		t.Fatalf("owner exact name GET expose = %d %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	SandboxPinContainerHandler(rec, portRouteRequest(ownerReq, http.MethodPost,
		"/api/sandbox/containers/astonish-session-owner/pin", `{"pinned":true}`,
		map[string]string{"id": "astonish-session-owner"}))
	if rec.Code != http.StatusOK {
		t.Fatalf("owner exact name pin status = %d, want 200", rec.Code)
	}
	if e1, e2 := reg.GetByContainerName("astonish-session-owner"), reg.GetByContainerName("astonish-session-owner-2"); e1 == nil || !e1.Pinned || e2 == nil || e2.Pinned {
		t.Fatalf("exact name pin targeted wrong row: e1=%+v e2=%+v", e1, e2)
	}

	rec = httptest.NewRecorder()
	SandboxUnexposePortHandler(rec, portRouteRequest(ownerReq, http.MethodDelete,
		"/api/sandbox/containers/astonish-session-owner/expose/3000", "",
		map[string]string{"id": "astonish-session-owner", "port": "3000"}))
	if rec.Code != http.StatusOK {
		t.Fatalf("owner exact name status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	if reg.IsPortExposed("astonish-session-owner", 3000) {
		t.Fatal("owner exact name did not remove owner's port")
	}
	if !reg.IsPortExposed("astonish-session-owner-2", 3000) {
		t.Fatal("owner exact name mutated mate's container with longer prefix")
	}
}

func TestTeamTemplateEditorRequiresTeamAdminOnGenericRoutes(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	svc, backend, err := entstore.NewPlatformServices(ctx, entstore.Config{
		DSN:     filepath.Join(dir, "platform.db"),
		DataDir: dir,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close() })

	orgID := uuid.NewString()
	if err := backend.ProvisionOrg(ctx, orgID, "acme"); err != nil {
		t.Fatal(err)
	}
	orgStore, err := backend.ForOrg("acme")
	if err != nil {
		t.Fatal(err)
	}
	if err := orgStore.ProvisionTeam(ctx, "general"); err != nil {
		t.Fatal(err)
	}
	teamObj := &store.Team{ID: uuid.NewString(), Name: "General", Slug: "general", SchemaName: "team_general"}
	if err := orgStore.Teams().CreateTeam(ctx, teamObj); err != nil {
		t.Fatal(err)
	}
	adminID := uuid.NewString()
	memberID := uuid.NewString()
	if err := orgStore.Teams().AddMember(ctx, &store.TeamMembership{TeamID: teamObj.ID, UserID: adminID, Role: "admin"}); err != nil {
		t.Fatal(err)
	}
	if err := orgStore.Teams().AddMember(ctx, &store.TeamMembership{TeamID: teamObj.ID, UserID: memberID, Role: "member"}); err != nil {
		t.Fatal(err)
	}

	st, err := sandbox.NewLocalSessionStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	reg := sandbox.NewSessionRegistryFromStore(st)
	if err := reg.PutSession(&store.SandboxSession{
		SessionID:     "team-template-general",
		ChatSessionID: "team-template-general",
		Backend:       "docker",
		ContainerName: "astonish-session-team-template-general",
		State:         store.SandboxSessionStateRunning,
		ExposedPorts:  []int{3000},
	}); err != nil {
		t.Fatal(err)
	}

	makeReq := func(userID, orgRole string) *http.Request {
		rCtx := store.WithTenantContext(context.Background(), &store.TenantContext{
			OrgSlug:  "acme",
			TeamSlug: "general",
			UserID:   userID,
		})
		rCtx = WithPlatformUser(rCtx, &PlatformUser{
			ID:       userID,
			OrgSlug:  "acme",
			TeamSlug: "general",
			Role:     orgRole,
		})
		req := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(store.WithServices(rCtx, svc))
		return withSandboxRegistry(req, reg)
	}

	memberReq := makeReq(memberID, "member")
	teamAdminReq := makeReq(adminID, "member")

	// Ordinary team member must be denied on generic routes for team-template-general.
	if sandboxSessionVisible(memberReq, reg, "team-template-general") {
		t.Fatal("ordinary team member must not have access to team-template-general")
	}
	for _, fn := range []func(){
		func() {
			rec := httptest.NewRecorder()
			SandboxListExposedPortsHandler(rec, portRouteRequest(memberReq, http.MethodGet,
				"/api/sandbox/containers/team-template-general/expose", "",
				map[string]string{"id": "team-template-general"}))
			if rec.Code != http.StatusNotFound {
				t.Errorf("member GET expose status = %d, want 404", rec.Code)
			}
		},
		func() {
			rec := httptest.NewRecorder()
			SandboxUnexposePortHandler(rec, portRouteRequest(memberReq, http.MethodDelete,
				"/api/sandbox/containers/team-template-general/expose/3000", "",
				map[string]string{"id": "team-template-general", "port": "3000"}))
			if rec.Code != http.StatusNotFound {
				t.Errorf("member DELETE expose status = %d, want 404", rec.Code)
			}
		},
		func() {
			rec := httptest.NewRecorder()
			SandboxPinContainerHandler(rec, portRouteRequest(memberReq, http.MethodPost,
				"/api/sandbox/containers/team-template-general/pin", `{"pinned":true}`,
				map[string]string{"id": "team-template-general"}))
			if rec.Code != http.StatusNotFound {
				t.Errorf("member POST pin status = %d, want 404", rec.Code)
			}
		},
		func() {
			rec := httptest.NewRecorder()
			SandboxContainerDeleteHandler(rec, portRouteRequest(memberReq, http.MethodDelete,
				"/api/sandbox/containers/team-template-general", "",
				map[string]string{"id": "team-template-general"}))
			if rec.Code != http.StatusNotFound {
				t.Errorf("member DELETE container status = %d, want 404", rec.Code)
			}
		},
	} {
		fn()
	}
	if !reg.IsPortExposed("astonish-session-team-template-general", 3000) {
		t.Fatal("ordinary team member removed team-template editor port")
	}

	// Team admin is allowed.
	if !sandboxSessionVisible(teamAdminReq, reg, "team-template-general") {
		t.Fatal("team admin must have access to team-template-general")
	}
	rec := httptest.NewRecorder()
	SandboxPinContainerHandler(rec, portRouteRequest(teamAdminReq, http.MethodPost,
		"/api/sandbox/containers/team-template-general/pin", `{"pinned":true}`,
		map[string]string{"id": "team-template-general"}))
	if rec.Code != http.StatusOK {
		t.Fatalf("team admin pin status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	SandboxUnexposePortHandler(rec, portRouteRequest(teamAdminReq, http.MethodDelete,
		"/api/sandbox/containers/team-template-general/expose/3000", "",
		map[string]string{"id": "team-template-general", "port": "3000"}))
	if rec.Code != http.StatusOK || reg.IsPortExposed("astonish-session-team-template-general", 3000) {
		t.Fatalf("team admin unexpose failed: status=%d", rec.Code)
	}
}

func TestPlatformRegistryFailsClosedWithoutGlobalFallback(t *testing.T) {
	globalDir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", globalDir)

	// Seed the unscoped process-global registry with a container.
	globalReg, err := sandbox.NewSessionRegistry()
	if err != nil {
		t.Fatalf("NewSessionRegistry: %v", err)
	}
	if err := globalReg.PutSession(&store.SandboxSession{
		SessionID:     "global-secret-session",
		ChatSessionID: "global-secret-session",
		Backend:       "docker",
		ContainerName: "astonish-session-global",
		State:         store.SandboxSessionStateRunning,
		ExposedPorts:  []int{3000},
	}); err != nil {
		t.Fatal(err)
	}

	router := mux.NewRouter()
	router.HandleFunc("/api/sandbox/containers/{id}/expose/{port}", SandboxUnexposePortHandler).Methods(http.MethodDelete)
	router.HandleFunc("/api/sandbox/containers/{id}/pin", SandboxPinContainerHandler).Methods(http.MethodPost)

	// 1. Platform mode with missing TenantContext -> must fail closed (500) and never touch globalReg.
	svcNoProvider := &store.Services{Mode: store.ModePlatform}
	ctxMissingTC := WithPlatformUser(store.WithServices(context.Background(), svcNoProvider), &PlatformUser{
		ID: "user-1", Role: "member",
	})
	req := httptest.NewRequest(http.MethodDelete, "/api/sandbox/containers/astonish/expose/3000", nil).WithContext(ctxMissingTC)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("missing tenant context status = %d, want 500; body %s", rec.Code, rec.Body.String())
	}

	// 2. Platform mode with nil provider / unprovisioned team -> must fail closed (500) and never touch globalReg.
	ctxNilProvider := store.WithTenantContext(ctxMissingTC, &store.TenantContext{
		OrgSlug: "acme", TeamSlug: "missing-team", UserID: "user-1",
	})
	req = httptest.NewRequest(http.MethodDelete, "/api/sandbox/containers/astonish/expose/3000", nil).WithContext(ctxNilProvider)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("unavailable team store status = %d, want 500; body %s", rec.Code, rec.Body.String())
	}

	if !globalReg.IsPortExposed("astonish-session-global", 3000) {
		t.Fatal("platform registry failure fell back to global registry and removed port")
	}

	// 3. Real SQLite multi-org/multi-team routed requests: cross-team and cross-org with same team slug.
	sqlDir := t.TempDir()
	sqlSvc, backend, err := entstore.NewPlatformServices(context.Background(), entstore.Config{
		DSN:     filepath.Join(sqlDir, "platform.db"),
		DataDir: sqlDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close() })

	for _, orgSlug := range []string{"org-a", "org-b"} {
		if err := backend.ProvisionOrg(context.Background(), uuid.NewString(), orgSlug); err != nil {
			t.Fatal(err)
		}
		oStore, err := backend.ForOrg(orgSlug)
		if err != nil {
			t.Fatal(err)
		}
		for _, teamSlug := range []string{"general", "delivery"} {
			if err := oStore.ProvisionTeam(context.Background(), teamSlug); err != nil {
				t.Fatal(err)
			}
			if err := oStore.Teams().CreateTeam(context.Background(), &store.Team{
				ID: uuid.NewString(), Name: teamSlug, Slug: teamSlug, SchemaName: "team_" + teamSlug,
			}); err != nil {
				t.Fatal(err)
			}
		}
	}

	ownerA := uuid.NewSHA1(uuid.NameSpaceOID, []byte("owner-a")).String()
	orgAGeneral := backend.SandboxSessionsForTeam(context.Background(), "org-a", "general")
	if err := orgAGeneral.Put(context.Background(), &store.SandboxSession{
		SessionID:     "sess-orga-general",
		ChatSessionID: "sess-orga-general",
		Backend:       "docker",
		ContainerName: "astonish-session-orga-general",
		State:         store.SandboxSessionStateRunning,
		CreatedBy:     ownerA,
		ExposedPorts:  []int{3000},
	}); err != nil {
		t.Fatal(err)
	}

	// Request from org-b/general (same team slug "general" in a different org) or org-a/delivery,
	// using the SAME user ID (ownerA) so that only tenant-scoped registry isolation (not CreatedBy mismatch)
	// can produce 404.
	for _, tc := range []store.TenantContext{
		{OrgSlug: "org-a", TeamSlug: "delivery", UserID: ownerA},
		{OrgSlug: "org-b", TeamSlug: "general", UserID: ownerA},
	} {
		rCtx := store.WithTenantContext(context.Background(), &tc)
		rCtx = WithPlatformUser(rCtx, &PlatformUser{
			ID: tc.UserID, OrgSlug: tc.OrgSlug, TeamSlug: tc.TeamSlug, Role: "admin",
		})
		rCtx = store.WithServices(rCtx, sqlSvc)
		delReq := httptest.NewRequest(http.MethodDelete, "/api/sandbox/containers/astonish/expose/3000", nil).WithContext(rCtx)
		scopedReg, regErr := sandboxSessionRegistryForRequest(delReq)
		if regErr != nil {
			t.Fatalf("sandboxSessionRegistryForRequest(%s/%s): %v", tc.OrgSlug, tc.TeamSlug, regErr)
		}
		if sid, ok := scopedReg.ResolveSessionID("astonish"); ok || sid != "" {
			t.Fatalf("scoped registry for %s/%s resolved org-a/general session %q", tc.OrgSlug, tc.TeamSlug, sid)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, delReq)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("cross-tenant (%s/%s) unexpose status = %d, want 404; body %s", tc.OrgSlug, tc.TeamSlug, rec.Code, rec.Body.String())
		}
	}

	got, err := orgAGeneral.Get(context.Background(), "sess-orga-general")
	if err != nil || got == nil || len(got.ExposedPorts) != 1 || got.ExposedPorts[0] != 3000 {
		t.Fatalf("org-a/general port did not survive cross-tenant requests: %+v err=%v", got, err)
	}
	if _, err := os.Stat(filepath.Join(sqlDir, "sandbox_sessions.json")); err == nil {
		t.Fatal("unexpected sandbox_sessions.json created in SQLite dataDir")
	}
}

// A Code Cloud session never gets an untokened public subdomain alias,
// with or without a project binding: the generic expose route refuses one,
// and a base domain an older version stored is not turned back into a route
// by the container listing. Ordinary sandboxes keep theirs; a sandbox that
// cannot be classified gets none (fail closed).
func TestCodeSessionRefusesLegacyPublicPreviewAlias(t *testing.T) {
	const container = "astonish-session-owner"
	legacy := SubdomainHostname(container, 3000, "studio.example.com")
	saved := codeProjectStoreOverride
	t.Cleanup(func() { codeProjectStoreOverride = saved; GetSubdomainRouter().UnregisterAllForContainer(container) })
	expose := func(req *http.Request) int {
		rec := httptest.NewRecorder()
		SandboxExposePortHandler(rec, portRouteRequest(req, http.MethodPost, "/api/sandbox/containers/"+container+"/expose",
			`{"port":3000,"base_domain":"studio.example.com"}`, map[string]string{"id": container}))
		return rec.Code
	}
	withApp := func(app string, lookupErr error) (*http.Request, *sandbox.SessionRegistry) {
		fix := newOwnershipFixture(t)
		lookup := func(_ context.Context, id string) (*store.SessionMeta, error) {
			if lookupErr != nil {
				return nil, lookupErr
			}
			if id != "chat-owner" {
				return nil, nil
			}
			return &store.SessionMeta{ID: id, UserID: "user-owner", AppName: app}, nil
		}
		req := fix.ownerReq.WithContext(context.WithValue(fix.ownerReq.Context(), sandboxAccessMetaKey{}, lookup))
		return withSandboxRegistry(req, fix.registry), fix.registry
	}

	for _, tc := range []struct {
		name    string
		app     string
		binding bool
		want    int
	}{
		{"project or standalone binding", "astonish_cloud", true, http.StatusConflict},
		{"standalone Code session without a binding", CodeCloudAppName, false, http.StatusConflict},
	} {
		ps := newMemCodeProjects()
		if tc.binding {
			_ = ps.EnsureStandaloneBinding(context.Background(), "chat-owner", "user-owner")
		}
		codeProjectStoreOverride = ps
		req, reg := withApp(tc.app, nil)
		if got := expose(req); got != tc.want {
			t.Fatalf("%s: expose %d, want %d", tc.name, got, tc.want)
		}
		if _, ok := GetSubdomainRouter().LookupTarget(legacy); ok {
			t.Fatalf("%s: legacy alias registered", tc.name)
		}
		// A base domain stored by an older version is not restored, and the
		// alias it left in memory is retired.
		GetSubdomainRouter().RegisterHost(legacy, container, "chat-owner", 3000)
		if restorableSubdomainRoute(req, reg, "chat-owner", container) {
			t.Fatalf("%s: listing would restore the alias", tc.name)
		}
		if _, ok := GetSubdomainRouter().LookupTarget(legacy); ok {
			t.Fatalf("%s: legacy alias not retired", tc.name)
		}
	}

	// Classification unavailable for an authorized caller (the ownership
	// check passes; the Code binding lookup fails): no alias is created, and
	// an alias already in memory is suspended while the stored base domain
	// is kept for a later restore.
	req, reg := withApp("astonish", nil)
	codeProjectStoreOverride = failingBindingStore{newMemCodeProjects()}
	rec := httptest.NewRecorder()
	SandboxExposePortHandler(rec, portRouteRequest(req, http.MethodPost, "/api/sandbox/containers/"+container+"/expose",
		`{"port":3000,"base_domain":"studio.example.com"}`, map[string]string{"id": container}))
	if rec.Code != http.StatusServiceUnavailable || strings.Contains(rec.Body.String(), "store down") || !strings.Contains(rec.Body.String(), "try again later") {
		t.Fatalf("unclassified expose %d %s", rec.Code, rec.Body.String())
	}
	if _, ok := GetSubdomainRouter().LookupTarget(legacy); ok {
		t.Fatal("unclassified sandbox got an alias")
	}
	if err := reg.SetBaseDomain(container, "studio.example.com"); err != nil {
		t.Fatal(err)
	}
	GetSubdomainRouter().RegisterHost(legacy, container, "chat-owner", 3000)
	if restorableSubdomainRoute(req, reg, "chat-owner", container) {
		t.Fatal("unclassified sandbox would get its alias back")
	}
	if _, ok := GetSubdomainRouter().LookupTarget(legacy); ok {
		t.Fatal("existing alias of an unclassified sandbox still served")
	}
	if reg.GetBaseDomain(container) != "studio.example.com" {
		t.Fatal("stored base domain dropped for an unclassified sandbox")
	}
	// A sandbox without a registry row is never restored.
	if restorableSubdomainRoute(req, reg, "no-such-session", "astonish-session-none") {
		t.Fatal("unknown sandbox restorable")
	}
	codeProjectStoreOverride = newMemCodeProjects()

	// Once it can be classified, an ordinary sandbox keeps its public route.
	if !restorableSubdomainRoute(req, reg, "chat-owner", container) {
		t.Fatal("ordinary sandbox not restorable after classification recovered")
	}
	req, reg = withApp("astonish", nil)
	if got := expose(req); got != http.StatusOK {
		t.Fatalf("plain sandbox alias: %d", got)
	}
	if _, ok := GetSubdomainRouter().LookupTarget(legacy); !ok {
		t.Fatal("plain sandbox alias not registered")
	}
	if !restorableSubdomainRoute(req, reg, "chat-owner", container) {
		t.Fatal("plain sandbox alias would not be restored")
	}
}

// failingBindingStore fails Code binding lookups (classification unavailable).
type failingBindingStore struct{ *memCodeProjects }

func (failingBindingStore) GetBinding(context.Context, string) (*store.CodeSessionBinding, error) {
	return nil, errors.New("store down")
}
