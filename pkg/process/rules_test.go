package process

import (
	"strings"
	"testing"
)

func TestRuleRequires(t *testing.T) {
	r := newSoftwareRun(t, nil)
	code := mk(t, r, "CODE", "", "")
	rerr := CheckAssign(r, "dev", []string{code})
	if rerr == nil || rerr.Rule != "rules[0].requires" ||
		rerr.Reason != "No development work without a requirement. (CODE-1 needs Requirements (REQ) done first: there is no REQ item yet)" {
		t.Fatalf("no REQ: %+v", rerr)
	}
	req := mk(t, r, "REQ", "", "")
	h, _ := r.Assign("po", []string{req}, "x", t0)
	if rerr := CheckAssign(r, "dev", []string{code}); rerr == nil || !strings.Contains(rerr.Reason, "REQ-1 is assigned") {
		t.Fatalf("assigned REQ: %+v", rerr)
	}
	_ = r.StartHandoff(h.ID, t0)
	_, _ = r.ApplyReport(h.ID, done, t0)
	if rerr := CheckAssign(r, "dev", []string{code}); rerr != nil {
		t.Fatalf("REQ done but refused: %v", rerr)
	}

	// when_flag: a UI request also needs UX.
	ui := newSoftwareRun(t, map[FlagID]bool{"touches_ui": true})
	req = mk(t, ui, "REQ", "", "")
	work(t, ui, "po", []string{req}, done)
	code = mk(t, ui, "CODE", "", "")
	if rerr := CheckAssign(ui, "dev", []string{code}); rerr == nil || rerr.Rule != "rules[1].requires" || !strings.Contains(rerr.Reason, "UI work needs a UX design.") {
		t.Fatalf("UI without UX: %+v", rerr)
	}
	ux := mk(t, ui, "UX", "", "")
	work(t, ui, "ux", []string{ux}, done)
	if rerr := CheckAssign(ui, "dev", []string{code}); rerr != nil {
		t.Fatalf("UI with UX refused: %v", rerr)
	}

	// satisfied_by_prior: a follow-up bug goes straight to the Developer
	// once requirements exist from an earlier delivery.
	f := newSoftwareRun(t, nil)
	bug := mk(t, f, "BUG", "", "")
	if rerr := CheckAssign(f, "dev", []string{bug}); rerr == nil || rerr.Rule != "rules[2].requires" {
		t.Fatalf("bug without requirements: %+v", rerr)
	}
	f.Prior["REQ"] = true
	if rerr := CheckAssign(f, "dev", []string{bug}); rerr != nil {
		t.Fatalf("bug with prior REQ refused: %v", rerr)
	}
}

func TestRuleRequiresUnlessKind(t *testing.T) {
	p := loadTwoRole(t)
	p.Rules[0] = RuleSpec{Type: RuleRequires, Kind: "DRAFT", Needs: []KindID{"CHECK"}, UnlessKind: []KindID{"NOTE"}}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	r := NewRun(p, "r", "x", "piece", nil, "x", t0)
	d := mk(t, r, "DRAFT", "", "")
	if rerr := CheckAssign(r, "writer", []string{d}); rerr == nil {
		t.Fatal("draft without check allowed")
	}
	note := mk(t, r, "NOTE", "writer", "")
	child, _ := r.CreateItem("DRAFT", "from note", "", "", note, t0)
	if rerr := CheckAssign(r, "writer", []string{child.ID}); rerr != nil {
		t.Fatalf("unless_kind not applied: %v", rerr)
	}
}

func TestRuleOwner(t *testing.T) {
	r := newSoftwareRun(t, nil)
	req := mk(t, r, "REQ", "", "")
	rerr := CheckAssign(r, "dev", []string{req})
	if rerr == nil || rerr.Rule != "rules[3].owner" || rerr.Reason != "REQ-1 belongs to Product Owner, not Developer" {
		t.Fatalf("owner: %+v", rerr)
	}
	for _, c := range []struct {
		role RoleID
		ids  []string
		want string
	}{
		{"boss", []string{req}, `unknown role "boss"`},
		{"po", nil, "no items to assign"},
		{"po", []string{"REQ-9"}, `unknown item "REQ-9"`},
		{"po", []string{req, req}, "REQ-1 is listed twice"},
	} {
		if rerr := CheckAssign(r, c.role, c.ids); rerr == nil || rerr.Rule != "board" || rerr.Reason != c.want {
			t.Fatalf("%v: %+v", c, rerr)
		}
	}
	work(t, r, "po", []string{req}, done)
	if rerr := CheckAssign(r, "po", []string{req}); rerr == nil || rerr.Reason != "REQ-1 is done" {
		t.Fatalf("done item: %+v", rerr)
	}
	_ = r.Pause()
	if rerr := CheckAssign(r, "po", []string{mk(t, r, "REQ", "", "")}); rerr == nil || rerr.Reason != "the run is paused" {
		t.Fatalf("paused: %+v", rerr)
	}
	if r.LastRefusal != nil {
		t.Fatal("CheckAssign must not record")
	}
	_ = r.Resume()
	if _, err := r.Assign("dev", []string{req}, "x", t0); err == nil || r.LastRefusal == nil || r.LastRefusal.Rule != "board" {
		t.Fatalf("Assign refusal not recorded: %v %+v", err, r.LastRefusal)
	}
}

func TestRuleBlockedParent(t *testing.T) {
	r := newSoftwareRun(t, nil)
	req := mk(t, r, "REQ", "", "")
	work(t, r, "po", []string{req}, done)
	code := mk(t, r, "CODE", "", "")
	work(t, r, "dev", []string{code}, Report{Status: ReportBlocked, Summary: "?", Questions: []Question{{Topic: "po", Text: "Stack?"}}})
	rerr := CheckAssign(r, "dev", []string{code})
	if rerr == nil || rerr.Rule != "rules[4].blocked_parent" || rerr.Reason != "CODE-1 is waiting on CLAR-1" {
		t.Fatalf("blocked parent: %+v", rerr)
	}
	work(t, r, "po", []string{"CLAR-1"}, Report{Status: ReportDone, Summary: "no"})
	if rerr := CheckAssign(r, "dev", []string{code}); rerr != nil {
		t.Fatalf("after answer: %v", rerr)
	}
}

func TestRuleExclusive(t *testing.T) {
	r := newSoftwareRun(t, nil)
	code, _ := runToApproved(t, r)
	bug := mk(t, r, "BUG", "", code)
	rev := mk(t, r, "REV", "", bug)
	hb, err := r.Assign("dev", []string{bug}, "fix", t0)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.StartHandoff(hb.ID, t0); err != nil {
		t.Fatal(err)
	}
	rerr := CheckAssign(r, "qa", []string{rev})
	if rerr == nil || rerr.Rule != "rules[5].exclusive" || rerr.Reason != "QA Engineer cannot start while Developer is working (only one writes_code role at a time)" {
		t.Fatalf("exclusive assign: %+v", rerr)
	}
	// A pending handoff for an exclusive role cannot start either.
	r.Roles["dev"].Status = RoleIdle
	hq, err := r.Assign("qa", []string{rev}, "review", t0)
	if err != nil {
		t.Fatal(err)
	}
	r.Roles["dev"].Status = RoleRunning
	if err := r.StartHandoff(hq.ID, t0); err == nil || !strings.Contains(err.Error(), "cannot start while Developer") {
		t.Fatalf("exclusive start: %v", err)
	}
	// Non-exclusive roles are unaffected.
	req := mk(t, r, "REQ", "", "")
	if rerr := CheckAssign(r, "po", []string{req}); rerr != nil {
		t.Fatalf("po blocked by exclusive: %v", rerr)
	}
}

func TestRuleLoopLimit(t *testing.T) {
	r := newSoftwareRun(t, nil)
	req := mk(t, r, "REQ", "", "")
	work(t, r, "po", []string{req}, done)
	code := mk(t, r, "CODE", "", "")
	work(t, r, "dev", []string{code}, done)
	var lastBug string
	for i := 0; i < 4; i++ {
		rev := mk(t, r, "REV", "", code)
		created := work(t, r, "qa", []string{rev}, Report{Status: ReportFindings, Summary: "no", Verdict: VerdictChangesRequested, Findings: []Finding{{Title: "f"}}})
		lastBug = created[0].ID
		if i < 3 {
			work(t, r, "dev", []string{lastBug}, done)
		}
	}
	if r.Item(code).Loops != 4 {
		t.Fatalf("loops %d", r.Item(code).Loops)
	}
	rerr := CheckAssign(r, "dev", []string{lastBug})
	if rerr == nil || rerr.Rule != "rules[6].loop_limit" || !strings.Contains(rerr.Reason, "CODE-1 has been sent back 4 times (limit 3)") {
		t.Fatalf("loop limit: %+v", rerr)
	}
}

func TestCheckDeliver(t *testing.T) {
	r := newSoftwareRun(t, nil)
	if rerr := CheckDeliver(r); rerr == nil || rerr.Rule != "rules[8].deliver_requires" || !strings.Contains(rerr.Reason, "nothing to deliver") {
		t.Fatalf("empty: %+v", rerr)
	}
	req := mk(t, r, "REQ", "", "")
	work(t, r, "po", []string{req}, done)
	code := mk(t, r, "CODE", "", "")
	work(t, r, "dev", []string{code}, done)
	if rerr := CheckDeliver(r); rerr == nil || rerr.Reason != "no review after the last change (CODE-1)" {
		t.Fatalf("no review: %+v", rerr)
	}
	rev := mk(t, r, "REV", "", code)
	h, _ := r.Assign("qa", []string{rev}, "x", t0)
	if rerr := CheckDeliver(r); rerr == nil || rerr.Rule != "board" || !strings.Contains(rerr.Reason, "H-3 to QA Engineer is not finished") {
		t.Fatalf("pending handoff: %+v", rerr)
	}
	_ = r.StartHandoff(h.ID, t0)
	created, _ := r.ApplyReport(h.ID, Report{Status: ReportFindings, Summary: "x", Verdict: VerdictChangesRequested, Findings: []Finding{{Title: "f"}}}, t0)
	if rerr := CheckDeliver(r); rerr == nil || rerr.Reason != created[0].ID+" is open" {
		t.Fatalf("open bug: %+v", rerr)
	}
	work(t, r, "dev", itemList(created[0:1]).ids(), done)
	if rerr := CheckDeliver(r); rerr == nil || !strings.Contains(rerr.Reason, "no review after the last change (BUG-1)") {
		t.Fatalf("bug fixed, not reviewed: %+v", rerr)
	}
	if err := r.RequestDeliver("x"); err == nil || r.LastRefusal == nil {
		t.Fatal("RequestDeliver must refuse and record")
	}
	rev2 := mk(t, r, "REV", "", created[0].ID)
	work(t, r, "qa", []string{rev2}, Report{Status: ReportDone, Summary: "ok", Verdict: VerdictApproved})
	if rerr := CheckDeliver(r); rerr != nil {
		t.Fatalf("approved: %v", rerr)
	}
	// no_blocked
	extra := mk(t, r, "ARCH", "", "")
	hx, _ := r.Assign("architect", []string{extra}, "x", t0)
	_ = r.StartHandoff(hx.ID, t0)
	_ = r.FailHandoff(hx.ID, "boom", t0)
	if rerr := CheckDeliver(r); rerr == nil || rerr.Reason != "ARCH-1 is blocked" {
		t.Fatalf("blocked: %+v", rerr)
	}
}

type itemList []Item

func (l itemList) ids() []string {
	out := make([]string, len(l))
	for i, it := range l {
		out[i] = it.ID
	}
	return out
}

func TestRulesSummaryMentionsInterruptLimit(t *testing.T) {
	r := newSoftwareRun(t, nil)
	if s := RulesSummary(&r.Pack); !strings.Contains(s, "may be interrupted by the Orchestrator at most 2 times") {
		t.Fatalf("summary %q", s)
	}
}

func TestRulesSummaryMentionsGates(t *testing.T) {
	p, _ := Builtin(DefaultPackID)
	s := RulesSummary(p)
	for _, want := range []string{"Gate requirements", "approve requirements.md", "Gate architecture", "risk is at least medium"} {
		if !strings.Contains(s, want) {
			t.Fatalf("summary lacks %q:\n%s", want, s)
		}
	}
}
