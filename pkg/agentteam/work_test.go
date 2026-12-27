package agentteam

import (
	"context"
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
