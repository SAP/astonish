package entstore

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
)

func finalPublicationRepository(t *testing.T, s store.BotStore) *botRepository {
	t.Helper()
	switch s := s.(type) {
	case *personalBotStore:
		return s.repository()
	case *teamBotStore:
		return s.repository()
	default:
		t.Fatalf("unexpected scoped store %T", s)
		return nil
	}
}

func finalPublicationFixture(t *testing.T, scope store.BotScope) (*botRepository, context.Context, context.Context, store.BotRunCommit, func() *botRepository) {
	t.Helper()
	ctx, botID, runID, _, reopen := ApprovalScopeReopenFixture(t, scope, store.BotWorkProtocolAgentLedV1)
	s, _ := reopen()
	repo := finalPublicationRepository(t, s)
	b, err := repo.Get(ctx, botID)
	if err != nil {
		t.Fatal(err)
	}
	worker := execution.WithBotRunIdentity(ctx, execution.BotRunIdentity{BotID: botID, RunID: runID, Version: 1, ActorID: b.OwnerID.String(), OrgSlug: "org", TeamSlug: "team"})
	lease, err := repo.ClaimRun(worker, store.BotClaimRequest{BotID: botID, RunID: runID, WorkerID: "final-worker", ExpiresAt: time.Now().Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	report := finishedAgentWorkReport(t, repo, worker, lease, "The checked final answer.", store.AgentWorkAnswered)
	work, err := repo.LoadWork(worker, lease)
	if err != nil {
		t.Fatal(err)
	}
	message, err := store.NewBotEmployeeAgentMessage(store.RunSucceeded, report, work)
	if err != nil {
		t.Fatal(err)
	}
	report.EmployeeMessage = &message
	return repo, ctx, worker, store.BotRunCommit{Lease: lease, Status: store.RunSucceeded, Report: report}, func() *botRepository { s, _ := reopen(); return finalPublicationRepository(t, s) }
}

func TestBotAgentFinalPublicationAtomicCommit(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			repo, ctx, worker, q, _ := finalPublicationFixture(t, scope)
			if err := repo.CommitRun(worker, q); err != nil {
				t.Fatal(err)
			}
			run, err := repo.GetRun(ctx, q.Lease.BotID, q.Lease.RunID)
			if err != nil || run.Status != store.RunSucceeded {
				t.Fatalf("run=%+v err=%v", run, err)
			}
			p, err := readPublication(ctx, repo.db, run.BotID, run.ID, run.StateSequence)
			if err != nil || p == nil || !p.EmployeeSpeech || p.Text != q.Report.EmployeeMessage.Text {
				t.Fatalf("CommitRun did not atomically publish final: %+v %v", p, err)
			}
			final, err := repo.ReadBotFinalOutcome(ctx, run.BotID, run.ID, p.ReportSequence)
			if err != nil || final.Validate() != nil || final.FinalText != p.Text || final.RunState.Status != store.RunSucceeded || final.PublicationID.String() != p.EventID {
				t.Fatalf("invalid committed final: %+v %v", final, err)
			}
			if count := publicationTranscriptCount(t, repo, ctx, run.BotID); count != 1 {
				t.Fatalf("final count=%d", count)
			}
			before, _ := repo.db.GetBot(ctx, run.BotID)
			if err := repo.CommitRun(worker, q); err != nil {
				t.Fatal(err)
			}
			after, _ := repo.db.GetBot(ctx, run.BotID)
			if before.LastSequence != after.LastSequence || publicationTranscriptCount(t, repo, ctx, run.BotID) != 1 {
				t.Fatal("commit retry duplicated publication")
			}
		})
	}
}

func TestBotAgentFinalPublicationRollback(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			repo, ctx, worker, q, reopen := finalPublicationFixture(t, scope)
			before, err := repo.db.ReadRun(ctx, q.Lease.BotID, q.Lease.RunID)
			if err != nil {
				t.Fatal(err)
			}
			rootBefore, _ := repo.db.GetBot(ctx, q.Lease.BotID)
			original := repo.db
			notifications := 0
			worker = store.WithBotRunStateNotifier(worker, func(context.Context, store.BotRunState) { notifications++ })
			repo.db = publicationFailReceiptTransaction{original}
			if err := repo.CommitRun(worker, q); err == nil {
				t.Fatal("expected publication receipt failure to roll back CommitRun")
			}
			repo.db = original
			if notifications != 0 {
				t.Fatal("rollback emitted terminal callback")
			}
			repo = reopen()
			after, err := repo.db.ReadRun(ctx, q.Lease.BotID, q.Lease.RunID)
			if err != nil {
				t.Fatal(err)
			}
			rootAfter, _ := repo.db.GetBot(ctx, q.Lease.BotID)
			if !reflect.DeepEqual(before, after) || rootBefore.LastSequence != rootAfter.LastSequence {
				t.Fatal("rollback changed run, frozen outcomes, report or sequence")
			}
			if publicationTranscriptCount(t, repo, ctx, q.Lease.BotID) != 0 {
				t.Fatal("rollback left Home final")
			}
			if _, err := readPublication(ctx, repo.db, q.Lease.BotID, q.Lease.RunID, 0); !errors.Is(err, store.ErrBotNotFound) {
				t.Fatalf("rollback left publication: %v", err)
			}
			if err := repo.CommitRun(worker, q); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestBotAgentFinalPublicationReopenAndDelivery(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			repo, ctx, worker, q, reopen := finalPublicationFixture(t, scope)
			if err := repo.CommitRun(worker, q); err != nil {
				t.Fatal(err)
			}
			p, err := readPublication(ctx, repo.db, q.Lease.BotID, q.Lease.RunID, 0)
			if err != nil {
				t.Fatal(err)
			}
			repo = reopen()
			restored, err := repo.PublishReport(ctx, store.BotPublicationRequest{BotID: p.BotID, RunID: p.RunID, ReportSequence: p.ReportSequence})
			if err != nil || !reflect.DeepEqual(p, restored) {
				t.Fatalf("restored=%+v err=%v", restored, err)
			}
			if err := repo.CommitRun(worker, q); err != nil {
				t.Fatal(err)
			}
			if publicationTranscriptCount(t, repo, ctx, p.BotID) != 1 {
				t.Fatal("reopen or delivery retry duplicated final")
			}
		})
	}
}
