package agentteam

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/SAP/astonish/pkg/process"
)

// Orchestrator and role tool contracts.
//
// These are the operations behind the Orchestrator's tools
// (process_create_items, process_assign, process_status,
// process_cancel_items, process_interrupt, process_deliver) and a role's
// role_report. They are pure: every write is a compare-and-set update of the
// run checked by the pack rules. Adapters wrap them in their tool framework.

// ItemArg is one item to create.
type ItemArg struct {
	Kind   string
	Title  string
	Detail string
	Owner  string
	Parent string
	// Work groups related items (Bots); dropped unless works is set.
	Work string
	// WorkTitle is a readable title when the item starts a new work (Bots).
	WorkTitle string
}

// activeWorksHint names the run's active works for a refusal, so the
// Orchestrator can pick one or start a new one.
func activeWorksHint(run *process.Run) string {
	var names []string
	for _, w := range run.WorkSummaries() {
		if w.Status == process.WorkActive {
			names = append(names, fmt.Sprintf("%s (%s)", w.ID, w.Title))
		}
	}
	const fresh = "a new short slug such as market-report"
	if len(names) == 0 {
		return fresh
	}
	return "an active work: " + strings.Join(names, ", ") + "; or " + fresh
}

// CreateItems adds items to the board, ignoring their work labels.
func CreateItems(ctx context.Context, s RunStore, mainID string, items []ItemArg) ([]process.Item, error) {
	return CreateItemsWithWork(ctx, s, mainID, items, false)
}

// CreateItemsWithWork adds items to the board. With works set, an item's
// Work label is recorded; an item without one inherits its parent's work.
func CreateItemsWithWork(ctx context.Context, s RunStore, mainID string, items []ItemArg, works bool) ([]process.Item, error) {
	if len(items) == 0 {
		return nil, errors.New("no items")
	}
	var created []process.Item
	_, err := Update(ctx, s, mainID, func(run *process.Run) (bool, error) {
		created = nil
		if !run.Status.Open() {
			return false, ErrNoOpenRun
		}
		now := time.Now()
		for i, a := range items {
			if works && run.WorksRequired && strings.TrimSpace(a.Work) == "" && strings.TrimSpace(a.Parent) == "" {
				return false, fmt.Errorf("items[%d]: every task needs a work: set work to %s, or give a parent task", i, activeWorksHint(run))
			}
			it, err := run.CreateItem(process.KindID(a.Kind), a.Title, a.Detail, process.RoleID(a.Owner), a.Parent, now)
			if err != nil {
				return false, fmt.Errorf("items[%d]: %w", i, err)
			}
			if works {
				w := a.Work
				if a.Parent != "" {
					if p := run.Item(a.Parent); p != nil {
						pw := p.Work
						if w == "" {
							w = pw
						} else if nw, err := process.NormalizeWork(w); err != nil {
							return false, fmt.Errorf("items[%d]: %w", i, err)
						} else if pw != "" && nw != pw {
							// A task stays in its parent's work, so deleting one work
							// never leaves another work's tasks with a missing parent.
							return false, fmt.Errorf("items[%d]: its parent %s belongs to the work %s; leave work empty or give no parent", i, p.ID, pw)
						}
					}
				}
				if w == "" && run.WorksRequired {
					return false, fmt.Errorf("items[%d]: every task needs a work: its parent has none; set work to %s", i, activeWorksHint(run))
				}
				if w != "" {
					if err := run.SetItemWork(it.ID, w); err != nil {
						return false, fmt.Errorf("items[%d]: %w", i, err)
					}
					if cur := run.Item(it.ID); cur != nil {
						it = cur
					}
					if _, err := run.EnsureWork(it.Work, a.WorkTitle, now); err != nil {
						return false, fmt.Errorf("items[%d]: %w", i, err)
					}
				}
			}
			created = append(created, *it)
		}
		return true, nil
	})
	return created, err
}

// Assign hands items to a role. A rule refusal is returned as the
// *process.RuleError and is recorded on the run.
func Assign(ctx context.Context, s RunStore, mainID, role string, ids []string, text string) (*process.Handoff, *process.RuleError, error) {
	var h process.Handoff
	var refusal *process.RuleError
	_, err := Update(ctx, s, mainID, func(run *process.Run) (bool, error) {
		refusal = nil
		if !run.Status.Open() {
			return false, ErrNoOpenRun
		}
		got, err := run.Assign(process.RoleID(role), ids, text, time.Now())
		var rerr *process.RuleError
		if errors.As(err, &rerr) {
			refusal = rerr
			return true, nil // record the refusal
		}
		if err != nil {
			return false, err
		}
		h = got
		return true, nil
	})
	if err != nil || refusal != nil {
		return nil, refusal, err
	}
	return &h, nil, nil
}

// Deliver asks for delivery; refused until the pack's delivery rule passes.
func Deliver(ctx context.Context, s RunStore, mainID, summary string) (*process.RuleError, error) {
	var refusal *process.RuleError
	_, err := Update(ctx, s, mainID, func(run *process.Run) (bool, error) {
		refusal = nil
		if !run.Status.Open() {
			return false, ErrNoOpenRun
		}
		var rerr *process.RuleError
		if err := run.RequestDeliver(summary); errors.As(err, &rerr) {
			refusal = rerr
		} else if err != nil {
			return false, err
		}
		return true, nil
	})
	return refusal, err
}

// CancelItems closes items that are no longer needed. A refusal (an item
// being worked on, an unknown or closed item) is returned as reason.
func CancelItems(ctx context.Context, s RunStore, mainID string, ids []string, reason string) ([]string, string, error) {
	if len(ids) == 0 {
		return nil, "", errors.New("no items")
	}
	if strings.TrimSpace(reason) == "" {
		return nil, "", errors.New("a reason is required")
	}
	var refused string
	var cancelled []string
	_, err := Update(ctx, s, mainID, func(run *process.Run) (bool, error) {
		refused, cancelled = "", nil
		if !run.Status.Open() {
			return false, ErrNoOpenRun
		}
		before := map[string]process.ItemStatus{}
		for _, it := range run.Items {
			before[it.ID] = it.Status
		}
		if err := run.CancelItems(ids, strings.TrimSpace(reason), time.Now()); err != nil {
			refused = err.Error()
			return false, nil
		}
		for _, it := range run.Items {
			if it.Status == process.ItemCancelled && before[it.ID] != process.ItemCancelled {
				cancelled = append(cancelled, it.ID)
			}
		}
		return true, nil
	})
	return cancelled, refused, err
}

// SubmitReport records a role's report for its running handoff attempt; the
// driver applies it when the turn ends.
func SubmitReport(ctx context.Context, s RunStore, mainID, handoff string, attempt int, rep process.Report) error {
	_, err := Update(ctx, s, mainID, func(run *process.Run) (bool, error) {
		return true, run.SubmitReport(handoff, attempt, rep)
	})
	return err
}

// RefusalResult is the tool result of a rule refusal.
func RefusalResult(r *process.RuleError) map[string]any {
	return map[string]any{"ok": false, "refused": true, "rule": r.Rule, "reason": r.Reason}
}

// StatusResult is the process_status tool result. leaseLive is reported
// when known.
func StatusResult(run *process.Run, leaseLive *bool) map[string]any {
	items := make([]map[string]any, 0, len(run.Items))
	for _, it := range run.Items {
		m := map[string]any{"id": it.ID, "kind": it.Kind, "title": it.Title, "owner": it.Owner, "status": it.Status}
		if it.Status == process.ItemCancelled {
			m["cancelled"] = strings.TrimPrefix(it.Answer, "cancelled: ")
		}
		if it.Parent != "" {
			m["parent"] = it.Parent
		}
		if it.Work != "" {
			m["work"] = it.Work
		}
		if it.Answer != "" {
			m["answer"] = it.Answer
		}
		if it.Loops > 0 {
			m["loops"] = it.Loops
		}
		items = append(items, m)
	}
	roles := map[string]any{}
	for id, rs := range run.Roles {
		if rs != nil {
			rm := map[string]any{"status": rs.Status, "turns": rs.Turns}
			if rs.Work != "" {
				rm["work"] = rs.Work
			}
			roles[string(id)] = rm
		}
	}
	// Handoffs not finished yet: their state, attempt and whether a restart
	// cut them off (they re-run by themselves; never assign them again).
	var open []map[string]any
	for _, h := range run.Handoffs {
		if h.Status != process.HandoffPending && h.Status != process.HandoffRunning {
			continue
		}
		m := map[string]any{"handoff": h.ID, "role": h.Role, "items": h.Items, "status": h.Status, "attempt": h.Attempt}
		if h.Work != "" {
			m["work"] = h.Work
		}
		if h.StartedAt != nil {
			m["startedAt"] = h.StartedAt
		}
		if h.Interrupted {
			m["interrupted"] = true
		}
		if h.Recoveries > 0 {
			m["recoveries"] = h.Recoveries
		}
		if h.Status == process.HandoffRunning && h.StartedAt != nil {
			m["elapsedSeconds"] = int(time.Since(*h.StartedAt).Seconds())
		}
		if p := h.Progress; p != nil {
			m["actions"], m["changes"], m["progressAt"] = p.Actions, p.Changes, p.UpdatedAt
		}
		if h.Redirects > 0 {
			m["redirects"] = h.Redirects
		}
		if h.StopRequest != nil {
			m["stopRequested"] = h.StopRequest.Mode
		}
		open = append(open, m)
	}
	var reports []map[string]any
	for _, h := range run.Handoffs {
		if h.Report == nil && h.Status != process.HandoffFailed {
			continue
		}
		m := map[string]any{"handoff": h.ID, "role": h.Role, "items": h.Items, "status": h.Status, "attempt": h.Attempt}
		if h.Recoveries > 0 {
			m["recoveries"] = h.Recoveries
		}
		if h.Report != nil {
			m["report"] = h.Report
		}
		if h.Error != "" {
			m["error"] = h.Error
		}
		reports = append(reports, m)
	}
	if len(reports) > 10 {
		reports = reports[len(reports)-10:]
	}
	out := map[string]any{"ok": true, "status": run.Status, "items": items, "roles": roles, "handoffs": open, "reports": reports, "delivered": run.Delivered}
	if len(run.Works) > 0 {
		var works []map[string]any
		for _, w := range run.WorkSummaries() {
			works = append(works, map[string]any{"id": w.ID, "title": w.Title, "status": w.Status, "open": w.Open, "done": w.Done, "total": w.Total})
		}
		out["works"] = works
	}
	if leaseLive != nil {
		out["leaseLive"] = *leaseLive
	}
	if run.RecoveredAt != nil {
		out["recoveredAt"] = run.RecoveredAt
		out["recoveries"] = run.Recoveries
	}
	if rerr := process.CheckDeliver(run); rerr != nil {
		out["deliverBlockedBy"] = rerr.Reason
	} else {
		out["deliverable"] = true
	}
	return out
}
