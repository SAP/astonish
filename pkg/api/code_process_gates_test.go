package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/process"
)

// gatesTestScript plays the gate flow: requirements → G-1; the user's
// request changes re-runs the PO (on_changes writes v2 → G-2); after
// approval an unchanged clarification raises nothing, a changing one (v3)
// raises G-3; after its approval the run delivers.
const gatesTestScript = `[
 {"op":"create","label":"req","kind":"REQ","title":"Requirements"},
 {"op":"assign","role":"po","items":["req"],"text":"Write them.","report":{"status":"done","summary":"v1"}},
 {"op":"wait"},
 {"op":"create","label":"code","kind":"CODE","title":"Implement"},
 {"op":"expect_refusal","role":"dev","items":["code"],"expect":"approved by the user before"},
 {"op":"wait_gates"},
 {"op":"on_changes","items":["req"],"report":{"status":"done","summary":"v2"},"writes":{"requirements.md":"# Requirements v2\nGuest checkout.\n"}},
 {"op":"assign","role":"dev","items":["code"],"text":"Go.","report":{"status":"blocked","summary":"q","questions":[{"topic":"po","text":"Guest checkout?"}]}},
 {"op":"wait"},
 {"op":"assign","role":"po","items":["CLAR-1"],"text":"Answer.","report":{"status":"done","summary":"Yes"}},
 {"op":"wait"},
 {"op":"assign","role":"dev","items":["code"],"text":"Go.","report":{"status":"blocked","summary":"q","questions":[{"topic":"po","text":"Max coupon value?"}]}},
 {"op":"wait"},
 {"op":"assign","role":"po","items":["CLAR-2"],"text":"Answer.","report":{"status":"done","summary":"50"},"writes":{"requirements.md":"# Requirements v3\nGuest checkout.\nMax 50.\n"}},
 {"op":"wait"},
 {"op":"wait_gates"},
 {"op":"assign","role":"dev","items":["code"],"text":"Go.","report":{"status":"done","summary":"Implemented."}},
 {"op":"wait"},
 {"op":"create","label":"rev","kind":"REV","title":"Review","parent":"code"},
 {"op":"assign","role":"qa","items":["rev"],"text":"Review.","report":{"status":"done","summary":"ok","verdict":"approved"}},
 {"op":"wait"},
 {"op":"deliver","text":"done"}
]`

func decide(t *testing.T, ps *memCodeProjects, gid, decision, feedback string) (int, string) {
	t.Helper()
	_, code, msg := codeDecideGateRequest(context.Background(), ps, "s1", gid,
		strings.NewReader(`{"decision":"`+decision+`","feedback":"`+feedback+`"}`), "u1")
	return code, msg
}

func TestDriverGatesFullFlow(t *testing.T) {
	env, f, ps := newProcessTestEnv(t)
	seedGatedRun(t, ps, softwarePack(t), "Add a coupon field", true, []byte(gatesTestScript))

	// Requirements written → G-1; Code refused; the driver rests quietly.
	env.drive(context.Background())
	run, _ := loadRun(t, ps)
	if run.Status != process.RunWaitingUser || len(run.PendingGates()) != 1 || run.PendingGates()[0].ID != "G-1" {
		t.Fatalf("status %s gates %+v err %q", run.Status, run.Gates, run.Error)
	}
	refused := false
	for _, r := range run.Refusals {
		refused = refused || r.Rule == "gates[0].requirements"
	}
	if !refused {
		t.Fatalf("refusals %+v", run.Refusals)
	}
	for _, n := range run.Notices {
		if strings.Contains(n, "cannot start") {
			t.Fatalf("stuck notice while a gate waits: %q", n)
		}
	}
	if sum := codeSessionProcessSummary(context.Background(), ps, "s1"); sum == nil || sum.Gates != 1 {
		t.Fatalf("summary %+v", sum)
	}
	detail := codeGateDetail(run, run.Gate("G-1"))
	if detail.Documents[0].Path != "docs/coupon/requirements.md" || !strings.Contains(detail.Documents[0].Text, "Add a coupon field") ||
		detail.Documents[0].ApprovedText != "" || !detail.Gate.Documents[0].New {
		t.Fatalf("detail %+v", detail)
	}

	// Bad requests.
	if code, _ := decide(t, ps, "G-1", "maybe", ""); code != http.StatusBadRequest {
		t.Fatalf("bad decision %d", code)
	}
	if code, _ := decide(t, ps, "G-1", "request_changes", ""); code != http.StatusBadRequest {
		t.Fatalf("no feedback %d", code)
	}
	if code, _ := decide(t, ps, "G-9", "approve", ""); code != http.StatusNotFound {
		t.Fatalf("unknown gate %d", code)
	}

	// Request changes → the PO re-runs with the feedback → G-2.
	if code, msg := decide(t, ps, "G-1", "request_changes", "Add guest checkout"); code != http.StatusOK {
		t.Fatalf("request changes %d %s", code, msg)
	}
	if code, _ := decide(t, ps, "G-1", "approve", ""); code != http.StatusConflict {
		t.Fatalf("second decision %d", code)
	}
	env.drive(context.Background())
	run, _ = loadRun(t, ps)
	if g := run.Gate("G-2"); g == nil || g.Status != process.GatePending || run.Status != process.RunWaitingUser {
		t.Fatalf("after changes: status %s gates %+v err %q", run.Status, run.Gates, run.Error)
	}
	poMsgs := strings.Join(f.messages["s1-po"], "\n")
	if !strings.Contains(poMsgs, "**Changes requested by the user (gate G-1):** Add guest checkout") {
		t.Fatalf("po messages %s", poMsgs)
	}
	if run.Handoff(run.Handoffs[len(run.Handoffs)-1].ID).GateFeedback != "" {
		t.Fatal("feedback kept after the turn")
	}

	// Approve G-2 → the Developer works; an unchanged answer raises nothing;
	// a changing one raises G-3.
	if code, msg := decide(t, ps, "G-2", "approve", ""); code != http.StatusOK {
		t.Fatalf("approve %d %s", code, msg)
	}
	env.drive(context.Background())
	run, _ = loadRun(t, ps)
	if run.Item("CLAR-1") == nil || run.Item("CLAR-1").Status != process.ItemDone {
		t.Fatalf("CLAR-1 %+v err %q", run.Item("CLAR-1"), run.Error)
	}
	g3 := run.Gate("G-3")
	if g3 == nil || g3.Status != process.GatePending || len(run.Gates) != 3 || !codeGateView(run, g3).Documents[0].Changed {
		t.Fatalf("gates %+v status %s err %q", run.Gates, run.Status, run.Error)
	}
	d3 := codeGateDetail(run, g3)
	if !strings.Contains(d3.Documents[0].ApprovedText, "v2") || !strings.Contains(d3.Documents[0].Text, "v3") {
		t.Fatalf("G-3 detail %+v", d3.Documents)
	}

	// Approve G-3 → delivered.
	if code, msg := decide(t, ps, "G-3", "approve", ""); code != http.StatusOK {
		t.Fatalf("approve G-3 %d %s", code, msg)
	}
	env.drive(context.Background())
	run, _ = loadRun(t, ps)
	if run.Status != process.RunDelivered {
		t.Fatalf("status %s err %q gates %+v", run.Status, run.Error, run.Gates)
	}
	st := codeStatusResult(run, nil)
	if gs, _ := st["gates"].([]map[string]any); len(gs) != 3 {
		t.Fatalf("status gates %+v", st["gates"])
	}
}

func TestRoleReportRiskRaisesArchitectureGate(t *testing.T) {
	_, _, ps := newProcessTestEnv(t)
	seedGatedRun(t, ps, softwarePack(t), "x", false, nil)
	_, _, _ = codeUpdateRun(context.Background(), ps, "s1", func(run *process.Run) (bool, error) {
		arch, _ := run.CreateItem("ARCH", "a", "", "", "", run.StartedAt)
		h, err := run.Assign("architect", []string{arch.ID}, "go", run.StartedAt)
		if err != nil {
			return false, err
		}
		_ = run.StartHandoff(h.ID, run.StartedAt)
		rep := CodeRoleReportArgs{Status: "done", Summary: "migration", Risk: "medium"}.report()
		if _, err := run.ApplyReport(h.ID, rep, run.StartedAt); err != nil {
			return false, err
		}
		run.SyncGates(map[string]process.DocState{"architecture.md": {Exists: true, Text: "a"}}, run.StartedAt)
		return true, nil
	})
	run, _ := loadRun(t, ps)
	if run.Risk != process.RiskMedium || len(run.PendingGates()) != 1 || run.PendingGates()[0].Spec != "architecture" {
		t.Fatalf("risk %s gates %+v", run.Risk, run.Gates)
	}
	if st := codeStatusResult(run, nil); st["risk"] != process.RiskMedium || st["pendingGates"] != 1 {
		t.Fatalf("status %+v", st)
	}
}

func TestStartGatesOffRequiresScripted(t *testing.T) {
	if err := codeCheckGatesOption("off", false); err == nil || !strings.Contains(err.Error(), "requires a scripted run") {
		t.Fatalf("off unscripted: %v", err)
	}
	if err := codeCheckGatesOption("maybe", true); err == nil {
		t.Fatal("bad value accepted")
	}
	if codeCheckGatesOption("off", true) != nil || codeCheckGatesOption("", false) != nil {
		t.Fatal("valid values refused")
	}
	// Scripted runs themselves need test routes.
	t.Setenv("ASTONISH_CODE_TEST_ROUTES", "")
	if _, err := codeProcessScripted(true); err == nil {
		t.Fatal("scripted without test routes")
	}
}

// seedSubmittedReq leaves the PO's REQ report saved but not applied, as a
// daemon killed between role_report and the end of the handoff does.
func seedSubmittedReq(t *testing.T, ps *memCodeProjects) {
	t.Helper()
	seedGatedRun(t, ps, softwarePack(t), "Add a coupon field", false, nil)
	_, _, err := codeUpdateRun(context.Background(), ps, "s1", func(run *process.Run) (bool, error) {
		req, err := run.CreateItem("REQ", "Requirements", "", "", "", run.StartedAt)
		if err != nil {
			return false, err
		}
		h, err := run.Assign("po", []string{req.ID}, "write", run.StartedAt)
		if err != nil {
			return false, err
		}
		if err := run.StartHandoff(h.ID, run.StartedAt); err != nil {
			return false, err
		}
		run.OrchPending = false
		return true, run.SubmitReport(h.ID, 1, process.Report{Status: process.ReportDone, Summary: "written"})
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A REQ report applied by restart recovery still raises the gate: the
// driver syncs the gates before it starts more work.
func TestRecoveredReportRaisesGate(t *testing.T) {
	env, f, ps := newProcessTestEnv(t)
	f.files["docs/coupon/requirements.md"] = "# Requirements\n"
	seedSubmittedReq(t, ps)
	env.drive(context.Background())
	run, _ := loadRun(t, ps)
	if g := run.Gate("G-1"); g == nil || g.Status != process.GatePending || run.GateSyncDue {
		t.Fatalf("gates %+v due %v status %s err %q", run.Gates, run.GateSyncDue, run.Status, run.Error)
	}
}

// A failed document read raises no gate for a "missing" document: the
// sync stays due, and the next pass with a working read raises the gate.
func TestGateDocReadFailureRetries(t *testing.T) {
	env, _, ps := newProcessTestEnv(t)
	fail := true
	env.readDoc = func(_ context.Context, rel string) (process.DocState, error) {
		if fail {
			return process.DocState{}, errors.New("exec timeout")
		}
		return process.DocState{Exists: true, Text: "# R\n"}, nil
	}
	seedSubmittedReq(t, ps)
	env.drive(context.Background())
	run, _ := loadRun(t, ps)
	if len(run.Gates) != 0 || !run.GateSyncDue {
		t.Fatalf("gates %+v due %v", run.Gates, run.GateSyncDue)
	}
	if err := process.CheckGates(run, []*process.Item{{ID: "CODE-1", Kind: "CODE"}}); err == nil {
		t.Fatal("code allowed with an unsynced gate")
	}
	fail = false
	_, _, _ = codeUpdateRun(context.Background(), ps, "s1", func(r *process.Run) (bool, error) { return r.Wake() == nil, nil })
	env.drive(context.Background())
	run, _ = loadRun(t, ps)
	if g := run.Gate("G-1"); g == nil || g.Status != process.GatePending || !g.Docs[0].Exists || run.GateSyncDue {
		t.Fatalf("gates %+v due %v status %s", run.Gates, run.GateSyncDue, run.Status)
	}
}

func TestCodeParseDocRead(t *testing.T) {
	st, err := codeParseDocRead("70000 0123456789ABCDEFfff  \n# head\n")
	if err != nil || !st.Exists || st.Size != 70000 || st.Hash != "0123456789abcdef" || st.Text != "# head\n" {
		t.Fatalf("%+v %v", st, err)
	}
	for _, bad := range []string{"", "no newline", "x y\n", "12 short\n"} {
		if _, err := codeParseDocRead(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestGateDecideFeedbackLimits(t *testing.T) {
	_, _, ps := newProcessTestEnv(t)
	seedGatedRun(t, ps, softwarePack(t), "x", false, nil)
	// 4000 four-byte characters fit the body cap and get the length check.
	long := strings.Repeat("😀", codeProcessGateFeedbackMax+1)
	_, code, msg := codeDecideGateRequest(context.Background(), ps, "s1", "G-1",
		http.MaxBytesReader(nil, io.NopCloser(strings.NewReader(`{"decision":"request_changes","feedback":"`+long+`"}`)), codeProcessGateBodyMax), "u1")
	if code != http.StatusBadRequest || !strings.Contains(msg, "too long") {
		t.Fatalf("%d %s", code, msg)
	}
}
