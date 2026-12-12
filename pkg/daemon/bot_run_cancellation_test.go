package daemon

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

type cancellationJoinRuntime struct {
	bot.Runtime
	lease store.BotLease
	err   error
}

func (r *cancellationJoinRuntime) JoinRun(_ context.Context, lease store.BotLease) error {
	r.lease = lease
	return r.err
}

func TestBotRunCancellationJoinsThroughWrappersAndStillDestroys(t *testing.T) {
	id, rid, owner := uuid.New(), uuid.New(), uuid.New()
	ctx, err := execution.WithPrincipal(t.Context(), execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodLocalOS, Surface: execution.SurfaceCode, Subject: owner.String(), OrgSlug: "org", TeamSlug: "team", Authenticated: true})
	if err != nil {
		t.Fatal(err)
	}
	lease := store.BotLease{BotID: id, RunID: rid, Fence: 3, WorkerID: "fixture"}
	repo := &cancellationReceiptStore{bot: store.Bot{ID: id, OwnerID: owner, Revision: 2}, run: store.BotRun{BotID: id, ID: rid, SessionID: uuid.New(), Status: store.RunInterrupted, Lease: lease}}
	joinErr := errors.New("host transport join failed")
	runtime := &cancellationJoinRuntime{err: joinErr}
	ended := false
	wrapped := botStartupReadRuntime{Runtime: botMeteredRuntime{Runtime: runtime}, end: func() { ended = true }}
	physical := &cancellationReceiptBackend{}
	worker := &BotWorker{runtime: wrapped, config: BotWorkerConfig{WorkerID: "fixture", Sandbox: physical}}
	if err := worker.confirmCancelledRun(ctx, repo, id, rid); !errors.Is(err, joinErr) {
		t.Fatalf("join failure lost: %v", err)
	}
	if runtime.lease != lease || !ended || !repo.confirmed || physical.session != repo.run.SessionID.String() {
		t.Fatal("exact join or destructive receipt missing")
	}
}

type cancellationReceiptBackend struct {
	sandbox.Backend
	err     error
	session string
}

func (b *cancellationReceiptBackend) VerifySessionDestroyed(_ context.Context, id string) error {
	b.session = id
	return b.err
}

type cancellationReceiptStore struct {
	store.BotStore
	run         store.BotRun
	bot         store.Bot
	confirmed   bool
	confirmErr  error
	confirmCall int
}

func (s *cancellationReceiptStore) GetRun(context.Context, store.BotID, store.RunID) (*store.BotRun, error) {
	return &s.run, nil
}
func (s *cancellationReceiptStore) Get(context.Context, store.BotID) (*store.Bot, error) {
	return &s.bot, nil
}
func (s *cancellationReceiptStore) ConfirmCleanup(ctx context.Context, q store.BotCleanupRequest) error {
	s.confirmCall++
	if s.confirmErr != nil {
		return s.confirmErr
	}
	p, ok := execution.PrincipalFromContext(ctx)
	if !ok || p.Kind != execution.PrincipalKindService || !p.HasScope(store.BotCleanupScope) {
		return store.ErrBotForbidden
	}
	if q.RunID != s.run.ID || q.RunFence != s.run.Lease.Fence || q.Fence != q.RunFence+1 || q.Home != s.bot.Home {
		return store.ErrBotConflict
	}
	verify, ok := store.BotCleanupVerifierFromContext(ctx)
	if !ok {
		return store.ErrBotForbidden
	}
	if err := verify(ctx, q); err != nil {
		return err
	}
	s.confirmed = true
	return nil
}
func (s *cancellationReceiptStore) ConfirmBotRunTeardown(ctx context.Context, q store.BotRunTeardownConfirmation) error {
	verify, ok := store.BotRunTeardownVerifierFromContext(ctx)
	if !ok {
		return store.ErrBotForbidden
	}
	if q.BotID != s.run.BotID || q.RunID != s.run.ID || q.SessionID != s.run.SessionID || q.RunFence != s.run.Lease.Fence {
		return store.ErrBotConflict
	}
	if err := verify(ctx, q); err != nil {
		return err
	}
	s.confirmed = true
	return nil
}

type withdrawalReceiptStore struct {
	*cancellationReceiptStore
	control store.BotExecutorControl
}

func (s *withdrawalReceiptStore) ReserveBotRunExecutor(context.Context, store.BotLease, store.BotHomeBinding) (*store.BotExecutorReservation, error) {
	return nil, store.ErrBotUnsupported
}
func (s *withdrawalReceiptStore) WithBotRunExecutorCommit(context.Context, store.BotExecutorReservation, func() (*store.BotExecutorIdentity, error)) (*store.BotExecutorIdentity, error) {
	return nil, store.ErrBotUnsupported
}
func (s *withdrawalReceiptStore) GetBotRunExecutor(context.Context, store.BotID, store.RunID, int64) (*store.BotExecutorControl, error) {
	return &s.control, nil
}
func (s *withdrawalReceiptStore) BeginBotRunExecutorRevocation(context.Context, store.BotID, store.RunID, int64) (*store.BotExecutorControl, error) {
	s.control.State = store.BotExecutorWithdrawn
	return &s.control, nil
}
func (s *withdrawalReceiptStore) ConfirmBotRunExecutorQuiesced(context.Context, store.BotExecutorIdentity) error {
	return errors.New("withdrawal attempted physical confirmation")
}

type withdrawalPool struct {
	sandbox.ToolNodePool
	discarded store.BotExecutorReservation
	err       error
}

func (p *withdrawalPool) DiscardBotRunExecutor(r store.BotExecutorReservation) error {
	p.discarded = r
	return p.err
}
func TestBotWorkerCancellationWithdrawnNoPhysicalProof(t *testing.T) {
	id, rid, owner := uuid.New(), uuid.New(), uuid.New()
	ctx, err := execution.WithPrincipal(t.Context(), execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodLocalOS, Surface: execution.SurfaceCode, Subject: owner.String(), OrgSlug: "org", TeamSlug: "team", Authenticated: true})
	if err != nil {
		t.Fatal(err)
	}
	r := store.BotExecutorReservation{BotID: id, RunID: rid, Fence: 3, Generation: uuid.New()}
	repo := &withdrawalReceiptStore{cancellationReceiptStore: &cancellationReceiptStore{bot: store.Bot{ID: id, OwnerID: owner, Revision: 2}, run: store.BotRun{BotID: id, ID: rid, SessionID: uuid.New(), Status: store.RunInterrupted, Lease: store.BotLease{Fence: 3}}}, control: store.BotExecutorControl{Reservation: r, State: store.BotExecutorReserved}}
	pool := &withdrawalPool{err: errors.New("join pending")}
	worker := &BotWorker{config: BotWorkerConfig{WorkerID: "restart", Pool: pool}}
	if err = worker.confirmCancelledRun(ctx, repo, id, rid); err == nil || repo.confirmed {
		t.Fatal("join failure hidden", err)
	}
	pool.err = nil
	if err = worker.confirmCancelledRun(ctx, repo, id, rid); err != nil || !repo.confirmed || pool.discarded != r {
		t.Fatal("exact withdrawal did not settle without backend", err)
	}
}

func TestBotWorkerCancellationRequiresPhysicalReceipt(t *testing.T) {
	id, rid := uuid.New(), uuid.New()
	repo := &cancellationReceiptStore{bot: store.Bot{ID: id, Status: store.BotActive, Revision: 2}, run: store.BotRun{BotID: id, ID: rid, Status: store.RunInterrupted, SessionID: uuid.New(), Lease: store.BotLease{Fence: 3, WorkerID: "fixture"}}}
	ctx, err := execution.WithPrincipal(context.Background(), execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodLocalOS, Surface: execution.SurfaceCode, Subject: uuid.NewString(), OrgSlug: "org", TeamSlug: "team", Authenticated: true})
	if err != nil {
		t.Fatal(err)
	}
	owner, _ := execution.PrincipalFromContext(ctx)
	repo.bot.OwnerID = uuid.MustParse(owner.Subject)
	physical := &cancellationReceiptBackend{err: errors.New("still terminating")}
	worker := &BotWorker{config: BotWorkerConfig{WorkerID: "fixture", Sandbox: physical}}
	if err = worker.confirmCancelledRun(ctx, repo, id, rid); err == nil || repo.confirmed {
		t.Fatal("early receipt accepted")
	}
	physical.err = nil
	if err = worker.confirmCancelledRun(ctx, repo, id, rid); err != nil || !repo.confirmed {
		t.Fatalf("receipt not confirmed %v", err)
	}
	if physical.session != repo.run.SessionID.String() {
		t.Fatal("wrong physical run")
	}
	// A newer Bot fence makes the historical receipt non-writable, but direct
	// proof that this exact old session is destroyed must not block new work.
	repo.confirmed = false
	repo.confirmErr = store.ErrBotConflict
	physical.session = ""
	if err = worker.confirmCancelledRun(ctx, repo, id, rid); err != nil || !repo.confirmed || physical.session != repo.run.SessionID.String() {
		t.Fatalf("historical confirmed teardown blocked admission: %v", err)
	}
	repo.confirmErr = nil
	repo.confirmed = false
	physical.session = ""
	worker.config.WorkerID = "another-worker"
	repo.run.Lease.ExpiresAt = time.Now().Add(time.Minute)
	if err = worker.confirmCancelledRun(ctx, repo, id, rid); err != nil || repo.confirmed || physical.session != "" {
		t.Fatal("foreign worker verified teardown", err)
	}
	worker.config.WorkerID = "fixture"
	// Revoked (zero) leases and expired old leases can be verified after restart,
	// but a running run or a foreign owner must never reach physical verification.
	for _, expiry := range []time.Time{{}, time.Now().Add(-time.Minute)} {
		worker.config.WorkerID = "replacement"
		repo.run.Lease.ExpiresAt = expiry
		repo.bot.Status = store.BotPaused
		if err = worker.confirmCancelledRun(ctx, repo, id, rid); err != nil || !repo.confirmed {
			t.Fatal("restart receipt refused", err)
		}
		repo.confirmed = false
		physical.session = ""
	}
	repo.run.Status = store.RunRunning
	if err = worker.confirmCancelledRun(ctx, repo, id, rid); err != nil || repo.confirmed || physical.session != "" {
		t.Fatal("running worker inspected", err)
	}
	for _, status := range []store.RunStatus{store.RunWaitingApproval, store.RunQueued} {
		repo.run.Status = status
		repo.run.Checkpoint = []byte(`{"saved":true}`)
		repo.run.Lease.ExpiresAt = time.Time{}
		if err = worker.confirmCancelledRun(ctx, repo, id, rid); !errors.Is(err, store.ErrBotUnsupported) || repo.confirmed || physical.session != "" {
			t.Fatal("safe handoff accepted legacy alias proof", err)
		}
		repo.run.Lease.ExpiresAt = time.Now().Add(time.Minute)
		if err = worker.confirmCancelledRun(ctx, repo, id, rid); err != nil || physical.session != "" {
			t.Fatal("unreleased handoff inspected", err)
		}
	}
	repo.run.Status = store.RunInterrupted
	repo.run.Checkpoint = nil
	repo.run.Lease.ExpiresAt = time.Time{}
	repo.bot.OwnerID = uuid.New()
	if err = worker.confirmCancelledRun(ctx, repo, id, rid); !errors.Is(err, store.ErrBotForbidden) || physical.session != "" {
		t.Fatal("foreign owner inspected", err)
	}
	repo.bot.OwnerID = uuid.MustParse(owner.Subject)
	worker.config.WorkerID = "fixture"
	sessionID := repo.run.SessionID
	repo.run.SessionID = uuid.Nil
	if err = worker.confirmCancelledRun(ctx, repo, id, rid); !errors.Is(err, store.ErrBotConflict) || repo.confirmed || physical.session != "" {
		t.Fatal("missing session accepted as physical evidence", err)
	}
	repo.run.SessionID = sessionID
	worker.config.Sandbox = &executorReceiptBackend{live: true}
	if err = worker.confirmCancelledRun(ctx, repo, id, rid); !errors.Is(err, store.ErrBotUnsupported) || repo.confirmed {
		t.Fatal("executor backend downgraded to legacy alias proof", err)
	}
	worker.config.Sandbox = nil
	if err = worker.confirmCancelledRun(ctx, repo, id, rid); !errors.Is(err, store.ErrBotUnsupported) || repo.confirmed {
		t.Fatal("missing verifier accepted")
	}
}
