package entstore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	adksession "google.golang.org/adk/session"
)

func TestSessionFileCommitProductionSQLite(t *testing.T) {
	for _, team := range []bool{false, true} {
		t.Run(fmt.Sprint(team), func(t *testing.T) {
			ctx := context.Background()
			dir := t.TempDir()
			_, db, err := NewPlatformServices(ctx, Config{DSN: filepath.Join(dir, "platform.db"), DataDir: dir})
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			must := func(e error) {
				t.Helper()
				if e != nil {
					t.Fatal(e)
				}
			}
			org := &store.Organization{ID: uuid.NewString(), Slug: "files", Name: "Files", Status: "active"}
			must(db.Organizations().Create(ctx, org))
			must(db.ProvisionOrg(ctx, org.ID, org.Slug))
			ods, err := db.ForOrg(org.Slug)
			must(err)
			user := &store.User{ID: uuid.NewString(), Email: "owner@example.com", DisplayName: "Owner", Status: "active"}
			must(db.Users().Create(ctx, user))
			must(db.Organizations().AddMember(ctx, user.ID, org.ID, "member"))
			must(ods.ProvisionPersonalSchema(ctx, user.ID))
			var sessions store.SessionStore = ods.ForUser(user.ID).Sessions()
			slug := "eng"
			tm := &store.Team{ID: uuid.NewString(), Slug: "eng", Name: "Eng", SchemaName: "team_eng"}
			if team {
				slug = tm.Slug
				must(ods.Teams().CreateTeam(ctx, tm))
				must(ods.ProvisionTeam(ctx, tm.Slug))
				must(ods.Teams().AddMember(ctx, &store.TeamMembership{UserID: user.ID, TeamID: tm.ID, Role: "member"}))
				sessions = ods.ForTeam(slug).Sessions()
			}
			ctx = store.WithTeamSlug(store.WithOrgSlug(ctx, org.Slug), slug)
			ctx, err = execution.WithPrincipal(ctx, execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: user.ID, OrgSlug: org.Slug, TeamSlug: slug, Authenticated: true})
			must(err)
			id := uuid.NewString()
			_, err = sessions.Create(ctx, &adksession.CreateRequest{AppName: "chat", UserID: user.ID, SessionID: id})
			must(err)
			b := store.FileStorageBinding{Version: 1, Adapter: store.SharedFilesV1, BackendID: "docker", StorageInstanceID: "files", OrgID: org.Slug, ResourceScope: store.FileResourceUser, OwnerID: user.ID, ResourceID: id, Generation: uuid.NewString()}
			if team {
				b.ResourceScope = store.FileResourceTeam
				b.OwnerID = slug
			}
			bs := sessions.(store.SessionFileBindingStore)
			_, err = bs.BindSessionFiles(ctx, id, b)
			must(err)
			gate := sessions.(interface {
				WithSessionFileCommit(context.Context, store.FileStorageBinding, func() error) error
			})
			path := filepath.Join(dir, "public-file")
			calls := 0
			callback := func() error { calls++; return os.WriteFile(path, []byte("original"), 0600) }
			forged := b
			forged.Generation = uuid.NewString()
			if err = gate.WithSessionFileCommit(ctx, forged, callback); !errors.Is(err, store.ErrSessionFileForbidden) {
				t.Fatal("forged binding", err)
			}
			if calls != 0 {
				t.Fatal("denied create called callback")
			}
			must(gate.WithSessionFileCommit(ctx, b, callback))
			if calls != 1 {
				t.Fatal(calls)
			}
			terminalFailure := errors.New("terminal receipt failed")
			failureCalls := 0
			if err = gate.WithSessionFileCommit(ctx, b, func() error { failureCalls++; return terminalFailure }); !errors.Is(err, terminalFailure) || failureCalls != 1 {
				t.Fatal("callback retried or error lost", err, failureCalls)
			}
			if !team {
				ps := sessions.(*personalSessionStore)
				_, err = ps.fileScope.db.ExecContext(ctx, `UPDATE sessions SET user_id = $1 WHERE id = $2`, uuid.NewString(), id)
				must(err)
				if err = gate.WithSessionFileCommit(ctx, b, callback); !errors.Is(err, store.ErrSessionFileForbidden) || calls != 1 {
					t.Fatal("owner-binding mismatch", err, calls)
				}
				_, err = ps.fileScope.db.ExecContext(ctx, `UPDATE sessions SET user_id = $1 WHERE id = $2`, user.ID, id)
				must(err)
			} else {
				must(ods.Teams().SetRole(ctx, user.ID, tm.ID, "viewer"))
				if _, err = bs.GetSessionFileBinding(ctx, id); !errors.Is(err, store.ErrSessionFileForbidden) {
					t.Fatal("viewer read must be denied", err)
				}
				if err = gate.WithSessionFileCommit(ctx, b, callback); !errors.Is(err, store.ErrSessionFileForbidden) || calls != 1 {
					t.Fatal("viewer write", err, calls)
				}
				must(ods.Teams().SetRole(ctx, user.ID, tm.ID, "member"))
			}
			other, err := execution.WithPrincipal(ctx, execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: uuid.NewString(), OrgSlug: org.Slug, TeamSlug: slug, Authenticated: true})
			must(err)
			if _, err = bs.GetSessionFileBinding(other, id); !errors.Is(err, store.ErrSessionFileForbidden) {
				t.Fatal("cross-user resolver", err)
			}
			entered, release, finished := make(chan struct{}), make(chan struct{}), make(chan error, 1)
			commitCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			go func() {
				finished <- gate.WithSessionFileCommit(commitCtx, b, func() error { close(entered); <-release; return nil })
			}()
			<-entered
			cancel() // locks remain until transport callback has joined, not ctx.Done
			revoked := make(chan error, 1)
			go func() {
				if team {
					revoked <- ods.Teams().RemoveMember(context.Background(), user.ID, tm.ID)
				} else {
					revoked <- db.Organizations().RemoveMember(context.Background(), user.ID, org.ID)
				}
			}()
			select {
			case err := <-revoked:
				t.Fatalf("revocation did not wait for terminal callback: %v", err)
			case <-time.After(100 * time.Millisecond):
			}
			close(release)
			must(<-finished)
			must(<-revoked)
			if err = gate.WithSessionFileCommit(ctx, b, func() error { calls++; return os.WriteFile(path, []byte("overwrite"), 0600) }); !errors.Is(err, store.ErrSessionFileForbidden) {
				t.Fatal("revoked overwrite", err)
			}
			got, err := os.ReadFile(path)
			must(err)
			if string(got) != "original" || calls != 1 {
				t.Fatal(string(got), calls)
			}
			if _, err = bs.GetSessionFileBinding(ctx, id); !errors.Is(err, store.ErrSessionFileForbidden) {
				t.Fatal("revoked resolver", err)
			}
		})
	}
}

// Regression: a Studio chat request resolving its session file binding while
// the Bot worker held a personal-store transaction (PurgeDeleted ->
// botMembership reads platform.db) deadlocked the daemon. Production SQLite
// pools hold one connection each, so both paths must take the scope database
// before platform.db. Covers the read resolver and the upload commit barrier.
func TestSessionFileBindingDoesNotDeadlockWithScopeTransaction(t *testing.T) {
	for _, team := range []bool{false, true} {
		for _, upload := range []bool{false, true} {
			t.Run(fmt.Sprintf("team=%v/upload=%v", team, upload), func(t *testing.T) {
				ctx := context.Background()
				dir := t.TempDir()
				_, db, err := NewPlatformServices(ctx, Config{DSN: filepath.Join(dir, "platform.db"), DataDir: dir})
				if err != nil {
					t.Fatal(err)
				}
				// Cleanups run LIFO: the Bot transaction registered below is
				// rolled back before Close, so a regression fails fast instead
				// of hanging in Close until the go test timeout.
				t.Cleanup(func() { db.Close() })
				must := func(e error) {
					t.Helper()
					if e != nil {
						t.Fatal(e)
					}
				}
				org := &store.Organization{ID: uuid.NewString(), Slug: "files", Name: "Files", Status: "active"}
				must(db.Organizations().Create(ctx, org))
				must(db.ProvisionOrg(ctx, org.ID, org.Slug))
				ods, err := db.ForOrg(org.Slug)
				must(err)
				user := &store.User{ID: uuid.NewString(), Email: "owner@example.com", DisplayName: "Owner", Status: "active"}
				must(db.Users().Create(ctx, user))
				must(db.Organizations().AddMember(ctx, user.ID, org.ID, "member"))
				must(ods.ProvisionPersonalSchema(ctx, user.ID))
				var sessions store.SessionStore = ods.ForUser(user.ID).Sessions()
				slug := "eng"
				if team {
					tm := &store.Team{ID: uuid.NewString(), Slug: slug, Name: "Eng", SchemaName: "team_eng"}
					must(ods.Teams().CreateTeam(ctx, tm))
					must(ods.ProvisionTeam(ctx, tm.Slug))
					must(ods.Teams().AddMember(ctx, &store.TeamMembership{UserID: user.ID, TeamID: tm.ID, Role: "member"}))
					sessions = ods.ForTeam(slug).Sessions()
				}
				ctx = store.WithTeamSlug(store.WithOrgSlug(ctx, org.Slug), slug)
				ctx, err = execution.WithPrincipal(ctx, execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: user.ID, OrgSlug: org.Slug, TeamSlug: slug, Authenticated: true})
				must(err)
				id := uuid.NewString()
				_, err = sessions.Create(ctx, &adksession.CreateRequest{AppName: "chat", UserID: user.ID, SessionID: id})
				must(err)
				b := store.FileStorageBinding{Version: 1, Adapter: store.SharedFilesV1, BackendID: "docker", StorageInstanceID: "files", OrgID: org.Slug, ResourceScope: store.FileResourceUser, OwnerID: user.ID, ResourceID: id, Generation: uuid.NewString()}
				if team {
					b.ResourceScope = store.FileResourceTeam
					b.OwnerID = slug
				}
				bs := sessions.(store.SessionFileBindingStore)
				_, err = bs.BindSessionFiles(ctx, id, b)
				must(err)
				gate := sessions.(interface {
					WithSessionFileCommit(context.Context, store.FileStorageBinding, func() error) error
				})
				var scope *sessionFileScope
				if team {
					scope = sessions.(*teamSessionStore).fileScope
				} else {
					scope = sessions.(*personalSessionStore).fileScope
				}
				platformDB := scope.org.parentStore.platformDB

				// Bot-worker shape: hold the scope database's only connection in
				// a transaction, then read platform.db (botMembership).
				botTx, err := scope.db.BeginTx(ctx, nil)
				must(err)
				var rollbackOnce sync.Once
				rollback := func() { rollbackOnce.Do(func() { _ = botTx.Rollback() }) }
				t.Cleanup(rollback)
				waits := scope.db.Stats().WaitCount
				resolved := make(chan error, 1)
				go func() {
					if upload {
						resolved <- gate.WithSessionFileCommit(ctx, b, func() error { return nil })
						return
					}
					_, err := bs.GetSessionFileBinding(ctx, id)
					resolved <- err
				}()
				// Under either lock order the resolver ends up queued on the
				// scope connection; once it is, whatever it took first is held.
				deadline := time.Now().Add(5 * time.Second)
				for scope.db.Stats().WaitCount == waits {
					select {
					case err := <-resolved:
						// Finished without queuing: surface the real error
						// (e.g. a setup mistake) instead of a misleading timeout.
						t.Fatalf("resolver returned before queuing on the scope database connection: %v", err)
					default:
					}
					if time.Now().After(deadline) {
						t.Fatal("resolver never queued on the scope database connection")
					}
					time.Sleep(time.Millisecond)
				}
				membership := make(chan error, 1)
				go func() {
					var n int
					membership <- platformDB.QueryRowContext(context.Background(), `SELECT count(*) FROM users`).Scan(&n)
				}()
				select {
				case err := <-membership:
					must(err)
				case <-time.After(5 * time.Second):
					rollback()
					t.Fatal("deadlock: Bot transaction cannot read platform.db while a session file binding is resolved")
				}
				rollback()
				select {
				case err := <-resolved:
					must(err)
				case <-time.After(5 * time.Second):
					t.Fatal("session file binding never resolved")
				}
			})
		}
	}
}

// Review item 3: file reads must not take write locks on org-wide authority
// rows. Reads must issue no row-modifying statements (no-op UPDATEs count as
// changes in SQLite and take row locks on Postgres); uploads still do.
func TestSessionFileReadsDoNotTakeAuthorityWriteLocks(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	_, db, err := NewPlatformServices(ctx, Config{DSN: filepath.Join(dir, "platform.db"), DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	org := &store.Organization{ID: uuid.NewString(), Slug: "files", Name: "Files", Status: "active"}
	must(db.Organizations().Create(ctx, org))
	must(db.ProvisionOrg(ctx, org.ID, org.Slug))
	ods, err := db.ForOrg(org.Slug)
	must(err)
	user := &store.User{ID: uuid.NewString(), Email: "reader@example.com", DisplayName: "Reader", Status: "active"}
	must(db.Users().Create(ctx, user))
	must(db.Organizations().AddMember(ctx, user.ID, org.ID, "member"))
	must(ods.ProvisionPersonalSchema(ctx, user.ID))
	sessions := ods.ForUser(user.ID).Sessions()
	ctx = store.WithTeamSlug(store.WithOrgSlug(ctx, org.Slug), "eng")
	ctx, err = execution.WithPrincipal(ctx, execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: user.ID, OrgSlug: org.Slug, TeamSlug: "eng", Authenticated: true})
	must(err)
	id := uuid.NewString()
	_, err = sessions.Create(ctx, &adksession.CreateRequest{AppName: "chat", UserID: user.ID, SessionID: id})
	must(err)
	b := store.FileStorageBinding{Version: 1, Adapter: store.SharedFilesV1, BackendID: "docker", StorageInstanceID: "files", OrgID: org.Slug, ResourceScope: store.FileResourceUser, OwnerID: user.ID, ResourceID: id, Generation: uuid.NewString()}
	bs := sessions.(store.SessionFileBindingStore)
	_, err = bs.BindSessionFiles(ctx, id, b)
	must(err)
	scope := sessions.(*personalSessionStore).fileScope
	// SQLite pools here hold one connection, so total_changes() observes every
	// statement the scope ran (including no-op UPDATE "locks").
	changes := func() (int64, int64) {
		var platform, session int64
		must(scope.org.parentStore.platformDB.QueryRowContext(ctx, `SELECT total_changes()`).Scan(&platform))
		must(scope.db.QueryRowContext(ctx, `SELECT total_changes()`).Scan(&session))
		return platform, session
	}
	p0, s0 := changes()
	for i := 0; i < 3; i++ {
		got, err := bs.GetSessionFileBinding(ctx, id)
		if err != nil || got == nil || *got != b {
			t.Fatalf("read failed: %v %+v", err, got)
		}
	}
	if p1, s1 := changes(); p1 != p0 || s1 != s0 {
		t.Fatalf("reads modified authority rows: platform %d->%d session %d->%d", p0, p1, s0, s1)
	}
	gate := sessions.(interface {
		WithSessionFileCommit(context.Context, store.FileStorageBinding, func() error) error
	})
	must(gate.WithSessionFileCommit(ctx, b, func() error { return nil }))
	if p2, s2 := changes(); p2 == p0 || s2 == s0 {
		t.Fatal("upload commit barrier no longer locks authority rows")
	}
}
