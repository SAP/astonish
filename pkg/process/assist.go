package process

import (
	"encoding/json"
	"fmt"
	"strings"
)

// A ChangeOp is one step of a proposed change to a pack (Process Studio's
// "Describe a change"). A model proposes the ops; ApplyChange applies them
// to a copy of the pack and the result is validated like any pack, so a
// proposal can never produce a pack the engine would refuse.
type ChangeOp struct {
	Op string `json:"op"`
	// ID names the role, kind or flag an update/remove op targets.
	ID string `json:"id,omitempty"`
	// Index names the rule an update_rule/remove_rule op targets.
	Index *int      `json:"index,omitempty"`
	Role  *RoleSpec `json:"role,omitempty"`
	Kind  *KindSpec `json:"kind,omitempty"`
	Rule  *RuleSpec `json:"rule,omitempty"`
	Gate  *GateSpec `json:"gate,omitempty"`
	Flag  *FlagSpec `json:"flag,omitempty"`
	// Text is the playbook text of append_playbook.
	Text string `json:"text,omitempty"`
}

// ChangeOps lists the ops a proposal may use.
var ChangeOps = []string{
	"add_role", "update_role", "remove_role",
	"add_kind", "update_kind", "remove_kind",
	"add_rule", "update_rule", "remove_rule",
	"set_gate", "remove_gate",
	"add_flag", "update_flag",
	"append_playbook",
}

// MaxChangeOps bounds one proposal.
const MaxChangeOps = 40

// ApplyChange applies ops to a copy of p and validates the result. The
// pack's id, version and library metadata are never changed by a proposal.
// It returns the changed pack and one plain sentence per op.
func ApplyChange(p *Pack, ops []ChangeOp) (*Pack, []string, error) {
	if len(ops) == 0 {
		return nil, nil, fmt.Errorf("the proposal has no changes")
	}
	if len(ops) > MaxChangeOps {
		return nil, nil, fmt.Errorf("the proposal has %d changes (at most %d)", len(ops), MaxChangeOps)
	}
	c := p.Clone()
	var notes []string
	for i, op := range ops {
		note, err := applyOp(c, op)
		if err != nil {
			return nil, nil, fmt.Errorf("changes[%d] (%s): %w", i, op.Op, err)
		}
		notes = append(notes, note)
	}
	c.ID, c.Version, c.Library = p.ID, p.Version, p.Library
	if err := c.Validate(); err != nil {
		return nil, nil, err
	}
	return c, notes, nil
}

func (p *Pack) roleIndex(id RoleID) int {
	for i := range p.Roles {
		if p.Roles[i].ID == id {
			return i
		}
	}
	return -1
}

func (p *Pack) kindIndex(id KindID) int {
	for i := range p.Kinds {
		if p.Kinds[i].ID == id {
			return i
		}
	}
	return -1
}

func (p *Pack) flagIndex(id FlagID) int {
	for i := range p.Flags {
		if p.Flags[i].ID == id {
			return i
		}
	}
	return -1
}

func kindLabel(p *Pack, id KindID) string {
	if i := p.kindIndex(id); i >= 0 {
		return p.Kinds[i].Label
	}
	return string(id)
}

func applyOp(p *Pack, op ChangeOp) (string, error) {
	switch op.Op {
	case "add_role":
		if op.Role == nil || op.Role.ID == "" {
			return "", fmt.Errorf("role is required")
		}
		if p.roleIndex(op.Role.ID) >= 0 {
			return "", fmt.Errorf("role %q already exists", op.Role.ID)
		}
		p.Roles = append(p.Roles, *op.Role)
		return fmt.Sprintf("Add the role %s (%s).", op.Role.Name, op.Role.ID), nil
	case "update_role":
		i := p.roleIndex(RoleID(op.ID))
		if i < 0 || op.Role == nil {
			return "", fmt.Errorf("unknown role %q", op.ID)
		}
		r := *op.Role
		r.ID = p.Roles[i].ID
		p.Roles[i] = mergeRole(p.Roles[i], r)
		return fmt.Sprintf("Change the role %s.", p.Roles[i].Name), nil
	case "remove_role":
		i := p.roleIndex(RoleID(op.ID))
		if i < 0 {
			return "", fmt.Errorf("unknown role %q", op.ID)
		}
		name := p.Roles[i].Name
		p.Roles = append(p.Roles[:i], p.Roles[i+1:]...)
		return fmt.Sprintf("Remove the role %s.", name), nil
	case "add_kind":
		if op.Kind == nil || op.Kind.ID == "" {
			return "", fmt.Errorf("kind is required")
		}
		if p.kindIndex(op.Kind.ID) >= 0 {
			return "", fmt.Errorf("kind %q already exists", op.Kind.ID)
		}
		k := *op.Kind
		if k.Prefix == "" {
			k.Prefix = strings.ToUpper(string(k.ID))
		}
		p.Kinds = append(p.Kinds, k)
		return fmt.Sprintf("Add the work %s (%s)%s.", k.Label, k.ID, ownerNote(p, k.Owner)), nil
	case "update_kind":
		i := p.kindIndex(KindID(op.ID))
		if i < 0 || op.Kind == nil {
			return "", fmt.Errorf("unknown kind %q", op.ID)
		}
		k := mergeKind(p.Kinds[i], *op.Kind)
		k.ID = p.Kinds[i].ID
		p.Kinds[i] = k
		return fmt.Sprintf("Change the work %s.", k.Label), nil
	case "remove_kind":
		i := p.kindIndex(KindID(op.ID))
		if i < 0 {
			return "", fmt.Errorf("unknown kind %q", op.ID)
		}
		label := p.Kinds[i].Label
		removeKindRefs(p, p.Kinds[i].ID)
		p.Kinds = append(p.Kinds[:i], p.Kinds[i+1:]...)
		return fmt.Sprintf("Remove the work %s and the rules and approvals that name it.", label), nil
	case "add_rule":
		if op.Rule == nil {
			return "", fmt.Errorf("rule is required")
		}
		p.Rules = append(p.Rules, *op.Rule)
		return "Add the rule: " + ruleNote(p, op.Rule), nil
	case "update_rule":
		if op.Index == nil || *op.Index < 0 || *op.Index >= len(p.Rules) || op.Rule == nil {
			return "", fmt.Errorf("unknown rule index")
		}
		p.Rules[*op.Index] = *op.Rule
		return "Change a rule to: " + ruleNote(p, op.Rule), nil
	case "remove_rule":
		if op.Index == nil || *op.Index < 0 || *op.Index >= len(p.Rules) {
			return "", fmt.Errorf("unknown rule index")
		}
		r := p.Rules[*op.Index]
		p.Rules = append(p.Rules[:*op.Index], p.Rules[*op.Index+1:]...)
		return "Remove the rule: " + ruleNote(p, &r), nil
	case "set_gate":
		if op.Gate == nil || op.Gate.Kind == "" {
			return "", fmt.Errorf("gate is required")
		}
		g := *op.Gate
		if g.ID == "" {
			g.ID = strings.ToLower(string(g.Kind))
		}
		var kept []GateSpec
		for _, x := range p.Gates {
			if x.Kind != g.Kind && x.ID != g.ID {
				kept = append(kept, x)
			}
		}
		p.Gates = append(kept, g)
		when := ""
		if g.RiskAtLeast != "" {
			when = fmt.Sprintf(" when the risk is at least %s", g.RiskAtLeast)
		}
		return fmt.Sprintf("Require approval of %s%s before %s.", kindLabel(p, g.Kind), when, kindLabels(p, g.Blocks)), nil
	case "remove_gate":
		var kept []GateSpec
		found := false
		for _, x := range p.Gates {
			if string(x.Kind) == op.ID || x.ID == op.ID {
				found = true
				continue
			}
			kept = append(kept, x)
		}
		if !found {
			return "", fmt.Errorf("no approval for %q", op.ID)
		}
		p.Gates = kept
		return fmt.Sprintf("Make %s automatic (no approval).", kindLabel(p, KindID(op.ID))), nil
	case "add_flag":
		if op.Flag == nil || op.Flag.ID == "" {
			return "", fmt.Errorf("flag is required")
		}
		if p.flagIndex(op.Flag.ID) >= 0 {
			return "", fmt.Errorf("condition %q already exists", op.Flag.ID)
		}
		p.Flags = append(p.Flags, *op.Flag)
		return fmt.Sprintf("Add the condition %q.", op.Flag.Description), nil
	case "update_flag":
		i := p.flagIndex(FlagID(op.ID))
		if i < 0 || op.Flag == nil {
			return "", fmt.Errorf("unknown condition %q", op.ID)
		}
		p.Flags[i].Description = op.Flag.Description
		return fmt.Sprintf("Describe the condition %s as %q.", op.ID, op.Flag.Description), nil
	case "append_playbook":
		t := strings.TrimSpace(op.Text)
		if t == "" {
			return "", fmt.Errorf("text is required")
		}
		p.Playbook = strings.TrimRight(p.Playbook, "\n") + "\n\n" + t + "\n"
		return "Add to the Orchestrator's playbook: " + firstLine(t), nil
	}
	return "", fmt.Errorf("unknown op %q (use one of %s)", op.Op, strings.Join(ChangeOps, ", "))
}

// mergeRole keeps the fields of cur that patch leaves empty.
func mergeRole(cur, patch RoleSpec) RoleSpec {
	if patch.Name == "" {
		patch.Name = cur.Name
	}
	if patch.Description == "" {
		patch.Description = cur.Description
	}
	if patch.Instructions == "" {
		patch.Instructions = cur.Instructions
	}
	if patch.Model == "" {
		patch.Model = cur.Model
	}
	if patch.Capabilities == nil {
		patch.Capabilities = cur.Capabilities
	}
	if patch.OwnsDocs == nil {
		patch.OwnsDocs = cur.OwnsDocs
	}
	if patch.ToolGroups == nil {
		patch.ToolGroups = cur.ToolGroups
	}
	if patch.Memory == "" {
		patch.Memory = cur.Memory
	}
	return patch
}

// mergeKind keeps the text fields of cur that patch leaves empty; the
// boolean flags are taken from the patch only when it names a field set.
func mergeKind(cur, patch KindSpec) KindSpec {
	out := cur
	if patch.Label != "" {
		out.Label = patch.Label
	}
	if patch.Prefix != "" {
		out.Prefix = patch.Prefix
	}
	if patch.Owner != "" {
		out.Owner = patch.Owner
	}
	if patch.Produces != "" {
		out.Produces = patch.Produces
	}
	out.Work = out.Work || patch.Work
	out.Review = out.Review || patch.Review
	return out
}

func removeKindRefs(p *Pack, id KindID) {
	strip := func(xs []KindID) []KindID {
		var out []KindID
		for _, x := range xs {
			if x != id {
				out = append(out, x)
			}
		}
		return out
	}
	var rules []RuleSpec
	for _, r := range p.Rules {
		if r.Kind == id {
			continue
		}
		r.Needs, r.UnlessKind, r.AllDone, r.AtLeastOne = strip(r.Needs), strip(r.UnlessKind), strip(r.AllDone), strip(r.AtLeastOne)
		if r.Type == RuleRequires && len(r.Needs) == 0 {
			continue
		}
		rules = append(rules, r)
	}
	p.Rules = rules
	var gates []GateSpec
	for _, g := range p.Gates {
		if g.Kind == id {
			continue
		}
		g.Blocks = strip(g.Blocks)
		gates = append(gates, g)
	}
	p.Gates = gates
	if p.FindingsKind == id {
		p.FindingsKind = ""
	}
	if p.BlockedKind == id {
		p.BlockedKind = ""
	}
}

func ownerNote(p *Pack, owner RoleID) string {
	if owner == "" {
		return ""
	}
	if i := p.roleIndex(owner); i >= 0 {
		return ", done by " + p.Roles[i].Name
	}
	return ", done by " + string(owner)
}

func kindLabels(p *Pack, ids []KindID) string {
	if len(ids) == 0 {
		return "the next work"
	}
	var s []string
	for _, id := range ids {
		s = append(s, kindLabel(p, id))
	}
	return strings.Join(s, ", ")
}

func ruleNote(p *Pack, r *RuleSpec) string {
	switch r.Type {
	case RuleRequires:
		cond := ""
		if r.WhenFlag != "" {
			cond = " (only when " + string(r.WhenFlag) + ")"
		}
		return fmt.Sprintf("%s waits for %s%s.", kindLabel(p, r.Kind), kindLabels(p, r.Needs), cond)
	case RuleDeliverRequires:
		return "delivery requires " + kindLabels(p, r.AllDone) + " to be done."
	case RuleLoopLimit:
		return fmt.Sprintf("%s may be sent back at most %d times.", kindLabel(p, r.Kind), r.Max)
	}
	b, _ := json.Marshal(r)
	return string(b)
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 120 {
		s = s[:120] + "…"
	}
	return s
}
