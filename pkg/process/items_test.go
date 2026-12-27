package process

import (
	"encoding/json"
	"strings"
	"testing"
)

// work assigns ids to role, starts the handoff and applies rep.
func work(t *testing.T, r *Run, role RoleID, ids []string, rep Report) []Item {
	t.Helper()
	h, err := r.Assign(role, ids, "do it", t0)
	if err != nil {
		t.Fatalf("assign %v to %s: %v", ids, role, err)
	}
	if err := r.StartHandoff(h.ID, t0); err != nil {
		t.Fatalf("start %s: %v", h.ID, err)
	}
	created, err := r.ApplyReport(h.ID, rep, t0)
	if err != nil {
		t.Fatalf("report %s: %v", h.ID, err)
	}
	return created
}

func mk(t *testing.T, r *Run, kind KindID, owner RoleID, parent string) string {
	t.Helper()
	it, err := r.CreateItem(kind, string(kind)+" item", "", owner, parent, t0)
	if err != nil {
		t.Fatalf("create %s: %v", kind, err)
	}
	return it.ID
}

var done = Report{Status: ReportDone, Summary: "done"}

// runToApproved plays REQ → CODE → REV approved.
func runToApproved(t *testing.T, r *Run) (code, rev string) {
	t.Helper()
	req := mk(t, r, "REQ", "", "")
	work(t, r, "po", []string{req}, done)
	code = mk(t, r, "CODE", "", "")
	work(t, r, "dev", []string{code}, done)
	rev = mk(t, r, "REV", "", code)
	work(t, r, "qa", []string{rev}, Report{Status: ReportDone, Summary: "ok", Verdict: VerdictApproved})
	return code, rev
}

func TestCreateItem(t *testing.T) {
	r := newSoftwareRun(t, nil)
	a, _ := r.CreateItem("REQ", "Requirements", "", "", "", t0)
	b, _ := r.CreateItem("REQ", "More", "", "", "", t0)
	if a.ID != "REQ-1" || b.ID != "REQ-2" || a.Owner != "po" || a.Status != ItemOpen {
		t.Fatalf("items %+v %+v", a, b)
	}
	for _, c := range []struct {
		kind   KindID
		owner  RoleID
		parent string
		want   string
	}{
		{"NOPE", "", "", `unknown kind "NOPE"`},
		{"CLAR", "", "", "CLAR items need an owner role"},
		{"CLAR", "boss", "", `unknown role "boss"`},
		{"REQ", "dev", "", "REQ items belong to Product Owner"},
		{"REQ", "", "X-9", `unknown parent item "X-9"`},
	} {
		if _, err := r.CreateItem(c.kind, "t", "", c.owner, c.parent, t0); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%v: err %v, want %q", c, err, c.want)
		}
	}
	cl, err := r.CreateItem("CLAR", "Which currency?", "", "po", "REQ-1", t0)
	if err != nil || cl.Owner != "po" || cl.ID != "CLAR-1" {
		t.Fatalf("clar %+v %v", cl, err)
	}
}

func TestApplyReportClarificationFanout(t *testing.T) {
	r := newSoftwareRun(t, nil)
	req := mk(t, r, "REQ", "", "")
	work(t, r, "po", []string{req}, done)
	code := mk(t, r, "CODE", "", "")
	created := work(t, r, "dev", []string{code}, Report{Status: ReportBlocked, Summary: "need answers",
		Questions: []Question{{Topic: "po", Text: "Should coupons stack?"}, {Topic: "ux", Text: "Where does the field go?"}}})
	if len(created) != 2 || created[0].Owner != "po" || created[1].Owner != "ux" || created[0].Parent != code || created[0].Kind != "CLAR" {
		t.Fatalf("created %+v", created)
	}
	if r.Item(code).Status != ItemBlocked {
		t.Fatal("code not blocked")
	}
	// Both clarifications may run at once (neither role writes code).
	hpo, err := r.Assign("po", []string{created[0].ID}, "answer", t0)
	if err != nil {
		t.Fatal(err)
	}
	hux, err := r.Assign("ux", []string{created[1].ID}, "answer", t0)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.StartHandoff(hpo.ID, t0); err != nil {
		t.Fatal(err)
	}
	if err := r.StartHandoff(hux.ID, t0); err != nil {
		t.Fatalf("parallel start: %v", err)
	}
	if _, err := r.ApplyReport(hpo.ID, Report{Status: ReportDone, Summary: "No, one coupon."}, t0); err != nil {
		t.Fatal(err)
	}
	if r.Item(code).Status != ItemBlocked {
		t.Fatal("unblocked before all answers")
	}
	if rerr := CheckAssign(r, "dev", []string{code}); rerr == nil || rerr.Rule != "rules[4].blocked_parent" || !strings.Contains(rerr.Reason, "CLAR-2") {
		t.Fatalf("blocked parent rule %v", rerr)
	}
	if _, err := r.ApplyReport(hux.ID, Report{Status: ReportDone, Summary: "Below the total."}, t0); err != nil {
		t.Fatal(err)
	}
	if r.Item(code).Status != ItemOpen || r.Item(created[0].ID).Answer != "No, one coupon." {
		t.Fatalf("after answers: %+v", r.Item(code))
	}
	work(t, r, "dev", []string{code}, done)
	if len(r.Roles["dev"].SessionID) != 0 || r.Roles["dev"].Turns != 2 {
		t.Fatalf("dev turns %d", r.Roles["dev"].Turns)
	}
}

func TestApplyReportFindings(t *testing.T) {
	r := newSoftwareRun(t, nil)
	req := mk(t, r, "REQ", "", "")
	work(t, r, "po", []string{req}, done)
	code := mk(t, r, "CODE", "", "")
	work(t, r, "dev", []string{code}, done)
	rev := mk(t, r, "REV", "", code)
	created := work(t, r, "qa", []string{rev}, Report{Status: ReportFindings, Summary: "two bugs", Verdict: VerdictChangesRequested,
		Findings: []Finding{{Title: "Empty code accepted"}, {Title: "Unicode breaks"}}})
	if len(created) != 2 || created[0].Kind != "BUG" || created[0].Owner != "dev" || created[0].Parent != code {
		t.Fatalf("findings %+v", created)
	}
	if r.Item(code).Loops != 1 || r.Item(rev).Status != ItemDone || r.Item(rev).Verdict != VerdictChangesRequested {
		t.Fatalf("code %+v rev %+v", r.Item(code), r.Item(rev))
	}
	if !containsDoc(r.Item(rev).Docs, "qa-report.md") {
		t.Fatalf("rev docs %v", r.Item(rev).Docs)
	}
	// A report that is not a review cannot carry findings.
	b := created[0].ID
	h, _ := r.Assign("dev", []string{b}, "fix", t0)
	_ = r.StartHandoff(h.ID, t0)
	if _, err := r.ApplyReport(h.ID, Report{Status: ReportFindings, Summary: "x", Findings: []Finding{{Title: "y"}}}, t0); err == nil || !strings.Contains(err.Error(), "only a review") {
		t.Fatalf("non-review findings %v", err)
	}
	for _, bad := range []Report{
		{Status: "meh", Summary: "x"},
		{Status: ReportDone},
		{Status: ReportBlocked, Summary: "x", Questions: []Question{{Topic: "boss", Text: "?"}}},
		{Status: ReportDone, Summary: "x", Verdict: "maybe"},
	} {
		if _, err := r.ApplyReport(h.ID, bad, t0); err == nil {
			t.Fatalf("bad report %+v accepted", bad)
		}
	}
}

func containsDoc(ds []string, d string) bool {
	for _, x := range ds {
		if x == d {
			return true
		}
	}
	return false
}

func TestFailHandoffBlocksItems(t *testing.T) {
	r := newSoftwareRun(t, nil)
	req := mk(t, r, "REQ", "", "")
	h, _ := r.Assign("po", []string{req}, "x", t0)
	_ = r.StartHandoff(h.ID, t0)
	if err := r.FailHandoff(h.ID, "ended without a report", t0); err != nil {
		t.Fatal(err)
	}
	if r.Item(req).Status != ItemBlocked || r.Roles["po"].Status != RoleFailed || len(r.UnseenResults()) != 1 {
		t.Fatal("failure not recorded")
	}
	// The Orchestrator can hand the blocked item back.
	if _, err := r.Assign("po", []string{req}, "again", t0); err != nil {
		t.Fatalf("reassign after failure: %v", err)
	}
}

func TestTwoRolePackFlow(t *testing.T) {
	p := loadTwoRole(t)
	r := NewRun(p, "r2", "Write a haiku", "piece", nil, "haiku", t0)
	check := mk(t, r, "CHECK", "", "")
	if rerr := CheckAssign(r, "reviewer", []string{check}); rerr == nil || rerr.Rule != "rules[0].requires" ||
		!strings.Contains(rerr.Reason, "Nothing to check without a draft.") || !strings.Contains(rerr.Reason, "there is no DRAFT item yet") {
		t.Fatalf("requires %v", rerr)
	}
	draft := mk(t, r, "DRAFT", "", "")
	if rerr := CheckAssign(r, "reviewer", []string{draft}); rerr == nil || rerr.Rule != "rules[1].owner" {
		t.Fatalf("owner %v", rerr)
	}
	work(t, r, "writer", []string{draft}, done)
	if rerr := CheckDeliver(r); rerr == nil || !strings.Contains(rerr.Reason, "no review after the last change") {
		t.Fatalf("deliver before check %v", rerr)
	}
	// A review without a work item to review is refused (loop limits
	// count against that item).
	if rerr := CheckAssign(r, "reviewer", []string{check}); rerr == nil || rerr.Rule != "board" || !strings.Contains(rerr.Reason, "no work item to review") {
		t.Fatalf("orphan review %v", rerr)
	}
	check = mk(t, r, "CHECK", "", draft)
	created := work(t, r, "reviewer", []string{check}, Report{Status: ReportFindings, Summary: "s", Verdict: VerdictChangesRequested, Findings: []Finding{{Title: "too long"}}})
	if len(created) != 1 || created[0].Kind != "DRAFT" || created[0].Owner != "writer" {
		t.Fatalf("finding %+v", created)
	}
	work(t, r, "writer", []string{created[0].ID}, done)
	check2 := mk(t, r, "CHECK", "", created[0].ID)
	work(t, r, "reviewer", []string{check2}, Report{Status: ReportDone, Summary: "ok", Verdict: VerdictApproved})
	if err := r.RequestDeliver("haiku"); err != nil {
		t.Fatalf("deliver %v", err)
	}
	if err := r.MarkDelivered("", t0); err != nil || r.Status != RunDelivered {
		t.Fatal("delivered")
	}
}

func TestSubmitAndFinishHandoff(t *testing.T) {
	r := newSoftwareRun(t, nil)
	req := mk(t, r, "REQ", "", "")
	h, _ := r.Assign("po", []string{req}, "x", t0)
	_ = r.StartHandoff(h.ID, t0)
	if err := r.SubmitReport(h.ID, 2, done); err == nil {
		t.Fatal("stale attempt accepted")
	}
	if err := r.SubmitReport(h.ID, 1, Report{Status: ReportBlocked, Summary: "?", Questions: []Question{{Topic: "boss", Text: "?"}}}); err == nil {
		t.Fatal("bad topic accepted")
	}
	if err := r.SubmitReport(h.ID, 1, done); err != nil {
		t.Fatal(err)
	}
	if r.Item(req).Status != ItemActive {
		t.Fatal("report applied before the turn ended")
	}
	if _, err := r.FinishHandoff(h.ID, 1, "", t0); err != nil || r.Item(req).Status != ItemDone {
		t.Fatalf("finish %v %s", err, r.Item(req).Status)
	}
	arch := mk(t, r, "ARCH", "", "")
	h2, _ := r.Assign("architect", []string{arch}, "x", t0)
	_ = r.StartHandoff(h2.ID, t0)
	if _, err := r.FinishHandoff(h2.ID, 1, "", t0); err != nil || r.Handoff(h2.ID).Error != "the turn ended without a report" || r.Item(arch).Status != ItemBlocked {
		t.Fatalf("no report: %v %+v", err, r.Handoff(h2.ID))
	}
}

func TestReportDocsAliasStillDecodes(t *testing.T) {
	var rep Report
	if err := json.Unmarshal([]byte(`{"status":"done","summary":"Written.","docs":["requirements.md"]}`), &rep); err != nil {
		t.Fatal(err)
	}
	if len(rep.Docs) != 1 || rep.Docs[0] != "requirements.md" || rep.Artifacts != nil {
		t.Fatalf("report %+v", rep)
	}
	out, _ := json.Marshal(rep)
	if string(out) != `{"status":"done","summary":"Written.","docs":["requirements.md"]}` {
		t.Fatalf("encoded %s", out)
	}
	p, _ := Builtin(DefaultPackID)
	r := NewRun(p, "run-1", "req", "feature", nil, "f", t0)
	h := &Handoff{ID: "h1", Role: "po"}
	if err := r.ValidateReport(h, rep); err != nil {
		t.Fatal(err)
	}
	bad := rep
	bad.Artifacts = []ArtifactRef{{Name: "../x.md"}}
	if err := r.ValidateReport(h, bad); err == nil {
		t.Fatal("bad artifact name accepted")
	}
	bad.Artifacts = []ArtifactRef{{Name: "notes.md", Path: "docs/notes.md"}}
	if err := r.ValidateReport(h, bad); err != nil {
		t.Fatal(err)
	}
}

func TestReportArtifactPathsAllowSubfoldersAndCase(t *testing.T) {
	p, _ := Builtin(DefaultPackID)
	r := NewRun(p, "run-1", "req", "feature", nil, "f", t0)
	h := &Handoff{ID: "h1", Role: "po"}
	ok := Report{Status: ReportDone, Summary: "s", Docs: []string{"Notes (v2).md"}, Artifacts: []ArtifactRef{
		{Name: "gpt-ada/GPT-Ada.script.json"}, {Name: "GPT-Ada.narration.txt"}, {Name: "a/b/c/d.md"},
	}}
	if err := r.ValidateReport(h, ok); err != nil {
		t.Fatalf("subfolder / mixed-case artifacts rejected: %v", err)
	}
	for _, bad := range []string{"../x.md", "gpt-ada/../../x", "/etc/passwd", "a/b/c/d/e.md", ".env", "a/./b"} {
		rep := Report{Status: ReportDone, Summary: "s", Artifacts: []ArtifactRef{{Name: bad}}}
		if err := r.ValidateReport(h, rep); err == nil || !strings.Contains(err.Error(), "must be a file path inside") {
			t.Errorf("artifact %q: got %v", bad, err)
		}
	}
}

func TestReportUnmetTrimmedAndBounded(t *testing.T) {
	r := newSoftwareRun(t, nil)
	req := mk(t, r, "REQ", "", "")
	h, _ := r.Assign("po", []string{req}, "x", t0)
	_ = r.StartHandoff(h.ID, t0)
	if err := r.SubmitReport(h.ID, 1, Report{Status: ReportDone, Summary: "s", Unmet: []string{strings.Repeat("x", 501)}}); err == nil {
		t.Fatal("over-long unmet accepted")
	}
	many := make([]string, 21)
	for i := range many {
		many[i] = "rule"
	}
	if err := r.SubmitReport(h.ID, 1, Report{Status: ReportDone, Summary: "s", Unmet: many}); err == nil {
		t.Fatal("21 unmet entries accepted")
	}
	if err := r.SubmitReport(h.ID, 1, Report{Status: ReportDone, Summary: "s", Unmet: []string{"  Hyperframes share 61% > 40%  ", " ", ""}}); err != nil {
		t.Fatal(err)
	}
	if got := r.Handoff(h.ID).Pending.Unmet; len(got) != 1 || got[0] != "Hyperframes share 61% > 40%" {
		t.Fatalf("unmet = %q", got)
	}
}
