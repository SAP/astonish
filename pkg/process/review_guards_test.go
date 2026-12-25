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
	if err := r.SubmitReport(h.ID, 1, Report{Status: ReportFindings, Summary: "x", Verdict: VerdictApproved, Findings: []Finding{{Title: "f"}}}); err == nil {
		t.Fatal("findings + approved accepted")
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
