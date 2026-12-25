package entstore

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	adksession "google.golang.org/adk/session"
)

func TestSessionFileStorageTenantAdmission(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	base, db, err := NewPlatformServices(ctx, Config{DSN: filepath.Join(dir, "platform.db"), DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	org := &store.Organization{ID: uuid.NewString(), Slug: "admission", Name: "Admission", Status: "active"}
	if err = db.Organizations().Create(ctx, org); err != nil {
		t.Fatal(err)
	}
	if err = db.ProvisionOrg(ctx, org.ID, org.Slug); err != nil {
		t.Fatal(err)
	}
	orgStore, err := db.ForOrg(org.Slug)
	if err != nil {
		t.Fatal(err)
	}
	owner := uuid.NewString()
	if err = db.Users().Create(ctx, &store.User{ID: owner, Email: "admission@example.com", DisplayName: "Owner", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err = db.Organizations().AddMember(ctx, owner, org.ID, "member"); err != nil {
		t.Fatal(err)
	}
	ctx, err = execution.WithPrincipal(ctx, execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: owner, OrgSlug: org.Slug, TeamSlug: "eng", Authenticated: true})
	if err != nil {
		t.Fatal(err)
	}
	if err = orgStore.ProvisionPersonalSchema(ctx, owner); err != nil {
		t.Fatal(err)
	}
	handler := TenantMiddleware(db)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scoped := store.FromRequest(r)
		if store.OrgSlugFromContext(r.Context()) != org.Slug || store.TeamSlugFromContext(r.Context()) != "" {
			t.Fatal("authenticated tenant identity was not projected into persistence context")
		}
		if scoped.PersonalSessions == nil {
			t.Fatal("personal Chat store absent without selected team")
		}
		created, err := scoped.PersonalSessions.Create(r.Context(), &adksession.CreateRequest{AppName: "chat", UserID: owner})
		if err != nil {
			t.Fatal(err)
		}
		id := created.Session.ID()
		b := store.FileStorageBinding{Version: 1, Adapter: store.SharedFilesV1, BackendID: "docker", StorageInstanceID: "files", OrgID: org.Slug, ResourceScope: store.FileResourceUser, OwnerID: owner, ResourceID: id, Generation: uuid.NewString()}
		bs := scoped.PersonalSessions.(store.SessionFileBindingStore)
		if _, err = bs.BindSessionFiles(r.Context(), id, b); err != nil {
			t.Fatalf("request-scoped admission: %v", err)
		}
		if _, err = bs.GetSessionFileBinding(r.Context(), id); err != nil {
			t.Fatal(err)
		}
	}))
	req := httptest.NewRequest("POST", "/api/studio/chat", nil)
	req = req.WithContext(store.WithTenantContext(store.WithServices(ctx, base), &store.TenantContext{OrgSlug: org.Slug, UserID: owner}))
	handler.ServeHTTP(httptest.NewRecorder(), req)
}

func TestSessionFileStorageImmutable(t *testing.T) {
	for _, team := range []bool{false, true} {
		t.Run(fmt.Sprint(team), func(t *testing.T) {
			ctx := store.WithTeamSlug(store.WithOrgSlug(context.Background(), "org"), "team")
			owner := uuid.NewString()
			id := uuid.NewString()
			var sessions store.SessionStore
			if team {
				sessions = &teamSessionStore{client: newTeamClient(t)}
			} else {
				sessions = &personalSessionStore{client: newPersonalClient(t)}
			}
			bindings := sessions.(store.SessionFileBindingStore)
			req := &adksession.CreateRequest{AppName: "astonish", UserID: owner, SessionID: id, State: map[string]any{store.FileStorageMetadataKey: "forged"}}
			if _, err := sessions.Create(ctx, req); !errors.Is(err, store.ErrSessionFileForbidden) {
				t.Fatal("forged create", err)
			}
			req.State = nil
			created, err := sessions.Create(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			b := store.FileStorageBinding{Version: 1, Adapter: store.SharedFilesV1, BackendID: "docker", StorageInstanceID: "files", OrgID: "org", ResourceScope: store.FileResourceUser, OwnerID: owner, ResourceID: id, Generation: uuid.NewString()}
			if team {
				b.ResourceScope = store.FileResourceTeam
				b.OwnerID = "team"
			}
			var wg sync.WaitGroup
			failures := make(chan error, 12)
			for i := 0; i < 12; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					_, err := bindings.BindSessionFiles(ctx, id, b)
					if err != nil {
						failures <- err
					}
				}()
			}
			wg.Wait()
			close(failures)
			for err := range failures {
				t.Fatal(err)
			}
			for _, mutate := range []func(*store.SessionMeta){func(m *store.SessionMeta) { m.FileStorage = nil }, func(m *store.SessionMeta) { m.FileStorage.Generation = uuid.NewString() }, func(m *store.SessionMeta) { m.UserID = uuid.NewString() }} {
				if err := sessions.UpdateSessionMeta(ctx, id, mutate); !errors.Is(err, store.ErrSessionFileForbidden) {
					t.Fatal("mutable binding", err)
				}
			}
			if err := sessions.UpdateSessionMeta(ctx, id, func(m *store.SessionMeta) { m.Title = "safe" }); err != nil {
				t.Fatal(err)
			}
			if err := sessions.AppendEvent(ctx, created.Session, &adksession.Event{Actions: adksession.EventActions{StateDelta: map[string]any{store.FileStorageMetadataKey: b}}}); !errors.Is(err, store.ErrSessionFileForbidden) {
				t.Fatal("model binding", err)
			}
			got, err := bindings.GetSessionFileBinding(ctx, id)
			if err != nil || *got != b {
				t.Fatal(got, err)
			}
			got.Generation = uuid.NewString()
			other := b
			other.Generation = uuid.NewString()
			if _, err := bindings.BindSessionFiles(ctx, id, other); !errors.Is(err, store.ErrSessionFileConflict) {
				t.Fatal("replacement", err)
			}
			if _, err := bindings.GetSessionFileBinding(store.WithTeamSlug(ctx, "foreign"), id); team && !errors.Is(err, store.ErrSessionFileForbidden) {
				t.Fatal("foreign team", err)
			}
		})
	}
}
