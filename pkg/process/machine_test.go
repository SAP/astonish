package process

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

var t0 = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func newSoftwareRun(t *testing.T, flags map[FlagID]bool) *Run {
	t.Helper()
	p, err := Builtin(DefaultPackID)
	if err != nil {
		t.Fatal(err)
	}
	r := NewRun(p, "r1", "Add a coupon field", "feature", flags, "coupon", t0)
	r.GatesOff = true // gate behavior is tested with newGatedRun
	return r
}

// newGatedRun is a software-dev run with the pack's approval gates on.
func newGatedRun(t *testing.T, flags map[FlagID]bool) *Run {
	t.Helper()
	r := newSoftwareRun(t, flags)
	r.GatesOff = false
	r.FeatureDir = "docs/coupon"
	return r
}

func TestNewRunFreezesPack(t *testing.T) {
	r := newSoftwareRun(t, map[FlagID]bool{"touches_ui": true, "unknown": true})
	if r.Version != RunVersion || r.Status != RunRunning || r.PackDigest == "" {
		t.Fatalf("run %+v", r)
	}
	if !r.Flags["touches_ui"] || r.Flags["unknown"] {
		t.Fatalf("flags %v", r.Flags)
	}
	if len(r.Roles) != 5 || r.Roles["dev"].Status != RoleIdle {
		t.Fatalf("roles %v", r.Roles)
	}
}

func TestFrozenPackIndependentOfSource(t *testing.T) {
	src, _ := Builtin(DefaultPackID)
	r := NewRun(src, "r1", "x", "feature", nil, "x", t0)
	digest := r.PackDigest
	src.Roles[0].Name = "Changed"
	src.Rules = src.Rules[:1]
	if r.Pack.Roles[0].Name != "Product Owner" || len(r.Pack.Rules) == 1 {
		t.Fatal("run pack follows the source")
	}
	raw, _ := json.Marshal(r)
	got, err := DecodeRun(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got.Pack.Digest() != digest || got.PackDigest != digest {
		t.Fatalf("digest after round trip %s vs %s", got.Pack.Digest(), digest)
	}
	var s PackSource = BuiltinSource{}
	fresh, err := s.Pack(context.Background(), DefaultPackID)
	if err != nil || fresh.Roles[0].Name != "Product Owner" {
		t.Fatalf("source %v %v", fresh, err)
	}
	infos, err := ChainSource{BuiltinSource{}}.List(context.Background())
	if err != nil || len(infos) == 0 || infos[0].Digest == "" {
		t.Fatalf("list %v %v", infos, err)
	}
	if _, err := (ChainSource{BuiltinSource{}}).Pack(context.Background(), "nope"); !errors.Is(err, ErrUnknownPack) {
		t.Fatalf("unknown pack err %v", err)
	}
}

func TestLegacyRunDecode(t *testing.T) {
	if _, err := DecodeRun([]byte(`{"id":"old","stages":[],"stageIndex":0}`)); !errors.Is(err, ErrLegacyRun) {
		t.Fatalf("legacy err %v", err)
	}
	if _, err := DecodeRun([]byte(`{"version":1}`)); !errors.Is(err, ErrLegacyRun) {
		t.Fatalf("v1 err %v", err)
	}
	if _, err := DecodeRun([]byte(`nope`)); err == nil || errors.Is(err, ErrLegacyRun) {
		t.Fatalf("garbage err %v", err)
	}
}

func TestLifecycle(t *testing.T) {
	r := newSoftwareRun(t, nil)
	it, _ := r.CreateItem("REQ", "Requirements", "", "", "", t0)
	h, err := r.Assign("po", []string{it.ID}, "write it", t0)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.StartHandoff(h.ID, t0); err != nil {
		t.Fatal(err)
	}
	e := r.Epoch
	if err := r.Pause(); err != nil || r.Status != RunPaused || r.Epoch != e+1 {
		t.Fatalf("pause %v %s", err, r.Status)
	}
	if r.Handoff(h.ID).Status != HandoffPending || r.Item(it.ID).Status != ItemAssigned || r.Roles["po"].Status != RoleIdle {
		t.Fatal("pause did not revert the running handoff")
	}
	if err := r.Pause(); !errors.Is(err, ErrInvalidTransition) {
		t.Fatal("double pause")
	}
	if err := r.Resume(); err != nil || r.Status != RunRunning {
		t.Fatal("resume")
	}
	if err := r.Interrupt(""); err != nil || r.Resume() != nil {
		t.Fatal("interrupt/resume")
	}
	if err := r.WaitUser(); err != nil || r.Status != RunWaitingUser || r.Wake() != nil {
		t.Fatal("wait/wake")
	}
	if err := r.Reopen(); !errors.Is(err, ErrInvalidTransition) {
		t.Fatal("reopen of a running run")
	}
	if err := r.Cancel(t0); err != nil || r.Status != RunCancelled || r.FinishedAt == nil {
		t.Fatal("cancel")
	}
	if err := r.Cancel(t0); !errors.Is(err, ErrInvalidTransition) {
		t.Fatal("double cancel")
	}
}

func TestDeliverAndReopen(t *testing.T) {
	r := newSoftwareRun(t, nil)
	runToApproved(t, r)
	if err := r.RequestDeliver("done"); err != nil {
		t.Fatal(err)
	}
	if err := r.MarkDelivered("https://x/pull/1", t0); err != nil {
		t.Fatal(err)
	}
	if r.Status != RunDelivered || !r.Prior["REQ"] || !r.Prior["CODE"] || r.PRURL == "" {
		t.Fatalf("delivered %+v", r)
	}
	e := r.Epoch
	if err := r.Reopen(); err != nil || r.Status != RunWaitingUser || r.Epoch != e+1 || r.FinishedAt != nil {
		t.Fatal("reopen")
	}
	r.Rest(t0)
	if r.Status != RunDelivered {
		t.Fatalf("rest with a closed board = %s", r.Status)
	}
	_ = r.Reopen()
	_ = r.Wake()
	_, _ = r.CreateItem("BUG", "Spaces accepted", "", "", "", t0)
	r.Rest(t0)
	if r.Status != RunWaitingUser {
		t.Fatalf("rest with open items = %s", r.Status)
	}
}
