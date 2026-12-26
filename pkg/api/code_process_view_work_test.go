package api

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/process"
	"github.com/SAP/astonish/pkg/store"
)

// TestRunViewCarriesWorkSessions: the Studio opens a Bot specialist's
// conversation from the run view, so the view must carry the role's per-work
// sessions and current work, and the items' work labels.
func TestRunViewCarriesWorkSessions(t *testing.T) {
	p, err := process.Builtin("assistant")
	if err != nil {
		t.Fatal(err)
	}
	run := process.NewRun(p, "r1", "help", p.Tracks[0].ID, nil, "bot", time.Now())
	it, err := run.CreateItem("TASK", "one", "", "generalist", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := run.SetItemWork(it.ID, "trip"); err != nil {
		t.Fatal(err)
	}
	rs := run.Role("generalist")
	rs.SetSession("trip", "s-trip")
	rs.Work = "trip"
	v := codeProcessViewOf(&store.CodeProcessRecord{}, run, true, nil)
	if v.Run == nil {
		t.Fatal("no run view")
	}
	rv := v.Run.Roles["generalist"]
	if rv.Work != "trip" || rv.Sessions["trip"] != "s-trip" {
		t.Fatalf("role view %+v", rv)
	}
	if len(v.Run.Items) != 1 || v.Run.Items[0].Work != "trip" {
		t.Fatalf("items %+v", v.Run.Items)
	}
}

// TestRunViewCarriesRoleInstructions: the Team panel shows what each agent
// does, so the pack view carries its instructions (and nothing about its
// tools or model, which the Employee chooses).
func TestRunViewCarriesRoleInstructions(t *testing.T) {
	p, err := process.Builtin("assistant")
	if err != nil {
		t.Fatal(err)
	}
	run := process.NewRun(p, "r1", "help", p.Tracks[0].ID, nil, "bot", time.Now())
	v := codeProcessViewOf(&store.CodeProcessRecord{}, run, true, nil)
	want := strings.TrimSpace(p.Role("generalist").Instructions)
	var got *CodeProcessPackRole
	for i := range v.Run.Pack.Roles {
		if v.Run.Pack.Roles[i].ID == "generalist" {
			got = &v.Run.Pack.Roles[i]
		}
	}
	if want == "" || got == nil || got.Instructions != want {
		t.Fatalf("role view %+v, want instructions %q", got, want)
	}
	wire, _ := json.Marshal(v.Run.Pack.Roles)
	for _, hidden := range []string{"toolGroups", "model"} {
		if strings.Contains(string(wire), `"`+hidden+`"`) {
			t.Fatalf("pack roles expose %s: %s", hidden, wire)
		}
	}
}
