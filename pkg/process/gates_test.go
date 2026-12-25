package process

import (
	"errors"
	"strings"
	"testing"
)

func reqDocs(text string) map[string]DocState {
	return map[string]DocState{"requirements.md": {Exists: true, Text: text}, "architecture.md": {Exists: true, Text: "arch"}}
}

// gatedReqDone runs a REQ to done and syncs gates with the given text.
func gatedReqDone(t *testing.T, text string) (*Run, string) {
	t.Helper()
	r := newGatedRun(t, nil)
	req := mk(t, r, "REQ", "", "")
	work(t, r, "po", []string{req}, done)
	r.SyncGates(reqDocs(text), t0)
	return r, req
}

func TestGateRaisedWhenRequirementsDone(t *testing.T) {
	r, req := gatedReqDone(t, "v1")
	gs := r.PendingGates()
	if len(gs) != 1 || gs[0].ID != "G-1" || gs[0].Spec != "requirements" || gs[0].Item != req {
		t.Fatalf("gates %+v", r.Gates)
	}
	d := gs[0].Docs[0]
	if d.Path != "docs/coupon/requirements.md" || d.Hash != HashDoc("v1") || d.Text != "v1" || !d.Exists {
		t.Fatalf("doc %+v", d)
	}
	if !hasNotice(r, "G-1: docs/coupon/requirements.md wait for the user's approval") || !hasNotice(r, "not an approval") {
		t.Fatalf("notices %v", r.Notices)
	}
	// Syncing the same text again raises nothing new.
	if ids := r.SyncGates(reqDocs("v1"), t0); len(ids) != 0 || len(r.Gates) != 1 {
		t.Fatalf("raised again %v", ids)
	}
}

func TestGateBlocksCodeAssignAndStart(t *testing.T) {
	r := newGatedRun(t, nil)
	req := mk(t, r, "REQ", "", "")
	code := mk(t, r, "CODE", "", "")
	work(t, r, "po", []string{req}, done)
	// Assigned before the gate is raised (no gate yet; the REQ is done but
	// not synced): blocked anyway because the requirements are unapproved.
	if _, err := r.Assign("dev", []string{code}, "go", t0); err == nil {
		t.Fatal("assign before approval allowed")
	}
	r.SyncGates(reqDocs("v1"), t0)
	_, err := r.Assign("dev", []string{code}, "go", t0)
	var rerr *RuleError
	if !errors.As(err, &rerr) || rerr.Rule != "gates[0].requirements" || !strings.Contains(rerr.Reason, "G-1 is waiting for the user's approval") {
		t.Fatalf("assign err %v", err)
	}
	// A handoff queued before the gate does not start while it is open.
	r.GatesOff = true
	h, err := r.Assign("dev", []string{code}, "go", t0)
	if err != nil {
		t.Fatal(err)
	}
	r.GatesOff = false
	if err := r.StartHandoff(h.ID, t0); !errors.As(err, &rerr) || rerr.Rule != "gates[0].requirements" {
		t.Fatalf("start err %v", err)
	}
}

func TestGateNeverBlocksClarification(t *testing.T) {
	r, req := gatedReqDone(t, "v1")
	clar, err := r.CreateItem("CLAR", "Guests?", "", "po", req, t0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Assign("po", []string{clar.ID}, "answer", t0); err != nil {
		t.Fatalf("clarification blocked: %v", err)
	}
	// The phases after the requirements are held back while the gate is open.
	for kind, role := range map[KindID]RoleID{"ARCH": "architect", "UX": "ux"} {
		id := mk(t, r, kind, "", "")
		_, err := r.Assign(role, []string{id}, "go", t0)
		var rerr *RuleError
		if !errors.As(err, &rerr) || rerr.Rule != "gates[0].requirements" {
			t.Fatalf("%s assign while G-1 is open: %v", kind, err)
		}
	}
}

func TestGateApproveReleases(t *testing.T) {
	r, _ := gatedReqDone(t, "v1")
	code := mk(t, r, "CODE", "", "")
	_ = r.WaitUser()
	if err := r.DecideGate("G-1", true, "", "u1", t0); err != nil {
		t.Fatal(err)
	}
	g := r.Gate("G-1")
	if g.Status != GateApproved || g.DecidedBy != "u1" || g.Docs[0].Text != "" || r.Status != RunRunning {
		t.Fatalf("gate %+v status %s", g, r.Status)
	}
	if a := r.Approvals["requirements"]; a == nil || a.Gate != "G-1" || a.Docs[0].Text != "v1" {
		t.Fatalf("approval %+v", a)
	}
	if _, err := r.Assign("dev", []string{code}, "go", t0); err != nil {
		t.Fatalf("assign after approval: %v", err)
	}
	if err := r.DecideGate("G-1", true, "", "u1", t0); !errors.Is(err, ErrGateDecided) {
		t.Fatalf("second decision %v", err)
	}
	if err := r.DecideGate("G-9", true, "", "u1", t0); !errors.Is(err, ErrUnknownGate) {
		t.Fatalf("unknown %v", err)
	}
	if !hasNotice(r, "G-1 (Requirements) was approved by the user") {
		t.Fatalf("notices %v", r.Notices)
	}
}

func TestGateUnchangedDocRaisesNothing(t *testing.T) {
	r, _ := gatedReqDone(t, "v1")
	_ = r.DecideGate("G-1", true, "", "u1", t0)
	if ids := r.SyncGates(reqDocs("v1"), t0); len(ids) != 0 {
		t.Fatalf("unchanged doc raised %v", ids)
	}
}

func TestGateChangedDocRaisesNew(t *testing.T) {
	r, _ := gatedReqDone(t, "v1")
	code := mk(t, r, "CODE", "", "")
	_ = r.DecideGate("G-1", true, "", "u1", t0)
	ids := r.SyncGates(reqDocs("v2"), t0)
	if len(ids) != 1 || ids[0] != "G-2" || r.Gate("G-2").Docs[0].Hash == r.Approvals["requirements"].Docs[0].Hash {
		t.Fatalf("raised %v gates %+v", ids, r.Gates)
	}
	if r.Approvals["requirements"].Gate != "G-1" {
		t.Fatal("approval replaced before a decision")
	}
	if _, err := r.Assign("dev", []string{code}, "go", t0); err == nil {
		t.Fatal("assign allowed while the changed document waits")
	}
}

func TestGateSupersedesPending(t *testing.T) {
	r, _ := gatedReqDone(t, "v1")
	r.SyncGates(reqDocs("v1b"), t0)
	if r.Gate("G-1").Status != GateSuperseded || r.Gate("G-2").Status != GatePending || len(r.PendingGates()) != 1 {
		t.Fatalf("gates %+v", r.Gates)
	}
	if err := r.DecideGate("G-1", true, "", "u1", t0); !errors.Is(err, ErrGateDecided) {
		t.Fatalf("decide superseded %v", err)
	}
}

func TestGateRequestChanges(t *testing.T) {
	r, req := gatedReqDone(t, "v1")
	_ = r.WaitUser()
	if err := r.DecideGate("G-1", false, "  ", "u1", t0); !errors.Is(err, ErrFeedbackRequired) {
		t.Fatalf("empty feedback %v", err)
	}
	if err := r.DecideGate("G-1", false, "Add guest checkout", "u1", t0); err != nil {
		t.Fatal(err)
	}
	if r.Status != RunRunning || r.Item(req).Status != ItemAssigned || r.Gate("G-1").Feedback != "Add guest checkout" {
		t.Fatalf("status %s item %s", r.Status, r.Item(req).Status)
	}
	h := r.PendingHandoffs()
	if len(h) != 1 || h[0].Role != "po" || h[0].Gate != "G-1" || h[0].GateFeedback != "Add guest checkout" || h[0].Items[0] != req {
		t.Fatalf("handoffs %+v", r.Handoffs)
	}
	if !hasNotice(r, "Product Owner revises docs/coupon/requirements.md") {
		t.Fatalf("notices %v", r.Notices)
	}
	// The revision runs (the gated kind is never blocked) and its report
	// raises the next gate.
	if err := r.StartHandoff(h[0].ID, t0); err != nil {
		t.Fatalf("revision blocked: %v", err)
	}
	if r.Handoff(h[0].ID).GateFeedback != "Add guest checkout" {
		t.Fatal("start dropped the feedback")
	}
	if _, err := r.ApplyReport(h[0].ID, done, t0); err != nil {
		t.Fatal(err)
	}
	if r.Handoff(h[0].ID).GateFeedback != "" {
		t.Fatal("feedback kept after the report")
	}
	if ids := r.SyncGates(reqDocs("v2"), t0); len(ids) != 1 || ids[0] != "G-2" {
		t.Fatalf("raised %v", ids)
	}
}

func TestRiskGate(t *testing.T) {
	r, _ := gatedReqDone(t, "v1")
	_ = r.DecideGate("G-1", true, "", "u1", t0)
	code := mk(t, r, "CODE", "", "")
	arch := mk(t, r, "ARCH", "", "")
	_, err := r.Assign("dev", []string{code}, "go", t0)
	if err == nil || !strings.Contains(err.Error(), "must finish first (it reports the risk)") {
		t.Fatalf("open ARCH: %v", err)
	}
	work(t, r, "architect", []string{arch}, Report{Status: ReportDone, Summary: "ok", Risk: RiskLow})
	if ids := r.SyncGates(reqDocs("v1"), t0); len(ids) != 0 {
		t.Fatalf("low risk raised %v", ids)
	}
	if _, err := r.Assign("dev", []string{code}, "go", t0); err != nil {
		t.Fatalf("low risk blocked: %v", err)
	}

	r2, _ := gatedReqDone(t, "v1")
	_ = r2.DecideGate("G-1", true, "", "u1", t0)
	arch2 := mk(t, r2, "ARCH", "", "")
	code2 := mk(t, r2, "CODE", "", "")
	work(t, r2, "architect", []string{arch2}, Report{Status: ReportDone, Summary: "migration", Risk: RiskMedium})
	if r2.Risk != RiskMedium {
		t.Fatalf("risk %s", r2.Risk)
	}
	ids := r2.SyncGates(reqDocs("v1"), t0)
	if len(ids) != 1 || r2.Gate(ids[0]).Spec != "architecture" || r2.Gate(ids[0]).Approver != "tech-lead" {
		t.Fatalf("raised %v %+v", ids, r2.Gates)
	}
	if _, err := r2.Assign("dev", []string{code2}, "go", t0); err == nil || !strings.Contains(err.Error(), "risky design") {
		t.Fatalf("risky design not gated: %v", err)
	}
	// A lower risk reported by another item never lowers the run's risk.
	arch3 := mk(t, r2, "ARCH", "", "")
	work(t, r2, "architect", []string{arch3}, Report{Status: ReportDone, Summary: "small", Risk: RiskLow})
	if r2.Risk != RiskMedium {
		t.Fatal("risk lowered")
	}
}

func TestGatesOff(t *testing.T) {
	r := newSoftwareRun(t, nil)
	req := mk(t, r, "REQ", "", "")
	code := mk(t, r, "CODE", "", "")
	work(t, r, "po", []string{req}, done)
	if ids := r.SyncGates(reqDocs("v1"), t0); len(ids) != 0 {
		t.Fatal("gates raised while off")
	}
	if _, err := r.Assign("dev", []string{code}, "go", t0); err != nil {
		t.Fatalf("blocked while off: %v", err)
	}
}

func TestDeliverWaitsForGates(t *testing.T) {
	r := newGatedRun(t, nil)
	r.GatesOff = true
	code, _ := runToApproved(t, r)
	_ = code
	r.GatesOff = false
	r.SyncGates(reqDocs("v1"), t0)
	rerr := CheckDeliver(r)
	if rerr == nil || rerr.Rule != "gates[0].requirements" || !strings.Contains(rerr.Reason, "delivery waits for approval") {
		t.Fatalf("deliver %v", rerr)
	}
	_ = r.DecideGate("G-1", true, "", "u1", t0)
	if rerr := CheckDeliver(r); rerr != nil {
		t.Fatalf("deliver after approval: %v", rerr)
	}
}

func TestReportRiskValidation(t *testing.T) {
	r := newGatedRun(t, nil)
	req := mk(t, r, "REQ", "", "")
	h, _ := r.Assign("po", []string{req}, "go", t0)
	_ = r.StartHandoff(h.ID, t0)
	if err := r.SubmitReport(h.ID, 1, Report{Status: ReportDone, Summary: "x", Risk: "huge"}); err == nil || !strings.Contains(err.Error(), "risk must be") {
		t.Fatalf("bad risk accepted: %v", err)
	}
}

// A revision that reports a lower risk lifts the risk gate (the latest
// report of the gated kind counts, not the run's highest).
func TestRiskGateLiftedByRevision(t *testing.T) {
	r, _ := gatedReqDone(t, "v1")
	_ = r.DecideGate("G-1", true, "", "u1", t0)
	arch := mk(t, r, "ARCH", "", "")
	code := mk(t, r, "CODE", "", "")
	work(t, r, "architect", []string{arch}, Report{Status: ReportDone, Summary: "migration", Risk: RiskMedium})
	ids := r.SyncGates(reqDocs("v1"), t0)
	if len(ids) != 1 {
		t.Fatalf("raised %v", ids)
	}
	if err := r.DecideGate(ids[0], false, "Avoid the migration", "u1", t0); err != nil {
		t.Fatal(err)
	}
	h := r.PendingHandoffs()
	if len(h) != 1 || h[0].Role != "architect" {
		t.Fatalf("handoffs %+v", h)
	}
	if err := r.StartHandoff(h[0].ID, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ApplyReport(h[0].ID, Report{Status: ReportDone, Summary: "no migration", Risk: RiskLow}, t0); err != nil {
		t.Fatal(err)
	}
	if ids := r.SyncGates(reqDocs("v1"), t0); len(ids) != 0 {
		t.Fatalf("low-risk revision raised %v", ids)
	}
	if _, err := r.Assign("dev", []string{code}, "go", t0); err != nil {
		t.Fatalf("low-risk revision still gated: %v", err)
	}
	if r.Risk != RiskMedium {
		t.Fatalf("run risk %s (the highest reported stays visible)", r.Risk)
	}
}

// A pending risk gate whose risk is gone is superseded instead of waiting.
func TestRiskGatePendingSupersededWhenNoLongerNeeded(t *testing.T) {
	r, _ := gatedReqDone(t, "v1")
	_ = r.DecideGate("G-1", true, "", "u1", t0)
	arch := mk(t, r, "ARCH", "", "")
	work(t, r, "architect", []string{arch}, Report{Status: ReportDone, Summary: "migration", Risk: RiskMedium})
	ids := r.SyncGates(reqDocs("v1"), t0)
	r.Item(arch).Risk = RiskLow
	r.SyncGates(reqDocs("v1"), t0)
	if g := r.Gate(ids[0]); g.Status != GateSuperseded || len(r.PendingGates()) != 0 || !hasNotice(r, "no longer needs approval") {
		t.Fatalf("gate %+v", g)
	}
}

// A report applied on recovery finishes the REQ without the driver having
// read the documents: the run asks for a sync, which raises the gate.
func TestRecoveredReportNeedsGateSync(t *testing.T) {
	r := newGatedRun(t, nil)
	req := mk(t, r, "REQ", "", "")
	code := mk(t, r, "CODE", "", "")
	h, _ := r.Assign("po", []string{req}, "go", t0)
	_ = r.StartHandoff(h.ID, t0)
	if err := r.SubmitReport(h.ID, 1, done); err != nil {
		t.Fatal(err)
	}
	if rep := r.Recover(t0); len(rep.Applied) != 1 || r.Item(req).Status != ItemDone {
		t.Fatalf("recover %+v item %+v", rep, r.Item(req))
	}
	if !r.GateSyncDue || !r.GateSyncNeeded() || len(r.Gates) != 0 {
		t.Fatalf("sync due %v needed %v gates %+v", r.GateSyncDue, r.GateSyncNeeded(), r.Gates)
	}
	if ids := r.SyncGates(reqDocs("v1"), t0); len(ids) != 1 || r.GateSyncDue || r.GateSyncNeeded() {
		t.Fatalf("after sync: ids %v due %v needed %v", ids, r.GateSyncDue, r.GateSyncNeeded())
	}
	if _, err := r.Assign("dev", []string{code}, "go", t0); err == nil || !strings.Contains(err.Error(), "waiting for the user's approval") {
		t.Fatalf("assign %v", err)
	}
}

// A gate that applies with neither a pending gate nor an approval (a sync
// was missed for any reason) is reported as needing a sync.
func TestGateSyncNeededWhenGateMissing(t *testing.T) {
	r := newGatedRun(t, nil)
	req := mk(t, r, "REQ", "", "")
	work(t, r, "po", []string{req}, done)
	if !r.GateSyncNeeded() {
		t.Fatal("missing gate not detected")
	}
	r.SyncGates(reqDocs("v1"), t0)
	_ = r.DecideGate("G-1", true, "", "u1", t0)
	if r.GateSyncNeeded() {
		t.Fatal("sync needed after approval")
	}
}

// Requesting changes while the owner is already revising the document is
// refused: the revised version raises its own gate.
func TestGateRequestChangesWhileRevising(t *testing.T) {
	r, req := gatedReqDone(t, "v1")
	r.Item(req).Status = ItemAssigned
	if err := r.DecideGate("G-1", false, "x", "u1", t0); !errors.Is(err, ErrGateItemBusy) {
		t.Fatalf("err %v", err)
	}
	if r.Gate("G-1").Status != GatePending {
		t.Fatal("gate decided")
	}
}

// A document longer than the snapshot: the hash covers the whole file
// (given by the reader) and the snapshot is marked truncated.
func TestGateLargeDocument(t *testing.T) {
	r := newGatedRun(t, nil)
	req := mk(t, r, "REQ", "", "")
	work(t, r, "po", []string{req}, done)
	head := strings.Repeat("x", GateSnapshotMax+10)
	r.SyncGates(map[string]DocState{"requirements.md": {Exists: true, Text: head, Hash: "aaaaaaaaaaaaaaaa", Size: 200 << 10}}, t0)
	d := r.Gate("G-1").Docs[0]
	if d.Hash != "aaaaaaaaaaaaaaaa" || !d.Truncated || d.Size != 200<<10 || len(d.Text) != GateSnapshotMax {
		t.Fatalf("doc %+v", GateDoc{Name: d.Name, Hash: d.Hash, Size: d.Size, Truncated: d.Truncated})
	}
	_ = r.DecideGate("G-1", true, "", "u1", t0)
	// Same head, different tail (a different whole-file hash) raises G-2.
	if ids := r.SyncGates(map[string]DocState{"requirements.md": {Exists: true, Text: head, Hash: "bbbbbbbbbbbbbbbb", Size: 200 << 10}}, t0); len(ids) != 1 {
		t.Fatalf("tail change raised %v", ids)
	}
}
