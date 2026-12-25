package process

import (
	"fmt"
	"strings"
)

// RuleError is a refusal by the rule engine.
type RuleError struct {
	// Rule identifies the rule: "rules[<i>].<type>", or "board" for the
	// structural checks every assignment passes.
	Rule   string `json:"rule"`
	Reason string `json:"reason"`
}

func (e *RuleError) Error() string { return e.Reason }

func ruleRef(i int, r *RuleSpec) string { return fmt.Sprintf("rules[%d].%s", i, r.Type) }

func refuse(i int, r *RuleSpec, generated string) *RuleError {
	reason := generated
	if strings.TrimSpace(r.Reason) != "" {
		reason = strings.TrimSpace(r.Reason) + " (" + generated + ")"
	}
	return &RuleError{Rule: ruleRef(i, r), Reason: reason}
}

func board(format string, a ...any) *RuleError {
	return &RuleError{Rule: "board", Reason: fmt.Sprintf(format, a...)}
}

func kindIn(k KindID, list []KindID) bool {
	for _, x := range list {
		if x == k {
			return true
		}
	}
	return false
}

// ancestorOfKind reports whether an ancestor of it has a kind in list.
func (r *Run) ancestorOfKind(it *Item, list []KindID) bool {
	seen := map[string]bool{it.ID: true}
	for p := r.Item(it.Parent); p != nil && !seen[p.ID]; p = r.Item(p.Parent) {
		seen[p.ID] = true
		if kindIn(p.Kind, list) {
			return true
		}
	}
	return false
}

// needState describes why a needed kind is not satisfied.
func (r *Run) needState(need KindID) (bool, string) {
	var states []string
	for _, it := range r.Items {
		if it.Kind != need || it.Status == ItemCancelled {
			continue
		}
		if it.Status == ItemDone {
			return true, ""
		}
		states = append(states, fmt.Sprintf("%s is %s", it.ID, it.Status))
	}
	if len(states) == 0 {
		return false, fmt.Sprintf("there is no %s item yet", need)
	}
	return false, strings.Join(states, ", ")
}

// CheckInterrupt evaluates the pack's interrupt_limit rules for
// interrupting handoff h. It returns nil when the interrupt is allowed.
func CheckInterrupt(run *Run, h *Handoff) *RuleError {
	p := &run.Pack
	for i := range p.Rules {
		rule := &p.Rules[i]
		if rule.Type != RuleInterruptLimit {
			continue
		}
		max := p.InterruptMax(rule)
		for _, id := range h.Items {
			it := run.Item(id)
			if it == nil || (rule.Kind != "" && it.Kind != rule.Kind) {
				continue
			}
			if it.Interrupts >= max {
				return refuse(i, rule, fmt.Sprintf("%s has been interrupted %d times (limit %d); let it finish or ask the user", it.ID, it.Interrupts, max))
			}
		}
	}
	return nil
}

// CheckAssign evaluates every rule of the run's pack for handing ids to
// role. It returns nil when the assignment is allowed.
func CheckAssign(run *Run, role RoleID, ids []string) *RuleError {
	p := &run.Pack
	if !run.Status.Open() {
		return board("the run is %s", run.Status)
	}
	rs := p.Role(role)
	if rs == nil {
		return board("unknown role %q", role)
	}
	if len(ids) == 0 {
		return board("no items to assign")
	}
	items := make([]*Item, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			return board("%s is listed twice", id)
		}
		seen[id] = true
		it := run.Item(id)
		if it == nil {
			return board("unknown item %q", id)
		}
		if it.External != nil {
			return board("%s is handled by %s", it.ID, it.External.label())
		}
		switch it.Status {
		case ItemOpen, ItemBlocked:
		default:
			return board("%s is %s", it.ID, it.Status)
		}
		items = append(items, it)
	}
	for i := range p.Rules {
		rule := &p.Rules[i]
		switch rule.Type {
		case RuleOwner:
			for _, it := range items {
				if it.Owner != role {
					return refuse(i, rule, fmt.Sprintf("%s belongs to %s, not %s", it.ID, p.RoleName(it.Owner), rs.Name))
				}
			}
		case RuleRequires:
			if rule.WhenFlag != "" && !run.Flags[rule.WhenFlag] {
				continue
			}
			for _, it := range items {
				if it.Kind != rule.Kind || run.ancestorOfKind(it, rule.UnlessKind) {
					continue
				}
				for _, need := range rule.Needs {
					ok, state := run.needState(need)
					if ok || (rule.SatisfiedByPrior && run.Prior[need]) {
						continue
					}
					return refuse(i, rule, fmt.Sprintf("%s needs %s (%s) done first: %s", it.ID, p.KindLabel(need), need, state))
				}
			}
		case RuleBlockedParent:
			for _, it := range items {
				var open []string
				for _, c := range run.Children(it.ID) {
					if k := p.Kind(c.Kind); k != nil && k.Clarification && !c.Status.Closed() {
						open = append(open, c.ID)
					}
				}
				if len(open) > 0 {
					return refuse(i, rule, fmt.Sprintf("%s is waiting on %s", it.ID, strings.Join(open, ", ")))
				}
			}
		case RuleExclusive:
			if err := checkExclusive(run, i, rule, role); err != nil {
				return err
			}
		case RuleLoopLimit:
			max := p.LoopMax(rule)
			for _, it := range items {
				root := run.rootWork(it, rule.Kind)
				if root != nil && root.Loops > max {
					return refuse(i, rule, fmt.Sprintf("%s has been sent back %d times (limit %d); ask the user how to proceed", root.ID, root.Loops, max))
				}
			}
		}
	}
	if rerr := CheckGates(run, items); rerr != nil {
		return rerr
	}
	// A review reviews work: it must hang under a work item, so its
	// findings always count against that item's loop limit.
	for _, it := range items {
		if k := p.Kind(it.Kind); k != nil && k.Review && run.rootWork(it, "") == nil {
			return board("%s has no work item to review; create it with the reviewed item as parent", it.ID)
		}
	}
	return nil
}

func checkExclusive(run *Run, i int, rule *RuleSpec, role RoleID) *RuleError {
	p := &run.Pack
	rs := p.Role(role)
	if rs == nil || !rs.Has(rule.Capability) {
		return nil
	}
	for _, other := range p.Roles {
		if other.ID == role || !other.Has(rule.Capability) {
			continue
		}
		if st := run.Roles[other.ID]; st != nil && st.Status == RoleRunning {
			return refuse(i, rule, fmt.Sprintf("%s cannot start while %s is working (only one %s role at a time)", rs.Name, other.Name, rule.Capability))
		}
	}
	return nil
}

// CheckStart evaluates the rules that decide whether a role turn may start
// now (exclusive capabilities).
func CheckStart(run *Run, role RoleID) *RuleError {
	for i := range run.Pack.Rules {
		rule := &run.Pack.Rules[i]
		if rule.Type == RuleExclusive {
			if err := checkExclusive(run, i, rule, role); err != nil {
				return err
			}
		}
	}
	return nil
}

// CheckDeliver evaluates the pack's deliver_requires rule.
func CheckDeliver(run *Run) *RuleError {
	p := &run.Pack
	if !run.Status.Open() {
		return board("the run is %s", run.Status)
	}
	for _, h := range run.Handoffs {
		if h.Status == HandoffPending || h.Status == HandoffRunning {
			return board("%s to %s is not finished", h.ID, p.RoleName(h.Role))
		}
	}
	for _, it := range run.Items {
		if it.External != nil && !it.Status.Closed() {
			return board("%s waits for %s; cancel it or wait for the reply", it.ID, it.External.label())
		}
	}
	idx := -1
	for i := range p.Rules {
		if p.Rules[i].Type == RuleDeliverRequires {
			idx = i
		}
	}
	if idx < 0 {
		return nil
	}
	rule := &p.Rules[idx]
	if len(rule.AtLeastOne) > 0 {
		found := false
		for _, it := range run.Items {
			if kindIn(it.Kind, rule.AtLeastOne) && it.Status == ItemDone {
				found = true
			}
		}
		if !found {
			return refuse(idx, rule, fmt.Sprintf("nothing to deliver: no %s item is done", joinKinds(rule.AtLeastOne, " or ")))
		}
	}
	for _, it := range run.Items {
		if kindIn(it.Kind, rule.AllDone) && it.Status != ItemDone && it.Status != ItemCancelled {
			return refuse(idx, rule, fmt.Sprintf("%s is %s", it.ID, it.Status))
		}
	}
	if rule.NoBlocked {
		for _, it := range run.Items {
			if it.Status == ItemBlocked {
				return refuse(idx, rule, fmt.Sprintf("%s is blocked", it.ID))
			}
		}
	}
	if rule.ReviewAfterWork {
		var lastWork, lastReview *Item
		for i := range run.Items {
			it := &run.Items[i]
			if it.Status != ItemDone {
				continue
			}
			k := p.Kind(it.Kind)
			if k == nil {
				continue
			}
			if k.Work && (lastWork == nil || it.DoneSeq > lastWork.DoneSeq) {
				lastWork = it
			}
			if k.Review && (lastReview == nil || it.DoneSeq > lastReview.DoneSeq) {
				lastReview = it
			}
		}
		if lastWork != nil {
			switch {
			case lastReview == nil || lastReview.DoneSeq < lastWork.DoneSeq:
				return refuse(idx, rule, fmt.Sprintf("no review after the last change (%s)", lastWork.ID))
			case lastReview.Verdict != VerdictApproved:
				return refuse(idx, rule, fmt.Sprintf("the last review (%s) requested changes", lastReview.ID))
			}
		}
	}
	// Delivery waits for every gate that is open or not reached yet (its
	// items unfinished: why is set); a gate that does not apply is ok.
	for i := range p.Gates {
		if _, ok, why := run.gateState(i); !ok {
			return &RuleError{Rule: fmt.Sprintf("gates[%d].%s", i, p.Gates[i].ID), Reason: "delivery waits for approval: " + why}
		}
	}
	return nil
}

func joinKinds(ks []KindID, sep string) string {
	s := make([]string, len(ks))
	for i, k := range ks {
		s[i] = string(k)
	}
	return strings.Join(s, sep)
}

// RulesSummary renders the pack's rules as plain sentences.
func RulesSummary(p *Pack) string {
	var b strings.Builder
	for i := range p.Rules {
		r := &p.Rules[i]
		b.WriteString("- ")
		switch r.Type {
		case RuleRequires:
			fmt.Fprintf(&b, "A %s item cannot be assigned until a %s item is done", r.Kind, joinKinds(r.Needs, " and a "))
			if r.SatisfiedByPrior {
				b.WriteString(" (in this run or an earlier delivery)")
			}
			if r.WhenFlag != "" {
				fmt.Fprintf(&b, ", when the request is %s", r.WhenFlag)
			}
			if len(r.UnlessKind) > 0 {
				fmt.Fprintf(&b, ", unless it descends from a %s item", joinKinds(r.UnlessKind, " or "))
			}
			b.WriteString(".")
		case RuleOwner:
			b.WriteString("An item can only be assigned to its owner role.")
		case RuleBlockedParent:
			b.WriteString("An item cannot be assigned while it has open clarification items.")
		case RuleExclusive:
			fmt.Fprintf(&b, "Only one role with %s works at a time; other roles may work in parallel.", r.Capability)
		case RuleLoopLimit:
			fmt.Fprintf(&b, "A %s item may be sent back by reviews at most %d times.", r.Kind, p.LoopMax(r))
		case RuleInterruptLimit:
			what := "work"
			if r.Kind != "" {
				what = string(r.Kind)
			}
			fmt.Fprintf(&b, "A %s item may be interrupted by the Orchestrator at most %d times.", what, p.InterruptMax(r))
		case RuleDeliverRequires:
			var parts []string
			if len(r.AtLeastOne) > 0 {
				parts = append(parts, fmt.Sprintf("at least one %s item is done", joinKinds(r.AtLeastOne, " or ")))
			}
			if len(r.AllDone) > 0 {
				parts = append(parts, fmt.Sprintf("every %s item is done or cancelled", joinKinds(r.AllDone, " and ")))
			}
			if r.NoBlocked {
				parts = append(parts, "no item is blocked")
			}
			if r.ReviewAfterWork {
				parts = append(parts, "an approved review came after the last change")
			}
			parts = append(parts, "no handoff is still running")
			fmt.Fprintf(&b, "Delivery requires that %s.", strings.Join(parts, ", "))
		}
		if r.Reason != "" {
			fmt.Fprintf(&b, " %s", strings.TrimSpace(r.Reason))
		}
		b.WriteString("\n")
	}
	if gs := GatesSummary(p); gs != "" {
		b.WriteString(gs + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}
