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
	status := codeStatusResult(run)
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
