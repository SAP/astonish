package process

import (
	"strings"
	"testing"
)

// startOnly assigns ids to role and starts the handoff (the turn is "running").
func startOnly(t *testing.T, r *Run, role RoleID, ids []string) *Handoff {
	t.Helper()
	h, err := r.Assign(role, ids, "do it", t0)
	if err != nil {
		t.Fatalf("assign %v: %v", ids, err)
	}
	if err := r.StartHandoff(h.ID, t0); err != nil {
		t.Fatalf("start: %v", err)
	}
	return r.Handoff(h.ID)
}

func hasNotice(r *Run, sub string) bool {
	for _, n := range r.Notices {
		if strings.Contains(n, sub) {
			return true
		}
	}
	return false
}

func TestRecoverAppliesSubmittedReport(t *testing.T) {
	r := newSoftwareRun(t, nil)
	req := mk(t, r, "REQ", "", "")
	h := startOnly(t, r, "po", []string{req})
	if err := r.SubmitReport(h.ID, h.Attempt, done); err != nil {
		t.Fatal(err)
	}
	// The pod dies here: the report is saved, the turn never finished.
	rep := r.Recover(t0)
	if len(rep.Applied) != 1 || r.Item(req).Status != ItemDone || r.Handoff(h.ID).Status != HandoffDone || r.Handoff(h.ID).Attempt != 1 {
		t.Fatalf("recover %+v item %s handoff %+v", rep, r.Item(req).Status, r.Handoff(h.ID))
	}
	if r.Roles["po"].Status != RoleIdle || r.RecoveredAt == nil || r.Recoveries != 1 {
		t.Fatalf("role %s recovered %v %d", r.Roles["po"].Status, r.RecoveredAt, r.Recoveries)
	}
	if !hasNotice(r, "its report was applied") {
		t.Fatalf("notices %v", r.Notices)
	}
}

func TestRecoverRestartsCutTurnWithInterrupted(t *testing.T) {
	r := newSoftwareRun(t, nil)
	req := mk(t, r, "REQ", "", "")
	h := startOnly(t, r, "po", []string{req})
	rep := r.Recover(t0)
	hh := r.Handoff(h.ID)
	if len(rep.Restarted) != 1 || hh.Status != HandoffPending || !hh.Interrupted || hh.Recoveries != 1 || r.Item(req).Status != ItemAssigned {
		t.Fatalf("recover %+v handoff %+v item %s", rep, hh, r.Item(req).Status)
	}
	if !hasNotice(r, "H-1 (Product Owner) was interrupted by a server restart") {
		t.Fatalf("notices %v", r.Notices)
	}
	// It starts again as attempt 2 and finishes normally.
	if err := r.StartHandoff(h.ID, t0); err != nil {
		t.Fatal(err)
	}
	if err := r.SubmitReport(h.ID, 2, done); err != nil {
		t.Fatal(err)
	}
	if _, err := r.FinishHandoff(h.ID, 2, "", t0); err != nil || r.Handoff(h.ID).Interrupted {
		t.Fatalf("finish %v %+v", err, r.Handoff(h.ID))
	}
	// A run with nothing running recovers nothing.
	if rep := r.Recover(t0); rep.Any() {
		t.Fatalf("idle recover %+v", rep)
	}
}

func TestRecoverFailsAfterMaxRecoveries(t *testing.T) {
	r := newSoftwareRun(t, nil)
	req := mk(t, r, "REQ", "", "")
	h := startOnly(t, r, "po", []string{req})
	for i := 0; i < MaxRecoveries; i++ {
		if rep := r.Recover(t0); len(rep.Restarted) != 1 {
			t.Fatalf("recovery %d: %+v", i, rep)
		}
		if err := r.StartHandoff(h.ID, t0); err != nil {
			t.Fatal(err)
		}
	}
	rep := r.Recover(t0)
	hh := r.Handoff(h.ID)
	if len(rep.Failed) != 1 || hh.Status != HandoffFailed || !strings.Contains(hh.Error, "interrupted repeatedly") || r.Item(req).Status != ItemBlocked {
		t.Fatalf("recover %+v handoff %+v", rep, hh)
	}
}

func TestRecoverRepeatsOrchestratorTurn(t *testing.T) {
	r := newSoftwareRun(t, nil)
	req := mk(t, r, "REQ", "", "")
	work(t, r, "po", []string{req}, done)
	r.Inbox = []string{"also add a footer"}
	r.Notices = []string{"Delivery failed: x"}
	seen := []string{r.UnseenResults()[0].ID}
	r.BeginOrchTurn(seen, len(r.Inbox), len(r.Notices))
	rep := r.Recover(t0)
	if !rep.OrchRepeated || r.OrchActive || !r.OrchPending {
		t.Fatalf("recover %+v active %v pending %v", rep, r.OrchActive, r.OrchPending)
	}
	if len(r.UnseenResults()) != 1 || len(r.Inbox) != 1 || !hasNotice(r, "Delivery failed") || !hasNotice(r, "Orchestrator turn was interrupted") {
		t.Fatalf("inputs lost: unseen %d inbox %v notices %v", len(r.UnseenResults()), r.Inbox, r.Notices)
	}
	// A normal turn consumes exactly what it was given.
	r.Notices = append(r.Notices, "later notice")
	r.Inbox = append(r.Inbox, "later message")
	r.BeginOrchTurn(seen, 1, 2)
	r.EndOrchTurn()
	if len(r.UnseenResults()) != 0 || len(r.Inbox) != 1 || r.Inbox[0] != "later message" || len(r.Notices) != 1 || r.Notices[0] != "later notice" || r.OrchActive {
		t.Fatalf("end: unseen %d inbox %v notices %v", len(r.UnseenResults()), r.Inbox, r.Notices)
	}
}

func TestPauseKeepsSubmittedReportAndResumeApplies(t *testing.T) {
	r := newSoftwareRun(t, nil)
	req := mk(t, r, "REQ", "", "")
	h := startOnly(t, r, "po", []string{req})
	if err := r.SubmitReport(h.ID, h.Attempt, done); err != nil {
		t.Fatal(err)
	}
	if err := r.Pause(); err != nil {
		t.Fatal(err)
	}
	if r.Handoff(h.ID).Pending == nil {
		t.Fatal("pause dropped the submitted report")
	}
	if err := r.Resume(); err != nil {
		t.Fatal(err)
	}
	if rep := r.Recover(t0); len(rep.Applied) != 1 || r.Item(req).Status != ItemDone {
		t.Fatalf("resume recover %+v item %s", rep, r.Item(req).Status)
	}
}

func TestInterruptReason(t *testing.T) {
	r := newSoftwareRun(t, nil)
	if err := r.Interrupt("recovery refused: gone"); err != nil || r.Error != "recovery refused: gone" {
		t.Fatalf("interrupt %v %q", err, r.Error)
	}
	if err := r.Resume(); err != nil || r.Error != "" {
		t.Fatalf("resume %v %q", err, r.Error)
	}
}

func TestCancelItems(t *testing.T) {
	r := newSoftwareRun(t, nil)
	req := mk(t, r, "REQ", "", "")
	work(t, r, "po", []string{req}, done)
	code := mk(t, r, "CODE", "", "")
	extra := mk(t, r, "CODE", "", "")
	// A blocked item with open clarifications.
	work(t, r, "dev", []string{code}, Report{Status: ReportBlocked, Summary: "?", Questions: []Question{{Topic: "po", Text: "which?"}}})
	clar := r.Children(code)[0].ID
	// A pending handoff for the extra item.
	h, err := r.Assign("dev", []string{extra}, "x", t0)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.CancelItems([]string{code, extra}, "not needed", t0); err != nil {
		t.Fatal(err)
	}
	if r.Item(code).Status != ItemCancelled || r.Item(clar).Status != ItemCancelled || r.Item(extra).Status != ItemCancelled {
		t.Fatalf("statuses %v", []ItemStatus{r.Item(code).Status, r.Item(clar).Status, r.Item(extra).Status})
	}
	if hh := r.Handoff(h.ID); hh.Status != HandoffFailed || !hh.Seen || !strings.Contains(hh.Error, "cancelled") {
		t.Fatalf("pending handoff %+v", hh)
	}
	if !strings.Contains(r.Item(code).Answer, "not needed") {
		t.Fatalf("answer %q", r.Item(code).Answer)
	}
	// Active and closed items are refused; a reason is required.
	active := mk(t, r, "CODE", "", "")
	startOnly(t, r, "dev", []string{active})
	if err := r.CancelItems([]string{active}, "x", t0); err == nil || !strings.Contains(err.Error(), "being worked on") {
		t.Fatalf("active cancel %v", err)
	}
	if err := r.CancelItems([]string{req}, "x", t0); err == nil {
		t.Fatal("cancelled a done item")
	}
	if err := r.CancelItems([]string{active}, " ", t0); err == nil {
		t.Fatal("cancel without a reason")
	}
}

func TestCancelledClarificationUnblocksParent(t *testing.T) {
	r := newSoftwareRun(t, nil)
	req := mk(t, r, "REQ", "", "")
	work(t, r, "po", []string{req}, done)
	code := mk(t, r, "CODE", "", "")
	work(t, r, "dev", []string{code}, Report{Status: ReportBlocked, Summary: "?", Questions: []Question{{Topic: "po", Text: "which?"}}})
	clar := r.Children(code)[0].ID
	if err := r.CancelItems([]string{clar}, "answered in chat", t0); err != nil {
		t.Fatal(err)
	}
	if r.Item(code).Status != ItemOpen {
		t.Fatalf("parent %s", r.Item(code).Status)
	}
}

func TestDeliverWithCancelledItems(t *testing.T) {
	r := newSoftwareRun(t, nil)
	runToApproved(t, r)
	extra := mk(t, r, "CODE", "", "")
	if rerr := CheckDeliver(r); rerr == nil {
		t.Fatal("delivered with an open CODE item")
	}
	if err := r.CancelItems([]string{extra}, "out of scope", t0); err != nil {
		t.Fatal(err)
	}
	if rerr := CheckDeliver(r); rerr != nil {
		t.Fatalf("deliver with a cancelled item: %v", rerr)
	}
	if !strings.Contains(RulesSummary(&r.Pack), "done or cancelled") {
		t.Fatal("rules summary does not mention cancelled items")
	}
}

func TestRecoverNoticesUsePackNames(t *testing.T) {
	p := loadTwoRole(t)
	r := NewRun(p, "r", "x", "piece", nil, "x", t0)
	d := mk(t, r, "DRAFT", "", "")
	startOnly(t, r, "writer", []string{d})
	r.Recover(t0)
	if !hasNotice(r, "H-1 (Writer) was interrupted") {
		t.Fatalf("notices %v", r.Notices)
	}
}

func TestRecoverAppliesPendingStop(t *testing.T) {
	r := newSoftwareRun(t, nil)
	req := mk(t, r, "REQ", "", "")
	h := startOnly(t, r, "po", []string{req})
	if err := r.RequestInterrupt(h.ID, InterruptRedirect, "wrong scope", t0); err != nil {
		t.Fatal(err)
	}
	// The pod dies before the driver applied the stop request.
	rep := r.Recover(t0)
	hh := r.Handoff(h.ID)
	if len(rep.Interrupted) != 1 || len(rep.Restarted) != 0 || hh.Status != HandoffPending || hh.Redirect != "wrong scope" || hh.Recoveries != 0 || hh.Interrupted {
		t.Fatalf("recover %+v handoff %+v", rep, hh)
	}
}
