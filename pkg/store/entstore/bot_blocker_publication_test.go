package entstore

import (
	"github.com/SAP/astonish/pkg/store"
	"strings"
	"testing"
)

func TestBotBlockerFinalPublicationAtomicCommit(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			repo, ctx, worker, q, reopen := finalPublicationFixture(t, scope)
			q.Status = store.RunFailed
			q.Report.Summary = "The next model decision is blocked."
			q.Report.Failure = &store.BotReportFailure{Kind: store.BotReportFailureOperational, Reason: store.BotEmployeeReasonMediaEstimator, TechnicalDetails: "SECRET provider payload"}
			message := store.NewBotEmployeeFallback(q.Status, q.Report, q.Report.Failure.Reason)
			q.Report.EmployeeMessage = &message
			original := repo.db
			repo.db = publicationFailReceiptTransaction{original}
			if err := repo.CommitRun(worker, q); err == nil {
				t.Fatal("failed publication must roll back failed status")
			}
			repo.db = original
			run, _ := repo.GetRun(ctx, q.Lease.BotID, q.Lease.RunID)
			if run.Status != store.RunRunning || publicationTranscriptCount(t, repo, ctx, run.BotID) != 0 {
				t.Fatal("failed commit published terminal state or answer")
			}
			if err := repo.CommitRun(worker, q); err != nil {
				t.Fatal(err)
			}
			repo = reopen()
			run, _ = repo.GetRun(ctx, q.Lease.BotID, q.Lease.RunID)
			final, err := repo.ReadBotFinalOutcome(ctx, run.BotID, run.ID, run.StateSequence)
			if err != nil || final.RunState.Status != store.RunFailed || !strings.Contains(final.FinalText, "media token estimator") || strings.Contains(final.FinalText, "SECRET") {
				t.Fatalf("missing atomic blocker: %+v %v", final, err)
			}
			if publicationTranscriptCount(t, repo, ctx, run.BotID) != 1 {
				t.Fatal("blocker final not exactly once")
			}
			if err := repo.CommitRun(worker, q); err != nil {
				t.Fatal(err)
			}
			if publicationTranscriptCount(t, repo, ctx, run.BotID) != 1 {
				t.Fatal("replayed commit duplicated blocker final")
			}
		})
	}
}
