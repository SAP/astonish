package process

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// Review-driven guards against model (LLM) input that the rule engine must
// reject rather than trust.

func TestReportDocsMustStayInFolder(t *testing.T) {
	r := newSoftwareRun(t, nil)
	req := mk(t, r, "REQ", "", "")
	h, _ := r.Assign("po", []string{req}, "x", t0)
	_ = r.StartHandoff(h.ID, t0)
	for _, bad := range []string{"../../etc/passwd", "a/../b.md", "./a.md", "/abs.md", ".hidden", "a\\b.md", "a/b/c/d/e.md", "a//b.md", ""} {
		if err := r.SubmitReport(h.ID, 1, Report{Status: ReportDone, Summary: "s", Docs: []string{bad}}); err == nil {
			t.Errorf("doc %q accepted", bad)
		}
	}
	if err := r.SubmitReport(h.ID, 1, Report{Status: ReportDone, Summary: "s", Docs: []string{"requirements.md"}}); err != nil {
		t.Fatal(err)
	}
}

func TestReviewNeedsAWorkParent(t *testing.T) {
	r := newSoftwareRun(t, nil)
	req := mk(t, r, "REQ", "", "")
	work(t, r, "po", []string{req}, done)
	orphan := mk(t, r, "REV", "", "")
	if rerr := CheckAssign(r, "qa", []string{orphan}); rerr == nil || !strings.Contains(rerr.Reason, "no work item to review") {
		t.Fatalf("orphan review assigned: %v", rerr)
	}
	// Under a non-work item (REQ) it is still an orphan.
	underReq := mk(t, r, "REV", "", req)
	if rerr := CheckAssign(r, "qa", []string{underReq}); rerr == nil {
		t.Fatal("review of a requirement assigned")
	}
}

func TestReviewVerdictConsistency(t *testing.T) {
	r := newSoftwareRun(t, nil)
	code, _ := runToApproved(t, r)
	rev := mk(t, r, "REV", "", code)
	h, _ := r.Assign("qa", []string{rev}, "x", t0)
	_ = r.StartHandoff(h.ID, t0)
	if err := r.SubmitReport(h.ID, 1, Report{Status: ReportDone, Summary: "ok"}); err == nil || !strings.Contains(err.Error(), "needs a verdict") {
		t.Fatalf("review without verdict: %v", err)
	}
	// A blocking finding (the default severity) cannot be approved.
	if err := r.SubmitReport(h.ID, 1, Report{Status: ReportFindings, Summary: "x", Verdict: VerdictApproved, Findings: []Finding{{Title: "f"}}}); err == nil || !strings.Contains(err.Error(), "blocking") {
		t.Fatalf("blocking finding + approved: %v", err)
	}
	// Changes requested with only minor findings is contradictory.
	if err := r.SubmitReport(h.ID, 1, Report{Status: ReportFindings, Summary: "x", Verdict: VerdictChangesRequested, Findings: []Finding{{Title: "nit", Severity: SeverityMinor}}}); err == nil || !strings.Contains(err.Error(), "minor") {
		t.Fatalf("changes_requested with only minor findings: %v", err)
	}
	if err := r.SubmitReport(h.ID, 1, Report{Status: ReportDone, Summary: "x", Verdict: VerdictApproved, Findings: []Finding{{Title: "f", Severity: "nit"}}}); err == nil || !strings.Contains(err.Error(), "severity") {
		t.Fatalf("unknown severity: %v", err)
	}
}

// QA can approve and keep non-blocking notes instead of dropping them; only
// blocking findings create fix work.
func TestReviewApprovedWithMinorFindings(t *testing.T) {
	for _, status := range []ReportStatus{ReportDone, ReportFindings} {
		r := newSoftwareRun(t, nil)
		code, _ := runToApproved(t, r)
		rev := mk(t, r, "REV", "", code)
		created := work(t, r, "qa", []string{rev}, Report{Status: status, Summary: "ok, two nits", Verdict: VerdictApproved,
			Findings: []Finding{{Title: "naming", Severity: SeverityMinor}, {Title: "doc typo", Severity: SeverityMinor}}})
		if len(created) != 0 {
			t.Fatalf("status %s: minor findings created items: %+v", status, created)
		}
		if it := r.Item(rev); it.Verdict != VerdictApproved || !it.Status.Closed() {
			t.Fatalf("status %s: review = %+v", status, it)
		}
		if root := r.Item(code); root.Loops != 0 {
			t.Fatalf("status %s: an approval must not count a review loop: %d", status, root.Loops)
		}
	}
	// Mixed: only the blocking finding becomes a BUG item.
	r := newSoftwareRun(t, nil)
	code, _ := runToApproved(t, r)
	rev := mk(t, r, "REV", "", code)
	created := work(t, r, "qa", []string{rev}, Report{Status: ReportFindings, Summary: "one bug", Verdict: VerdictChangesRequested,
		Findings: []Finding{{Title: "crash on empty title"}, {Title: "naming", Severity: SeverityMinor}}})
	if len(created) != 1 || created[0].Title != "crash on empty title" || created[0].Kind != "BUG" {
		t.Fatalf("created = %+v", created)
	}
}

// Severity is matched case-insensitively; a non-review report cannot carry
// findings; status findings without a verdict and only minor findings asks
// for changes with nothing to fix, so it is rejected.
func TestReviewFindingEdgeCases(t *testing.T) {
	r := newSoftwareRun(t, nil)
	code, _ := runToApproved(t, r)
	rev := mk(t, r, "REV", "", code)
	h, _ := r.Assign("qa", []string{rev}, "x", t0)
	_ = r.StartHandoff(h.ID, t0)
	if err := r.SubmitReport(h.ID, 1, Report{Status: ReportFindings, Summary: "x", Findings: []Finding{{Title: "nit", Severity: SeverityMinor}}}); err == nil || !strings.Contains(err.Error(), "every finding is minor") {
		t.Fatalf("status findings, no verdict, only minor: %v", err)
	}
	if err := r.SubmitReport(h.ID, 1, Report{Status: ReportDone, Summary: "x", Verdict: VerdictApproved, Findings: []Finding{{Title: "nit", Severity: " Minor "}}}); err != nil {
		t.Fatalf("mixed-case severity: %v", err)
	}
	if p := r.Handoff(h.ID).Pending; p == nil || p.Findings[0].Severity != SeverityMinor {
		t.Fatalf("severity not normalized: %+v", p)
	}

	r = newSoftwareRun(t, nil)
	req := mk(t, r, "REQ", "", "")
	h, _ = r.Assign("po", []string{req}, "x", t0)
	_ = r.StartHandoff(h.ID, t0)
	if err := r.SubmitReport(h.ID, 1, Report{Status: ReportDone, Summary: "done", Findings: []Finding{{Title: "stray"}}}); err == nil || !strings.Contains(err.Error(), "only a review can report findings") {
		t.Fatalf("non-review report with findings: %v", err)
	}
}

func TestPackFindingsKindMustHaveOwner(t *testing.T) {
	src := strings.Replace(basePack, "findings_kind: WORK", "findings_kind: Q", 1)
	if _, err := ParsePack([]byte(src)); err == nil || !strings.Contains(err.Error(), "findings_kind") {
		t.Fatalf("clarification findings_kind accepted: %v", err)
	}
}

func TestBlockedMultiItemReopensOthers(t *testing.T) {
	r := newSoftwareRun(t, nil)
	req := mk(t, r, "REQ", "", "")
	work(t, r, "po", []string{req}, done)
	a, b := mk(t, r, "CODE", "", ""), mk(t, r, "CODE", "", "")
	created := work(t, r, "dev", []string{a, b}, Report{Status: ReportBlocked, Summary: "?", Questions: []Question{{Topic: "po", Text: "which?"}}})
	if len(created) != 1 || created[0].Parent != a {
		t.Fatalf("clarifications %+v", created)
	}
	if r.Item(a).Status != ItemBlocked || r.Item(b).Status != ItemOpen {
		t.Fatalf("statuses a=%s b=%s", r.Item(a).Status, r.Item(b).Status)
	}
}

func TestRevertReopen(t *testing.T) {
	p := loadTwoRole(t)
	r := NewRun(p, "r", "x", "piece", nil, "x", t0)
	d := mk(t, r, "DRAFT", "", "")
	work(t, r, "writer", []string{d}, done)
	c := mk(t, r, "CHECK", "", d)
	work(t, r, "reviewer", []string{c}, Report{Status: ReportDone, Summary: "ok", Verdict: VerdictApproved})
	if err := r.RequestDeliver(""); err != nil {
		t.Fatal(err)
	}
	_ = r.MarkDelivered("", t0)
	_ = r.Reopen()
	epoch := r.Epoch
	if err := r.RevertReopen(epoch, t0); err != nil || r.Status != RunDelivered {
		t.Fatalf("revert %v %s", err, r.Status)
	}
	if err := r.RevertReopen(r.Epoch, t0); err == nil {
		t.Fatal("revert of a delivered run")
	}
}

func TestDecodeRunRejectsNewerVersion(t *testing.T) {
	if _, err := DecodeRun([]byte(`{"version": 99}`)); err == nil || errors.Is(err, ErrLegacyRun) {
		t.Fatalf("newer run: %v", err)
	}
}

type failingSource struct{}

func (failingSource) Pack(context.Context, string) (*Pack, error) { return nil, errors.New("db down") }
func (failingSource) List(context.Context) ([]PackInfo, error)    { return nil, nil }

func TestChainSourceDoesNotMaskFailures(t *testing.T) {
	if _, err := (ChainSource{failingSource{}, BuiltinSource{}}).Pack(context.Background(), DefaultPackID); err == nil || !strings.Contains(err.Error(), "db down") {
		t.Fatalf("failure masked: %v", err)
	}
}
