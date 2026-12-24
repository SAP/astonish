package process

import (
	"os"
	"strings"
	"testing"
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
