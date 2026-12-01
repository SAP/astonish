package entstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	personalrun "github.com/SAP/astonish/ent/personal/botrun"
	personalversion "github.com/SAP/astonish/ent/personal/botversion"
	personalevent "github.com/SAP/astonish/ent/personal/sessionevent"
	teamrun "github.com/SAP/astonish/ent/team/botrun"
	teamversion "github.com/SAP/astonish/ent/team/botversion"
	teamevent "github.com/SAP/astonish/ent/team/sessionevent"
	botdomain "github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	adksession "google.golang.org/adk/session"
)

type publicationTransport struct {
	calls []botdomain.NotificationRequest
	send  func() (botdomain.NotificationReceipt, error)
}

func (n *publicationTransport) Send(_ context.Context, q botdomain.NotificationRequest) (botdomain.NotificationReceipt, error) {
	n.calls = append(n.calls, q)
	if n.send != nil {
		return n.send()
	}
	return botdomain.NotificationReceipt{ProviderID: "provider-receipt"}, nil
}

// Seed an approved immutable snapshot through the scoped generated test client.
// The public draft/configuration API intentionally cannot grant channel authority.
func publicationFixture(t *testing.T, scope store.BotScope, report store.BotReport, prefs string) (*botRepository, context.Context, *store.BotRun, *time.Time, store.BotChannelBinding) {
	t.Helper()
	repo, ctx, worker, run, lease, now := botRunFixture(t, scope)
	version, err := repo.GetVersion(ctx, run.BotID, run.Version)
	if err != nil {
		t.Fatal(err)
	}
	binding := store.BotChannelBinding{ID: uuid.New(), Channel: "slack", ChatID: "approved-chat", ThreadID: "approved-thread"}
	// Trusted fixture verifier, independent of the version/body being tested.
	repo.auth.checkDelivery = func(c context.Context, owner uuid.UUID, target store.BotChannelBinding) error {
		p, ok := execution.PrincipalFromContext(c)
		if !ok || owner.String() != p.Subject || target != binding {
			return store.ErrBotForbidden
		}
		return nil
	}
	version.Delivery = store.DeliveryPolicy{Notify: store.NotifyOnChange, Preferences: prefs, Bindings: []store.BotChannelBinding{binding}}
	seedPublicationVersion(t, repo, ctx, *version)
	report.Quality = acceptedWorkReport(t, repo, worker, lease, report.Summary).Quality
	if err := repo.CommitRun(worker, store.BotRunCommit{Lease: lease, Status: store.RunSucceeded, Report: report}); err != nil {
		t.Fatal(err)
	}
	return repo, ctx, run, now, binding
}
func seedPublicationVersion(t *testing.T, repo *botRepository, ctx context.Context, v store.BotVersion) {
	t.Helper()
	var err error
	switch db := repo.db.(type) {
	case personalBotDB:
		_, err = db.client.BotVersion.Delete().Where(personalversion.BotIDEQ(v.BotID), personalversion.VersionEQ(v.Version)).Exec(ctx)
	case teamBotDB:
		_, err = db.client.BotVersion.Delete().Where(teamversion.BotIDEQ(v.BotID), teamversion.VersionEQ(v.Version)).Exec(ctx)
	}
	if err == nil {
		hash, hashErr := botHash(v)
		if hashErr != nil {
			t.Fatal(hashErr)
		}
		err = repo.db.InsertVersion(ctx, v, hash)
	}
	if err != nil {
		t.Fatal(err)
	}
}
func publicationTranscriptCount(t *testing.T, repo *botRepository, ctx context.Context, id uuid.UUID) int {
	t.Helper()
	b, err := repo.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var count int
	switch db := repo.db.(type) {
	case personalBotDB:
		count, err = db.client.SessionEvent.Query().Where(personalevent.SessionIDEQ(b.HomeSessionID.String())).Count(ctx)
	case teamBotDB:
		count, err = db.client.SessionEvent.Query().Where(teamevent.SessionIDEQ(b.HomeSessionID.String())).Count(ctx)
	}
	if err != nil {
		t.Fatal(err)
	}
	return count
}

func TestEmployeeScheduleCoordinationPublicationCrashWindow(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			repo, rt, owner, worker, q := authorizedScheduleFixture(t, scope)
			if _, err := rt.EnqueueAuthorizedOperation(worker, q); err != nil {
				t.Fatal(err)
			}
			report := acceptedWorkReport(t, repo, worker, q.Lease, "private draft before synchronous application")
			if err := repo.CommitRun(WithEmployeeScheduleCoordinator(worker), store.BotRunCommit{Lease: q.Lease, Status: store.RunSucceeded, Report: report}); err != nil {
				t.Fatal(err)
			}
			before := publicationTranscriptCount(t, repo, owner, q.MandateRef.BotID)
			// Simulate restart between durable source commit and final presentation.
			if p, err := repo.PublishReport(owner, store.BotPublicationRequest{BotID: q.MandateRef.BotID, RunID: q.Lease.RunID}); !errors.Is(err, store.ErrBotConflict) || p != nil {
				t.Fatalf("private source published without final envelope: %+v %v", p, err)
			}
			if after := publicationTranscriptCount(t, repo, owner, q.MandateRef.BotID); after != before {
				t.Fatalf("private draft appended: %d -> %d", before, after)
			}
			stored, err := repo.db.ReadRun(owner, q.MandateRef.BotID, q.Lease.RunID)
			if err != nil || stored.Run.Report.Summary != report.Summary {
				t.Fatalf("private receipt changed: %+v %v", stored, err)
			}
		})
	}
}

func TestBotPublicationWaitingThenFinal(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			repo, ctx, worker, run, lease, now := botRunFixture(t, scope)
			testPublicationWaitingThenFinal(t, repo, ctx, worker, run, lease, now)
		})
	}
}

func testPublicationWaitingThenFinal(t *testing.T, repo *botRepository, ctx, worker context.Context, run *store.BotRun, lease store.BotLease, now *time.Time) {
	t.Helper()
	// This scenario finishes with acceptedWorkReport and exercises historical
	// assessment publication. Pin that protocol before the approval checkpoint,
	// rather than changing an agent-led run's protocol halfway through resume.
	pinLegacyWorkFixture(t, repo, worker, lease)
	version, err := repo.GetVersion(ctx, run.BotID, run.Version)
	if err != nil {
		t.Fatal(err)
	}
	approvedTarget := store.BotChannelBinding{ID: uuid.New(), Channel: "slack", ChatID: "approved"}
	repo.auth.checkDelivery = func(c context.Context, owner uuid.UUID, target store.BotChannelBinding) error {
		p, ok := execution.PrincipalFromContext(c)
		if !ok || owner.String() != p.Subject || target != approvedTarget {
			return store.ErrBotForbidden
		}
		return nil
	}
	version.Delivery = store.DeliveryPolicy{Notify: store.NotifyAlways, Bindings: []store.BotChannelBinding{approvedTarget}}
	seedPublicationVersion(t, repo, ctx, *version)
	action := execution.ActionDescriptor{Tool: "send", Effect: execution.EffectSend, Arguments: json.RawMessage(`{"body":"exact"}`), Recipient: "alice"}
	digest, _ := action.Digest()
	approval, err := repo.RequestApproval(worker, lease, store.BotApproval{BotID: run.BotID, RunID: run.ID, Version: run.Version, Action: action, ActionDigest: digest, ExpiresAt: now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	checkpoint, _ := json.Marshal(botdomain.ApprovalCheckpoint{Format: botdomain.ApprovalCheckpointFormat, ApprovalID: approval.ID, BotID: run.BotID, RunID: run.ID, SessionID: run.SessionID, Version: run.Version, ActionDigest: digest, Fence: lease.Fence})
	if err := repo.CommitRun(worker, store.BotRunCommit{Lease: lease, Status: store.RunWaitingApproval, Checkpoint: checkpoint, Report: store.BotReport{Summary: "Waiting for a decision", NeedsApproval: []uuid.UUID{approval.ID}}}); err != nil {
		t.Fatal(err)
	}
	transport := &publicationTransport{}
	publisher := &botdomain.Publisher{Store: repo, Notifier: transport, Now: func() time.Time { return *now }}
	first, err := publisher.Publish(ctx, run.BotID, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	assertTranscript := func(publications ...*store.BotPublication) {
		t.Helper()
		b, err := repo.Get(ctx, run.BotID)
		if err != nil {
			t.Fatal(err)
		}
		rows := reviewTranscript(t, ctx, repo, *b)
		// Approval creation adds a metadata reference, not another report.
		// Check every row so duplicate reports or reviews cannot be filtered out.
		if len(rows) != 1+len(publications) {
			t.Fatalf("want one review and %d reports, got %d rows: %+v", len(publications), len(rows), rows)
		}
		review := rows[0].Event
		reviewID := uuid.NewSHA1(approval.ID, []byte("bot-review:"+string(botReviewApproval)))
		if review == nil || review.ID != reviewID.String() || review.Author != "bot_runtime" || review.Content != nil {
			t.Fatalf("unexpected approval reference: %+v", review)
		}
		encoded, err := json.Marshal(review.Actions.StateDelta["bot_runtime_event"])
		if err != nil {
			t.Fatal(err)
		}
		var event botdomain.RuntimeEvent
		if err := json.Unmarshal(encoded, &event); err != nil {
			t.Fatal(err)
		}
		if event.Type != "bot_review" || event.SessionID != b.HomeSessionID || event.RunID != run.ID || event.TurnID != reviewID || event.Sequence != 1 {
			t.Fatalf("unexpected review envelope: %+v", event)
		}
		var ref struct {
			Kind botReviewKind `json:"kind"`
			ID   uuid.UUID     `json:"review_id"`
		}
		if err := json.Unmarshal(event.Payload, &ref); err != nil {
			t.Fatal(err)
		}
		if ref.Kind != botReviewApproval || ref.ID != approval.ID {
			t.Fatalf("unexpected review payload: %+v", ref)
		}
		for i, publication := range publications {
			report := rows[i+1].Event
			if report == nil || report.ID != publication.EventID || report.Author != "assistant" || report.InvocationID != "bot-report:"+run.ID.String() {
				t.Fatalf("report %d identity mismatch: %+v", i, report)
			}
			if report.Content == nil || report.Content.Role != "model" || len(report.Content.Parts) != 1 || report.Content.Parts[0] == nil || report.Content.Parts[0].Text != publication.Text {
				t.Fatalf("report %d content mismatch: %+v", i, report.Content)
			}
			if _, ok := report.Actions.StateDelta["bot_runtime_event"]; ok {
				t.Fatalf("report %d unexpectedly contains review metadata", i)
			}
		}
	}
	if first.EmployeeSpeech || first.Text != "" || len(first.Notifications) != 0 {
		t.Fatalf("waiting diagnostics became conversation or external notification: %+v", first)
	}
	assertTranscript()
	b, err := repo.Get(ctx, run.BotID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.DecideApproval(ctx, store.BotApprovalDecision{BotID: b.ID, ApprovalID: approval.ID, ActorID: b.OwnerID, ActionDigest: digest, Status: store.ApprovalApproved}); err != nil {
		t.Fatal(err)
	}
	if err := repo.RequeueApprovedRun(ctx, b.ID, run.ID, approval.ID); err != nil {
		t.Fatal(err)
	}
	fresh, err := repo.ClaimRun(worker, store.BotClaimRequest{BotID: b.ID, RunID: run.ID, WorkerID: "resumed", ExpiresAt: now.Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.ConsumeApproval(worker, store.BotApprovalConsumption{Lease: fresh, ApprovalID: approval.ID, Version: run.Version, ActionDigest: digest}); err != nil {
		t.Fatal(err)
	}
	if err := repo.CommitRun(worker, store.BotRunCommit{Lease: fresh, Status: store.RunSucceeded, Report: acceptedWorkReport(t, repo, worker, fresh, "Final verified outcome")}); err != nil {
		t.Fatal(err)
	}
	final, err := publisher.Publish(ctx, run.BotID, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if final.EventID == first.EventID || final.Text == first.Text {
		t.Fatalf("final outcome suppressed: first=%+v final=%+v", first, final)
	}
	assertTranscript(final)
	if first.ReportSequence == 0 || final.ReportSequence <= first.ReportSequence {
		t.Fatal("missing committed sequence identity")
	}
	replayedFinal, err := publisher.Publish(ctx, run.BotID, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if replayedFinal.EventID != final.EventID || replayedFinal.ReportSequence != final.ReportSequence || replayedFinal.Text != final.Text {
		t.Fatalf("final replay changed report: %+v", replayedFinal)
	}
	assertTranscript(final)
	replayedFirst, err := publisher.PublishOutcome(ctx, run.BotID, run.ID, first.ReportSequence)
	if err != nil {
		t.Fatal(err)
	}
	if replayedFirst.EventID != first.EventID || replayedFirst.ReportSequence != first.ReportSequence || replayedFirst.Text != first.Text {
		t.Fatalf("waiting replay changed report: %+v", replayedFirst)
	}
	assertTranscript(final)
	if len(transport.calls) != 1 {
		t.Fatalf("want only final Employee send once, got %d", len(transport.calls))
	}
}
func TestBotPublicationNoChange(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			repo, ctx, run, now, _ := publicationFixture(t, scope, store.BotReport{Summary: "No change", Unchanged: []store.BotEvidence{{Summary: "stable observation"}}}, "")
			notifier := &publicationTransport{}
			publisher := &botdomain.Publisher{Store: repo, Notifier: notifier, Now: func() time.Time { return *now }}
			first, err := publisher.Publish(ctx, run.BotID, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			// Fresh repository simulates process restart; no in-memory deduplication.
			publisher.Store = &botRepository{auth: repo.auth, db: repo.db, now: repo.now}
			second, err := publisher.Publish(ctx, run.BotID, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if first.EventID != second.EventID || first.ReportSequence == 0 || first.ReportSequence != second.ReportSequence || first.Text != "No change" || second.Text != first.Text || len(notifier.calls) != 0 || len(second.Notifications) != 1 || second.Notifications[0].State != store.BotNotificationSkipped {
				t.Fatalf("unexpected publication %+v calls=%d", second, len(notifier.calls))
			}
			for _, unwanted := range []string{"Run report", run.ID.String(), "stable observation", "Quality assessment"} {
				if strings.Contains(second.Text, unwanted) {
					t.Errorf("diagnostic %q leaked into employee message", unwanted)
				}
			}
			saved, err := repo.GetRun(ctx, run.BotID, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if saved.Report.Summary != "No change" || len(saved.Report.Unchanged) != 1 || saved.Report.Unchanged[0].Summary != "stable observation" {
				t.Fatalf("lost unchanged evidence: %+v", saved.Report)
			}
			if !strings.Contains(botdomain.RenderDiagnosticReport(*saved), "stable observation") {
				t.Error("diagnostic rendering lost unchanged evidence")
			}
			b, err := repo.Get(ctx, run.BotID)
			if err != nil {
				t.Fatal(err)
			}
			rows := reviewTranscript(t, ctx, repo, *b)
			if len(rows) != 1 {
				t.Fatalf("home transcript count=%d", len(rows))
			}
			e := rows[0].Event
			if e == nil || e.ID != second.EventID || e.Author != "assistant" || e.InvocationID != "bot-report:"+run.ID.String() || e.Content == nil || len(e.Content.Parts) != 1 || e.Content.Parts[0] == nil || e.Content.Parts[0].Text != second.Text {
				t.Fatalf("not a canonical employee message: %+v", e)
			}
		})
	}
}
func TestBotNotificationsThresholdOnce(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			repo, ctx, run, now, target := publicationFixture(t, scope, store.BotReport{Summary: "Changed", Changed: []store.BotEvidence{{Summary: "A"}, {Summary: "B"}}}, `{"min_changed":2}`)
			notifier := &publicationTransport{}
			publisher := &botdomain.Publisher{Store: repo, Notifier: notifier, Now: func() time.Time { return *now }}
			for i := 0; i < 3; i++ {
				p, err := publisher.Publish(ctx, run.BotID, run.ID)
				if err != nil {
					t.Fatal(err)
				}
				if p.Notifications[0].State != store.BotNotificationDelivered {
					t.Fatalf("not delivered: %+v", p)
				}
			}
			if len(notifier.calls) != 1 || notifier.calls[0].Target != target || notifier.calls[0].ID == uuid.Nil {
				t.Fatalf("wrong transport calls %+v", notifier.calls)
			}
			if count := publicationTranscriptCount(t, repo, ctx, run.BotID); count != 1 {
				t.Fatal(count)
			}
		})
	}
}

func TestBotNotificationsCrashBoundaries(t *testing.T) {
	for _, boundary := range []string{"before-send", "after-send", "ambiguous"} {
		t.Run(boundary, func(t *testing.T) {
			repo, ctx, run, now, target := publicationFixture(t, store.BotScopePersonal, store.BotReport{Summary: "Changed", Changed: []store.BotEvidence{{Summary: "A"}}}, "")
			notifier := &publicationTransport{}
			publisher := &botdomain.Publisher{Store: repo, Notifier: notifier, Now: func() time.Time { return *now }}
			if boundary == "before-send" {
				if _, err := repo.PublishReport(ctx, store.BotPublicationRequest{BotID: run.BotID, RunID: run.ID}); err != nil {
					t.Fatal(err)
				}
				if _, send, err := repo.ClaimNotification(ctx, store.BotNotificationClaim{BotID: run.BotID, RunID: run.ID, BindingID: target.ID}); err != nil || !send {
					t.Fatalf("claim %v %v", send, err)
				}
			} else {
				if boundary == "after-send" {
					publisher.Store = publicationFinishFailure{repo}
				} else {
					notifier.send = func() (botdomain.NotificationReceipt, error) {
						return botdomain.NotificationReceipt{Uncertain: true}, errors.New("connection lost after write")
					}
				}
				if _, err := publisher.Publish(ctx, run.BotID, run.ID); err == nil {
					t.Fatal("missing injected error")
				}
			}
			publisher.Store = &botRepository{auth: repo.auth, db: repo.db, now: repo.now}
			*now = now.Add(24 * time.Hour)
			p, err := publisher.Publish(ctx, run.BotID, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			wantCalls := 1
			if boundary == "before-send" {
				wantCalls = 0
			}
			if len(notifier.calls) != wantCalls || p.Notifications[0].State != store.BotNotificationUncertain {
				t.Fatalf("blind retry or lost uncertainty: calls=%d %+v", len(notifier.calls), p)
			}
		})
	}
}

type publicationFinishFailure struct{ store.BotPublicationStore }

func (publicationFinishFailure) FinishNotification(context.Context, store.BotNotificationFinish) error {
	return errors.New("crash after send before receipt commit")
}

type publicationFailReceiptDB struct{ botDB }

func (d publicationFailReceiptDB) AppendHomeReport(ctx context.Context, b store.Bot, e *adksession.Event) error {
	return d.botDB.(botPublicationDB).AppendHomeReport(ctx, b, e)
}
func (d publicationFailReceiptDB) InsertActivity(ctx context.Context, a store.BotActivity, key string) error {
	if strings.HasPrefix(key, "home-report:") {
		return errors.New("receipt write failed")
	}
	return d.botDB.InsertActivity(ctx, a, key)
}

type publicationFailReceiptTransaction struct{ botDB }

func (d publicationFailReceiptTransaction) Transaction(ctx context.Context, fn func(botDB) error) error {
	return d.botDB.Transaction(ctx, func(tx botDB) error { return fn(publicationFailReceiptDB{tx}) })
}
func TestBotNotificationsDeferredRevalidate(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		for _, complete := range []bool{false, true} {
			t.Run(string(scope)+fmt.Sprint(complete), func(t *testing.T) {
				repo, ctx, run, now, _ := publicationFixture(t, scope, store.BotReport{Summary: "Changed", Changed: []store.BotEvidence{{Summary: "A"}}}, `{"defer_seconds":60}`)
				goal := store.BotGoal{ID: uuid.New(), BotID: run.BotID, Revision: 1, Title: "Watch goal", Status: store.BotGoalActive}
				if err := repo.db.InsertGoal(ctx, goal); err != nil {
					t.Fatal(err)
				}
				version, err := repo.GetVersion(ctx, run.BotID, run.Version)
				if err != nil {
					t.Fatal(err)
				}
				// Attach this controlled run's persisted trigger identity to the goal.
				version.Triggers = []store.TriggerSpec{{ID: run.TriggerID, GoalID: &goal.ID}}
				seedPublicationVersion(t, repo, ctx, *version)
				notifier := &publicationTransport{}
				publisher := &botdomain.Publisher{Store: repo, Notifier: notifier, Now: func() time.Time { return *now }}
				first, err := publisher.Publish(ctx, run.BotID, run.ID)
				if err != nil {
					t.Fatal(err)
				}
				if first.Notifications[0].State != store.BotNotificationDeferred || len(notifier.calls) != 0 {
					t.Fatal("not deferred")
				}
				if complete {
					goal.Status = store.BotGoalCompleted
					goal.Revision++
					if err := repo.db.UpdateGoal(ctx, goal, 1); err != nil {
						t.Fatal(err)
					}
				}
				*now = now.Add(time.Minute)
				second, err := publisher.Publish(ctx, run.BotID, run.ID)
				if err != nil {
					t.Fatal(err)
				}
				wantState, wantCalls := store.BotNotificationDelivered, 1
				if complete {
					wantState, wantCalls = store.BotNotificationSkipped, 0
				}
				if second.Notifications[0].State != wantState || len(notifier.calls) != wantCalls {
					t.Fatalf("bad deferred reconciliation: %+v calls=%d", second, len(notifier.calls))
				}
				*now = now.Add(time.Hour)
				if _, err := publisher.Publish(ctx, run.BotID, run.ID); err != nil {
					t.Fatal(err)
				}
				if len(notifier.calls) != wantCalls {
					t.Fatal("repeated deferred send")
				}
			})
		}
	}
}

func TestBotNotificationsReceiptReconciliation(t *testing.T) {
	repo, ctx, run, _, target := publicationFixture(t, store.BotScopePersonal, store.BotReport{Summary: "Changed", Changed: []store.BotEvidence{{Summary: "A"}}}, "")
	if _, err := repo.PublishReport(ctx, store.BotPublicationRequest{BotID: run.BotID, RunID: run.ID}); err != nil {
		t.Fatal(err)
	}
	claimed, send, err := repo.ClaimNotification(ctx, store.BotNotificationClaim{BotID: run.BotID, RunID: run.ID, BindingID: target.ID})
	if err != nil || !send {
		t.Fatalf("claim: %v %v", send, err)
	}
	finish := store.BotNotificationFinish{BotID: run.BotID, RunID: run.ID, BindingID: target.ID, AttemptID: uuid.New(), Delivered: true, Receipt: "positive-provider-receipt"}
	if err := repo.FinishNotification(ctx, finish); !errors.Is(err, store.ErrBotConflict) {
		t.Fatalf("accepted wrong attempt: %v", err)
	}
	finish.AttemptID = claimed.AttemptID
	for i := 0; i < 2; i++ {
		if err := repo.FinishNotification(ctx, finish); err != nil {
			t.Fatal(err)
		}
	}
	p, err := repo.PublishReport(ctx, store.BotPublicationRequest{BotID: run.BotID, RunID: run.ID})
	if err != nil {
		t.Fatal(err)
	}
	if p.Notifications[0].State != store.BotNotificationDelivered || p.Notifications[0].Receipt != finish.Receipt {
		t.Fatalf("receipt missing: %+v", p)
	}
	if _, send, err := repo.ClaimNotification(ctx, store.BotNotificationClaim{BotID: run.BotID, RunID: run.ID, BindingID: target.ID}); err != nil || send {
		t.Fatalf("reconciled delivery retried: %v %v", send, err)
	}
	if _, err := repo.PublishReport(context.Background(), store.BotPublicationRequest{BotID: run.BotID, RunID: run.ID}); !errors.Is(err, store.ErrBotForbidden) {
		t.Fatalf("unauthorized publication: %v", err)
	}
}

func TestBotPublicationAtomicReceipt(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			repo, ctx, run, _, _ := publicationFixture(t, scope, store.BotReport{Summary: "No change"}, "")
			original := repo.db
			repo.db = publicationFailReceiptTransaction{original}
			if _, err := repo.PublishReport(ctx, store.BotPublicationRequest{BotID: run.BotID, RunID: run.ID}); err == nil {
				t.Fatal("expected rollback")
			}
			repo.db = original
			if count := publicationTranscriptCount(t, repo, ctx, run.BotID); count != 0 {
				t.Fatalf("orphan transcript event: %d", count)
			}
			if _, err := repo.PublishReport(ctx, store.BotPublicationRequest{BotID: run.BotID, RunID: run.ID}); err != nil {
				t.Fatal(err)
			}
			if count := publicationTranscriptCount(t, repo, ctx, run.BotID); count != 1 {
				t.Fatal(count)
			}
		})
	}
}

// Historical report wording is diagnostic unless the trusted producer binding
// exists. Reads and exact replay must never manufacture a new Employee message.
func TestEmployeeOnlyPublicationUnboundReport(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			repo, ctx, run, _, _ := publicationFixture(t, scope, store.BotReport{Summary: "I've completed the requested update."}, "")
			// Recreate a pre-provenance persisted run through the real storage codec.
			// A current valid CommitRun intentionally mints provenance; its output
			// cannot stand in for a historical unbound report without removing it.
			saved, err := repo.db.ReadRun(ctx, run.BotID, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			saved.EmployeeOutcomes = nil
			saved.EmployeePresentation = nil
			data, err := encodeBotRunData(ctx, repo.db, *saved)
			if err != nil {
				t.Fatal(err)
			}
			switch db := repo.db.(type) {
			case personalBotDB:
				_, err = db.client.BotRun.Update().Where(personalrun.IDEQ(run.ID), personalrun.BotIDEQ(run.BotID)).SetData(data).Save(ctx)
			case teamBotDB:
				_, err = db.client.BotRun.Update().Where(teamrun.IDEQ(run.ID), teamrun.BotIDEQ(run.BotID)).SetData(data).Save(ctx)
			default:
				t.Fatal("unsupported fixture database")
			}
			if err != nil {
				t.Fatal(err)
			}
			repo = &botRepository{db: repo.db, auth: repo.auth, now: repo.now}
			before := publicationTranscriptCount(t, repo, ctx, run.BotID)
			pub, err := repo.PublishReport(ctx, store.BotPublicationRequest{BotID: run.BotID, RunID: run.ID})
			if err != nil {
				t.Fatal(err)
			}
			if pub.EmployeeSpeech || pub.Text != "" || pub.Suppressed {
				t.Fatalf("private report became speech: %+v", pub)
			}
			if publicationTranscriptCount(t, repo, ctx, run.BotID) != before {
				t.Fatal("runtime fallback appended")
			}
			got, err := repo.ReadBotPublication(ctx, run.BotID, run.ID, pub.ReportSequence)
			if err != nil || got.Text != "" || got.EmployeeSpeech {
				t.Fatal("read promoted historical report", err)
			}
			again, err := repo.PublishReport(ctx, store.BotPublicationRequest{BotID: run.BotID, RunID: run.ID, ReportSequence: pub.ReportSequence})
			if err != nil || again.EventID != pub.EventID || again.Text != "" {
				t.Fatal("exact replay changed", err)
			}
		})
	}
}

func TestEmployeeOnlyArtifactsIgnoreSpeechSuppression(t *testing.T) {
	botID, runID, home := uuid.New(), uuid.New(), uuid.New()
	digest := strings.Repeat("a", 64)
	artifact := store.BotArtifact{ID: uuid.New(), HomeID: home, RelativePath: "result.txt", SHA256: digest, SizeBytes: 1, MediaType: "text/plain", ContentRef: &store.BotContentRef{Format: store.BotContentFormatVersion, Scope: store.BotContentScope{OrgID: "org", TeamID: "team", OwnerID: uuid.NewString(), BotID: botID}, Kind: store.BotContentArtifact, Key: "private-key", SHA256: digest, SizeBytes: 1, Revision: 1}}
	publication := store.BotPublication{BotID: botID, RunID: runID, HomeSessionID: uuid.New(), ReportSequence: 7, EventID: store.BotPublicationEventID(runID, 7), Suppressed: true, Artifacts: []store.BotArtifact{artifact}}
	file, err := publication.FilePublication()
	if err != nil || file == nil || len(file.Artifacts) != 1 || file.Summary != "" {
		t.Fatalf("speech suppression blocked file: %+v %v", file, err)
	}
}

func TestBotNotificationVerifierOutageRecovery(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		for _, prefs := range []string{"", `{"defer_seconds":60}`} {
			for _, failure := range []string{"missing", "unsupported", "cancelled", "timeout", "backend", "not-found", "forbidden"} {
				t.Run(string(scope)+"/"+prefs+"/"+failure, func(t *testing.T) {
					repo, ctx, run, now, target := publicationFixture(t, scope, store.BotReport{Summary: "Changed", Changed: []store.BotEvidence{{Summary: "A"}}}, prefs)
					p, err := repo.PublishReport(ctx, store.BotPublicationRequest{BotID: run.BotID, RunID: run.ID})
					if err != nil || len(p.Notifications) != 1 {
						t.Fatalf("publication: %+v %v", p, err)
					}
					original := p.Notifications[0]
					*now = original.AvailableAt.Add(time.Second)
					verify := repo.auth.checkDelivery
					wantErr := map[string]error{"missing": store.ErrBotUnsupported, "unsupported": store.ErrBotUnsupported, "cancelled": context.Canceled, "timeout": context.DeadlineExceeded, "backend": errors.New("channel database unavailable"), "not-found": store.ErrBotNotFound, "forbidden": store.ErrBotForbidden}[failure]
					if failure == "missing" {
						repo.auth.checkDelivery = nil
					} else {
						repo.auth.checkDelivery = func(context.Context, uuid.UUID, store.BotChannelBinding) error { return wantErr }
					}
					claim := store.BotNotificationClaim{BotID: run.BotID, RunID: run.ID, BindingID: target.ID, Now: *now}
					n, send, err := repo.ClaimNotification(ctx, claim)
					if failure == "forbidden" {
						if err != nil || send || n.State != store.BotNotificationSkipped {
							t.Fatalf("semantic denial: %+v %v %v", n, send, err)
						}
						return
					}
					if !errors.Is(err, wantErr) || send || n == nil || *n != original {
						t.Fatalf("outage consumed unsent notification: %+v send=%v err=%v want=%v", n, send, err, wantErr)
					}
					// Reconstruct the repository over durable SQL, dropping all per-call state.
					repo = &botRepository{db: repo.db, auth: repo.auth, now: repo.now}
					repo.auth.checkDelivery = verify
					notifier := &publicationTransport{}
					publisher := &botdomain.Publisher{Store: repo, Notifier: notifier, Now: func() time.Time { return *now }}
					for i := 0; i < 2; i++ {
						p, err = publisher.Publish(ctx, run.BotID, run.ID)
						if err != nil || p.Notifications[0].State != store.BotNotificationDelivered || len(notifier.calls) != 1 {
							t.Fatalf("recovery replay %d: %+v calls=%d err=%v", i, p, len(notifier.calls), err)
						}
					}
				})
			}
		}
	}
}

type notificationIdentityBackend struct {
	store.PlatformBackend
	owner uuid.UUID
	links store.UserChannelStore
}

func (b notificationIdentityBackend) Users() store.UserStore {
	return notificationIdentityUsers{owner: b.owner}
}
func (b notificationIdentityBackend) Organizations() store.OrganizationStore {
	return notificationIdentityOrgs{}
}
func (b notificationIdentityBackend) ForOrg(string) (store.OrgDataStore, error) {
	return notificationIdentityOrg{}, nil
}
func (b notificationIdentityBackend) UserChannels() store.UserChannelStore { return b.links }

type notificationIdentityUsers struct {
	store.UserStore
	owner uuid.UUID
}

func (u notificationIdentityUsers) GetByID(context.Context, string) (*store.User, error) {
	return &store.User{ID: u.owner.String(), Status: "active"}, nil
}

type notificationIdentityOrgs struct{ store.OrganizationStore }

func (notificationIdentityOrgs) GetBySlug(context.Context, string) (*store.Organization, error) {
	return &store.Organization{ID: "org", Status: "active"}, nil
}
func (notificationIdentityOrgs) GetMemberRole(context.Context, string, string) (string, error) {
	return "member", nil
}

type notificationIdentityOrg struct{ store.OrgDataStore }

func (notificationIdentityOrg) Teams() store.TeamManagementStore { return notificationIdentityTeams{} }

type notificationIdentityTeams struct{ store.TeamManagementStore }

func (notificationIdentityTeams) IsTeamMember(context.Context, string, string) (bool, error) {
	return true, nil
}

type notificationIdentityLinks struct {
	store.UserChannelStore
	err error
}

func (l notificationIdentityLinks) GetByID(context.Context, string) (*store.UserChannel, error) {
	return nil, l.err
}

func TestBotNotificationVerifierLookupClassification(t *testing.T) {
	owner := uuid.New()
	ctx, err := execution.WithPrincipal(t.Context(), execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: owner.String(), OrgSlug: "org", TeamSlug: "team", Authenticated: true})
	if err != nil {
		t.Fatal(err)
	}
	target := store.BotChannelBinding{ID: uuid.New(), Channel: "telegram", ChatID: "123"}
	outage := errors.New("backend unavailable")
	for _, tc := range []struct {
		name  string
		links store.UserChannelStore
		want  error
	}{
		{"missing-verifier", nil, store.ErrBotUnsupported},
		{"nil-absence", notificationIdentityLinks{}, store.ErrBotForbidden},
		{"definitive-absence", notificationIdentityLinks{err: fmt.Errorf("lookup: %w", store.ErrBotNotFound)}, store.ErrBotForbidden},
		{"outage", notificationIdentityLinks{err: outage}, outage},
		{"cancelled", notificationIdentityLinks{err: context.Canceled}, context.Canceled},
		{"timeout", notificationIdentityLinks{err: context.DeadlineExceeded}, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := store.CheckBotDeliveryIdentity(ctx, notificationIdentityBackend{owner: owner, links: tc.links}, owner, target)
			if !errors.Is(err, tc.want) {
				t.Fatalf("classification: %v want %v", err, tc.want)
			}
		})
	}
}
