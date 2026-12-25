package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/process"
)

func TestOrchestratorToolRefusalIsToolError(t *testing.T) {
	_, _, ps := newProcessTestEnv(t)
	seedRun(t, ps, softwarePack(t), "x", nil, false, nil)
	created, err := codeOpCreateItems(context.Background(), ps, "s1", []CodeProcessItemArg{{Kind: "CODE", Title: "Implement"}})
	if err != nil || len(created) != 1 || created[0].ID != "CODE-1" {
		t.Fatalf("create %v %v", created, err)
	}
	h, refusal, err := codeOpAssign(context.Background(), ps, "s1", "dev", []string{"CODE-1"}, "go")
	if err != nil || h != nil || refusal == nil || refusal.Rule != "rules[0].requires" {
		t.Fatalf("assign %v %+v %v", h, refusal, err)
	}
	res := codeRefusalResult(refusal)
	if res["ok"] != false || !strings.Contains(res["reason"].(string), "No development work without a requirement") {
		t.Fatalf("result %+v", res)
	}
	run, _ := loadRun(t, ps)
	if run.LastRefusal == nil || len(run.Refusals) != 1 || run.Item("CODE-1").Status != process.ItemOpen {
		t.Fatalf("refusal not recorded: %+v", run.LastRefusal)
	}
	if _, err := codeOpCreateItems(context.Background(), ps, "s1", []CodeProcessItemArg{{Kind: "NOPE", Title: "x"}}); err == nil || !strings.Contains(err.Error(), `items[0]: unknown kind "NOPE"`) {
		t.Fatalf("bad kind %v", err)
	}
	refusal, err = codeOpDeliver(context.Background(), ps, "s1", "x")
	if err != nil || refusal == nil || !strings.Contains(refusal.Reason, "nothing to deliver") {
		t.Fatalf("deliver %+v %v", refusal, err)
	}
	status := codeStatusResult(run, nil)
	if status["deliverBlockedBy"] == nil || len(status["items"].([]map[string]any)) != 1 {
		t.Fatalf("status %+v", status)
	}
	_, _, _ = codeUpdateRun(context.Background(), ps, "s1", func(r *process.Run) (bool, error) { return r.Cancel(time.Now()) == nil, nil })
	if _, err := codeOpCreateItems(context.Background(), ps, "s1", []CodeProcessItemArg{{Kind: "REQ", Title: "x"}}); err == nil {
		t.Fatal("created on a closed run")
	}
}

func TestToolDescriptionsListPackRoles(t *testing.T) {
	_, _, ps := newProcessTestEnv(t)
	p := twoRolePack(t)
	ts := codeOrchestratorTools(ps, "s1", p)
	var assign, create string
	for _, tl := range ts {
		switch tl.Name() {
		case "process_assign":
			assign = tl.Description()
		case "process_create_items":
			create = tl.Description()
		}
	}
	if !strings.Contains(assign, "writer (Writer)") || !strings.Contains(assign, "reviewer (Reviewer)") || strings.Contains(assign, "Developer") {
		t.Fatalf("assign description %q", assign)
	}
	if !strings.Contains(create, "DRAFT (Draft, owner writer)") || !strings.Contains(create, "NOTE (Note, needs an owner)") {
		t.Fatalf("create description %q", create)
	}
}

func TestRoleReportTopicMustBePackRole(t *testing.T) {
	_, _, ps := newProcessTestEnv(t)
	seedRun(t, ps, softwarePack(t), "x", nil, false, nil)
	var hid string
	_, _, _ = codeUpdateRun(context.Background(), ps, "s1", func(run *process.Run) (bool, error) {
		run.Prior["REQ"] = true
		it, _ := run.CreateItem("CODE", "c", "", "", "", time.Now())
		h, err := run.Assign("dev", []string{it.ID}, "go", time.Now())
		if err != nil {
			return false, err
		}
		hid = h.ID
		return true, run.StartHandoff(h.ID, time.Now())
	})
	tr := codeTurnRole{Main: "s1", Role: "dev", Handoff: hid, Attempt: 1}
	submit := func(a CodeRoleReportArgs) error {
		_, _, err := codeUpdateRun(context.Background(), ps, tr.Main, func(run *process.Run) (bool, error) {
			return true, run.SubmitReport(tr.Handoff, tr.Attempt, a.report())
		})
		return err
	}
	if err := submit(CodeRoleReportArgs{Status: "blocked", Summary: "?", Questions: []process.Question{{Topic: "boss", Text: "?"}}}); err == nil || !strings.Contains(err.Error(), `unknown role "boss"`) {
		t.Fatalf("bad topic %v", err)
	}
	if err := submit(CodeRoleReportArgs{Status: "blocked", Summary: "?", Questions: []process.Question{{Topic: "po", Text: "Stack?"}}}); err != nil {
		t.Fatal(err)
	}
	if codeRoleReportTool(ps, tr) == nil {
		t.Fatal("no role_report tool")
	}
}

func TestRoleModelOverride(t *testing.T) {
	env, f, ps := newProcessTestEnv(t)
	p := softwarePack(t)
	p.Role("qa").Model = "small-model"
	seedRun(t, ps, p, "x", nil, false, nil)
	_, _, _ = codeUpdateRun(context.Background(), ps, "s1", func(run *process.Run) (bool, error) {
		run.OrchPending = false
		run.Prior["REQ"] = true
		code, _ := run.CreateItem("CODE", "c", "", "", "", time.Now())
		rev, _ := run.CreateItem("REV", "r", "", "", code.ID, time.Now())
		_, err := run.Assign("qa", []string{rev.ID}, "go", time.Now())
		return err == nil, err
	})
	env.drive(context.Background())
	if len(f.specs) == 0 || f.specs[0].Model != "small-model" || codeTurnRequest(f.specs[0]).Model != "small-model" {
		t.Fatalf("specs %+v", f.specs)
	}
}

func TestCancelItemsTool(t *testing.T) {
	_, _, ps := newProcessTestEnv(t)
	seedRun(t, ps, softwarePack(t), "x", nil, false, nil)
	created, err := codeOpCreateItems(context.Background(), ps, "s1", []CodeProcessItemArg{{Kind: "REQ", Title: "r"}, {Kind: "REV", Title: "dup review"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := codeOpCancelItems(context.Background(), ps, "s1", []string{created[1].ID}, " "); err == nil {
		t.Fatal("cancel without a reason accepted")
	}
	got, refused, err := codeOpCancelItems(context.Background(), ps, "s1", []string{created[1].ID}, "duplicate of an earlier review")
	if err != nil || refused != "" || len(got) != 1 || got[0] != created[1].ID {
		t.Fatalf("cancel %v %q %v", got, refused, err)
	}
	// An item being worked on is refused.
	_, _, _ = codeUpdateRun(context.Background(), ps, "s1", func(run *process.Run) (bool, error) {
		h, err := run.Assign("po", []string{created[0].ID}, "go", time.Now())
		if err != nil {
			return false, err
		}
		return true, run.StartHandoff(h.ID, time.Now())
	})
	if _, refused, err := codeOpCancelItems(context.Background(), ps, "s1", []string{created[0].ID}, "no longer needed"); err != nil || !strings.Contains(refused, "is being worked on") {
		t.Fatalf("active cancel refused=%q err=%v", refused, err)
	}
	run, rec := loadRun(t, ps)
	st := codeStatusResult(run, rec)
	var found bool
	for _, it := range st["items"].([]map[string]any) {
		if it["id"] == created[1].ID {
			found = it["status"] == process.ItemCancelled && it["cancelled"] == "duplicate of an earlier review"
		}
	}
	if !found {
		t.Fatalf("status items %+v", st["items"])
	}
	var names []string
	for _, tl := range codeOrchestratorTools(ps, "s1", &run.Pack) {
		names = append(names, tl.Name())
	}
	if !strings.Contains(strings.Join(names, ","), "process_cancel_items") {
		t.Fatalf("tools %v", names)
	}
}

func TestProcessStatusShowsRecovery(t *testing.T) {
	_, _, ps := newProcessTestEnv(t)
	assignOne(t, ps)
	startCutOff(t, ps, nil)
	_, _, _ = codeUpdateRun(context.Background(), ps, "s1", func(run *process.Run) (bool, error) {
		return run.Recover(time.Now()).Any(), nil
	})
	run, rec := loadRun(t, ps)
	st := codeStatusResult(run, rec)
	open := st["handoffs"].([]map[string]any)
	if len(open) != 1 || open[0]["interrupted"] != true || open[0]["recoveries"] != 1 || open[0]["attempt"] != 1 {
		t.Fatalf("open handoffs %+v", open)
	}
	if st["recoveredAt"] == nil || st["leaseLive"] != false {
		t.Fatalf("status %+v", st)
	}
	view := codeProcessViewOf(rec, run, true, nil)
	if !view.Run.Handoffs[0].Interrupted || view.Run.Handoffs[0].Recoveries != 1 || view.Run.RecoveredAt == nil {
		t.Fatalf("view %+v", view.Run.Handoffs[0])
	}
}

func TestInterruptToolDescribed(t *testing.T) {
	_, _, ps := newProcessTestEnv(t)
	var desc string
	for _, tl := range codeOrchestratorTools(ps, "s1", softwarePack(t)) {
		if tl.Name() == "process_interrupt" {
			desc = tl.Description()
		}
	}
	for _, want := range []string{"redirect", "stop", "follow-up item", "process_status"} {
		if !strings.Contains(desc, want) {
			t.Fatalf("process_interrupt description lacks %q: %q", want, desc)
		}
	}
}

func TestGateToolsDescribedAndNoApproveTool(t *testing.T) {
	_, _, ps := newProcessTestEnv(t)
	var status string
	for _, tl := range codeOrchestratorTools(ps, "s1", softwarePack(t)) {
		if strings.Contains(strings.ToLower(tl.Name()), "approve") || strings.Contains(strings.ToLower(tl.Name()), "gate") {
			t.Fatalf("the Orchestrator must have no gate decision tool: %s", tl.Name())
		}
		if tl.Name() == "process_status" {
			status = tl.Description()
		}
	}
	if !strings.Contains(status, "approval gates") || !strings.Contains(status, "approval card") {
		t.Fatalf("process_status description lacks gates: %q", status)
	}
	if rep := (CodeRoleReportArgs{Status: "done", Summary: "x", Risk: "high"}).report(); rep.Risk != process.RiskHigh {
		t.Fatalf("risk not mapped: %+v", rep)
	}
}
