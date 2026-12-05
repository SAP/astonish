package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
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

func TestBotSandboxDoesNotUseCreatedByFallback(t *testing.T) {
	fix := newOwnershipFixture(t)
	sess, err := fix.registry.GetSession("chat-owner")
	if err != nil {
		t.Fatal(err)
	}
	sess.CreatedBy = "user-owner"
	if err := fix.registry.PutSession(sess); err != nil {
		t.Fatal(err)
	}
	svc := store.FromRequest(fix.ownerReq)
	svc.Sessions = &memSessionStore{metas: map[string]*store.SessionMeta{"chat-owner": {ID: "chat-owner", UserID: "user-owner", BotID: "bot", Purpose: store.SessionPurposeBotHome, Retention: store.SessionRetentionBot}}}
	if sandboxSessionVisible(fix.ownerReq, fix.registry, "chat-owner") {
		t.Fatal("Bot compute allowed through owner fallback")
	}
	rec := httptest.NewRecorder()
	if authorizeSandboxSession(rec, fix.ownerReq, fix.registry, "chat-owner") != nil || rec.Code != 404 {
		t.Fatal("Bot sandbox authorization did not fail closed")
	}
	if _, ok := readFromSandboxContainer(fix.ownerReq, "chat-owner", "/reports/x.md"); ok {
		t.Fatal("Bot artifact resumed generic compute")
	}
	svc.PersonalSessions = &botSessionMetaFixture{err: store.ErrBotUnsupported}
	if sandboxSessionVisible(fix.ownerReq, fix.registry, "chat-owner") {
		t.Fatal("lookup error allowed compute")
	}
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
			if entry != nil && entry.Pinned {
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
	})
}

func TestSandboxTemplateDelete_NonAdmin403(t *testing.T) {
	req := platformSandboxRequest(t, "user-member", "member", &memSessionStore{})
	req = mux.SetURLVars(req, map[string]string{"name": "custom"})
	rec := httptest.NewRecorder()
	SandboxTemplateDeleteHandler(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("template delete status = %d, want 403; body %s", rec.Code, rec.Body.String())
	}
}
