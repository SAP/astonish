package agentteam

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/process"
)

func assistantStore(t *testing.T) *memStore {
	t.Helper()
	p, err := process.Builtin("assistant")
	if err != nil {
		t.Fatal(err)
	}
	s := &memStore{}
	s.put(t, process.NewRun(p, "r1", "research", "request", nil, "f", time.Now()))
	return s
}

func TestCreateItemsWorkInheritsParent(t *testing.T) {
	s := assistantStore(t)
	ctx := context.Background()
	got, err := CreateItemsWithWork(ctx, s, "m", []ItemArg{{Kind: "TASK", Title: "a", Owner: "generalist", Work: "Market Report"}}, true)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Work != "market-report" {
		t.Fatalf("work %q, want market-report", got[0].Work)
	}
	child, err := CreateItemsWithWork(ctx, s, "m", []ItemArg{{Kind: "TASK", Title: "b", Owner: "generalist", Parent: got[0].ID}}, true)
	if err != nil {
		t.Fatal(err)
	}
	if child[0].Work != "market-report" {
		t.Fatalf("child work %q, want inherited market-report", child[0].Work)
	}
	if it := s.run(t).Item(child[0].ID); it == nil || it.Work != "market-report" {
		t.Fatalf("stored child %+v", it)
	}
	st := StatusResult(s.run(t), nil)
	items := st["items"].([]map[string]any)
	if items[1]["work"] != "market-report" {
		t.Fatalf("status items %v", items)
	}
}

func TestCreateItemsWithoutWorksDropsLabel(t *testing.T) {
	s := assistantStore(t)
	got, err := CreateItems(context.Background(), s, "m", []ItemArg{{Kind: "TASK", Title: "a", Owner: "generalist", Work: "report"}})
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Work != "" || s.run(t).Item(got[0].ID).Work != "" {
		t.Fatalf("work must be dropped: %+v", got[0])
	}
	if len(s.run(t).Works) != 0 {
		t.Fatalf("no work records without works: %+v", s.run(t).Works)
	}
}

func worksRequiredStore(t *testing.T) *memStore {
	t.Helper()
	p, err := process.Builtin("assistant")
	if err != nil {
		t.Fatal(err)
	}
	r := process.NewRun(p, "r1", "research", "request", nil, "f", time.Now())
	r.WorksRequired = true
	s := &memStore{}
	s.put(t, r)
	return s
}

// TestCreateItemsRequiresWorkForBots: a Bot task needs a work or a parent;
// the refusal names the active works so the Lead can pick one, and nothing
// is created.
func TestCreateItemsRequiresWorkForBots(t *testing.T) {
	s := worksRequiredStore(t)
	ctx := context.Background()
	_, err := CreateItemsWithWork(ctx, s, "m", []ItemArg{{Kind: "TASK", Title: "a", Owner: "generalist"}}, true)
	if err == nil || !strings.Contains(err.Error(), "every task needs a work") || !strings.Contains(err.Error(), "new short slug") {
		t.Fatalf("no-work task: %v", err)
	}
	first, err := CreateItemsWithWork(ctx, s, "m", []ItemArg{{Kind: "TASK", Title: "a", Owner: "generalist", Work: "lisbon", WorkTitle: "Lisbon trip"}}, true)
	if err != nil {
		t.Fatal(err)
	}
	// A batch with one bad item creates nothing.
	_, err = CreateItemsWithWork(ctx, s, "m", []ItemArg{
		{Kind: "TASK", Title: "ok", Owner: "generalist", Work: "porto"},
		{Kind: "TASK", Title: "bad", Owner: "generalist"},
	}, true)
	if err == nil || !strings.Contains(err.Error(), "lisbon (Lisbon trip)") {
		t.Fatalf("refusal must list active works: %v", err)
	}
	if n := len(s.run(t).Items); n != 1 {
		t.Fatalf("refused batch created items: %d", n)
	}
	child, err := CreateItemsWithWork(ctx, s, "m", []ItemArg{{Kind: "TASK", Title: "b", Owner: "generalist", Parent: first[0].ID}}, true)
	if err != nil || child[0].Work != "lisbon" {
		t.Fatalf("parent inherited: %+v %v", child, err)
	}
	// An invalid work with a parent gets the slug error, not the parent one.
	if _, err := CreateItemsWithWork(ctx, s, "m", []ItemArg{{Kind: "TASK", Title: "z", Owner: "generalist", Parent: first[0].ID, Work: "../x"}}, true); err == nil || strings.Contains(err.Error(), "belongs to the work") {
		t.Fatalf("invalid work with a parent: %v", err)
	}
	// A task stays in its parent's work.
	if _, err := CreateItemsWithWork(ctx, s, "m", []ItemArg{{Kind: "TASK", Title: "x", Owner: "generalist", Parent: first[0].ID, Work: "porto"}}, true); err == nil || !strings.Contains(err.Error(), "belongs to the work lisbon") {
		t.Fatalf("cross-work parent: %v", err)
	}
	if _, err := CreateItemsWithWork(ctx, s, "m", []ItemArg{{Kind: "TASK", Title: "y", Owner: "generalist", Parent: first[0].ID, Work: "lisbon"}}, true); err != nil {
		t.Fatalf("same-work parent refused: %v", err)
	}
	// Code Cloud tools (works=false) never refuse.
	if _, err := CreateItems(ctx, s, "m", []ItemArg{{Kind: "TASK", Title: "c", Owner: "generalist"}}); err != nil {
		t.Fatalf("works=false refused: %v", err)
	}
}

func TestCreateItemsRecordsWorkTitle(t *testing.T) {
	s := worksRequiredStore(t)
	ctx := context.Background()
	if _, err := CreateItemsWithWork(ctx, s, "m", []ItemArg{{Kind: "TASK", Title: "a", Owner: "generalist", Work: "Market Report", WorkTitle: "Q3 market report"}}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateItemsWithWork(ctx, s, "m", []ItemArg{{Kind: "TASK", Title: "b", Owner: "generalist", Work: "porto"}}, true); err != nil {
		t.Fatal(err)
	}
	run := s.run(t)
	if w := run.Work("market-report"); w == nil || w.Title != "Q3 market report" {
		t.Fatalf("titled work %+v", run.Works)
	}
	if w := run.Work("porto"); w == nil || w.Title != "Porto" {
		t.Fatalf("default title %+v", run.Works)
	}
}

func TestStatusResultListsWorks(t *testing.T) {
	s := worksRequiredStore(t)
	ctx := context.Background()
	if _, err := CreateItemsWithWork(ctx, s, "m", []ItemArg{{Kind: "TASK", Title: "a", Owner: "generalist", Work: "lisbon", WorkTitle: "Lisbon trip"}}, true); err != nil {
		t.Fatal(err)
	}
	st := StatusResult(s.run(t), nil)
	works, ok := st["works"].([]map[string]any)
	if !ok || len(works) != 1 || works[0]["id"] != "lisbon" || works[0]["title"] != "Lisbon trip" || works[0]["status"] != process.WorkActive || works[0]["open"] != 1 {
		t.Fatalf("works %v", st["works"])
	}
	// Code Cloud runs (no works) keep the old shape.
	if _, has := StatusResult(assistantStore(t).run(t), nil)["works"]; has {
		t.Fatal("works listed for a run without works")
	}
}

// driveWorks creates and runs one task per work in order and returns the
// session each role turn ran in.
func driveWorks(t *testing.T, s *memStore, perWork bool, works []string) []string {
	t.Helper()
	ctx := context.Background()
	var mu sync.Mutex
	var sessions []string
	h := &fakeHost{store: s}
	h.role = func(spec TurnSpec) TurnResult {
		mu.Lock()
		sessions = append(sessions, spec.SessionID)
		mu.Unlock()
		return doneReport(s, spec)
	}
	for i, w := range works {
		items, err := CreateItemsWithWork(ctx, s, "m", []ItemArg{{Kind: "TASK", Title: "t", Owner: "generalist", Work: w}}, true)
		if err != nil {
			t.Fatalf("create %d: %v", i, err)
		}
		if _, ref, err := Assign(ctx, s, "m", "generalist", []string{items[0].ID}, "go"); err != nil || ref != nil {
			t.Fatalf("assign %d: %v %v", i, err, ref)
		}
	}
	// One role runs one handoff at a time, in order.
	team := newTeam(s, h)
	team.Config.SessionPerWork = perWork
	team.Drive(ctx)
	for i := range works {
		if got := s.run(t).Handoffs[i].Status; got != process.HandoffDone {
			t.Fatalf("handoff %d: %s", i, got)
		}
	}
	return sessions
}

func TestDriverSessionPerWork(t *testing.T) {
	s := assistantStore(t)
	got := driveWorks(t, s, true, []string{"a", "b", "a"})
	want := []string{"s-generalist-a", "s-generalist-b", "s-generalist-a"}
	for i := range want {
		if i >= len(got) || got[i] != want[i] {
			t.Fatalf("sessions %v, want %v", got, want)
		}
	}
	rs := s.run(t).Roles["generalist"]
	if rs == nil || len(rs.Sessions) != 2 || rs.Sessions["a"] != "s-generalist-a" || rs.Sessions["b"] != "s-generalist-b" {
		t.Fatalf("role state %+v", rs)
	}
	if rs.Work != "a" {
		t.Fatalf("role work %q, want a", rs.Work)
	}
	if rs.SessionID != "" {
		t.Fatalf("no-work session must stay empty, got %q", rs.SessionID)
	}
}

func TestDriverOneSessionWithoutSessionPerWork(t *testing.T) {
	s := assistantStore(t)
	got := driveWorks(t, s, false, []string{"a", "b", "a"})
	if len(got) != 3 {
		t.Fatalf("turns %v", got)
	}
	for _, sid := range got {
		if sid != "s-generalist" {
			t.Fatalf("sessions %v, want all s-generalist", got)
		}
	}
	rs := s.run(t).Roles["generalist"]
	if rs == nil || len(rs.Sessions) != 0 || rs.SessionID != "s-generalist" || rs.Work != "" {
		t.Fatalf("role state %+v", rs)
	}
}

// TestDriverWorkReturnsToUnlabeled: named → unlabeled → named. The role's
// current work follows the session it runs in, also when it is "", so the
// UI never keeps showing the previous work's conversation.
func TestDriverWorkReturnsToUnlabeled(t *testing.T) {
	s := assistantStore(t)
	got := driveWorks(t, s, true, []string{"a", ""})
	if len(got) != 2 || got[0] != "s-generalist-a" || got[1] != "s-generalist" {
		t.Fatalf("sessions %v", got)
	}
	if rs := s.run(t).Roles["generalist"]; rs == nil || rs.Work != "" || rs.SessionFor(rs.Work) != "s-generalist" {
		t.Fatalf("after unlabeled work the role must point at its unlabeled session: %+v", rs)
	}
}
