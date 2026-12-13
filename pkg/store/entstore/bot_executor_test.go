package entstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestBotRestoredGenerationAdmissionRetainsSourceHistory(t *testing.T) {
	r, owner, worker, lease, home := executorFixture(t, store.BotScopeTeam)
	reservation, err := r.ReserveBotRunExecutor(worker, lease, home)
	if err != nil {
		t.Fatal(err)
	}
	db := r.db.(botExecutorDB)
	rec, _, err := db.readExecutorRecord(owner, lease.BotID, lease.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if err = holdRestoredBotExecutors(&rec.Control); err != nil {
		t.Fatal(err)
	}
	target := home
	target.Revision++
	target.StorageKey = "fresh-destination"
	// A physically independent file-first restore must admit destination work;
	// imported source controls must remain held rather than certified quiescent.
	if err = executorPredecessorRecord(rec, uuid.New(), lease.Fence+1, target); err == nil {
		t.Fatal("legacy restore admitted")
	}
	rec.Control.RestoredExecutorAdmissions = map[int64]botRestoredHomeAdmission{lease.Fence: {Version: 1, Source: home, Target: target}}
	if err = executorPredecessorRecord(rec, uuid.New(), lease.Fence+1, target); err != nil {
		t.Fatal("verified destination held by source history", err)
	}
	held := rec.Control.Executors[lease.Fence]
	if held.State != store.BotExecutorRestoredHeld || held.Reservation != *reservation {
		t.Fatal("source evidence changed")
	}
	for _, forged := range []store.BotHomeBinding{home, func() store.BotHomeBinding { h := target; h.Revision++; return h }(), func() store.BotHomeBinding { h := target; h.StorageKey = "foreign"; return h }()} {
		if err = executorPredecessorRecord(rec, uuid.New(), lease.Fence+1, forged); err == nil {
			t.Fatal("foreign target admitted")
		}
	}
	if err = holdRestoredBotExecutors(&rec.Control); err != nil {
		t.Fatal(err)
	}
	if len(rec.Control.RestoredExecutorAdmissions) != 0 {
		t.Fatal("re-restore inherited admission")
	}
	if err = executorPredecessorRecord(rec, uuid.New(), lease.Fence+1, target); err == nil {
		t.Fatal("re-restore reused old target admission")
	}
}
func installExecutorReceiptFixture(t *testing.T, r *botRepository, ctx context.Context, lease store.BotLease, home store.BotHomeBinding) {
	t.Helper()
	db := r.db.(botExecutorDB)
	rec, old, err := db.readExecutorRecord(ctx, lease.BotID, lease.RunID)
	if err != nil {
		t.Fatal(err)
	}
	reservation := store.BotExecutorReservation{BotID: lease.BotID, RunID: lease.RunID, Fence: lease.Fence, WorkerID: lease.WorkerID, Home: home, Generation: uuid.New(), CanonicalSessionID: "controlled-cleanup"}
	identity := store.BotExecutorIdentity{Reservation: reservation, Backend: "fixture", DeploymentLocator: "controlled", ResourceName: "controlled-cleanup", ResourceID: uuid.NewString()}
	rec.Control.ExecutorControlVersion = 1
	rec.Control.Executors = map[int64]store.BotExecutorControl{lease.Fence: {Reservation: reservation, Identity: &identity, State: store.BotExecutorQuiesced}}
	if err = db.saveExecutorRecord(ctx, lease.BotID, lease.RunID, old, rec); err != nil {
		t.Fatal(err)
	}
}

func TestBotExecutorReservedWithdrawal(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, owner, worker, lease, home := executorFixture(t, scope)
			reservation, err := r.ReserveBotRunExecutor(worker, lease, home)
			if err != nil {
				t.Fatal(err)
			}
			// Simulate a committed model-only outcome and its advanced root fence.
			db := r.db.(botExecutorDB)
			rec, old, err := db.readExecutorRecord(owner, lease.BotID, lease.RunID)
			if err != nil {
				t.Fatal(err)
			}
			rec.Control.Status = store.RunSucceeded
			if err = db.saveExecutorRecord(owner, lease.BotID, lease.RunID, old, rec); err != nil {
				t.Fatal(err)
			}
			switch d := r.db.(type) {
			case personalBotDB:
				err = d.client.Bot.UpdateOneID(lease.BotID).AddFence(1).Exec(owner)
			case teamBotDB:
				err = d.client.Bot.UpdateOneID(lease.BotID).AddFence(1).Exec(owner)
			}
			if err != nil {
				t.Fatal(err)
			}
			internal := cleanupRuntimeContext(t, nil)
			for i := 0; i < 2; i++ {
				control, err := r.BeginBotRunExecutorRevocation(internal, lease.BotID, lease.RunID, lease.Fence)
				if err != nil || control.State != store.BotExecutorState("withdrawn") || control.Identity != nil {
					t.Fatalf("never-submitted reservation not withdrawn: %+v %v", control, err)
				}
			}
			calls := 0
			_, err = r.WithBotRunExecutorCommit(worker, *reservation, func() (*store.BotExecutorIdentity, error) { calls++; return nil, nil })
			if err == nil || calls != 0 {
				t.Fatal("withdrawn reservation submitted")
			}
			if err = executorPredecessorRecord(rec, uuid.New(), lease.Fence+1); !errors.Is(err, store.ErrBotConflict) {
				t.Fatal("reserved predecessor admitted", err)
			}
			rec, _, err = db.readExecutorRecord(owner, lease.BotID, lease.RunID)
			if err != nil {
				t.Fatal(err)
			}
			if err = executorPredecessorRecord(rec, uuid.New(), lease.Fence+1); err != nil {
				t.Fatal("withdrawn predecessor blocked", err)
			}
			if err = requireExecutorTeardownReceipt(r.db, &botStoredRun{ExecutorControlVersion: 1, Executors: rec.Control.Executors}, lease.Fence); err != nil {
				t.Fatal("withdrawn logical receipt", err)
			}
		})
	}
}

func TestBotExecutorIdentitylessRevokingRemainsUncertain(t *testing.T) {
	r, owner, worker, lease, home := executorFixture(t, store.BotScopeTeam)
	if _, err := r.ReserveBotRunExecutor(worker, lease, home); err != nil {
		t.Fatal(err)
	}
	db := r.db.(botExecutorDB)
	rec, old, err := db.readExecutorRecord(owner, lease.BotID, lease.RunID)
	if err != nil {
		t.Fatal(err)
	}
	e := rec.Control.Executors[lease.Fence]
	e.State = store.BotExecutorRevoking
	rec.Control.Executors[lease.Fence] = e
	if err = db.saveExecutorRecord(owner, lease.BotID, lease.RunID, old, rec); err != nil {
		t.Fatal(err)
	}
	if _, err = r.CancelRun(owner, lease.BotID, lease.RunID); err != nil {
		t.Fatal(err)
	}
	control, err := r.BeginBotRunExecutorRevocation(cleanupRuntimeContext(t, nil), lease.BotID, lease.RunID, lease.Fence)
	if err != nil || control.State != store.BotExecutorRevoking || control.Identity != nil {
		t.Fatalf("uncertainty rewritten: %+v %v", control, err)
	}
	if err := executorPredecessorRecord(rec, uuid.New(), lease.Fence+1); !errors.Is(err, store.ErrBotConflict) {
		t.Fatal("uncertain predecessor admitted", err)
	}
}

func TestBotExecutorConcurrentSubmissionOnce(t *testing.T) {
	r, owner, worker, lease, home := executorFixture(t, store.BotScopeTeam)
	reservation, err := r.ReserveBotRunExecutor(worker, lease, home)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	start := make(chan struct{})
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			_, err := r.WithBotRunExecutorCommit(worker, *reservation, func() (*store.BotExecutorIdentity, error) {
				calls.Add(1)
				return &store.BotExecutorIdentity{Reservation: *reservation, Backend: "docker", DeploymentLocator: "controlled", ResourceName: "canonical", ResourceID: "immutable"}, nil
			})
			results <- err
		}()
	}
	close(start)
	first, second := <-results, <-results
	if calls.Load() != 1 || (first == nil) == (second == nil) {
		t.Fatalf("submission calls=%d errors=%v / %v", calls.Load(), first, second)
	}
	control, err := r.GetBotRunExecutor(cleanupRuntimeContext(t, nil), lease.BotID, lease.RunID, lease.Fence)
	if err != nil || control.State != store.BotExecutorBound {
		t.Fatal("cleanup service cannot read exact identity", err)
	}
	if _, err := r.GetBotRunExecutor(owner, lease.BotID, lease.RunID, lease.Fence); err != nil {
		t.Fatal(err)
	}
}

func TestBotExecutorIdentityRecordingRollback(t *testing.T) {
	r, owner, worker, l, h := executorFixture(t, store.BotScopeTeam)
	reservation, e := r.ReserveBotRunExecutor(worker, l, h)
	if e != nil {
		t.Fatal(e)
	}
	identity := store.BotExecutorIdentity{Reservation: *reservation, Backend: "docker", DeploymentLocator: "source", ResourceName: "canonical", ResourceID: "immutable"}
	original := r.db
	r.db = executorRollbackDB{botDB: original}
	_, e = r.WithBotRunExecutorCommit(worker, *reservation, func() (*store.BotExecutorIdentity, error) { return &identity, nil })
	r.db = original
	if e == nil {
		t.Fatal("rollback succeeded")
	}
	control, e := r.GetBotRunExecutor(owner, l.BotID, l.RunID, l.Fence)
	if e != nil || control.State != store.BotExecutorSubmitted || control.Identity != nil {
		t.Fatal("ambiguous commit lost submission", e)
	}
}

type executorRollbackDB struct{ botDB }

func (d executorRollbackDB) Transaction(c context.Context, f func(botDB) error) error {
	return d.botDB.Transaction(c, func(tx botDB) error {
		if e := f(tx); e != nil {
			return e
		}
		// Submission's first transaction commits; recording Bound must roll back.
		db := tx.(botExecutorDB)
		rows, e := tx.ListBots(c, 200, uuid.Nil)
		if e != nil {
			return e
		}
		for _, root := range rows {
			if root.ActiveRunID != nil {
				rec, _, e := db.readExecutorRecord(c, root.Bot.ID, *root.ActiveRunID)
				if e != nil {
					return e
				}
				for _, control := range rec.Control.Executors {
					if control.State == store.BotExecutorBound {
						return errors.New("injected identity commit rollback")
					}
				}
			}
		}
		return nil
	})
}
func TestBotExecutorRevocationExcludesDelayedPrepare(t *testing.T) {
	r, owner, worker, l, h := executorFixture(t, store.BotScopePersonal)
	reservation, e := r.ReserveBotRunExecutor(worker, l, h)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = r.CancelRun(owner, l.BotID, l.RunID); e != nil {
		t.Fatal(e)
	}
	calls := 0
	_, e = r.WithBotRunExecutorCommit(worker, *reservation, func() (*store.BotExecutorIdentity, error) { calls++; return nil, nil })
	if e == nil || calls != 0 {
		t.Fatal("delayed backend entered after SQL revocation")
	}
}
func TestBotExecutorPrivateBodyCannotOverwriteSQL(t *testing.T) {
	r, owner, worker, l, h := executorFixture(t, store.BotScopeTeam)
	reservation, e := r.ReserveBotRunExecutor(worker, l, h)
	if e != nil {
		t.Fatal(e)
	}
	db := r.db.(botExecutorDB)
	rec, old, e := db.readExecutorRecord(owner, l.BotID, l.RunID)
	if e != nil {
		t.Fatal(e)
	}
	rec.Control.ExecutorControlVersion = 99
	if e = db.saveExecutorRecord(owner, l.BotID, l.RunID, old, rec); !errors.Is(e, store.ErrBotUnsupported) {
		t.Fatal("unknown SQL version overwritten", e)
	}
	// Private controls are excluded even from the runtime body's custom codec.
	raw, e := json.Marshal(botStoredRun{ExecutorControlVersion: 99, Executors: map[int64]store.BotExecutorControl{l.Fence: {Reservation: *reservation, State: store.BotExecutorQuiesced}}})
	if e != nil {
		t.Fatal(e)
	}
	if bytes.Contains(raw, []byte("executor")) {
		t.Fatal("executor authority in content body")
	}
	control, e := r.GetBotRunExecutor(owner, l.BotID, l.RunID, l.Fence)
	if e != nil || control.State != store.BotExecutorReserved {
		t.Fatal("SQL authority changed", e)
	}
}

func TestBotExecutorControlVersionFailsClosed(t *testing.T) {
	c := botRunControl{ExecutorControlVersion: 99}
	if !errors.Is(validateBotExecutorControls(c), store.ErrBotUnsupported) {
		t.Fatal("unknown executor version accepted")
	}
}
func executorFixture(t *testing.T, scope store.BotScope) (*botRepository, context.Context, context.Context, store.BotLease, store.BotHomeBinding) {
	t.Helper()
	r, owner, worker, run, lease, _ := botRunFixture(t, scope)
	home := store.BotHomeBinding{ID: uuid.New(), BotID: run.BotID, Scope: scope, Backend: "docker", StorageKey: "retained", Revision: 1}
	p, _ := execution.PrincipalFromContext(owner)
	selection := botContentHomeSelection{Home: home, Binding: sandbox.BotHomeBinding{Backend: sandbox.BackendKindDocker, Ref: home.StorageKey, Scope: sandbox.BotHomeScope{OrgID: p.OrgSlug, TeamID: "original-team", UserID: p.Subject, BotID: run.BotID.String()}}}
	data, err := botJSONMap(home)
	if err != nil {
		t.Fatal(err)
	}
	selected, err := botJSONMap(selection)
	if err != nil {
		t.Fatal(err)
	}
	root, err := r.db.GetBot(owner, run.BotID)
	if err != nil {
		t.Fatal(err)
	}
	root.Metadata[botContentHomeSelectionKey] = selected
	switch d := r.db.(type) {
	case personalBotDB:
		err = d.client.Bot.UpdateOneID(run.BotID).SetHomeBinding(data).SetData(root.Metadata).Exec(owner)
	case teamBotDB:
		err = d.client.Bot.UpdateOneID(run.BotID).SetHomeBinding(data).SetData(root.Metadata).Exec(owner)
	}
	if err != nil {
		t.Fatal(err)
	}
	return r, owner, worker, lease, home
}
func TestBotExecutorDurableSubmissionAndReceipt(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopeTeam, store.BotScopePersonal} {
		t.Run(string(scope), func(t *testing.T) {
			r, owner, worker, lease, home := executorFixture(t, scope)
			reservation, err := r.ReserveBotRunExecutor(worker, lease, home)
			if err != nil {
				t.Fatal(err)
			}
			if reservation.HomeScope.TeamID != "original-team" {
				t.Fatal("used current team")
			}
			same, err := r.ReserveBotRunExecutor(worker, lease, home)
			if err != nil || *same != *reservation {
				t.Fatal("reservation replay", err)
			}
			identity := store.BotExecutorIdentity{Reservation: *reservation, Backend: "docker", DeploymentLocator: "local-daemon", ResourceName: "canonical", ResourceID: "container-id"}
			calls := 0
			bound, err := r.WithBotRunExecutorCommit(worker, *reservation, func() (*store.BotExecutorIdentity, error) {
				calls++
				// Transaction-local SQL proves Submitted before the backend callback.
				return &identity, nil
			})
			if err != nil || *bound != identity {
				t.Fatal("bind", err)
			}
			_, err = r.WithBotRunExecutorCommit(worker, *reservation, func() (*store.BotExecutorIdentity, error) { calls++; return &identity, nil })
			if err == nil || calls != 1 {
				t.Fatal("resubmitted bound work")
			}
			if _, err = r.CancelRun(owner, lease.BotID, lease.RunID); err != nil {
				t.Fatal(err)
			}
			runtime := cleanupRuntimeContext(t, func(context.Context, store.BotCleanupRequest) error { return nil })
			e, err := r.BeginBotRunExecutorRevocation(runtime, lease.BotID, lease.RunID, lease.Fence)
			if err != nil || e.State != store.BotExecutorRevoking {
				t.Fatal("revoke", err)
			}
			q := store.BotRunTeardownConfirmation{BotID: lease.BotID, RunID: lease.RunID, SessionID: mustRunSession(t, r, owner, lease), RunFence: lease.Fence}
			teardown := store.WithBotRunTeardownVerifier(runtime, func(context.Context, store.BotRunTeardownConfirmation) error { return nil })
			if err = r.ConfirmBotRunTeardown(teardown, q); err == nil {
				t.Fatal("alias absence accepted")
			}
			proof := store.WithBotExecutorQuiescenceVerifier(runtime, func(context.Context, store.BotExecutorIdentity) error { return nil })
			forged := identity
			forged.ResourceID = "replacement"
			if err = r.ConfirmBotRunExecutorQuiesced(proof, forged); err == nil {
				t.Fatal("replacement accepted")
			}
			if err = r.ConfirmBotRunExecutorQuiesced(proof, identity); err != nil {
				t.Fatal(err)
			}
			if err = r.ConfirmBotRunTeardown(teardown, q); err != nil {
				t.Fatal(err)
			}
			saved, err := r.db.ReadRun(owner, lease.BotID, lease.RunID)
			if err != nil || saved.Executors[lease.Fence].State != store.BotExecutorQuiesced {
				t.Fatal("SQL control lost", err)
			}
		})
	}
}
func mustRunSession(t *testing.T, r *botRepository, c context.Context, l store.BotLease) uuid.UUID {
	t.Helper()
	run, e := r.GetRun(c, l.BotID, l.RunID)
	if e != nil {
		t.Fatal(e)
	}
	return run.SessionID
}
func TestBotExecutorAmbiguousSubmissionBlocksRetry(t *testing.T) {
	r, owner, worker, l, h := executorFixture(t, store.BotScopeTeam)
	reservation, e := r.ReserveBotRunExecutor(worker, l, h)
	if e != nil {
		t.Fatal(e)
	}
	calls := 0
	_, e = r.WithBotRunExecutorCommit(worker, *reservation, func() (*store.BotExecutorIdentity, error) { calls++; return nil, errors.New("ambiguous create") })
	if e == nil {
		t.Fatal("ambiguous succeeded")
	}
	control, e := r.GetBotRunExecutor(owner, l.BotID, l.RunID, l.Fence)
	if e != nil || control.State != store.BotExecutorSubmitted {
		t.Fatal("submission rolled back", e)
	}
	_, e = r.WithBotRunExecutorCommit(worker, *reservation, func() (*store.BotExecutorIdentity, error) { calls++; return nil, nil })
	if e == nil || calls != 1 {
		t.Fatal("ambiguous resubmitted")
	}
	if _, e = r.ReserveBotRunExecutor(worker, l, h); e == nil {
		t.Fatal("ambiguous reserved again")
	}
}
func TestBotRestoreExecutorHeldRetainsSource(t *testing.T) {
	r, owner, worker, l, h := executorFixture(t, store.BotScopePersonal)
	reservation, e := r.ReserveBotRunExecutor(worker, l, h)
	if e != nil {
		t.Fatal(e)
	}
	identity := store.BotExecutorIdentity{Reservation: *reservation, Backend: "docker", DeploymentLocator: "source", ResourceName: "canonical", ResourceID: "source-id"}
	if _, e = r.WithBotRunExecutorCommit(worker, *reservation, func() (*store.BotExecutorIdentity, error) { return &identity, nil }); e != nil {
		t.Fatal(e)
	}
	rec, _, e := r.db.(botExecutorDB).readExecutorRecord(owner, l.BotID, l.RunID)
	if e != nil {
		t.Fatal(e)
	}
	rec.Control.TeardownConfirmedFence = l.Fence
	if e = holdRestoredBotExecutors(&rec.Control); e != nil {
		t.Fatal(e)
	}
	held := rec.Control.Executors[l.Fence]
	if held.State != store.BotExecutorRestoredHeld || !reflect.DeepEqual(*held.Identity, identity) || rec.Control.TeardownConfirmedFence != 0 {
		t.Fatal("restore inherited authority or lost source")
	}
	if e = executorPredecessorRecord(rec, uuid.New(), l.Fence+1); e == nil {
		t.Fatal("restored predecessor admitted")
	}
	// Persist the restored control: neither revocation nor an injected verifier
	// may confer deletion authority against the source deployment.
	_, old, e := r.db.(botExecutorDB).readExecutorRecord(owner, l.BotID, l.RunID)
	if e != nil {
		t.Fatal(e)
	}
	if e = r.db.(botExecutorDB).saveExecutorRecord(owner, l.BotID, l.RunID, old, rec); e != nil {
		t.Fatal(e)
	}
	if _, e = r.CancelRun(owner, l.BotID, l.RunID); e != nil {
		t.Fatal(e)
	}
	runtime := cleanupRuntimeContext(t, nil)
	if _, e = r.BeginBotRunExecutorRevocation(runtime, l.BotID, l.RunID, l.Fence); !errors.Is(e, store.ErrBotConflict) {
		t.Fatal("restore transferred source deletion authority", e)
	}
	calls := 0
	proof := store.WithBotExecutorQuiescenceVerifier(runtime, func(context.Context, store.BotExecutorIdentity) error { calls++; return nil })
	if e = r.ConfirmBotRunExecutorQuiesced(proof, identity); !errors.Is(e, store.ErrBotConflict) || calls != 0 {
		t.Fatal("restore invoked source quiescence verifier", e, calls)
	}
}
func TestBotExecutorVersionZeroRecoveryRequiresGenericCleanupReceipt(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			repo, owner, _, run, lease, now := botRunFixture(t, scope)
			*now = now.Add(2 * time.Minute)
			if err := repo.RecoverRun(owner, lease); err != nil {
				t.Fatal(err)
			}
			queued, err := repo.RequestRun(owner, store.BotRunRequest{BotID: run.BotID, Version: run.Version, Trigger: store.TriggerManual, Instructions: "Continue only after teardown", IdempotencyKey: "version-zero-successor"})
			if err != nil {
				t.Fatal(err)
			}
			saved, err := repo.GetRun(owner, run.BotID, queued.ID)
			if err != nil {
				t.Fatal(err)
			}
			principal, ok := execution.PrincipalFromContext(owner)
			if !ok {
				t.Fatal("missing owner principal")
			}
			successor := execution.WithBotRunIdentity(owner, execution.BotRunIdentity{BotID: run.BotID, RunID: queued.ID, Version: saved.Version, ActorID: principal.Subject, OrgSlug: principal.OrgSlug, TeamSlug: principal.TeamSlug})
			claim := store.BotClaimRequest{BotID: run.BotID, RunID: queued.ID, WorkerID: "successor", ExpiresAt: now.Add(time.Minute)}
			if _, err := repo.ClaimRun(successor, claim); !errors.Is(err, store.ErrBotConflict) {
				t.Fatalf("successor claimed before version-zero teardown proof: %v", err)
			}
			root, err := repo.db.GetBot(owner, run.BotID)
			if err != nil {
				t.Fatal(err)
			}
			cleanup := store.BotCleanupRequest{Kind: store.BotCleanupRunTeardown, BotID: run.BotID, RunID: run.ID, RunFence: lease.Fence, Fence: root.Fence, ExpectedRevision: root.Bot.Revision, Home: root.Bot.Home}
			if err := repo.ConfirmCleanup(cleanupRuntimeContext(t, func(context.Context, store.BotCleanupRequest) error { return nil }), cleanup); err != nil {
				t.Fatal(err)
			}
			if _, err := repo.ClaimRun(successor, claim); err != nil {
				t.Fatalf("successor remained blocked after exact version-zero cleanup receipt: %v", err)
			}
		})
	}
}

func TestBotExecutorLegacyInterruptedCannotCertifyAlias(t *testing.T) {
	r, owner, _, run, l, now := botRunFixture(t, store.BotScopeTeam)
	*now = now.Add(2 * time.Minute)
	if e := r.RecoverRun(owner, l); e != nil {
		t.Fatal(e)
	}
	runtime := cleanupRuntimeContext(t, func(context.Context, store.BotCleanupRequest) error { return nil })
	runtime = store.WithBotRunTeardownVerifier(runtime, func(context.Context, store.BotRunTeardownConfirmation) error { return nil })
	if e := r.ConfirmBotRunTeardown(runtime, store.BotRunTeardownConfirmation{BotID: l.BotID, RunID: l.RunID, SessionID: run.SessionID, RunFence: l.Fence}); e == nil {
		t.Fatal("legacy alias synthesized physical proof")
	}
}

// A composed HTTP/SQLite journey exercises durable admission rather than treating
// an in-memory lifecycle receipt as persistence evidence.
func TestComputeOwnershipHTTPAcceptance(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, owner, worker, lease, home := executorFixture(t, scope)
			q, err := r.ReserveBotRunExecutor(worker, lease, home)
			if err != nil {
				t.Fatal(err)
			}
			ownerID := q.HomeScope.UserID
			if scope == store.BotScopeTeam {
				ownerID = q.HomeScope.TeamID
			}
			o := store.BotExecutorOwnership{BotID: q.BotID, OrgID: q.HomeScope.OrgID, Scope: scope, OwnerID: ownerID, Backend: "docker", DeploymentLocator: "daemon", ResourceName: "warm", ResourceID: "immutable", RecipeDigest: strings.Repeat("a", 64), Incarnation: uuid.New()}
			identity := store.BotExecutorIdentity{Reservation: *q, Backend: o.Backend, DeploymentLocator: o.DeploymentLocator, ResourceName: o.ResourceName, ResourceID: o.ResourceID}
			if _, err = r.WithBotRunExecutorOwnershipCommit(worker, *q, o, func() (*store.BotExecutorIdentity, error) { return &identity, nil }); err != nil {
				t.Fatal(err)
			}
			if _, err = r.CancelRun(owner, q.BotID, q.RunID); err != nil {
				t.Fatal(err)
			}
			runtime := cleanupRuntimeContext(t, nil)
			if _, err = r.BeginBotRunExecutorRevocation(runtime, q.BotID, q.RunID, q.Fence); err != nil {
				t.Fatal(err)
			}
			proof := store.BotExecutorReleaseProof{Ownership: o, RunID: q.RunID, RunFence: q.Fence, Epoch: 1, Generation: q.Generation}
			verified := 0
			trusted := store.WithBotExecutorReleaseVerifier(runtime, func(_ context.Context, p store.BotExecutorReleaseProof) error {
				verified++
				if p != proof {
					return store.ErrBotConflict
				}
				return nil
			})
			// Transport data cannot install the trusted verifier; only this composition can.
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				var p store.BotExecutorReleaseProof
				if json.NewDecoder(req.Body).Decode(&p) != nil {
					w.WriteHeader(400)
					return
				}
				c := runtime
				if req.URL.Path == "/trusted-release" {
					c = trusted
				}
				if err := r.ConfirmBotRunExecutorReleased(c, p); err != nil {

					w.WriteHeader(http.StatusConflict)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			defer server.Close()
			post := func(path string, p store.BotExecutorReleaseProof, want int) {
				t.Helper()
				raw, _ := json.Marshal(p)
				response, err := http.Post(server.URL+path, "application/json", bytes.NewReader(raw))
				if err != nil {
					t.Fatal(err)
				}
				response.Body.Close()
				if response.StatusCode != want {
					t.Fatalf("%s status=%d want=%d", path, response.StatusCode, want)
				}
			}
			post("/release", proof, http.StatusConflict)
			foreign := proof
			foreign.Ownership.OwnerID = "foreign"
			post("/trusted-release", foreign, http.StatusConflict)
			if verified != 0 {
				t.Fatal("foreign proof reached trusted verifier")
			}
			post("/trusted-release", proof, http.StatusNoContent)
			if verified != 1 {
				t.Fatal("trusted proof not verified")
			}
			rec, _, err := r.db.(botExecutorDB).readExecutorRecord(owner, q.BotID, q.RunID)
			if err != nil {
				t.Fatal(err)
			}
			if err = executorPredecessorRecord(rec, uuid.New(), q.Fence+1); err != nil {
				t.Fatal("release failed predecessor admission", err)
			}
			for _, kind := range []store.BotRunCandidateKind{store.BotRunCandidateMaintenance, store.BotRunCandidatePredecessors, store.BotRunCandidatePoll} {
				if got := candidates(t, r, owner, q.BotID, kind, r.clock()); len(got) != 0 {
					t.Fatalf("verified release remained an actionable %s candidate: %+v", kind, got)
				}
			}
			stored, err := r.db.ReadRun(owner, q.BotID, q.RunID)
			if err != nil || stored.Compute[q.Fence].Release == nil {
				t.Fatal("codec lost release", err)
			}
			if err = requireExecutorTeardownReceipt(r.db, stored, q.Fence); err == nil {
				t.Fatal("release authorized physical teardown")
			}
			// Strict v2 controls must reject malformed or foreign authority through
			// every SQL-only and content codec consumer, not just predecessor admission.
			for name, mutate := range map[string]func(*botRunControl){
				"legacy-released": func(c *botRunControl) { c.ExecutorControlVersion = 1; c.Compute = nil },
				"missing-release": func(c *botRunControl) { s := c.Compute[q.Fence]; s.Release = nil; c.Compute[q.Fence] = s },
				"foreign-owner": func(c *botRunControl) {
					s := c.Compute[q.Fence]
					s.Ownership.OwnerID = "foreign"
					c.Compute[q.Fence] = s
				},
				"foreign-generation": func(c *botRunControl) {
					s := c.Compute[q.Fence]
					p := *s.Release
					p.Generation = uuid.New()
					s.Release = &p
					c.Compute[q.Fence] = s
				},
				"missing-predecessor":  func(c *botRunControl) { s := c.Compute[q.Fence]; s.Epoch = 2; c.Compute[q.Fence] = s },
				"version-zero-compute": func(c *botRunControl) { c.ExecutorControlVersion = 0; c.Executors = nil },
			} {
				t.Run(name, func(t *testing.T) {
					raw, err := json.Marshal(rec)
					if err != nil {
						t.Fatal(err)
					}
					var bad botRunRecord
					if err = json.Unmarshal(raw, &bad); err != nil {
						t.Fatal(err)
					}
					mutate(&bad.Control)
					data, err := encodeRuntimeRecord(bad)
					if err != nil {
						t.Fatal(err)
					}
					if _, _, err = decodeExecutorRecord(data); err == nil {
						t.Fatal("executor decoder accepted malformed control")
					}
					if _, err = botRunCandidateControl(data, store.BotRunCandidatePredecessors, r.clock()); err == nil {
						t.Fatal("candidate control accepted malformed release")
					}
					if _, err = sqlRunControlFromRow(q.BotID, q.RunID, bad.Control.Version, string(bad.Control.Status), q.WorkerID, q.Fence, nil, data); err == nil {
						t.Fatal("SQL control accepted malformed control")
					}
					var codec *botContentCodec
					switch d := r.db.(type) {
					case personalBotDB:
						codec = d.contentCodec()
					case teamBotDB:
						codec = d.contentCodec()
					}
					if _, err = codec.decodeRun(owner, q.BotID, data); err == nil {
						t.Fatal("content decoder accepted malformed control")
					}
				})
			}
			// Every malformed receipt remains an actionable predecessor in SQL and Go.
			bad := rec
			bad.Control.Compute = map[int64]botComputeSlot{}
			for f, s := range rec.Control.Compute {
				bad.Control.Compute[f] = s
			}
			slot := bad.Control.Compute[q.Fence]
			slot.Release = nil
			bad.Control.Compute[q.Fence] = slot
			if validateBotExecutorControls(bad.Control) == nil {
				t.Fatal("missing release admitted")
			}
			source, err := r.db.ReadRun(owner, q.BotID, q.RunID)
			if err != nil {
				t.Fatal(err)
			}
			queued := store.BotRun{ID: uuid.MustParse("ffffffff-ffff-4fff-bfff-ffffffffffff"), BotID: q.BotID, Version: source.Run.Version, SessionID: uuid.New(), Intent: store.BotIntentRegular, Trigger: store.TriggerManual, Status: store.RunQueued, IdempotencyKey: "warm-successor", CreatedAt: r.clock()}
			// The fixture has no external content backend. Seed an independently
			// admitted work contract; exercise the actual public claim CAS below.
			work := store.NewBotAgentWorkState(store.BotWorkContract{BotID: q.BotID, RunID: queued.ID, Version: queued.Version, Instructions: "Observe", Charter: "Observe source and report"})
			if err = r.db.InsertRun(owner, botStoredRun{Run: queued, RequestHash: strings.Repeat("b", 64), Instructions: "Observe", Work: work}, uuid.MustParse(q.HomeScope.UserID)); err != nil {
				t.Fatal(err)
			}
			page, err := r.ListBotRunCandidates(owner, q.BotID, store.BotRunCandidateQuery{Kind: store.BotRunCandidatePoll, Now: r.clock(), Page: store.BotPage{Limit: 1}})
			if err != nil || len(page) != 1 || page[0].ID != queued.ID {
				t.Fatal("historical release consumed candidate page", page, err)
			}
			p, _ := execution.PrincipalFromContext(owner)
			successor := execution.WithBotRunIdentity(owner, execution.BotRunIdentity{BotID: q.BotID, RunID: queued.ID, Version: queued.Version, ActorID: p.Subject, OrgSlug: p.OrgSlug, TeamSlug: p.TeamSlug})
			next, err := r.ClaimRun(successor, store.BotClaimRequest{BotID: q.BotID, RunID: queued.ID, WorkerID: "next", ExpiresAt: r.clock().Add(time.Minute)})
			if err != nil {
				t.Fatalf("fresh claim blocked by verified release: %v", err)
			}
			nq, err := r.ReserveBotRunExecutor(successor, next, home)
			if err != nil {
				t.Fatal(err)
			}
			ni := identity
			ni.Reservation = *nq
			intent := store.BotExecutorSubmissionIntent{BotID: o.BotID, OrgID: o.OrgID, Scope: o.Scope, OwnerID: o.OwnerID, Backend: o.Backend, DeploymentLocator: o.DeploymentLocator, ResourceName: o.ResourceName, Namespace: o.Namespace, RecipeDigest: o.RecipeDigest, Incarnation: o.Incarnation}
			replacement := intent
			replacement.Incarnation = uuid.New()
			callsBeforeBind := 0
			if _, err = r.WithBotRunExecutorAdmissionCommit(successor, *nq, replacement, func(store.BotExecutorAdmission) (*store.BotExecutorIdentity, error) {
				callsBeforeBind++
				return &ni, nil
			}); err == nil || callsBeforeBind != 0 {
				t.Fatal("release alone admitted replacement")
			}
			if _, err = r.WithBotRunExecutorAdmissionCommit(successor, *nq, intent, func(a store.BotExecutorAdmission) (*store.BotExecutorIdentity, error) {
				if a.Epoch != 2 || a.OperationID == uuid.Nil || a.PreviousRelease == nil || *a.PreviousRelease != proof {
					t.Fatal("warm callback lost predecessor epoch", a)
				}
				// Callback must not be able to rewrite durable predecessor evidence.
				a.PreviousRelease.Epoch = 999
				return &ni, nil
			}); err != nil {
				t.Fatal(err)
			}
			root, err := r.db.GetBot(owner, q.BotID)
			if err != nil {
				t.Fatal(err)
			}
			control, err := readBotComputeControl(root)
			if err != nil {
				t.Fatal(err)
			}
			if control.Slot.Epoch != 2 || control.Slot.Ownership != o || control.Slot.PreviousRelease == nil || control.Slot.Release != nil {
				t.Fatal("successor lost fresh epoch/exact warm ownership")
			}
			before := verified
			post("/trusted-release", proof, http.StatusConflict)
			if before != verified {
				t.Fatal("stale release reached verifier")
			}
			if _, err = r.BeginBotRunExecutorRevocation(runtime, q.BotID, q.RunID, q.Fence); err == nil {
				t.Fatal("released history authorized successor deletion")
			}
			calls := 0
			destroy := store.WithBotExecutorQuiescenceVerifier(runtime, func(context.Context, store.BotExecutorIdentity) error { calls++; return nil })
			if err = r.ConfirmBotRunExecutorQuiesced(destroy, identity); err == nil || calls != 0 {
				t.Fatal("stale cleanup reached physical verifier")
			}
			for _, mode := range []string{"sql", "file-first"} {
				original, err := r.db.GetBot(owner, q.BotID)
				if err != nil {
					t.Fatal(err)
				}
				raw, err := json.Marshal(original.Metadata)
				if err != nil {
					t.Fatal(err)
				}
				row := map[string]any{"id": q.BotID.String(), "data": string(raw), "status": "active", "fence": original.Fence, "revision": original.Bot.Revision, "cleanup_complete": true}
				if mode == "sql" {
					err = quiesceRestoredBotRow("bots", row)
				} else {
					selection := botContentHomeSelection{Home: home}
					err = quiesceFileFirstRestoreRow("bots", row, &fileFirstRestoreState{homes: map[uuid.UUID]fileFirstBot{q.BotID: {Bot: original.Bot, Selection: selection}}})
				}
				if err != nil {
					t.Fatal(mode, err)
				}
				metadata, err := restoredBotDocument(row["data"])
				if err != nil {
					t.Fatal(err)
				}
				original.Metadata = metadata
				held, err := readBotComputeControl(original)
				if err != nil || held.State != store.BotExecutorRestoredHeld || held.Slot.OperationID != uuid.Nil || !held.Slot.IdleSince.IsZero() || held.Slot.Ownership != o || held.Slot.Epoch != 2 || held.Slot.PreviousRelease == nil {
					t.Fatal(mode, "restore retained authority or lost source evidence", err)
				}
			}
			if err = holdRestoredBotExecutors(&rec.Control); err != nil {
				t.Fatal(err)
			}
			held := rec.Control.Compute[q.Fence]
			if held.Release == nil || held.Epoch != 1 || held.Ownership != o || held.OperationID != uuid.Nil || !held.IdleSince.IsZero() || !held.IdleDeadline.IsZero() {
				t.Fatal("restore lost evidence or retained authority")
			}
			if !held.IdleSince.IsZero() || !held.IdleDeadline.IsZero() || held.OperationID != uuid.Nil {
				t.Fatal("restored history retained warm authority")
			}
			if cValidRelease(rec.Control, q.Fence) {
				t.Fatal("restored receipt retained release authority")
			}
			if _, err = r.CancelRun(owner, nq.BotID, nq.RunID); err != nil {
				t.Fatal(err)
			}
			if _, err = r.BeginBotRunExecutorRevocation(runtime, nq.BotID, nq.RunID, nq.Fence); err != nil {
				t.Fatal(err)
			}
			if err = r.ConfirmBotRunExecutorQuiesced(destroy, ni); err != nil || calls != 1 {
				t.Fatal("exact successor teardown failed", err, calls)
			}
			destroyedRoot, err := r.db.GetBot(owner, nq.BotID)
			if err != nil {
				t.Fatal(err)
			}
			if _, exists := destroyedRoot.Metadata[botComputeControlKey]; exists {
				t.Fatal("destroyed compute retained warm root authority")
			}
		})
	}
}
func TestBotExecutorOwnershipSubmissionUncertainty(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, owner, worker, lease, home := executorFixture(t, scope)
			q, err := r.ReserveBotRunExecutor(worker, lease, home)
			if err != nil {
				t.Fatal(err)
			}
			ownerID := q.HomeScope.UserID
			if scope == store.BotScopeTeam {
				ownerID = q.HomeScope.TeamID
			}
			o := store.BotExecutorOwnership{BotID: q.BotID, OrgID: q.HomeScope.OrgID, Scope: scope, OwnerID: ownerID, Backend: "docker", DeploymentLocator: "daemon", ResourceName: "warm", ResourceID: "immutable", RecipeDigest: strings.Repeat("a", 64), Incarnation: uuid.New()}
			calls := 0
			_, err = r.WithBotRunExecutorOwnershipCommit(worker, *q, o, func() (*store.BotExecutorIdentity, error) {
				calls++
				// The callback runs inside the binding transaction. Reading through
				// the fixture's single-connection pool here would deadlock; after
				// rollback below, Submitted must still be durable from transaction one.
				return nil, errors.New("transport lost after submission")
			})
			if err == nil || calls != 1 {
				t.Fatal("uncertain submission replayed", err, calls)
			}
			root, err := r.db.GetBot(owner, q.BotID)
			if err != nil {
				t.Fatal(err)
			}
			c, err := readBotComputeControl(root)
			if err != nil || c.State != store.BotExecutorSubmitted || c.Slot.Release != nil {
				t.Fatal("uncertain submission lost authority barrier", err)
			}
			if _, err = r.CancelRun(owner, q.BotID, q.RunID); err != nil {
				t.Fatal(err)
			}
			runtime := cleanupRuntimeContext(t, nil)
			if _, err = r.BeginBotRunExecutorRevocation(runtime, q.BotID, q.RunID, q.Fence); err != nil {
				t.Fatal(err)
			}
			proof := store.BotExecutorReleaseProof{Ownership: o, RunID: q.RunID, RunFence: q.Fence, Epoch: 1, Generation: q.Generation}
			trusted := store.WithBotExecutorReleaseVerifier(runtime, func(context.Context, store.BotExecutorReleaseProof) error { calls++; return nil })
			if err = r.ConfirmBotRunExecutorReleased(trusted, proof); err == nil || calls != 1 {
				t.Fatal("unknown submission authorized warm release", err, calls)
			}
		})
	}
}

func TestBotExecutorAdmissionBootstrap(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		for _, mode := range []string{"bound", "uncertain", "missing-id", "foreign", "stale"} {
			t.Run(string(scope)+"/"+mode, func(t *testing.T) {
				r, owner, worker, lease, home := executorFixture(t, scope)
				q, err := r.ReserveBotRunExecutor(worker, lease, home)
				if err != nil {
					t.Fatal(err)
				}
				ownerID := q.HomeScope.UserID
				if scope == store.BotScopeTeam {
					ownerID = q.HomeScope.TeamID
				}
				intent := store.BotExecutorSubmissionIntent{BotID: q.BotID, OrgID: q.HomeScope.OrgID, Scope: scope, OwnerID: ownerID, Backend: "docker", DeploymentLocator: "daemon", ResourceName: "new-compute", RecipeDigest: strings.Repeat("a", 64), Incarnation: uuid.New()}
				calls := 0
				callback := func(a store.BotExecutorAdmission) (*store.BotExecutorIdentity, error) {
					calls++
					if a.Epoch != 1 || a.OperationID == uuid.Nil || a.Reservation != *q || a.Intent != intent || a.PreviousRelease != nil {
						t.Fatal("callback did not receive persisted admission", a)
					}
					// SQL control is already durable Submitted. The first transaction cannot
					// be undone by failures in this callback or binding transaction.
					identity := store.BotExecutorIdentity{Reservation: a.Reservation, Backend: intent.Backend, DeploymentLocator: intent.DeploymentLocator, ResourceName: intent.ResourceName, ResourceID: "real-id-assigned-by-backend"}
					switch mode {
					case "uncertain":
						return nil, store.ErrBotConflict
					case "missing-id":
						identity.ResourceID = ""
					case "foreign":
						identity.DeploymentLocator = "foreign"
					case "stale":
						identity.Reservation.Generation = uuid.New()
					}
					return &identity, nil
				}
				result, err := r.WithBotRunExecutorAdmissionCommit(worker, *q, intent, callback)
				if (err == nil) != (mode == "bound") || calls != 1 {
					t.Fatal("unexpected bind", result, err, calls)
				}
				root, e := r.db.GetBot(owner, q.BotID)
				if e != nil {
					t.Fatal(e)
				}
				compute, e := readBotComputeControl(root)
				if e != nil {
					t.Fatal(e)
				}
				run, _, e := r.db.(botExecutorDB).readExecutorRecord(owner, q.BotID, q.RunID)
				if e != nil {
					t.Fatal(e)
				}
				got, e := r.GetBotRunExecutorAdmission(owner, q.BotID, q.RunID, q.Fence)
				stored, codecErr := r.db.ReadRun(owner, q.BotID, q.RunID)
				if codecErr != nil || stored.Compute[q.Fence].Epoch != compute.Slot.Epoch || !reflect.DeepEqual(stored.Compute[q.Fence].Intent, compute.Slot.Intent) {
					t.Fatal("codec lost submission control", codecErr)
				}
				if e != nil || got.Intent != intent || got.Epoch != 1 || got.OperationID != compute.Slot.OperationID {
					t.Fatal("lookup lost persisted epoch", got, e)
				}
				if mode == "bound" {
					if compute.State != store.BotExecutorBound || compute.Slot.Intent != nil || compute.Slot.Ownership.ResourceID != result.ResourceID || compute.Slot.Ownership.Validate() != nil {
						t.Fatal("strict ownership not bound")
					}
				} else {
					if compute.State != store.BotExecutorSubmitted || compute.Slot.Intent == nil || *compute.Slot.Intent != intent || compute.Slot.Ownership != (store.BotExecutorOwnership{}) || run.Control.Executors[q.Fence].Identity != nil {
						t.Fatal("uncertainty granted identity")
					}
					if executorPredecessorRecord(run, uuid.New(), q.Fence+1) == nil {
						t.Fatal("uncertainty allowed successor")
					}
					actionable, e := botRunCandidateControl(rootRunData(t, run), store.BotRunCandidatePredecessors, r.clock())
					if e != nil || !actionable {
						t.Fatal("SQL control omitted intent", e)
					}
					for name, mutate := range map[string]func(*botRunControl){
						"foreign-owner": func(c *botRunControl) {
							s := c.Compute[q.Fence]
							i := *s.Intent
							i.OwnerID = "foreign"
							s.Intent = &i
							c.Compute[q.Fence] = s
						},
						"bound-intent": func(c *botRunControl) {
							v := c.Executors[q.Fence]
							v.State = store.BotExecutorBound
							c.Executors[q.Fence] = v
						},
						"missing-operation": func(c *botRunControl) { s := c.Compute[q.Fence]; s.OperationID = uuid.Nil; c.Compute[q.Fence] = s },
					} {
						t.Run(name, func(t *testing.T) {
							raw, _ := json.Marshal(run.Control)
							var c botRunControl
							json.Unmarshal(raw, &c)
							mutate(&c)
							if validateBotExecutorControls(c) == nil {
								t.Fatal("malformed intent accepted")
							}
						})
					}
				}
				_, e = r.WithBotRunExecutorAdmissionCommit(worker, *q, intent, callback)
				if e == nil || calls != 1 {
					t.Fatal("submission replayed")
				}
				// Both backup forms preserve intent/epoch audit while stripping authority.
				if mode != "bound" {
					if _, e = r.CancelRun(owner, q.BotID, q.RunID); e != nil {
						t.Fatal(e)
					}
					runtime := cleanupRuntimeContext(t, nil)
					if revoking, revokeErr := r.BeginBotRunExecutorRevocation(runtime, q.BotID, q.RunID, q.Fence); revokeErr != nil || revoking.Identity != nil || revoking.State != store.BotExecutorRevoking {
						t.Fatal("uncertain revocation lost fencing", revokeErr)
					}
					nameOnly := store.BotExecutorIdentity{Reservation: *q, Backend: intent.Backend, DeploymentLocator: intent.DeploymentLocator, ResourceName: intent.ResourceName}
					physicalCalls := 0
					trusted := store.WithBotExecutorQuiescenceVerifier(runtime, func(context.Context, store.BotExecutorIdentity) error { physicalCalls++; return nil })
					if e = r.ConfirmBotRunExecutorQuiesced(trusted, nameOnly); e == nil || physicalCalls != 0 {
						t.Fatal("name-only identity reached deletion verifier")
					}
					if e = holdRestoredBotExecutors(&run.Control); e != nil {
						t.Fatal(e)
					}
					if e = validateBotExecutorControls(run.Control); e != nil {
						t.Fatal(e)
					}
					s := run.Control.Compute[q.Fence]
					if s.Intent == nil || *s.Intent != intent || s.OperationID != uuid.Nil || s.Epoch != 1 {
						t.Fatal("restore lost intent audit")
					}
					data := root.Metadata
					if e = holdRestoredBotComputeRoot(data); e != nil {
						t.Fatal(e)
					}
					held, e := readBotComputeControl(root)
					if e != nil || held.State != store.BotExecutorRestoredHeld || held.Slot.Intent == nil || held.Slot.OperationID != uuid.Nil {
						t.Fatal("root restore retained authority", e)
					}
				}
			})
		}
	}
}
func TestBotExecutorSubmissionAbsenceSettlesOnlyWithProof(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, owner, worker, lease, home := executorFixture(t, scope)
			q, err := r.ReserveBotRunExecutor(worker, lease, home)
			if err != nil {
				t.Fatal(err)
			}
			ownerID := q.HomeScope.UserID
			if scope == store.BotScopeTeam {
				ownerID = q.HomeScope.TeamID
			}
			intent := store.BotExecutorSubmissionIntent{BotID: q.BotID, OrgID: q.HomeScope.OrgID, Scope: scope, OwnerID: ownerID, Backend: "docker", DeploymentLocator: "daemon", ResourceName: "new-compute", RecipeDigest: strings.Repeat("a", 64), Incarnation: uuid.New()}
			if _, err = r.WithBotRunExecutorAdmissionCommit(worker, *q, intent, func(store.BotExecutorAdmission) (*store.BotExecutorIdentity, error) {
				return nil, errors.New("backend refused after submission was recorded")
			}); err == nil {
				t.Fatal("uncertain submission bound")
			}
			runtime := cleanupRuntimeContext(t, nil)
			calls := 0
			absent := func(err error) context.Context {
				return store.WithBotExecutorSubmissionAbsenceVerifier(runtime, func(_ context.Context, got store.BotExecutorReservation, gotIntent store.BotExecutorSubmissionIntent) error {
					calls++
					if got != *q || gotIntent != intent {
						t.Fatal("verifier received wrong submission", got, gotIntent)
					}
					return err
				})
			}
			// Live writer is not yet excluded: no settlement, verifier not consulted.
			if err = r.ConfirmBotRunExecutorSubmissionAbsent(absent(nil), *q); !errors.Is(err, store.ErrBotConflict) || calls != 0 {
				t.Fatal("settled before SQL exclusion", err, calls)
			}
			if _, err = r.CancelRun(owner, q.BotID, q.RunID); err != nil {
				t.Fatal(err)
			}
			if c, err := r.BeginBotRunExecutorRevocation(runtime, q.BotID, q.RunID, q.Fence); err != nil || c.State != store.BotExecutorRevoking || c.Identity != nil {
				t.Fatal("revocation", c, err)
			}
			if err = r.ConfirmBotRunExecutorSubmissionAbsent(runtime, *q); !errors.Is(err, store.ErrBotForbidden) {
				t.Fatal("settled without trusted verifier", err)
			}
			if err = r.ConfirmBotRunExecutorSubmissionAbsent(absent(errors.New("container exists")), *q); err == nil || calls != 1 {
				t.Fatal("settled despite presence", err)
			}
			run, _, err := r.db.(botExecutorDB).readExecutorRecord(owner, q.BotID, q.RunID)
			if err != nil || run.Control.Executors[q.Fence].State != store.BotExecutorRevoking || executorPredecessorRecord(run, uuid.New(), q.Fence+1) == nil {
				t.Fatal("unproven presence released fencing", err)
			}
			if err = r.ConfirmBotRunExecutorSubmissionAbsent(absent(nil), *q); err != nil || calls != 2 {
				t.Fatal(err, calls)
			}
			run, _, err = r.db.(botExecutorDB).readExecutorRecord(owner, q.BotID, q.RunID)
			if err != nil {
				t.Fatal(err)
			}
			if e := run.Control.Executors[q.Fence]; e.State != store.BotExecutorWithdrawn || e.Identity != nil {
				t.Fatal("absence not recorded as withdrawn", e)
			}
			if _, ok := run.Control.Compute[q.Fence]; ok {
				t.Fatal("uncertain compute slot retained")
			}
			// Interrupted history still needs the generic teardown receipt written
			// by confirmCancelledRun; with it, only the executor state matters.
			confirmed := run
			confirmed.Control.TeardownConfirmedFence = confirmed.Control.Lease.Fence
			if err = executorPredecessorRecord(confirmed, uuid.New(), q.Fence+1); err != nil {
				t.Fatal("proven absence still blocks successor", err)
			}
			root, err := r.db.GetBot(owner, q.BotID)
			if err != nil {
				t.Fatal(err)
			}
			if c, err := readBotComputeControl(root); err != nil || c != nil {
				t.Fatal("root compute control retained", c, err)
			}
			if err = r.ConfirmBotRunExecutorSubmissionAbsent(absent(nil), *q); !errors.Is(err, store.ErrBotConflict) || calls != 2 {
				t.Fatal("settlement replayed", err)
			}
		})
	}
}
func rootRunData(t *testing.T, r botRunRecord) map[string]any {
	t.Helper()
	data, err := encodeRuntimeRecord(r)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
