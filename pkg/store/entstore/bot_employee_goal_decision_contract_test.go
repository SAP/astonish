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

// Keep decision state-machine coverage out of the daemon/model/bootstrap journey.
// Existing responsibility and fresh-memory exception tests cover other payloads.
func TestEmployeeGoalExceptionDecisionContract(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		for _, decision := range []string{"deny", "approve", "expiry"} {
			t.Run(string(scope)+"/"+decision, func(t *testing.T) {
				r, rt, owner, worker, q := routineConfirmationFixture(t, scope, store.BotControlResponsibility)
				q.Payload = store.BotControlPayload{Operation: store.BotControlGoalCreate, Reason: "owner requested goal", Goal: &store.BotControlGoal{Goal: store.BotGoal{BotID: q.MandateRef.BotID, Title: "Ship report", CompletionCriteria: "Report delivered"}}}
				policy := rt.policy
				rt.policy = func(ctx context.Context, ref store.BotMandateRef) (store.BotMandatePolicy, error) {
					p, err := policy(ctx, ref)
					p.ExceptionConstraints = []execution.BotActionResourceConstraint{{Action: execution.CapabilityToolExecute, Resources: []string{RoutineControlResource(store.BotControlGoalCreate)}}}
					return p, err
				}
				op, err := rt.EnqueueAuthorizedOperation(worker, q)
				if err != nil || op.Status != store.BotOperationBlocked {
					t.Fatalf("blocked goal: %+v %v", op, err)
				}
				if err = r.CommitRun(worker, store.BotRunCommit{Lease: q.Lease, Status: store.RunSucceeded, Report: acceptedWorkReport(t, r, worker, q.Lease, "captured")}); err != nil {
					t.Fatal(err)
				}
				now := r.clock()
				d := BotRoutineExceptionDecision{MandateRef: q.MandateRef, OperationID: op.ID, PayloadDigest: op.Provenance.PayloadDigest, ExpectedRevision: op.Revision, Approve: decision != "deny", ExpiresAt: now.Add(time.Minute)}
				stale := d
				stale.ExpectedRevision++
				if _, err = rt.DecideRoutineException(owner, stale); !errors.Is(err, store.ErrBotConflict) {
					t.Fatalf("stale revision: %v", err)
				}
				unchanged, err := rt.ReadAuthorizedOperation(owner, q.MandateRef, op.ID)
				if err != nil || !reflect.DeepEqual(unchanged, op) {
					t.Fatalf("stale decision mutated operation: %+v %v", unchanged, err)
				}
				if decision == "expiry" {
					d.ExpiresAt = now.Add(-time.Second)
					if _, err = rt.DecideRoutineException(owner, d); !errors.Is(err, store.ErrBotExpired) {
						t.Fatalf("expired approval: %v", err)
					}
					unchanged, err = rt.ReadAuthorizedOperation(owner, q.MandateRef, op.ID)
					if err != nil || !reflect.DeepEqual(unchanged, op) {
						t.Fatalf("expiry mutated operation: %+v %v", unchanged, err)
					}
					return
				}
				decided, err := rt.DecideRoutineException(owner, d)
				if err != nil {
					t.Fatal(err)
				}
				_, view, err := r.ReadOperationForViewer(owner, q.MandateRef.BotID, op.ID)
				if err != nil {
					t.Fatal(err)
				}
				if decision == "approve" && (decided.Status != store.BotOperationPending || view.VerifiedSchedule != nil || decided.Receipt != nil) {
					t.Fatalf("approval applied prematurely: %+v", decided)
				}
				if decision == "deny" && (decided.Status != store.BotOperationCancelled || decided.Decision != store.BotOperationDeny || decided.Revision != d.ExpectedRevision+1 || view.Exception != nil || decided.Receipt == nil || decided.Receipt.Status != store.BotOperationCancelled || decided.Receipt.ObservedAt.IsZero() || decided.Receipt.Reason != "authorization_denied") {
					t.Fatalf("denial not durable: %+v", decided)
				}
				restarted := &botAuthorizedOperationRuntime{botMandateRuntime: &botMandateRuntime{repo: r, policy: rt.policy}, authorize: rt.authorize, readiness: rt.readiness}
				for range 3 {
					if err = restarted.ReconcileAuthorizedOperations(owner, q.MandateRef.BotID, 32); err != nil {
						t.Fatal(err)
					}
					source, err := r.GetRun(owner, q.Lease.BotID, q.Lease.RunID)
					if err != nil || source.Status != store.RunSucceeded || source.FinishedAt == nil {
						t.Fatalf("source reopened: %+v %v", source, err)
					}
					ops, err := restarted.ListAuthorizedOperations(owner, q.MandateRef)
					if err != nil || len(ops) != 1 {
						t.Fatalf("operations: %+v %v", ops, err)
					}
					goals, err := r.ListGoals(owner, q.MandateRef.BotID)
					if err != nil {
						t.Fatal(err)
					}
					if decision == "deny" {
						if len(goals) != 0 || !reflect.DeepEqual(&ops[0], decided) {
							t.Fatalf("denial changed: %+v %+v", goals, ops)
						}
					} else if len(goals) != 1 || goals[0].Title != q.Payload.Goal.Goal.Title || ops[0].Status != store.BotOperationApplied || ops[0].Receipt == nil {
						t.Fatalf("goal not applied exactly once: %+v %+v", goals, ops)
					}
				}
				approvals, err := r.ListApprovals(owner, q.MandateRef.BotID, store.BotPage{})
				if err != nil || len(approvals) != 0 {
					t.Fatalf("unexpected approvals: %+v %v", approvals, err)
				}
			})
		}
	}
}
