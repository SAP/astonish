package entstore

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"google.golang.org/adk/session"
)

// Complements the actual API producer journey with the mandate occupancy consumer.
// Each resume retains cumulative charges across SQLite reopen and reacquires only
// the exact next approval, never a new daily run or a consumed prior dispatch.
func TestMandateWorkerTwoApprovalQuotaContinuation(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			repo, ctx, run, reopen := questionQuotaFixture(t, scope)
			runtime := &botMandateRuntime{repo: repo, policy: questionQuotaPolicy}
			ref := *run.MandateRef
			if err := runtime.ReserveBotMandateRun(ctx, ref, run.ID); err != nil {
				t.Fatal(err)
			}
			if err := runtime.ConsumeBotMandateQuota(ctx, ref, run.ID, 1, 2, 3); err != nil {
				t.Fatal(err)
			}
			before := questionQuotaUsage(t, repo, ctx, run.BotID)
			var seq int64
			var controlFence int64
			var prior *store.BotApproval
			var priorDispatch string
			for round := 0; round < 2; round++ {
				lease, err := repo.ClaimRun(ctx, store.BotClaimRequest{BotID: run.BotID, RunID: run.ID, WorkerID: "quota", ExpiresAt: time.Now().Add(time.Minute)})
				if err != nil {
					t.Fatal(err)
				}
				if controlFence == 0 {
					controlFence = lease.Fence
				}
				if prior != nil {
					if err := repo.ConsumeApproval(ctx, store.BotApprovalConsumption{Lease: lease, ApprovalID: prior.ID, Version: run.Version, ActionDigest: prior.ActionDigest}); err != nil {
						t.Fatal(err)
					}
					if _, err := repo.DecideAndRequeueApprovedRun(ctx, store.BotApproveContinueRequest{BotID: run.BotID, ApprovalID: prior.ID, ActorID: uuid.MustParse(ref.OwnerID), ActionDigest: prior.ActionDigest}); err == nil {
						t.Fatal("consumed A replay accepted")
					}
				}
				dispatch := fmt.Sprintf("dispatch-%d", round)
				action := execution.ActionDescriptor{Tool: "read_file", Effect: execution.EffectRead, Arguments: json.RawMessage(fmt.Sprintf(`{"path":"source-%d"}`, round)), ConstraintsVerified: true}
				digest, _ := action.Digest()
				a, err := repo.RequestApproval(ctx, lease, store.BotApproval{BotID: run.BotID, RunID: run.ID, Version: run.Version, Action: action, ActionDigest: digest, ExpiresAt: time.Now().Add(time.Hour)})
				if err != nil {
					t.Fatal(err)
				}
				appendEvent := func(key string, v any) {
					t.Helper()
					e := &session.Event{ID: uuid.NewString(), Author: "bot_runtime", Timestamp: time.Now(), Actions: session.EventActions{StateDelta: map[string]any{key: v}}}
					if err := repo.appendBotRunEvent(ctx, lease, run.SessionID, e); err != nil {
						t.Fatal(err)
					}
				}
				trace := func(d string, phase store.BotPrivateWorkerPhase, approval *store.BotApproval) {
					v := store.BotPrivateWorkerTrace{WorkerID: "worker", DispatchID: d, Phase: phase}
					if approval != nil {
						v.ApprovalID, v.ActionDigest = approval.ID, approval.ActionDigest
					}
					appendEvent(store.BotPrivateWorkerTraceKey, v)
				}
				control := func(kind store.BotWorkerControlEvent, settlement store.BotWorkerSettlement, approval *store.BotApproval) {
					seq++
					v := store.BotPrivateWorkerControlEnvelope{SchemaVersion: 1, BotID: run.BotID, RunID: run.ID, WorkerID: "worker", DispatchID: dispatch, Fence: controlFence, Sequence: seq, Event: kind, Settlement: settlement}
					if kind == store.BotWorkerStartAccepted || kind == store.BotWorkerContinueAccepted {
						v.Command = &store.BotWorkerCommandReceipt{CommandID: fmt.Sprintf("command-%d", seq), ReceiptID: uuid.NewString(), Sequence: seq, RequestDigest: digest}
					}
					if approval != nil {
						v.ApprovalID, v.ActionDigest = approval.ID, approval.ActionDigest
					}
					appendEvent(store.BotPrivateWorkerControlKey, v)
				}
				if prior != nil {
					// The historical exact admission must precede dependent control.
					trace(priorDispatch, store.BotPrivateWorkerResuming, prior)
					trace(priorDispatch, store.BotPrivateWorkerSettled, nil)
					control(store.BotWorkerContinueAccepted, store.BotWorkerEffectsKnown, nil)
				} else {
					control(store.BotWorkerStartAccepted, store.BotWorkerEffectsKnown, nil)
				}
				control(store.BotWorkerDispatchStarted, store.BotWorkerEffectsUnsettled, nil)
				trace(dispatch, store.BotPrivateWorkerStarted, nil)
				trace(dispatch, store.BotPrivateWorkerApproval, a)
				control(store.BotWorkerApprovalWaiting, store.BotWorkerEffectsKnown, a)
				checkpoint, _ := json.Marshal(bot.ApprovalCheckpoint{Format: bot.ApprovalCheckpointFormat, ApprovalID: a.ID, BotID: run.BotID, RunID: run.ID, SessionID: run.SessionID, Version: run.Version, ActionDigest: digest, Fence: lease.Fence})
				work, err := repo.LoadWork(ctx, lease)
				if err != nil {
					t.Fatal(err)
				}
				if err := repo.CommitRun(ctx, store.BotRunCommit{Lease: lease, Status: store.RunWaitingApproval, Checkpoint: checkpoint, Report: store.BotReport{Work: store.BuildBotWorkProjection(work), Summary: "Waiting", NeedsApproval: []uuid.UUID{a.ID}}}); err != nil {
					t.Fatal(err)
				}
				if err := runtime.ReleaseBotMandateRun(ctx, ref, run.ID); err != nil {
					t.Fatal(err)
				}
				waiting := questionQuotaUsage(t, repo, ctx, run.BotID)
				if len(waiting.Active) != 0 || waiting.QuestionContinuations[run.ID.String()].ApprovalID != a.ID {
					t.Fatalf("round %d exact approval failed to retain released accounting", round)
				}
				if err := runtime.ReserveBotMandateRun(ctx, ref, run.ID); err == nil {
					t.Fatal("pending approval reacquired occupancy")
				}
				reopen()
				ctx = store.WithBotMessageAdmission(ctx, execution.NewBotTurnAuthorizationRegistry(10))
				q := store.BotApproveContinueRequest{BotID: run.BotID, ApprovalID: a.ID, ActorID: uuid.MustParse(ref.OwnerID), ActionDigest: digest}
				wrong := q
				wrong.ActionDigest = "wrong"
				if _, err := repo.DecideAndRequeueApprovedRun(ctx, wrong); err == nil {
					t.Fatal("wrong action accepted")
				}
				if _, err := repo.DecideAndRequeueApprovedRun(ctx, q); err != nil {
					t.Fatal(err)
				}
				if err := runtime.ReserveBotMandateRun(ctx, ref, run.ID); err != nil {
					t.Fatalf("round %d exact quota reacquisition: %v", round, err)
				}
				after := questionQuotaUsage(t, repo, ctx, run.BotID)
				if !reflect.DeepEqual(before.Active, after.Active) || before.DailyRuns != after.DailyRuns || before.Tools != after.Tools || before.Tokens != after.Tokens || before.Spend != after.Spend {
					t.Fatalf("quota reset: before=%+v after=%+v", before, after)
				}
				// The next lease consumes A before writing its historical resume.
				prior, priorDispatch = a, dispatch
			}
			lease, err := repo.ClaimRun(ctx, store.BotClaimRequest{BotID: run.BotID, RunID: run.ID, WorkerID: "final-resume", ExpiresAt: time.Now().Add(time.Minute)})
			if err != nil {
				t.Fatal(err)
			}
			consumption := store.BotApprovalConsumption{Lease: lease, ApprovalID: prior.ID, Version: run.Version, ActionDigest: prior.ActionDigest}
			if err := repo.ConsumeApproval(ctx, consumption); err != nil {
				t.Fatal(err)
			}
			if err := repo.ConsumeApproval(ctx, consumption); err == nil {
				t.Fatal("consumed B replay accepted")
			}
		})
	}
}
