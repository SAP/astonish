package launcher

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/SAP/astonish/pkg/store/entstore"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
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

// cleanupScopeHomeBackend observes the exact context passed to both retirement
// and purge without supplying ownership through the backend itself.
type cleanupScopeHomeBackend struct {
	reconcilingHomeBackend
	observe func(context.Context, *sandbox.BotHomeBinding)
}

func (b *cleanupScopeHomeBackend) ReconcileBotHomeSessions(ctx context.Context, h *sandbox.BotHomeBinding, authorize func(context.Context) error) error {
	b.observe(ctx, h)
	return b.reconcilingHomeBackend.ReconcileBotHomeSessions(ctx, h, authorize)
}

func (b *cleanupScopeHomeBackend) DeleteBotHome(ctx context.Context, h *sandbox.BotHomeBinding) error {
	b.observe(ctx, h)
	return b.reconcilingHomeBackend.DeleteBotHome(ctx, h)
}

func TestBotHomeManagerCleanupScopeProjection(t *testing.T) {
	for _, tc := range []struct {
		name  string
		scope store.BotScope
	}{
		{name: "personal", scope: store.BotScopePersonal},
		{name: "team", scope: store.BotScopeTeam},
		{name: "invalid", scope: store.BotScope("invalid")},
		{name: "empty", scope: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := uuid.New()
			home := store.BotHomeBinding{ID: uuid.New(), BotID: id, Scope: tc.scope, Revision: 1, Backend: "k8s", StorageKey: "exact-generation"}
			// A personal Home retains platform tenant metadata. Cleanup projects
			// SQL ownership without erasing the original org/team or changing its ref.
			exact := sandbox.BotHomeBinding{Scope: sandbox.BotHomeScope{OrgID: "org", TeamID: "team", UserID: "owner", BotID: id.String()}, Backend: sandbox.BackendKindK8s, Ref: home.StorageKey}
			authorizations, observations := 0, 0
			backend := &cleanupScopeHomeBackend{observe: func(ctx context.Context, h *sandbox.BotHomeBinding) {
				observations++
				if authorizations == 0 || h == nil || *h != exact {
					t.Fatal("cleanup reached backend before exact authorized binding validation")
				}
				got, supplied, err := sandbox.BotHomeCleanupScopeFromContext(ctx, h)
				if err != nil || supplied != (tc.scope != "") || got != tc.scope {
					t.Fatalf("projection: scope=%q supplied=%v err=%v", got, supplied, err)
				}
				if supplied {
					other := *h
					other.Ref = "successor-generation"
					if _, present, err := sandbox.BotHomeCleanupScopeFromContext(ctx, &other); !present || !errors.Is(err, store.ErrBotConflict) {
						t.Fatalf("projection escaped exact generation: present=%v err=%v", present, err)
					}
				}
			}}
			manager := &BotHomeManager{Backend: backend, AuthorizeDelete: func(ctx context.Context, got store.BotHomeBinding) (*sandbox.BotHomeBinding, error) {
				authorizations++
				if got != home {
					t.Fatal("authorization received a different SQL home")
				}
				return exact.Clone(), nil
			}}
			err := manager.Delete(t.Context(), home)
			if tc.name == "invalid" {
				if !errors.Is(err, store.ErrBotConflict) || authorizations != 1 || observations != 0 || backend.reconciled || backend.deleted {
					t.Fatalf("invalid scope reached cleanup: err=%v auth=%d observations=%d", err, authorizations, observations)
				}
				return
			}
			if err != nil || observations != 2 || !backend.reconciled || !backend.deleted {
				t.Fatalf("cleanup: err=%v observations=%d reconciled=%v deleted=%v", err, observations, backend.reconciled, backend.deleted)
			}
		})
	}
}

// The pool uses the SQLite callback's epoch (not a generated local epoch) and
// keeps the same physical executor only after exact durable release confirmation.
type durableManagerBackend struct {
	sandbox.Backend
	*retentionForwardingBackend
	token    sandbox.ComputeRunToken
	previous *sandbox.ComputeRunToken
	physical string
	acquires int
}

func (b *durableManagerBackend) Kind() sandbox.BackendKind                                { return sandbox.BackendKindDocker }
func (b *durableManagerBackend) BindBotHomeSession(*sandbox.BotHomeBinding, string) error { return nil }
func (b *durableManagerBackend) PrepareBotRunExecutor(context.Context, store.BotExecutorReservation, sandbox.BotExecutorCommit) (*store.BotExecutorIdentity, error) {
	panic("legacy admission bypass")
}
func (b *durableManagerBackend) RevokeBotRunExecutor(context.Context, store.BotExecutorIdentity) error {
	return nil
}
func (b *durableManagerBackend) VerifyBotRunExecutor(context.Context, store.BotExecutorIdentity) error {
	return nil
}
func (b *durableManagerBackend) AcquireComputeRun(_ context.Context, _ string, _ sandbox.SessionSpec, token sandbox.ComputeRunToken, previous *sandbox.ComputeRunToken) error {
	b.acquires++
	b.token, b.previous = token, previous
	return nil
}
func (b *durableManagerBackend) TerminateComputeRun(context.Context, string, sandbox.ComputeRunToken) error {
	return nil
}
func (b *durableManagerBackend) VerifyComputeRunRevoked(_ context.Context, _ string, token sandbox.ComputeRunToken) error {
	if token != b.token {
		return store.ErrBotConflict
	}
	return nil
}
func (b *durableManagerBackend) DestroyComputeRun(context.Context, string, sandbox.ComputeRunToken) error {
	return nil
}
func (b *durableManagerBackend) StopComputeRun(context.Context, string, sandbox.ComputeRunToken) error {
	return nil
}
func (b *durableManagerBackend) BindComputeRunContext(ctx context.Context, _ sandbox.ComputeRunToken) context.Context {
	return ctx
}
func (b *durableManagerBackend) Exec(ctx context.Context, id string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if id == "" || len(spec.Command) != 2 || spec.Command[0] != "/usr/local/bin/astonish" || spec.Command[1] != "node" {
		return nil, store.ErrBotConflict
	}
	return &sandbox.ExecResult{Stdout: []byte("{\"id\":\"1\",\"result\":{\"stdout\":\"worker-bytes\",\"exit_code\":0}}\n")}, nil
}
func (b *durableManagerBackend) BotComputeAdmissionSpec(_ context.Context, r store.BotExecutorReservation, spec sandbox.SessionSpec) (sandbox.SessionSpec, store.BotExecutorSubmissionIntent, error) {
	owner := r.HomeScope.UserID
	if r.Home.Scope == store.BotScopeTeam {
		owner = r.HomeScope.TeamID
	}
	return spec, store.BotExecutorSubmissionIntent{BotID: r.BotID, OrgID: r.HomeScope.OrgID, Scope: r.Home.Scope, OwnerID: owner, Backend: "docker", DeploymentLocator: "test-daemon", ResourceName: "exact-bot", RecipeDigest: strings.Repeat("a", 64), Incarnation: uuid.New()}, nil
}
func (b *durableManagerBackend) BotComputeIdentity(_ context.Context, r store.BotExecutorReservation, token sandbox.ComputeRunToken) (*store.BotExecutorIdentity, error) {
	if token != b.token {
		return nil, store.ErrBotConflict
	}
	return &store.BotExecutorIdentity{Reservation: r, Backend: "docker", DeploymentLocator: "test-daemon", ResourceName: "exact-bot", ResourceID: b.physical}, nil
}
func TestBotComputeDurableManagerSQLiteAdmission(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			f, repo := durableScheduleFixture(t, scope)
			ctx, p := f.ctx, f.req.Principal
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			b, err := repo.Get(ctx, f.req.Bot.ID)
			must(err)
			// A canonical shared-files reference: Home selection validates its
			// encoded ownership against the Bot row.
			homeScope := sandbox.BotHomeScope{OrgID: p.OrgSlug, TeamID: p.TeamSlug, UserID: p.Subject, BotID: b.ID.String()}
			shared, err := (&sandbox.BotFileService{Client: &sandbox.FileServiceClient{}, Backend: sandbox.BackendKindDocker, StorageInstanceID: "durable-test"}).NewOwnedSessionBinding(homeScope, scope, b.HomeSessionID.String(), "")
			must(err)
			home := store.BotHomeBinding{ID: uuid.New(), BotID: b.ID, Scope: scope, Backend: "docker", StorageKey: shared.Ref, Revision: 1}
			service, err := execution.WithPrincipal(ctx, execution.Principal{Kind: execution.PrincipalKindService, ClientID: "durable-test", Authentication: execution.AuthMethod("internal"), Surface: execution.SurfaceCode, OrgSlug: p.OrgSlug, TeamSlug: p.TeamSlug, Authenticated: true, Scopes: []string{entstore.BotHomeRegistrationScope, store.BotCleanupScope}})
			must(err)
			must(entstore.RegisterBotHomeBinding(service, repo, entstore.BotHomeRegistration{BotID: b.ID, ExpectedRevision: b.Revision, Home: home}, func(context.Context, entstore.BotHomeRegistration) error { return nil }))
			physical := &durableManagerBackend{retentionForwardingBackend: &retentionForwardingBackend{homeManagerBackend: homeManagerBackend{binding: sandbox.BotHomeBinding{Scope: sandbox.BotHomeScope{OrgID: p.OrgSlug, TeamID: p.TeamSlug, UserID: p.Subject, BotID: b.ID.String()}, Backend: "docker", Ref: home.StorageKey}}}, physical: "immutable-container"}
			must(f.services.Platform.(*entstore.Store).InstallBotContentHomeBackend(physical))
			must(entstore.SelectBotHomeConfiguration(ctx, repo, physical.binding, physical))
			pool := sandbox.NewBackendPool(physical, sandbox.ResourceLimits{})
			defer pool.Cleanup()
			// Trace wrappers must preserve this metadata capability: otherwise BindRun
			// returns via the legacy fallback without canonical aliasing or admission.
			manager := &BotHomeManager{Backend: struct {
				sandbox.BotHomeBackend
				sandbox.BotHomeRecoveryBackend
				sandbox.BotHomeSessionBinder
			}{physical, physical, physical}, Pool: pool, Bots: repo}
			var old sandbox.ComputeRunToken
			var oldIdentity store.BotExecutorIdentity
			for n := 1; n <= 2; n++ {
				run, err := repo.RequestRun(ctx, store.BotRunRequest{BotID: b.ID, Version: b.Version, Trigger: store.TriggerManual, IdempotencyKey: fmt.Sprintf("durable-%d", n), Instructions: "Controlled assignment"})
				must(err)
				worker := execution.WithBotRunIdentity(ctx, execution.BotRunIdentity{BotID: b.ID, RunID: run.ID, Version: b.Version, ActorID: p.Subject, OrgSlug: p.OrgSlug, TeamSlug: p.TeamSlug})
				lease, err := repo.ClaimRun(worker, store.BotClaimRequest{BotID: b.ID, RunID: run.ID, WorkerID: "durable-worker", ExpiresAt: time.Now().Add(time.Minute)})
				must(err)
				reservation, err := repo.(store.BotRunExecutorStore).ReserveBotRunExecutor(worker, lease, home)
				must(err)
				run, err = repo.GetRun(worker, b.ID, run.ID)
				must(err)
				bindErr := manager.BindRun(worker, bot.HomeRunBinding{Home: home, PhysicalSessionID: run.SessionID, Lease: lease, Executor: reservation, ExecutorCommit: func(func() (*store.BotExecutorIdentity, error)) (*store.BotExecutorIdentity, error) {
					panic("legacy SQL callback")
				}})
				if bindErr != nil {
					control, controlErr := repo.(store.BotRunExecutorStore).GetBotRunExecutor(ctx, b.ID, run.ID, lease.Fence)
					t.Fatalf("bind: %v control=%+v err=%v", bindErr, control, controlErr)
				}
				client := pool.GetOrCreate(run.SessionID.String())
				if err := client.EnsureReady(run.SessionID.String()); err != nil {
					t.Fatalf("private worker readiness after durable Home binding: %v", err)
				}
				result, err := client.Call(run.SessionID.String(), "shell_command", map[string]any{"command": "printf worker-bytes"})
				must(err)
				if !strings.Contains(string(result), "worker-bytes") {
					t.Fatalf("private worker shell result: %s", result)
				}
				if _, err := pool.(sandbox.ComputeRunPool).AcquireRun(worker, run.SessionID.String()); !errors.Is(err, sandbox.ErrComputeLifecycleBusy) {
					t.Fatalf("concurrent admission was not rejected: %v", err)
				}
				a, err := repo.(store.BotExecutorAdmissionStore).GetBotRunExecutorAdmission(ctx, b.ID, run.ID, lease.Fence)
				must(err)
				if uint64(physical.token.Epoch) != a.Epoch || a.Epoch != uint64(n) || physical.token.RunID != run.ID || uuid.UUID(physical.token.Incarnation) != a.Intent.Incarnation {
					t.Fatal("backend did not use durable authority", physical.token, a)
				}
				if n == 2 && (physical.previous == nil || *physical.previous != old || physical.token.Incarnation != old.Incarnation) {
					t.Fatal("exact physical predecessor was not reused")
				}
				bound, err := repo.(store.BotRunExecutorStore).GetBotRunExecutor(ctx, b.ID, run.ID, lease.Fence)
				must(err)
				if bound.State != store.BotExecutorBound || bound.Identity == nil || bound.Identity.ResourceID != physical.physical {
					t.Fatal("durable physical identity was not bound", bound)
				}
				if n == 2 {
					if err := pool.(sandbox.BotComputeAdmissionPool).ReleaseBotComputeAdmission(ctx, oldIdentity, func(context.Context, store.BotExecutorReleaseProof) error {
						t.Fatal("stale release reached durable confirmation")
						return nil
					}); err == nil {
						t.Fatal("stale predecessor release admitted")
					}
					if err := pool.(sandbox.ComputeRunPool).CancelRun(ctx, b.HomeSessionID.String(), old); !errors.Is(err, sandbox.ErrComputeLifecycleStale) {
						t.Fatal("stale predecessor cancellation admitted", err)
					}
				}
				oldIdentity = *bound.Identity
				old = physical.token
				work, err := repo.(store.BotWorkStore).LoadWork(worker, lease)
				must(err)
				must(repo.CommitRun(worker, store.BotRunCommit{Lease: lease, Status: store.RunCancelled, Report: store.BotReport{Summary: "Controlled fixture joined", Work: store.BuildBotWorkProjection(work)}}))
				control, err := repo.(store.BotRunExecutorStore).BeginBotRunExecutorRevocation(service, b.ID, run.ID, lease.Fence)
				must(err)
				must(pool.(sandbox.BotComputeAdmissionPool).ReleaseBotComputeAdmission(ctx, *control.Identity, func(c context.Context, proof store.BotExecutorReleaseProof) error {
					if proof.Epoch != a.Epoch || proof.Ownership.ResourceID != physical.physical {
						return store.ErrBotConflict
					}
					trusted := store.WithBotExecutorReleaseVerifier(service, func(context.Context, store.BotExecutorReleaseProof) error {
						return physical.VerifyComputeRunRevoked(c, b.HomeSessionID.String(), physical.token)
					})
					return repo.(store.BotRunExecutorReleaseStore).ConfirmBotRunExecutorReleased(trusted, proof)
				}))
				released, err := repo.(store.BotRunExecutorStore).GetBotRunExecutor(ctx, b.ID, run.ID, lease.Fence)
				must(err)
				if released.State != store.BotExecutorReleased || released.Identity == nil || released.Identity.ResourceID != physical.physical {
					t.Fatal("exact executor release was not persisted", released)
				}
			}
			if physical.acquires != 2 {
				t.Fatal("unexpected acquisitions", physical.acquires)
			}
		})
	}
}

// Controlled framed private-content service: the SQL admission test remains portable
// on non-Linux hosts and does not bypass the production private-content client.
func installDurableFixtureContentService(t *testing.T, db *entstore.Store) {
	t.Helper()
	objects := map[string][]byte{}
	key := bytes.Repeat([]byte("k"), 32)
	frame := func(w io.Writer, kind byte, data []byte) {
		header := make([]byte, 5)
		header[0] = kind
		binary.BigEndian.PutUint32(header[1:], uint32(len(data)))
		_, _ = w.Write(header)
		_, _ = w.Write(data)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = http.NewResponseController(w).EnableFullDuplex()
		in := bufio.NewReader(r.Body)
		line, _ := in.ReadBytes('\n')
		var request sandbox.FileServiceRequest
		if err := json.Unmarshal(line, &request); err != nil {
			t.Error(err)
			return
		}
		raw, err := base64.RawURLEncoding.DecodeString(strings.Split(request.Capability, ".")[0])
		var g sandbox.FileServiceGrant
		if err != nil || json.Unmarshal(raw, &g) != nil {
			t.Error("invalid capability")
			return
		}
		var q struct {
			Op       string `json:"op"`
			Path     string `json:"path"`
			Size     int64  `json:"size"`
			Kind     string `json:"kind"`
			Revision int64  `json:"revision"`
		}
		if err := json.Unmarshal(request.Request, &q); err != nil {
			t.Error(err)
			return
		}
		switch q.Op {
		case "ensure":
			frame(w, 1, []byte("{\"ready\":true}\n"))
		case "put":
			body := make([]byte, q.Size)
			if _, err := io.ReadFull(in, body); err != nil {
				t.Error(err)
				return
			}
			frame(w, 2, nil)
			_ = http.NewResponseController(w).Flush()
			if decision, _ := in.ReadString('\n'); decision != "commit\n" {
				t.Error("missing fenced commit")
				return
			}
			digest := fmt.Sprintf("%x", sha256.Sum256(body))
			path := fmt.Sprintf("content-v1/%s-%d-%s", q.Kind, q.Revision, strings.ReplaceAll(uuid.NewString(), "-", ""))
			objects[path] = body
			entry, _ := json.Marshal(store.BotFileEntry{Path: path, SizeBytes: q.Size, SHA256: digest})
			frame(w, 1, append(entry, '\n'))
		case "open":
			body, ok := objects[q.Path]
			if !ok {
				t.Errorf("missing private object %s", q.Path)
				return
			}
			entry, _ := json.Marshal(store.BotFileEntry{Path: q.Path, SizeBytes: int64(len(body)), SHA256: fmt.Sprintf("%x", sha256.Sum256(body))})
			frame(w, 1, append(entry, '\n'))
			frame(w, 1, body)
		default:
			t.Errorf("unexpected content operation %s", q.Op)
			return
		}
		receipt, _ := json.Marshal(sandbox.FileServiceReceipt{OperationID: g.OperationID, RequestDigest: g.RequestDigest, State: sandbox.FileServiceDurable})
		frame(w, 3, receipt)
	}))
	t.Cleanup(server.Close)
	if err := db.InstallBotContentFileService(&sandbox.FileServiceClient{URL: server.URL}, "durable-files", "durable-files", func(g sandbox.FileServiceGrant) (string, error) { return sandbox.SignFileServiceGrant(key, g) }); err != nil {
		t.Fatal(err)
	}
}

func durableScheduleFixture(t *testing.T, scope store.BotScope) (*botFactoryFixture, store.BotStore) {
	t.Helper()
	f := newBotFactoryFixture(t)
	dir := t.TempDir()
	_, db, err := entstore.NewPlatformServices(f.ctx, entstore.Config{DSN: filepath.Join(dir, "platform.db"), DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	installDurableFixtureContentService(t, db)
	p := f.req.Principal
	org := &store.Organization{ID: uuid.NewString(), Slug: p.OrgSlug, Name: "Schedules", Status: "active"}
	if err := db.Organizations().Create(f.ctx, org); err != nil {
		t.Fatal(err)
	}
	if err := db.ProvisionOrg(f.ctx, org.ID, org.Slug); err != nil {
		t.Fatal(err)
	}
	ods, err := db.ForOrg(org.Slug)
	if err != nil {
		t.Fatal(err)
	}
	team := &store.Team{ID: uuid.NewString(), Slug: p.TeamSlug, Name: "Schedules", SchemaName: "team_schedules"}
	if err := ods.Teams().CreateTeam(f.ctx, team); err != nil {
		t.Fatal(err)
	}
	if err := db.Users().Create(f.ctx, &store.User{ID: p.Subject, Email: "schedules@example.test", DisplayName: "Owner", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err := db.Organizations().AddMember(f.ctx, p.Subject, org.ID, "member"); err != nil {
		t.Fatal(err)
	}
	if err := ods.Teams().AddMember(f.ctx, &store.TeamMembership{UserID: p.Subject, TeamID: team.ID, Role: "admin"}); err != nil {
		t.Fatal(err)
	}
	fileFactory := f.services.BotFilesFactory
	f.services, err = BotChatServicesForOwner(ods, p, scope)
	if err != nil {
		t.Fatal(err)
	}
	// Supply the same live authority dependencies as production tenant loading.
	// The users and memberships above must be checked at model/tool boundaries.
	f.services.Platform, f.services.TenantRouter = db, db
	// Store scoping does not provision retained Home files. Preserve the explicit
	// file capability and critical documents seeded by newBotFactoryFixture.
	f.services.BotFilesFactory = fileFactory
	if f.services.Scheduler == nil {
		t.Fatal("owner-scoped services omitted the team scheduler")
	}
	if scope == store.BotScopePersonal && f.services.PersonalScheduler == nil {
		t.Fatal("owner-scoped services omitted the personal scheduler")
	}
	if scope == store.BotScopeTeam && f.services.PersonalScheduler != nil {
		t.Fatal("team services exposed a personal scheduler")
	}
	repo := f.services.Bots
	dbPath := filepath.Join(dir, "orgs", p.OrgSlug, "teams", p.TeamSlug+".db")
	if scope == store.BotScopePersonal {
		repo = f.services.PersonalBots
		dbPath = filepath.Join(dir, "orgs", p.OrgSlug, "personal", p.Subject+".db")
	}
	b, err := repo.Create(f.ctx, store.BotCreateRequest{Name: "Schedules", OwnerID: f.req.Bot.OwnerID, Version: func() store.BotVersion {
		v := store.DefaultBotVersion()
		v.Charter = "Controlled authority fixture"
		return v
	}(), IdempotencyKey: "schedule"})
	if err != nil {
		t.Fatal(err)
	}
	// Activation infrastructure is covered independently; seed active lifecycle.
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = raw.ExecContext(f.ctx, "UPDATE bots SET status='active' WHERE id=?", b.ID.String())
	_ = raw.Close()
	if err != nil {
		t.Fatal(err)
	}
	f.req.Bot.ID = b.ID
	wrapped := scheduleTestRepo{BotStore: repo, BotTriggerStore: repo.(store.BotTriggerStore), f: f}
	if scope == store.BotScopePersonal {
		f.services.PersonalBots = wrapped
	} else {
		f.services.Bots = wrapped
	}
	prepare := f.cfg.Prepare
	f.cfg.Prepare = func(ctx context.Context, q bot.RunRequest, s *BotChatScope) (*BotChatSafeResources, error) {
		r, err := prepare(ctx, q, s)
		if err != nil {
			return r, err
		}
		r.Tools, err = BotScheduleTools(q, s)
		return r, err
	}
	return f, repo
}
