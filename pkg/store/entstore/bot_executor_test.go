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
	"reflect"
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
