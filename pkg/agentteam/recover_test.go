package agentteam

import (
	"context"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/process"
)

func runningHandoff(t *testing.T) (*memStore, string, string) {
	t.Helper()
	p := twoRolePack(t)
	s := &memStore{}
	s.put(t, process.NewRun(p, "r1", "write", "piece", nil, "f", time.Now()))
	ctx := context.Background()
	items, _ := CreateItems(ctx, s, "m", []ItemArg{{Kind: "DRAFT", Title: "a"}})
	h, _, _ := Assign(ctx, s, "m", "writer", []string{items[0].ID}, "go")
	if _, err := Update(ctx, s, "m", func(r *process.Run) (bool, error) {
		return r.StartHandoff(h.ID, time.Now()) == nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	return s, h.ID, items[0].ID
}

func TestRecoverAppliesSubmittedReport(t *testing.T) {
	s, hid, item := runningHandoff(t)
	ctx := context.Background()
	if err := SubmitReport(ctx, s, "m", hid, 1, process.Report{Status: process.ReportDone, Summary: "done"}); err != nil {
		t.Fatal(err)
	}
	rep, err := ApplyRecover(ctx, s, "m")
	if err != nil || !rep.Any() {
		t.Fatalf("recover: %+v %v", rep, err)
	}
	got := s.run(t)
	if h := got.Handoff(hid); h.Attempt != 1 || h.Status == process.HandoffRunning {
		t.Fatalf("submitted report must be applied, not re-run: %+v", h)
	}
	if it := got.Item(item); it.Status != process.ItemDone {
		t.Fatalf("item %s", it.Status)
	}
}

func TestRecoverRestartsInterruptedHandoffOnce(t *testing.T) {
	s, hid, _ := runningHandoff(t)
	ctx := context.Background()
	if _, err := ApplyRecover(ctx, s, "m"); err != nil {
		t.Fatal(err)
	}
	h := s.run(t).Handoff(hid)
	if h.Status != process.HandoffPending || !h.Interrupted || h.Recoveries != 1 {
		t.Fatalf("cut-off handoff must go back to pending once: %+v", h)
	}
	// Driving it now re-runs it with the interrupted note.
	var msg string
	host := &fakeHost{store: s}
	host.role = func(spec TurnSpec) TurnResult {
		msg = spec.Message
		return doneReport(s, spec)
	}
	newTeam(s, host).Drive(ctx)
	if msg != "interrupted note" {
		t.Fatalf("re-run message %q", msg)
	}
	if h := s.run(t).Handoff(hid); h.Attempt != 2 {
		t.Fatalf("attempt %d, want 2", h.Attempt)
	}
}

func TestRefuseRecoveryUnderLease(t *testing.T) {
	s, _, _ := runningHandoff(t)
	s.leaseOwner, s.leaseUntil = "other", time.Now().Add(time.Hour)
	if out := RefuseRecovery(context.Background(), s, "m", "me", time.Second, "no"); out != RecoverLeased {
		t.Fatalf("outcome %s, want leased", out)
	}
	s.leaseOwner = ""
	if out := RefuseRecovery(context.Background(), s, "m", "me", time.Second, "recovery refused: gone"); out != RecoverRevoked {
		t.Fatalf("outcome %s, want revoked", out)
	}
	if got := s.run(t); got.Status != process.RunInterrupted {
		t.Fatalf("status %s", got.Status)
	}
}
