package process

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func workRun(t *testing.T) *Run {
	t.Helper()
	p, err := Builtin("assistant")
	if err != nil {
		t.Fatal(err)
	}
	return NewRun(p, "r1", "help", "request", nil, "f", time.Now())
}

func workItem(t *testing.T, r *Run, title, work string) string {
	t.Helper()
	it, err := r.CreateItem("TASK", title, "", "generalist", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := r.SetItemWork(it.ID, work); err != nil {
		t.Fatal(err)
	}
	return it.ID
}

func TestNormalizeWork(t *testing.T) {
	for _, c := range []struct {
		in, want string
		bad      bool
	}{
		{"", "", false},
		{"  ", "", false},
		{"market-report", "market-report", false},
		{"Market Report", "market-report", false},
		{"trip_plan.v2", "trip_plan.v2", false},
		{"-x", "", true},
		{"a/b", "", true},
		{"ünïcode", "", true},
		{strings.Repeat("a", MaxWorkLen), strings.Repeat("a", MaxWorkLen), false},
		{strings.Repeat("a", MaxWorkLen+1), "", true},
	} {
		got, err := NormalizeWork(c.in)
		if (err != nil) != c.bad || got != c.want {
			t.Errorf("NormalizeWork(%q) = %q, %v", c.in, got, err)
		}
	}
}

func TestAssignCarriesWork(t *testing.T) {
	r := workRun(t)
	a := workItem(t, r, "one", "report")
	b := workItem(t, r, "two", "Report")
	h, err := r.Assign("generalist", []string{a, b}, "go", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if h.Work != "report" || r.Handoff(h.ID).Work != "report" {
		t.Fatalf("handoff work %q", h.Work)
	}
}

func TestAssignRefusesMixedWorks(t *testing.T) {
	for _, works := range [][2]string{{"a", "b"}, {"", "a"}} {
		r := workRun(t)
		x := workItem(t, r, "one", works[0])
		y := workItem(t, r, "two", works[1])
		_, err := r.Assign("generalist", []string{x, y}, "go", time.Now())
		var rerr *RuleError
		if !errors.As(err, &rerr) || rerr.Rule != "work" {
			t.Fatalf("%v: err %v", works, err)
		}
		if r.LastRefusal == nil || r.LastRefusal.Rule != "work" || len(r.Handoffs) != 0 {
			t.Fatalf("%v: refusal %+v handoffs %d", works, r.LastRefusal, len(r.Handoffs))
		}
	}
}

func TestSetItemWorkOnlyWhileOpen(t *testing.T) {
	r := workRun(t)
	id := workItem(t, r, "one", "a")
	if err := r.SetItemWork(id, "bad/label"); err == nil {
		t.Fatal("bad label accepted")
	}
	if err := r.SetItemWork("TK-99", "a"); err == nil {
		t.Fatal("unknown item accepted")
	}
	if _, err := r.Assign("generalist", []string{id}, "go", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := r.SetItemWork(id, "a"); err != nil {
		t.Fatalf("same work refused: %v", err)
	}
	if err := r.SetItemWork(id, "b"); err == nil {
		t.Fatal("changed the work of an assigned item")
	}
}

func TestRoleStateSessionFor(t *testing.T) {
	s := &RoleState{SessionID: "legacy"}
	if s.SessionFor("") != "legacy" || s.SessionFor("a") != "" {
		t.Fatal("lookup before set")
	}
	s.SetSession("a", "s-a")
	s.SetSession("b", "s-b")
	s.SetSession("c", "legacy")
	if s.SessionFor("a") != "s-a" || s.SessionFor("") != "legacy" {
		t.Fatalf("sessions %+v", s)
	}
	if got := s.AllSessions(); !reflect.DeepEqual(got, []string{"legacy", "s-a", "s-b"}) {
		t.Fatalf("all %v", got)
	}
	s.SetSession("", "new")
	if s.SessionID != "new" {
		t.Fatal("legacy set")
	}
}

// TestChildItemsInheritParentWork: an item created with a parent belongs to
// the parent's work, also when the engine creates it — a review's findings
// (TK-2, TK-3 in a live Bot) used to have no work and ran in the role's
// legacy session instead of the work's conversation.
func TestChildItemsInheritParentWork(t *testing.T) {
	r := workRun(t)
	parent := workItem(t, r, "draft", "duplex-test")
	child, err := r.CreateItem("TASK", "fix", "", "generalist", parent, time.Now())
	if err != nil || child.Work != "duplex-test" {
		t.Fatalf("child work %q, %v", child.Work, err)
	}
	rv, err := r.CreateItem("REVIEW", "review", "", "generalist", parent, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	h, err := r.Assign("generalist", []string{rv.ID}, "review it", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := r.StartHandoff(h.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	created, err := r.ApplyReport(h.ID, Report{Status: ReportFindings, Summary: "two issues",
		Findings: []Finding{{Title: "baseline", Detail: "d"}, {Title: "frame rate", Detail: "d"}}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(created) != 2 {
		t.Fatalf("findings created %d items", len(created))
	}
	for _, it := range created {
		if it.Work != "duplex-test" || it.Parent != parent {
			t.Fatalf("finding %s: work %q parent %q", it.ID, it.Work, it.Parent)
		}
	}
	if h2, err := r.Assign("generalist", []string{created[0].ID, created[1].ID}, "fix both", time.Now()); err != nil || h2.Work != "duplex-test" {
		t.Fatalf("findings handoff work %v, %v", h2, err)
	}
}

// TestSetItemWorkCreatesNoRecord: labelling an item does not add a work
// record by itself; records come from EnsureWork (or the backfill when the
// run is normalized next).
func TestSetItemWorkCreatesNoRecord(t *testing.T) {
	r := workRun(t)
	workItem(t, r, "one", "trip")
	if len(r.Works) != 0 {
		t.Fatalf("works %+v", r.Works)
	}
	r.normalize()
	if r.Work("trip") == nil {
		t.Fatal("backfill missing")
	}
}
