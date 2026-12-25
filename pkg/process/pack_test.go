package process

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func TestParseBuiltinPack(t *testing.T) {
	ids := BuiltinIDs()
	if len(ids) == 0 {
		t.Fatal("no built-in packs")
	}
	for _, id := range ids {
		p, err := Builtin(id)
		if err != nil {
			t.Fatalf("pack %s: %v", id, err)
		}
		if p.ID != id {
			t.Fatalf("pack file %s declares id %s", id, p.ID)
		}
	}
	p, err := Builtin(DefaultPackID)
	if err != nil {
		t.Fatal(err)
	}
	var roles []string
	for _, r := range p.Roles {
		roles = append(roles, string(r.ID))
		low := strings.ToLower(r.Instructions)
		for _, banned := range []string{"fleet", "@po", "@dev", "customer", "save_drill"} {
			if strings.Contains(low, banned) {
				t.Fatalf("role %s instructions mention %q", r.ID, banned)
			}
		}
	}
	if strings.Join(roles, ",") != "po,architect,ux,dev,qa" {
		t.Fatalf("roles = %v", roles)
	}
	if p.FindingsKind != "BUG" || p.BlockedKind != "CLAR" || !p.HasFlag("touches_ui") || !p.HasTrack("bug") {
		t.Fatalf("pack shape %+v", p)
	}
	if p.DeliverRule() == nil {
		t.Fatal("no deliver rule")
	}
	if _, err := Builtin("nope"); err == nil {
		t.Fatal("unknown pack accepted")
	}
	pb := RenderPlaybook(p)
	for _, want := range []string{"`dev` Developer", "`CLAR` Clarification", "Only one role with writes_code"} {
		if !strings.Contains(pb, want) {
			t.Fatalf("playbook misses %q:\n%s", want, pb)
		}
	}
	if strings.Contains(pb, "{{") {
		t.Fatal("unrendered placeholder")
	}
}

func loadTwoRole(t *testing.T) *Pack {
	t.Helper()
	data, err := os.ReadFile("testdata/two-role.yaml")
	if err != nil {
		t.Fatal(err)
	}
	p, err := ParsePack(data)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestParseTwoRolePack(t *testing.T) {
	p := loadTwoRole(t)
	if len(p.Roles) != 2 || p.Roles[0].Name != "Writer" || p.Roles[1].Name != "Reviewer" {
		t.Fatalf("roles %+v", p.Roles)
	}
	if p.Kind("CHECK").Prefix != "CHK" || p.MaxLoops != DefaultMaxLoops {
		t.Fatalf("kinds %+v", p.Kinds)
	}
}

const basePack = `schema: 2
id: t
name: T
version: "1"
roles:
  - {id: a, name: A, instructions: x, capabilities: [writes_code], owns_docs: [a.md]}
  - {id: b, name: B, instructions: y}
kinds:
  - {id: SPEC, label: Spec, prefix: SPEC, owner: a, produces: a.md}
  - {id: WORK, label: Work, prefix: WORK, owner: a, work: true}
  - {id: REV, label: Review, prefix: REV, owner: b, review: true}
  - {id: Q, label: Question, prefix: QQ, clarification: true}
findings_kind: WORK
blocked_kind: Q
flags:
  - {id: ui, description: touches the ui}
tracks:
  - {id: feature, description: f}
rules:
  - {type: requires, kind: WORK, needs: [SPEC], when_flag: ui}
  - {type: exclusive, capability: writes_code}
  - {type: loop_limit, kind: WORK}
  - {type: deliver_requires, all_done: [WORK]}
playbook: go
`

func TestPackValidationErrors(t *testing.T) {
	if _, err := ParsePack([]byte(basePack)); err != nil {
		t.Fatalf("base pack: %v", err)
	}
	cases := []struct {
		name, from, to, want string
	}{
		{"schema", "schema: 2", "schema: 1", "schema: must be 2"},
		{"dup role", "{id: b, name: B", "{id: a, name: B", `roles[1].id: duplicate role "a"`},
		{"role name", "{id: b, name: B,", "{id: b, name: '',", "roles[1].name: is required"},
		{"owns docs", "owns_docs: [a.md]", "owns_docs: [../a.md]", "roles[0].owns_docs[0]"},
		{"kind owner", "owner: b, review", "owner: zz, review", `kinds[2].owner: unknown role "zz"`},
		{"owner and clar", "prefix: QQ, clarification: true", "prefix: QQ, owner: a, clarification: true", "kinds[3]: exactly one of owner and clarification"},
		{"neither", "prefix: QQ, clarification: true", "prefix: QQ", "kinds[3]: exactly one of owner and clarification"},
		{"prefix", "prefix: QQ", "prefix: Q1", "kinds[3].prefix"},
		{"dup prefix", "prefix: QQ", "prefix: REV", `kinds[3].prefix: duplicate prefix "REV"`},
		{"produces", "produces: a.md}", "produces: a/b.md}", "kinds[0].produces"},
		{"no work", "owner: a, work: true}", "owner: a}", "at least one work kind"},
		{"findings", "findings_kind: WORK", "findings_kind: BUG", `findings_kind: unknown kind "BUG"`},
		{"blocked clar", "blocked_kind: Q", "blocked_kind: REV", "must be a clarification kind"},
		{"needs", "needs: [SPEC]", "needs: [spec]", `rules[0].needs[0]: unknown kind "spec"`},
		{"flag", "when_flag: ui", "when_flag: mobile", `rules[0].when_flag: unknown flag "mobile"`},
		{"cap", "capability: writes_code", "capability: flies", `rules[1].capability: no role has capability "flies"`},
		{"loop kind", "{type: loop_limit, kind: WORK}", "{type: loop_limit, kind: SPEC}", "rules[2].kind"},
		{"rule type", "{type: loop_limit, kind: WORK}", "{type: magic}", `rules[2].type: unknown rule type "magic"`},
		{"interrupt kind", "{type: loop_limit, kind: WORK}", "{type: interrupt_limit, kind: NOPE}", `rules[2].kind: unknown kind "NOPE"`},
		{"interrupt max", "{type: loop_limit, kind: WORK}", "{type: interrupt_limit, max: -1}", "rules[2].max"},
		{"no deliver", "  - {type: deliver_requires, all_done: [WORK]}\n", "", "exactly one deliver_requires"},
		{"deliver kinds", "all_done: [WORK]", "all_done: [NOPE]", "rules[3].all_done[0]"},
		{"playbook", "playbook: go", "playbook: ''", "playbook: is required"},
		{"unknown field", "playbook: go", "playbook: go\nbogus: 1", "bogus"},
		{"gate kind", "playbook: go", "playbook: go\ngates:\n  - {id: g, kind: NOPE}", `gates[0].kind: unknown kind "NOPE"`},
		{"gate clar kind", "playbook: go", "playbook: go\ngates:\n  - {id: g, kind: Q, documents: [q.md]}", "gates[0].kind: \"Q\" is a clarification kind"},
		{"gate blocks own", "playbook: go", "playbook: go\ngates:\n  - {id: g, kind: SPEC, blocks: [SPEC]}", "cannot block its own kind"},
		{"gate blocks clar", "playbook: go", "playbook: go\ngates:\n  - {id: g, kind: SPEC, blocks: [Q]}", "answers are never blocked"},
		{"gate no docs", "playbook: go", "playbook: go\ngates:\n  - {id: g, kind: WORK}", "gates[0].documents: required"},
		{"gate bad doc", "playbook: go", "playbook: go\ngates:\n  - {id: g, kind: SPEC, documents: [../x.md]}", "gates[0].documents[0]"},
		{"gate risk", "playbook: go", "playbook: go\ngates:\n  - {id: g, kind: SPEC, risk_at_least: huge}", "gates[0].risk_at_least"},
		{"gate dup", "playbook: go", "playbook: go\ngates:\n  - {id: g, kind: SPEC}\n  - {id: g, kind: SPEC}", `gates[1].id: duplicate gate "g"`},
		{"gate approver", "playbook: go", "playbook: go\ngates:\n  - {id: g, kind: SPEC, approver: '<b>'}", "gates[0].approver"},
		{"no tracks", "tracks:\n  - {id: feature, description: f}\n", "tracks: []\n", "tracks: at least one"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			src := strings.Replace(basePack, c.from, c.to, 1)
			if src == basePack {
				t.Fatalf("replacement %q did not apply", c.from)
			}
			_, err := ParsePack([]byte(src))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
}

func TestDigestStable(t *testing.T) {
	a, _ := Builtin(DefaultPackID)
	b, _ := Builtin(DefaultPackID)
	if a.Digest() == "" || a.Digest() != b.Digest() || len(a.Digest()) != 12 {
		t.Fatalf("digest %q vs %q", a.Digest(), b.Digest())
	}
	b.Roles[0].Instructions += "!"
	if a.Digest() == b.Digest() {
		t.Fatal("digest ignores content")
	}
}

func TestRulesSummary(t *testing.T) {
	p, _ := Builtin(DefaultPackID)
	s := RulesSummary(p)
	for _, want := range []string{
		"A CODE item cannot be assigned until a REQ item is done (in this run or an earlier delivery). No development work without a requirement.",
		"when the request is touches_ui",
		"An item can only be assigned to its owner role.",
		"A CODE item may be sent back by reviews at most 3 times.",
		"Delivery requires that at least one CODE or BUG item is done",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("summary misses %q:\n%s", want, s)
		}
	}
	if lines := strings.Count(s, "\n") + 1; lines != len(p.Rules)+len(p.Gates) {
		t.Fatalf("%d lines for %d rules and %d gates", lines, len(p.Rules), len(p.Gates))
	}
}

func TestGateDefaultsFromPack(t *testing.T) {
	p, err := ParsePack([]byte(basePack + "gates:\n  - {id: spec, kind: SPEC}\n"))
	if err != nil {
		t.Fatal(err)
	}
	g := p.GateSpec("spec")
	if docs := p.GateDocs(g); len(docs) != 1 || docs[0] != "a.md" {
		t.Fatalf("docs %v", docs)
	}
	if b := p.GateBlocks(g); len(b) != 1 || b[0] != "WORK" {
		t.Fatalf("blocks %v", b)
	}
	sd, _ := Builtin(DefaultPackID)
	if len(sd.Gates) != 2 || sd.GateSpec("requirements") == nil || sd.GateSpec("architecture").RiskAtLeast != RiskMedium {
		t.Fatalf("built-in gates %+v", sd.Gates)
	}
}

func TestPackDeliveryDefaultsToPR(t *testing.T) {
	p, err := Builtin(DefaultPackID)
	if err != nil {
		t.Fatal(err)
	}
	if p.DeliveryMode() != DeliveryPR || p.ArtifactsDir() != DefaultArtifactsDir {
		t.Fatalf("delivery %q artifacts %q", p.DeliveryMode(), p.ArtifactsDir())
	}
	for _, r := range p.Roles {
		if r.MemoryMode() != MemorySession {
			t.Fatalf("role %s memory %q", r.ID, r.MemoryMode())
		}
	}
	bad := p.Clone()
	bad.Delivery = "fax"
	if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), `delivery: unknown mode "fax"`) {
		t.Fatalf("err = %v", err)
	}
	for _, dir := range []string{"/abs", "../up", "a/../b", "a//b"} {
		bad := p.Clone()
		bad.ArtifactsDirPath = dir
		if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "artifacts_dir") {
			t.Fatalf("artifacts_dir %q: err = %v", dir, err)
		}
	}
	ok := p.Clone()
	ok.ArtifactsDirPath = "out/files"
	ok.Delivery = DeliveryNone
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	mem := p.Clone()
	mem.Roles[0].Memory = "global"
	if err := mem.Validate(); err == nil || !strings.Contains(err.Error(), "roles[0].memory") {
		t.Fatalf("err = %v", err)
	}
}

func TestPackToolGroupsValidated(t *testing.T) {
	p, _ := Builtin(DefaultPackID)
	p.Roles[1].ToolGroups = []string{"files", "teleport"}
	err := p.Validate()
	if err == nil || !strings.Contains(err.Error(), `roles[1].tool_groups[1]: unknown tool group "teleport"`) {
		t.Fatalf("err = %v", err)
	}
	p.Roles[1].ToolGroups = []string{string(ToolGroupFiles), string(ToolGroupBrowser)}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := p.ValidateToolGroups([]ToolGroup{ToolGroupFiles}); err == nil || !strings.Contains(err.Error(), `roles[1].tool_groups[1]: unknown tool group "browser"`) {
		t.Fatalf("err = %v", err)
	}
	if err := p.ValidateToolGroups(KnownToolGroups()); err != nil {
		t.Fatal(err)
	}
}

func TestAssistantPackValid(t *testing.T) {
	p, err := Builtin("assistant")
	if err != nil {
		t.Fatal(err)
	}
	if p.DeliveryMode() != DeliveryMessage || p.ArtifactsDir() != "outputs" {
		t.Fatalf("delivery %q artifacts %q", p.DeliveryMode(), p.ArtifactsDir())
	}
	if p.Role("generalist") == nil || p.FindingsKind != "TASK" || p.BlockedKind != "QUESTION" || !p.HasTrack("request") {
		t.Fatalf("pack shape %+v", p)
	}
	pb := RenderPlaybook(p)
	for _, want := range []string{"Employee", "team_propose_role", "process_deliver", "`generalist` Generalist"} {
		if !strings.Contains(pb, want) {
			t.Fatalf("playbook misses %q", want)
		}
	}
	script, ok := BuiltinScript("assistant")
	if !ok {
		t.Fatal("no assistant script")
	}
	var steps []map[string]any
	if err := json.Unmarshal(script, &steps); err != nil || len(steps) == 0 {
		t.Fatalf("script: %v (%d steps)", err, len(steps))
	}
}

func TestWithRoleRejectsDuplicateID(t *testing.T) {
	p, _ := Builtin("assistant")
	if _, err := p.WithRole(RoleSpec{ID: "generalist", Name: "Again", Instructions: "x"}); err == nil || !strings.Contains(err.Error(), "duplicate role") {
		t.Fatalf("err = %v", err)
	}
	if _, err := p.WithRole(RoleSpec{ID: "researcher", Name: "Researcher", Instructions: "x", ToolGroups: []string{"warp"}}); err == nil {
		t.Fatal("unknown tool group accepted")
	}
	q, err := p.WithRole(RoleSpec{ID: "researcher", Name: "Researcher", Instructions: "Research.", ToolGroups: []string{"web", "browser"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Roles) != 1 || len(q.Roles) != 2 {
		t.Fatalf("roles %d / %d", len(p.Roles), len(q.Roles))
	}
	u, err := q.UpdateRole("researcher", func(r *RoleSpec) { r.Memory = MemoryShared })
	if err != nil || u.Role("researcher").MemoryMode() != MemoryShared || q.Role("researcher").Memory != "" {
		t.Fatalf("update: %v", err)
	}
	if _, err := q.UpdateRole("researcher", func(r *RoleSpec) { r.Name = "" }); err == nil {
		t.Fatal("invalid update accepted")
	}
	w, err := q.WithoutRole("researcher")
	if err != nil || len(w.Roles) != 1 {
		t.Fatalf("without: %v", err)
	}
	if _, err := w.WithoutRole("generalist"); err == nil {
		t.Fatal("removed the last role")
	}
	sw, _ := Builtin("software-dev")
	if _, err := sw.WithoutRole("dev"); err == nil || !strings.Contains(err.Error(), "owns kind") {
		t.Fatalf("err = %v", err)
	}
}

func TestAnyOwnerKindAndAdoptPack(t *testing.T) {
	p, _ := Builtin("assistant")
	q, err := p.WithRole(RoleSpec{ID: "researcher", Name: "Researcher", Instructions: "Research."})
	if err != nil {
		t.Fatal(err)
	}
	run := NewRun(p, "r1", "find flights", "request", nil, "f", time.Now())
	if _, err := run.CreateItem("TASK", "x", "", "", "", time.Now()); err == nil {
		t.Fatal("any_owner item without an owner accepted")
	}
	if _, err := run.CreateItem("TASK", "x", "", "researcher", "", time.Now()); err == nil {
		t.Fatal("owner outside the frozen pack accepted")
	}
	added, err := run.AdoptPack(q)
	if err != nil || len(added) != 1 || added[0] != "researcher" || run.Roles["researcher"] == nil {
		t.Fatalf("adopt: %v %v", added, err)
	}
	it, err := run.CreateItem("TASK", "Find flights", "", "researcher", "", time.Now())
	if err != nil || it.Owner != "researcher" {
		t.Fatalf("create: %+v %v", it, err)
	}
	if _, err := run.Assign("researcher", []string{it.ID}, "go", time.Now()); err != nil {
		t.Fatalf("assign: %v", err)
	}
	if again, _ := run.AdoptPack(q); len(again) != 0 {
		t.Fatalf("adopted twice: %v", again)
	}
}

func TestRunInputReopensAndWakes(t *testing.T) {
	p, _ := Builtin("assistant")
	run := NewRun(p, "r", "x", "request", nil, "f", time.Now())
	run.Status = RunDelivered
	run.Delivered = true
	if err := run.Input("hi"); err != nil || run.Status != RunRunning || len(run.Inbox) != 1 {
		t.Fatalf("delivered input: %v %s", err, run.Status)
	}
	run.Status = RunPaused
	if err := run.Input("again"); err == nil {
		t.Fatal("paused run accepted input")
	}
	for i := 0; i < MaxRunEvents+5; i++ {
		run.AddEvent(RunEvent{Kind: "routine"})
	}
	if len(run.Events) != MaxRunEvents {
		t.Fatalf("events %d", len(run.Events))
	}
}
