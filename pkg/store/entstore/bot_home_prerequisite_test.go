package entstore

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
)

func TestBotHomePrerequisiteQueuedCAS(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			repo, ctx, worker, active, lease, _ := botRunFixture(t, scope)
			action := execution.ActionDescriptor{Tool: "send", Effect: execution.EffectSend, Arguments: []byte(`{}`)}
			digest, _ := action.Digest()
			approval, err := repo.RequestApproval(worker, lease, store.BotApproval{BotID: active.BotID, RunID: active.ID, Version: active.Version, Action: action, ActionDigest: digest, ExpiresAt: time.Now().Add(time.Hour)})
			if err != nil {
				t.Fatal(err)
			}
			queued, err := repo.RequestRun(ctx, store.BotRunRequest{BotID: active.BotID, Version: active.Version, Trigger: store.TriggerManual, IdempotencyKey: "prerequisite", Instructions: "queued"})
			if err != nil {
				t.Fatal(err)
			}
			before, err := repo.db.GetBot(ctx, active.BotID)
			if err != nil {
				t.Fatal(err)
			}
			owner := execution.WithBotRunIdentity(ctx, execution.BotRunIdentity{BotID: queued.BotID, RunID: queued.ID, Version: queued.Version, ActorID: before.Bot.OwnerID.String(), OrgSlug: "org", TeamSlug: "team"})
			q := store.BotHomePrerequisiteFailure{BotID: queued.BotID, RunID: queued.ID, Version: queued.Version, Fence: queued.Lease.Fence, StateSequence: queued.StateSequence}
			if _, err = repo.RecordHomePrerequisiteFailure(context.Background(), q); !errors.Is(err, store.ErrBotForbidden) {
				t.Fatalf("anonymous: %v", err)
			}
			for attempt := 1; attempt <= store.BotHomePrerequisiteMaxAttempts; attempt++ {
				current, err := repo.GetRun(ctx, queued.BotID, queued.ID)
				if err != nil {
					t.Fatal(err)
				}
				q.StateSequence = current.StateSequence
				got, err := repo.RecordHomePrerequisiteFailure(owner, q)
				if err != nil {
					t.Fatal(err)
				}
				expected := store.RunQueued
				if attempt == store.BotHomePrerequisiteMaxAttempts {
					expected = store.RunFailed
				}
				if got.Status != expected || got.Lease.Fence != queued.Lease.Fence || got.Report.Failure == nil || got.Report.Failure.Kind != store.BotReportFailureHomePrerequisite || !strings.Contains(got.Report.Failure.TechnicalDetails, "bot_home_prerequisite") {
					t.Fatalf("attempt %d: %+v", attempt, got)
				}
				if _, err = repo.RecordHomePrerequisiteFailure(owner, q); !errors.Is(err, store.ErrBotConflict) {
					t.Fatalf("duplicate/stale snapshot: %v", err)
				}
			}
			after, err := repo.db.GetBot(ctx, active.BotID)
			if err != nil {
				t.Fatal(err)
			}
			if after.Fence != before.Fence || after.ActiveRunID == nil || *after.ActiveRunID != active.ID || after.Bot.Status != before.Bot.Status || after.Bot.Revision != before.Bot.Revision {
				t.Fatalf("changed unrelated active barrier: %+v", after)
			}
			approvals, err := repo.ListApprovals(ctx, active.BotID, store.BotPage{Limit: 100})
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, a := range approvals {
				if a.ID == approval.ID {
					found = true
					if a.Status != store.ApprovalPending {
						t.Fatalf("changed approval: %+v", a)
					}
				}
			}
			if !found {
				t.Fatal("lost original approval")
			}
			activeNow, err := repo.GetRun(ctx, active.BotID, active.ID)
			if err != nil || activeNow.Status != store.RunRunning || activeNow.Lease != lease {
				t.Fatalf("active run changed: %+v %v", activeNow, err)
			}
			another, err := repo.RequestRun(ctx, store.BotRunRequest{BotID: active.BotID, Version: active.Version, Trigger: store.TriggerManual, IdempotencyKey: "definitive", Instructions: "new explicit request"})
			if err != nil {
				t.Fatal(err)
			}
			another, err = repo.GetRun(ctx, another.BotID, another.ID)
			if err != nil {
				t.Fatal(err)
			}
			owner = execution.WithBotRunIdentity(ctx, execution.BotRunIdentity{BotID: another.BotID, RunID: another.ID, Version: another.Version, ActorID: before.Bot.OwnerID.String(), OrgSlug: "org", TeamSlug: "team"})
			got, err := repo.RecordHomePrerequisiteFailure(owner, store.BotHomePrerequisiteFailure{BotID: another.BotID, RunID: another.ID, Version: another.Version, Fence: another.Lease.Fence, StateSequence: another.StateSequence, Definitive: true})
			if err != nil || got.Status != store.RunFailed || got.StartedAt != nil || got.FinishedAt == nil {
				t.Fatalf("definitive: %+v %v", got, err)
			}
		})
	}
}
