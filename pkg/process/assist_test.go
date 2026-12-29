package process

import (
	"strings"
	"testing"
)

func TestApplyChangeAddsAPlacedStep(t *testing.T) {
	src, _ := Builtin(DefaultPackID)
	p, _ := ForkPack(src, "copy", "", "")
	ops := []ChangeOp{
		{Op: "add_role", Role: &RoleSpec{ID: "security", Name: "Security Reviewer", Instructions: "Review for security issues."}},
		{Op: "add_kind", Kind: &KindSpec{ID: "SEC", Label: "Security review", Owner: "security", Review: true}},
		{Op: "add_rule", Rule: &RuleSpec{Type: RuleRequires, Kind: "SEC", Needs: []KindID{"REV"}}},
		{Op: "set_gate", Gate: &GateSpec{Kind: "SEC", RiskAtLeast: RiskHigh, Documents: []string{"security.md"}, Blocks: []KindID{"BUG"}}},
	}
	got, notes, err := ApplyChange(p, ops)
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) != 4 || !strings.Contains(notes[3], "Security review when the risk is at least high") {
		t.Fatalf("notes %q", notes)
	}
	if got.ID != "copy" || got.Version != p.Version || got.Library == nil || got.Kind("SEC") == nil || got.Kinds[len(got.Kinds)-1].Prefix != "SEC" {
		t.Fatalf("pack %+v", got.Kinds)
	}
	if len(p.Kinds) == len(got.Kinds) {
		t.Fatal("the source pack was changed")
	}
}

func TestApplyChangeRefusesInvalidResults(t *testing.T) {
	src, _ := Builtin(DefaultPackID)
	cases := map[string][]ChangeOp{
		"no changes":   nil,
		"unknown op":   {{Op: "rewrite"}},
		"unknown role": {{Op: "update_role", ID: "ghost", Role: &RoleSpec{Name: "x"}}},
		"bad rule":     {{Op: "add_rule", Rule: &RuleSpec{Type: RuleRequires, Kind: "CODE", Needs: []KindID{"NOPE"}}}},
		"dup kind":     {{Op: "add_kind", Kind: &KindSpec{ID: "REQ", Label: "x"}}},
		"bad index":    {{Op: "remove_rule", Index: new(int)}, {Op: "remove_rule", Index: func() *int { i := 99; return &i }()}},
	}
	for name, ops := range cases {
		if _, _, err := ApplyChange(src, ops); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestApplyChangeMergesUpdatesAndRemovesReferences(t *testing.T) {
	src, _ := Builtin(DefaultPackID)
	got, _, err := ApplyChange(src, []ChangeOp{
		{Op: "update_role", ID: "po", Role: &RoleSpec{Name: "Product Lead"}},
		{Op: "remove_gate", ID: "REQ"},
		{Op: "update_flag", ID: "touches_ui", Flag: &FlagSpec{Description: "The request changes the UI"}},
		{Op: "append_playbook", Text: "Always run the security review."},
	})
	if err != nil {
		t.Fatal(err)
	}
	if r := got.Role("po"); r.Name != "Product Lead" || r.Instructions == "" {
		t.Fatalf("role %+v", r)
	}
	for _, g := range got.Gates {
		if g.Kind == "REQ" {
			t.Fatal("gate kept")
		}
	}
	if got.Flags[0].Description != "The request changes the UI" || !strings.HasSuffix(strings.TrimSpace(got.Playbook), "Always run the security review.") {
		t.Fatal("flag or playbook not changed")
	}
	// Removing a kind takes its rules and approvals with it.
	got, _, err = ApplyChange(src, []ChangeOp{{Op: "remove_kind", ID: "UX"}, {Op: "remove_role", ID: "ux"}})
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind("UX") != nil || got.Role("ux") != nil {
		t.Fatal("UX kept")
	}
}
