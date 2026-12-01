package launcher

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

type homeManagerStore struct {
	store.BotStore
	b store.Bot
	r store.BotRun
}

func (s homeManagerStore) Get(context.Context, store.BotID) (*store.Bot, error) { return &s.b, nil }
func (s homeManagerStore) GetRun(context.Context, store.BotID, store.RunID) (*store.BotRun, error) {
	return &s.r, nil
}

type homeManagerBackend struct{ binding sandbox.BotHomeBinding }

func (b homeManagerBackend) EnsureBotHome(context.Context, sandbox.BotHomeScope) (*sandbox.BotHomeBinding, error) {
	return &b.binding, nil
}

func resolveManagerTestBinding(ctx context.Context, repo store.BotStore, id store.BotID) (store.Bot, sandbox.BotHomeBinding, error) {
	p, ok := execution.PrincipalFromContext(ctx)
	if !ok || p.Validate() != nil {
		return store.Bot{}, sandbox.BotHomeBinding{}, store.ErrBotForbidden
	}
	b, err := repo.Get(ctx, id)
	if err != nil {
		return store.Bot{}, sandbox.BotHomeBinding{}, err
	}
	if b.ID != id || b.OwnerID == uuid.Nil || (b.Scope == store.BotScopePersonal && b.OwnerID.String() != p.Subject) {
		return store.Bot{}, sandbox.BotHomeBinding{}, store.ErrBotForbidden
	}
	if b.Home.ID == uuid.Nil || b.Home.BotID != id || b.Home.Scope != b.Scope {
		return store.Bot{}, sandbox.BotHomeBinding{}, store.ErrBotConflict
	}
	return *b, sandbox.BotHomeBinding{Scope: sandbox.BotHomeScope{OrgID: p.OrgSlug, TeamID: p.TeamSlug, UserID: b.OwnerID.String(), BotID: id.String()}, Backend: sandbox.BackendKind(b.Home.Backend), Ref: b.Home.StorageKey}, nil
}
func (b homeManagerBackend) RecoverBotHome(_ context.Context, h *sandbox.BotHomeBinding) error {
	if *h != b.binding {
		return store.ErrBotConflict
	}
	return nil
}

type homeManagerPool struct {
	sandbox.ToolNodePool
	got *sandbox.BotHomeBinding
}

func (p *homeManagerPool) SetBotHome(_ string, b *sandbox.BotHomeBinding) error {
	p.got = b
	return nil
}
func TestBotHomeManagerExactBindingAndFence(t *testing.T) {
	owner, id, runID := uuid.New(), uuid.New(), uuid.New()
	ctx, _ := execution.WithPrincipal(context.Background(), execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: owner.String(), OrgSlug: "org", TeamSlug: "team", Authenticated: true})
	home := store.BotHomeBinding{ID: uuid.New(), BotID: id, Scope: store.BotScopeTeam, Backend: "docker", StorageKey: "opaque", Revision: 1}
	lease := store.BotLease{BotID: id, RunID: runID, Fence: 2, WorkerID: "worker", ExpiresAt: time.Now().Add(time.Minute)}
	repo := homeManagerStore{b: store.Bot{ID: id, OwnerID: owner, Scope: store.BotScopeTeam, Home: home}, r: store.BotRun{ID: runID, BotID: id, SessionID: uuid.New(), Status: store.RunRunning, Lease: lease}}
	pool := &homeManagerPool{}
	backend := homeManagerBackend{binding: sandbox.BotHomeBinding{Scope: sandbox.BotHomeScope{OrgID: "org", TeamID: "team", UserID: owner.String(), BotID: id.String()}, Backend: sandbox.BackendKindDocker, Ref: "opaque"}}
	manager := &BotHomeManager{Backend: backend, Pool: pool, Bots: repo, resolveBinding: resolveManagerTestBinding}
	actual, err := manager.Ensure(ctx, bot.HomeRequest{BotID: id, Scope: store.BotScopeTeam})
	if err != nil || actual != home {
		t.Fatalf("ensure %v %v", actual, err)
	}
	binding := bot.HomeRunBinding{Home: home, PhysicalSessionID: repo.r.SessionID, Lease: lease}
	if err := manager.BindRun(ctx, binding); err != nil || pool.got == nil {
		t.Fatalf("bind %v", err)
	}
	binding.Lease.Fence--
	if err := manager.BindRun(ctx, binding); !errors.Is(err, store.ErrBotConflict) {
		t.Fatalf("stale %v", err)
	}
	backend.binding.Ref = "different"
	manager.Backend = backend
	if _, err := manager.Ensure(ctx, bot.HomeRequest{BotID: id, Scope: store.BotScopeTeam}); !errors.Is(err, store.ErrBotConflict) {
		t.Fatalf("home changed %v", err)
	}
	if _, err := manager.ReadArtifact(ctx, home, store.BotArtifact{}); !errors.Is(err, store.ErrBotUnsupported) {
		t.Fatal(err)
	}
	if err := manager.Delete(ctx, home); !errors.Is(err, store.ErrBotUnsupported) {
		t.Fatal(err)
	}
}

func TestBotHomeManagerRestoredGenerationTeamSwitchRecovery(t *testing.T) {
	owner, id := uuid.New(), uuid.New()
	ctx, _ := execution.WithPrincipal(t.Context(), execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: owner.String(), OrgSlug: "org", TeamSlug: "new-team", Authenticated: true})
	home := store.BotHomeBinding{ID: uuid.New(), BotID: id, Scope: store.BotScopePersonal, Backend: "docker", StorageKey: "restored-7", Revision: 7}
	b := store.Bot{ID: id, OwnerID: owner, Scope: store.BotScopePersonal, Home: home}
	exact := sandbox.BotHomeBinding{Scope: sandbox.BotHomeScope{OrgID: "org", TeamID: "original-team", UserID: owner.String(), BotID: id.String()}, Backend: "docker", Ref: home.StorageKey}
	backend := homeManagerBackend{binding: exact}
	manager := &BotHomeManager{Backend: backend, Pool: &homeManagerPool{}, Bots: homeManagerStore{b: b}, resolveBinding: func(context.Context, store.BotStore, store.BotID) (store.Bot, sandbox.BotHomeBinding, error) {
		return b, exact, nil
	}}
	got, err := manager.Ensure(ctx, bot.HomeRequest{BotID: id, Scope: store.BotScopePersonal})
	if err != nil || got != home {
		t.Fatalf("saved locator not recovered: %+v %v", got, err)
	}
}
func TestBotHomeMissingStorageDoesNotProvision(t *testing.T) {
	owner, id := uuid.New(), uuid.New()
	ctx, _ := execution.WithPrincipal(t.Context(), execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: owner.String(), OrgSlug: "org", TeamSlug: "team", Authenticated: true})
	h := store.BotHomeBinding{ID: uuid.New(), BotID: id, Scope: store.BotScopePersonal, Backend: "docker", StorageKey: "missing", Revision: 1}
	backend := &missingHomeManagerBackend{}
	m := &BotHomeManager{Backend: backend, Pool: &homeManagerPool{}, Bots: homeManagerStore{b: store.Bot{ID: id, OwnerID: owner, Scope: store.BotScopePersonal, Home: h}}, resolveBinding: resolveManagerTestBinding}
	if _, err := m.Ensure(ctx, bot.HomeRequest{BotID: id, Scope: store.BotScopePersonal}); err == nil || backend.ensures != 0 {
		t.Fatalf("missing storage provisioned: ensures=%d err=%v", backend.ensures, err)
	}
}

type executorHomeManagerPool struct {
	homeManagerPool
	reservation store.BotExecutorReservation
}

func (p *executorHomeManagerPool) BindBotRunExecutor(_ string, r store.BotExecutorReservation, _ sandbox.BotExecutorCommit) error {
	p.reservation = r
	return nil
}
func (*executorHomeManagerPool) ReleaseBotRunExecutor(store.BotExecutorIdentity) error { return nil }

func TestBotExecutorHomeManagerReservationBinding(t *testing.T) {
	owner, id, rid, canonical := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	ctx, _ := execution.WithPrincipal(t.Context(), execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: owner.String(), OrgSlug: "org", TeamSlug: "team", Authenticated: true})
	home := store.BotHomeBinding{ID: uuid.New(), BotID: id, Scope: store.BotScopeTeam, Backend: "docker", StorageKey: "opaque", Revision: 1}
	lease := store.BotLease{BotID: id, RunID: rid, Fence: 2, WorkerID: "worker", ExpiresAt: time.Now().Add(time.Minute)}
	repo := homeManagerStore{b: store.Bot{ID: id, OwnerID: owner, Scope: store.BotScopeTeam, Home: home, HomeSessionID: canonical}, r: store.BotRun{ID: rid, BotID: id, SessionID: uuid.New(), Status: store.RunRunning, Lease: lease}}
	backend := homeManagerBackend{binding: sandbox.BotHomeBinding{Scope: sandbox.BotHomeScope{OrgID: "org", TeamID: "team", UserID: owner.String(), BotID: id.String()}, Backend: "docker", Ref: "opaque"}}
	pool := &executorHomeManagerPool{}
	manager := &BotHomeManager{Backend: backend, Pool: pool, Bots: repo, resolveBinding: resolveManagerTestBinding}
	reservation := store.BotExecutorReservation{BotID: id, RunID: rid, Fence: lease.Fence, WorkerID: lease.WorkerID, Home: home, CanonicalSessionID: canonical.String(), Generation: uuid.New()}
	binding := bot.HomeRunBinding{Home: home, PhysicalSessionID: repo.r.SessionID, Lease: lease, Executor: &reservation, ExecutorCommit: func(func() (*store.BotExecutorIdentity, error)) (*store.BotExecutorIdentity, error) {
		t.Fatal("metadata binding submitted compute")
		return nil, nil
	}}
	if err := manager.BindRun(ctx, binding); err != nil || pool.reservation != reservation {
		t.Fatal("reservation not passed", err)
	}
	reservation.Fence++
	if err := manager.BindRun(ctx, binding); !errors.Is(err, store.ErrBotUnsupported) {
		t.Fatal("mismatched reservation admitted", err)
	}
}

type missingHomeManagerBackend struct{ ensures int }

func (b *missingHomeManagerBackend) EnsureBotHome(context.Context, sandbox.BotHomeScope) (*sandbox.BotHomeBinding, error) {
	b.ensures++
	return nil, store.ErrBotNotFound
}
func (*missingHomeManagerBackend) RecoverBotHome(context.Context, *sandbox.BotHomeBinding) error {
	return store.ErrBotNotFound
}

type reconcilingHomeBackend struct {
	homeManagerBackend
	reconciled, deleted bool
	reconcileErr        error
}

func (b *reconcilingHomeBackend) ReconcileBotHomeSessions(ctx context.Context, h *sandbox.BotHomeBinding, authorize func(context.Context) error) error {
	if err := authorize(ctx); err != nil {
		return err
	}
	b.reconciled = true
	return b.reconcileErr
}
func (b *reconcilingHomeBackend) DeleteBotHome(context.Context, *sandbox.BotHomeBinding) error {
	b.deleted = true
	if !b.reconciled {
		return errors.New("deleted before reconciliation")
	}
	return nil
}
func TestBotHomeManagerAuthorizedReconciliation(t *testing.T) {
	for _, mode := range []string{"success", "denied", "reconcile-error", "revoked"} {
		t.Run(mode, func(t *testing.T) {
			id := uuid.New()
			home := store.BotHomeBinding{ID: uuid.New(), BotID: id, Revision: 1, Backend: "docker", StorageKey: "owned"}
			binding := sandbox.BotHomeBinding{Scope: sandbox.BotHomeScope{UserID: "owner", BotID: id.String()}, Backend: sandbox.BackendKindDocker, Ref: "owned"}
			backend := &reconcilingHomeBackend{}
			if mode == "reconcile-error" {
				backend.reconcileErr = errors.New("foreign attachment")
			}
			calls := 0
			manager := &BotHomeManager{Backend: backend, AuthorizeDelete: func(context.Context, store.BotHomeBinding) (*sandbox.BotHomeBinding, error) {
				calls++
				if mode == "denied" || mode == "revoked" && calls > 2 {
					return nil, store.ErrBotConflict
				}
				return &binding, nil
			}}
			err := manager.Delete(t.Context(), home)
			if (err == nil) != (mode == "success") {
				t.Fatalf("delete: %v", err)
			}
			if backend.deleted != (mode == "success") {
				t.Fatal("deletion bypassed authorization/reconciliation")
			}
			if mode == "denied" && backend.reconciled {
				t.Fatal("unauthorized reconciliation")
			}
		})
	}
}
