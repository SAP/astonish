package process

import (
	"testing"
	"time"
)

func TestExternalItemTrackAndClose(t *testing.T) {
	p, err := Builtin("assistant")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	run := NewRun(p, "r1", "x", "", nil, "f", now)
	run.Status = RunRunning
	it, err := run.TrackExternal("TASK", "File the receipt", ExternalRef{Type: ExternalBot, BotID: "b2", Name: "Expenses"}, now)
	if err != nil || it.Status != ItemActive || it.Owner != "" {
		t.Fatalf("track: %+v %v", it, err)
	}
	if rerr := CheckDeliver(run); rerr == nil {
		t.Fatal("delivery must wait for the external item")
	}
	if _, err := run.Assign("generalist", []string{it.ID}, "x", now); err == nil {
		t.Fatal("an external item must not be assignable")
	}
	match := func(e ExternalRef) bool { return e.Type == ExternalBot && e.BotID == "b2" }
	if ids := run.CloseExternal(match, "Filed: 42 EUR", "", now); len(ids) != 1 {
		t.Fatalf("closed %v", ids)
	}
	if got := run.Item(it.ID); got.Status != ItemDone || got.Answer != "Filed: 42 EUR" {
		t.Fatalf("item %+v", got)
	}
	if ids := run.CloseExternal(match, "again", "", now); len(ids) != 0 {
		t.Fatal("closing twice must be a no-op")
	}
	if rerr := CheckDeliver(run); rerr != nil {
		t.Fatalf("deliver: %v", rerr)
	}
}

func TestExternalItemCancellable(t *testing.T) {
	p, _ := Builtin("assistant")
	now := time.Now()
	run := NewRun(p, "r1", "x", "", nil, "f", now)
	run.Status = RunRunning
	it, _ := run.TrackExternal("TASK", "Coupon field", ExternalRef{Type: ExternalCode, SessionID: "s1"}, now)
	if err := run.CancelItems([]string{it.ID}, "not needed", now); err != nil {
		t.Fatal(err)
	}
	if run.Item(it.ID).Status != ItemCancelled {
		t.Fatal("not cancelled")
	}
}

func TestExternalCodeState(t *testing.T) {
	p, err := Builtin("assistant")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	run := NewRun(p, "r1", "x", "", nil, "f", now)
	run.Status = RunRunning
	it, err := run.TrackExternal("TASK", "Code Cloud · new session: x", ExternalRef{Type: ExternalCode, SessionID: "s1", Mode: ExternalModeFactory, Process: "software-dev", State: ExternalStarting}, now)
	if err != nil {
		t.Fatal(err)
	}
	match := func(e ExternalRef) bool { return e.Type == ExternalCode && e.SessionID == "s1" }
	if !run.SetExternalState(match, ExternalNeedsApproval, "Requirements", now) {
		t.Fatal("state not set")
	}
	if run.SetExternalState(match, ExternalNeedsApproval, "Requirements", now) {
		t.Fatal("unchanged state reported as a change")
	}
	if got := run.Item(it.ID).External; got.State != ExternalNeedsApproval || got.Note != "Requirements" || got.Mode != ExternalModeFactory {
		t.Fatalf("ext %+v", got)
	}
	run.CloseExternal(match, "delivered", "https://x/pull/1", now)
	if got := run.Item(it.ID).External; got.State != ExternalDelivered || got.URL == "" {
		t.Fatalf("closed %+v", got)
	}
	if run.SetExternalState(match, ExternalWorking, "", now) {
		t.Fatal("a closed item changed")
	}
	// A done Normal request keeps its done state when closed.
	it2, _ := run.TrackExternal("TASK", "Code Cloud · new session: y", ExternalRef{Type: ExternalCode, SessionID: "s2", State: ExternalDone}, now)
	run.CloseExternal(func(e ExternalRef) bool { return e.SessionID == "s2" }, "ok", "", now)
	if run.Item(it2.ID).External.State != ExternalDone {
		t.Fatal("done overwritten")
	}
}
