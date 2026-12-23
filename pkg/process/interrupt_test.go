package process

import (
	"errors"
	"strings"
	"testing"
)

func TestRequestInterruptValidation(t *testing.T) {
	r := newSoftwareRun(t, nil)
	req := mk(t, r, "REQ", "", "")
	h, err := r.Assign("po", []string{req}, "go", t0)
	if err != nil {
		t.Fatal(err)
	}
	check := func(id string, mode InterruptMode, reason, want string) {
		t.Helper()
		err := r.RequestInterrupt(id, mode, reason, t0)
		var rerr *RuleError
		if !errors.As(err, &rerr) || !strings.Contains(rerr.Reason, want) {
			t.Fatalf("RequestInterrupt(%s,%s,%q) = %v, want %q", id, mode, reason, err, want)
		}
	}
	check(h.ID, InterruptRedirect, "x", "is not running")
	check("H-99", InterruptRedirect, "x", "unknown handoff")
	if err := r.StartHandoff(h.ID, t0); err != nil {
		t.Fatal(err)
	}
	check(h.ID, "pause", "x", "mode must be redirect or stop")
	check(h.ID, InterruptStop, "  ", "a reason is required")
	if err := r.RequestInterrupt(h.ID, InterruptStop, "no longer needed", t0); err != nil {
		t.Fatal(err)
	}
	check(h.ID, InterruptRedirect, "x", "already being stopped")
	if sr := r.Handoff(h.ID).StopRequest; sr == nil || sr.Mode != InterruptStop || sr.Reason != "no longer needed" {
		t.Fatalf("stop request %+v", sr)
	}
}

func TestApplyInterruptRedirect(t *testing.T) {
	r := newSoftwareRun(t, nil)
	req := mk(t, r, "REQ", "", "")
	h := startOnly(t, r, "po", []string{req})
	if err := r.RequestInterrupt(h.ID, InterruptRedirect, "cover API keys, not OAuth", t0); err != nil {
		t.Fatal(err)
	}
	applied, err := r.ApplyInterrupt(h.ID, h.Attempt, t0)
	hh := r.Handoff(h.ID)
	if err != nil || !applied || hh.Status != HandoffPending || hh.Redirect != "cover API keys, not OAuth" || hh.Redirects != 1 || hh.StopRequest != nil {
		t.Fatalf("applied=%v err=%v handoff %+v", applied, err, hh)
	}
	if it := r.Item(req); it.Status != ItemAssigned || it.Interrupts != 1 {
		t.Fatalf("item %+v", it)
	}
	if r.Roles["po"].Status != RoleIdle || !hasNotice(r, "H-1 (Product Owner) was redirected by the Orchestrator: cover API keys") {
		t.Fatalf("role %s notices %v", r.Roles["po"].Status, r.Notices)
	}
	// The next attempt still carries the correction; finishing clears it.
	if err := r.StartHandoff(h.ID, t0); err != nil {
		t.Fatal(err)
	}
	if hh := r.Handoff(h.ID); hh.Attempt != 2 || hh.Redirect == "" {
		t.Fatalf("restart %+v", hh)
	}
	if err := r.SubmitReport(h.ID, 2, done); err != nil {
		t.Fatal(err)
	}
	if _, err := r.FinishHandoff(h.ID, 2, "", t0); err != nil || r.Handoff(h.ID).Redirect != "" {
		t.Fatalf("finish %v %+v", err, r.Handoff(h.ID))
	}
}

func TestApplyInterruptStop(t *testing.T) {
	r := newSoftwareRun(t, nil)
	req := mk(t, r, "REQ", "", "")
	h := startOnly(t, r, "po", []string{req})
	if err := r.RequestInterrupt(h.ID, InterruptStop, "the user dropped it", t0); err != nil {
		t.Fatal(err)
	}
	if applied, err := r.ApplyInterrupt(h.ID, h.Attempt, t0); err != nil || !applied {
		t.Fatalf("applied=%v err=%v", applied, err)
	}
	hh := r.Handoff(h.ID)
	if hh.Status != HandoffFailed || hh.Error != "stopped by the Orchestrator: the user dropped it" || !hh.Seen {
		t.Fatalf("handoff %+v", hh)
	}
	if it := r.Item(req); it.Status != ItemBlocked || it.Interrupts != 1 {
		t.Fatalf("item %+v", it)
	}
	// Its item can be handed out again (or cancelled).
	if _, err := r.Assign("po", []string{req}, "again", t0); err != nil {
		t.Fatalf("reassign: %v", err)
	}
}

func TestApplyInterruptReportWins(t *testing.T) {
	r := newSoftwareRun(t, nil)
	req := mk(t, r, "REQ", "", "")
	h := startOnly(t, r, "po", []string{req})
	if err := r.SubmitReport(h.ID, h.Attempt, done); err != nil {
		t.Fatal(err)
	}
	if err := r.RequestInterrupt(h.ID, InterruptStop, "too slow", t0); err != nil {
		t.Fatal(err)
	}
	applied, err := r.ApplyInterrupt(h.ID, h.Attempt, t0)
	if err != nil || applied || r.Handoff(h.ID).Status != HandoffDone || r.Item(req).Status != ItemDone || r.Handoff(h.ID).StopRequest != nil {
		t.Fatalf("applied=%v err=%v handoff %+v", applied, err, r.Handoff(h.ID))
	}
	// A stale attempt or a handoff without a request is a no-op.
	if applied, err := r.ApplyInterrupt(h.ID, 9, t0); applied || err != nil {
		t.Fatalf("stale apply %v %v", applied, err)
	}
}

func TestInterruptLimitRule(t *testing.T) {
	r := newSoftwareRun(t, nil)
	req := mk(t, r, "REQ", "", "")
	h := startOnly(t, r, "po", []string{req})
	for i := 0; i < 2; i++ {
		if err := r.RequestInterrupt(h.ID, InterruptRedirect, "again", t0); err != nil {
			t.Fatalf("interrupt %d: %v", i+1, err)
		}
		if _, err := r.ApplyInterrupt(h.ID, r.Handoff(h.ID).Attempt, t0); err != nil {
			t.Fatal(err)
		}
		if err := r.StartHandoff(h.ID, t0); err != nil {
			t.Fatal(err)
		}
	}
	err := r.RequestInterrupt(h.ID, InterruptRedirect, "third time", t0)
	var rerr *RuleError
	if !errors.As(err, &rerr) || !strings.HasSuffix(rerr.Rule, ".interrupt_limit") || !strings.Contains(rerr.Reason, "REQ-1 has been interrupted 2 times (limit 2)") {
		t.Fatalf("third interrupt: %v", err)
	}
	if r.LastRefusal == nil || len(r.Refusals) == 0 || r.Handoff(h.ID).StopRequest != nil {
		t.Fatalf("refusal not recorded: %+v", r.LastRefusal)
	}
}

func TestStartHandoffKeepsRedirectClearsStop(t *testing.T) {
	r := newSoftwareRun(t, nil)
	req := mk(t, r, "REQ", "", "")
	h := startOnly(t, r, "po", []string{req})
	hh := r.Handoff(h.ID)
	hh.Progress = &HandoffProgress{Actions: []string{"edit_file: a"}}
	if !r.SetProgress(h.ID, hh.Attempt, HandoffProgress{Actions: []string{"edit_file: b"}}) || r.SetProgress(h.ID, 7, HandoffProgress{}) {
		t.Fatal("SetProgress attempt check")
	}
	if err := r.RequestInterrupt(h.ID, InterruptRedirect, "fix the scope", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ApplyInterrupt(h.ID, hh.Attempt, t0); err != nil {
		t.Fatal(err)
	}
	if err := r.StartHandoff(h.ID, t0); err != nil {
		t.Fatal(err)
	}
	hh = r.Handoff(h.ID)
	if hh.Redirect != "fix the scope" || hh.StopRequest != nil || hh.Progress != nil {
		t.Fatalf("handoff %+v", hh)
	}
}
