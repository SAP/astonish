package entstore

import (
	"context"
	"errors"
	"testing"

	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

// Observe the committed SQL row outside the identity-recording transaction.
// This distinguishes durable submission from an uncommitted local state change.
type executorSubmissionObserverDB struct {
	botDB
	beforeTransaction func()
}

func (d executorSubmissionObserverDB) Transaction(ctx context.Context, f func(botDB) error) error {
	d.beforeTransaction()
	return d.botDB.Transaction(ctx, f)
}

func TestBotExecutorSubmittedDurableBeforeCallback(t *testing.T) {
	r, owner, worker, lease, home := executorFixture(t, store.BotScopeTeam)
	reservation, err := r.ReserveBotRunExecutor(worker, lease, home)
	if err != nil {
		t.Fatal(err)
	}
	original := r.db
	transactions := 0
	observed := false
	r.db = executorSubmissionObserverDB{botDB: original, beforeTransaction: func() {
		transactions++
		if transactions == 2 {
			rec, _, err := original.(botExecutorDB).readExecutorRecord(owner, lease.BotID, lease.RunID)
			if err != nil || rec.Control.Executors[lease.Fence].State != store.BotExecutorSubmitted {
				t.Fatalf("submission not committed before callback: %v", err)
			}
			observed = true
		}
	}}
	defer func() { r.db = original }()
	_, err = r.WithBotRunExecutorCommit(worker, *reservation, func() (*store.BotExecutorIdentity, error) {
		if !observed {
			t.Fatal("callback before committed submission observation")
		}
		return &store.BotExecutorIdentity{Reservation: *reservation, Backend: "docker", DeploymentLocator: "controlled", ResourceName: "canonical", ResourceID: "immutable"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestBotExecutorStaleRootCAS(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopeTeam, store.BotScopePersonal} {
		t.Run(string(scope), func(t *testing.T) {
			r, owner, _, lease, _ := executorFixture(t, scope)
			stale, err := r.db.GetBot(owner, lease.BotID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = r.CancelRun(owner, lease.BotID, lease.RunID); err != nil {
				t.Fatal(err)
			}
			err = r.db.Transaction(owner, func(tx botDB) error {
				return tx.(botExecutorDB).lockExecutorRoot(owner, *stale)
			})
			if !errors.Is(err, store.ErrBotConflict) {
				t.Fatalf("stale root acquired create fence: %v", err)
			}
		})
	}
}

func TestBotExecutorTerminalUnresolvedPredecessor(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopeTeam, store.BotScopePersonal} {
		t.Run(string(scope), func(t *testing.T) {
			r, owner, worker, lease, home := executorFixture(t, scope)
			reservation, err := r.ReserveBotRunExecutor(worker, lease, home)
			if err != nil {
				t.Fatal(err)
			}
			db := r.db.(botExecutorDB)
			rec, old, err := db.readExecutorRecord(owner, lease.BotID, lease.RunID)
			if err != nil {
				t.Fatal(err)
			}
			// A terminal business outcome is not physical executor quiescence.
			rec.Control.Status = store.RunSucceeded
			switch d := r.db.(type) {
			case personalBotDB:
				err = d.client.BotRun.UpdateOneID(lease.RunID).SetStatus("succeeded").Exec(owner)
			case teamBotDB:
				err = d.client.BotRun.UpdateOneID(lease.RunID).SetStatus("succeeded").Exec(owner)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err = db.saveExecutorRecord(owner, lease.BotID, lease.RunID, old, rec); err != nil {
				t.Fatal(err)
			}
			if err = db.executorPredecessors(owner, lease.BotID, uuid.New(), lease.Fence+1); !errors.Is(err, store.ErrBotConflict) {
				t.Fatalf("terminal unresolved predecessor admitted: %v", err)
			}
			// Also block a later fence of the same logical run without erasure.
			if err = db.executorPredecessors(owner, lease.BotID, lease.RunID, lease.Fence+1); !errors.Is(err, store.ErrBotConflict) {
				t.Fatalf("same-run successor admitted: %v", err)
			}
			saved, _, err := db.readExecutorRecord(owner, lease.BotID, lease.RunID)
			if err != nil || saved.Control.Executors[lease.Fence].Reservation != *reservation {
				t.Fatalf("predecessor reservation lost: %v", err)
			}
		})
	}
}
