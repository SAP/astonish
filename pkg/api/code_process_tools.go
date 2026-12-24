package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"

	"github.com/SAP/astonish/pkg/process"
	"github.com/SAP/astonish/pkg/store"
)

// Orchestrator and role tools.
//
// The tools are generic: role and kind ids come from the run's frozen pack,
// and every write goes through the pack rule engine (process.CheckAssign /
// CheckDeliver) inside a compare-and-set update. Which tools a turn gets is
// decided here from the session binding and the process record, never from
// a client field: the main session with an open run gets the Orchestrator
// tools; a server-started role turn gets role_report only.

// CodeProcessItemArg is one item to create.
type CodeProcessItemArg struct {
	Kind   string `json:"kind" jsonschema:"Item kind id from the process pack."`
	Title  string `json:"title" jsonschema:"Short title."`
	Detail string `json:"detail,omitempty" jsonschema:"What exactly is needed."`
	Owner  string `json:"owner,omitempty" jsonschema:"Role id; required only for clarification kinds (whoever must answer)."`
	Parent string `json:"parent,omitempty" jsonschema:"Id of a related item (e.g. the work item a review checks)."`
}

type CodeProcessCreateArgs struct {
	Items []CodeProcessItemArg `json:"items" jsonschema:"Items to add to the board."`
}

type CodeProcessAssignArgs struct {
	Role    string   `json:"role" jsonschema:"Role id that gets the work."`
	Items   []string `json:"items" jsonschema:"Ids of the items to hand over."`
	Handoff string   `json:"handoff" jsonschema:"The message to the role: what to do, what to read. Never paste another agent's conversation."`
}

type CodeProcessStatusArgs struct{}

type CodeProcessCancelArgs struct {
	Items  []string `json:"items" jsonschema:"Ids of the items that are no longer needed."`
	Reason string   `json:"reason" jsonschema:"Why they are no longer needed (shown on the board)."`
}

type CodeProcessInterruptArgs struct {
	Handoff string `json:"handoff" jsonschema:"Id of the running handoff (H-n) to interrupt."`
	Mode    string `json:"mode" jsonschema:"redirect: stop the turn and re-run the handoff with your correction; stop: end the turn and fail the handoff (its items can be reassigned or cancelled)."`
	Reason  string `json:"reason" jsonschema:"Why. For redirect this is the correction the agent gets at the top of its next handoff message."`
}

type CodeProcessDeliverArgs struct {
	Summary string `json:"summary,omitempty" jsonschema:"What was delivered, for the pull request."`
}

// CodeRoleReportArgs is the body of role_report.
type CodeRoleReportArgs struct {
	Status    string             `json:"status" jsonschema:"done, blocked or findings."`
	Summary   string             `json:"summary" jsonschema:"What you did or found, for the Orchestrator. For a question you were asked: the answer."`
	Questions []process.Question `json:"questions,omitempty" jsonschema:"When blocked: one question per topic, each with the role id that can answer it."`
	Findings  []process.Finding  `json:"findings,omitempty" jsonschema:"When reviewing: one finding per problem."`
	Verdict   string             `json:"verdict,omitempty" jsonschema:"When reviewing: approved or changes_requested."`
	Docs      []string           `json:"docs,omitempty" jsonschema:"Bare file names of the feature documents you wrote."`
	Risk      string             `json:"risk,omitempty" jsonschema:"Optional: low, medium or high — the risk of the change you assessed (e.g. migrations, authentication)."`
}

func (a CodeRoleReportArgs) report() process.Report {
	return process.Report{Status: process.ReportStatus(a.Status), Summary: a.Summary, Questions: a.Questions,
		Findings: a.Findings, Verdict: process.Verdict(a.Verdict), Docs: a.Docs, Risk: process.RiskLevel(a.Risk)}
}

// --- shared operations (tools and the scripted Orchestrator) -----------------

var errCodeNoOpenRun = errors.New("there is no open process run in this session")

func codeOpCreateItems(ctx context.Context, ps store.CodeProjectStore, mainID string, items []CodeProcessItemArg) ([]process.Item, error) {
	if len(items) == 0 {
		return nil, errors.New("no items")
	}
	var created []process.Item
	_, _, err := codeUpdateRun(ctx, ps, mainID, func(run *process.Run) (bool, error) {
		created = nil
		if !run.Status.Open() {
			return false, errCodeNoOpenRun
		}
		now := time.Now()
		for i, a := range items {
			it, err := run.CreateItem(process.KindID(a.Kind), a.Title, a.Detail, process.RoleID(a.Owner), a.Parent, now)
			if err != nil {
				return false, fmt.Errorf("items[%d]: %w", i, err)
			}
			created = append(created, *it)
		}
		return true, nil
	})
	return created, err
}

// codeOpAssign hands items to a role. A rule refusal is returned as the
// *process.RuleError and is recorded on the run.
func codeOpAssign(ctx context.Context, ps store.CodeProjectStore, mainID, role string, ids []string, text string) (*process.Handoff, *process.RuleError, error) {
	var h process.Handoff
	var refusal *process.RuleError
	_, _, err := codeUpdateRun(ctx, ps, mainID, func(run *process.Run) (bool, error) {
		refusal = nil
		if !run.Status.Open() {
			return false, errCodeNoOpenRun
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

func codeOpDeliver(ctx context.Context, ps store.CodeProjectStore, mainID, summary string) (*process.RuleError, error) {
	var refusal *process.RuleError
	_, _, err := codeUpdateRun(ctx, ps, mainID, func(run *process.Run) (bool, error) {
		refusal = nil
		if !run.Status.Open() {
			return false, errCodeNoOpenRun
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

// codeOpCancelItems closes items that are no longer needed. A refusal (an
// item being worked on, an unknown or closed item) is returned as reason.
func codeOpCancelItems(ctx context.Context, ps store.CodeProjectStore, mainID string, ids []string, reason string) ([]string, string, error) {
	if len(ids) == 0 {
		return nil, "", errors.New("no items")
	}
	if strings.TrimSpace(reason) == "" {
		return nil, "", errors.New("a reason is required")
	}
	var refused string
	var cancelled []string
	_, _, err := codeUpdateRun(ctx, ps, mainID, func(run *process.Run) (bool, error) {
		refused, cancelled = "", nil
		if !run.Status.Open() {
			return false, errCodeNoOpenRun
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

// codeOpInterrupt records the Orchestrator's request to redirect or stop a
// running handoff. A refusal (board or interrupt_limit) is returned as the
// *process.RuleError and recorded on the run.
func codeOpInterrupt(ctx context.Context, ps store.CodeProjectStore, mainID, handoff, mode, reason string) (*process.RuleError, error) {
	var refusal *process.RuleError
	_, _, err := codeUpdateRun(ctx, ps, mainID, func(run *process.Run) (bool, error) {
		refusal = nil
		if !run.Status.Open() {
			return false, errCodeNoOpenRun
		}
		err := run.RequestInterrupt(strings.TrimSpace(handoff), process.InterruptMode(strings.TrimSpace(mode)), reason, time.Now())
		var rerr *process.RuleError
		if errors.As(err, &rerr) {
			refusal = rerr
			return rerr.Rule != "board", nil // rule refusals are recorded
		}
		if err != nil {
			return false, err
		}
		return true, nil
	})
	return refusal, err
}

func codeRefusalResult(r *process.RuleError) map[string]any {
	return map[string]any{"ok": false, "refused": true, "rule": r.Rule, "reason": r.Reason}
}

func codeStatusResult(run *process.Run, rec *store.CodeProcessRecord) map[string]any {
	items := make([]map[string]any, 0, len(run.Items))
	for _, it := range run.Items {
		m := map[string]any{"id": it.ID, "kind": it.Kind, "title": it.Title, "owner": it.Owner, "status": it.Status}
		if it.Status == process.ItemCancelled {
			m["cancelled"] = strings.TrimPrefix(it.Answer, "cancelled: ")
		}
		if it.Parent != "" {
			m["parent"] = it.Parent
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
			roles[string(id)] = map[string]any{"status": rs.Status, "turns": rs.Turns}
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
	if rec != nil {
		out["leaseLive"] = codeLeaseLive(rec, time.Now())
	}
	if run.RecoveredAt != nil {
		out["recoveredAt"] = run.RecoveredAt
		out["recoveries"] = run.Recoveries
	}
	if gates := codeStatusGates(run); len(gates) > 0 {
		out["gates"] = gates
		out["pendingGates"] = len(run.PendingGates())
	}
	if run.Risk != "" {
		out["risk"] = run.Risk
	}
	if rerr := process.CheckDeliver(run); rerr != nil {
		out["deliverBlockedBy"] = rerr.Reason
	} else {
		out["deliverable"] = true
	}
	return out
}

// codeStatusGates lists the pending gates, then the last 5 decided ones.
func codeStatusGates(run *process.Run) []map[string]any {
	view := func(g *process.Gate) map[string]any {
		paths := make([]string, len(g.Docs))
		for i, d := range g.Docs {
			paths[i] = d.Path
		}
		m := map[string]any{"gate": g.ID, "spec": g.Spec, "kind": g.Kind, "item": g.Item, "status": g.Status,
			"documents": paths, "blocks": g.Blocks, "approver": g.Approver}
		if g.Feedback != "" {
			m["feedback"] = g.Feedback
		}
		return m
	}
	var out, decided []map[string]any
	for i := range run.Gates {
		g := &run.Gates[i]
		if g.Status == process.GatePending {
			out = append(out, view(g))
		} else {
			decided = append(decided, view(g))
		}
	}
	if len(decided) > 5 {
		decided = decided[len(decided)-5:]
	}
	return append(out, decided...)
}

// codeOpDecideGate records the user's decision on a gate. It is called only
// by the owner-authorized HTTP route; no tool or script op reaches it.
func codeOpDecideGate(ctx context.Context, ps store.CodeProjectStore, mainID, gateID string, approve bool, feedback, by string) (*process.Run, error) {
	run, _, err := codeUpdateRun(ctx, ps, mainID, func(run *process.Run) (bool, error) {
		if err := run.DecideGate(gateID, approve, feedback, by, time.Now()); err != nil {
			return false, err
		}
		return true, nil
	})
	return run, err
}

// --- tool construction ------------------------------------------------------

// codeProcessTools returns the process tools for a Code Cloud turn in
// sessionID (nil when none apply).
func codeProcessTools(r *http.Request, sessionID string) []tool.Tool {
	ps := codeProjectStore(r)
	if ps == nil {
		return nil
	}
	if tr, ok := codeTurnRoleFrom(r.Context()); ok && tr.Role != "" {
		if t := codeRoleReportTool(ps, tr); t != nil {
			return []tool.Tool{t}
		}
		return nil
	}
	if _, isRole := codeRoleMain(r, sessionID); isRole {
		return nil
	}
	run, _, err := codeLoadRun(r.Context(), ps, sessionID)
	if err != nil || run == nil || !run.Status.Open() {
		return nil
	}
	return codeOrchestratorTools(ps, sessionID, &run.Pack)
}

func codePackRoleList(p *process.Pack) string {
	var parts []string
	for _, r := range p.Roles {
		parts = append(parts, string(r.ID)+" ("+r.Name+")")
	}
	return strings.Join(parts, ", ")
}

func codePackKindList(p *process.Pack) string {
	var parts []string
	for _, k := range p.Kinds {
		s := string(k.ID) + " (" + k.Label
		if k.Clarification {
			s += ", needs an owner"
		} else {
			s += ", owner " + string(k.Owner)
		}
		parts = append(parts, s+")")
	}
	return strings.Join(parts, ", ")
}

func codeOrchestratorTools(ps store.CodeProjectStore, mainID string, p *process.Pack) []tool.Tool {
	var out []tool.Tool
	add := func(t tool.Tool, err error) {
		if err != nil {
			slog.Warn("code process tool", "error", err)
			return
		}
		out = append(out, t)
	}
	add(functiontool.New(functiontool.Config{
		Name:        "process_create_items",
		Description: "Add work items to the process board. Kinds: " + codePackKindList(p) + ". Returns the new item ids.",
	}, func(ctx tool.Context, args CodeProcessCreateArgs) (map[string]any, error) {
		created, err := codeOpCreateItems(ctx, ps, mainID, args.Items)
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}, nil
		}
		ids := make([]string, len(created))
		for i, it := range created {
			ids[i] = it.ID
		}
		return map[string]any{"ok": true, "created": ids}, nil
	}))
	add(functiontool.New(functiontool.Config{
		Name: "process_assign",
		Description: "Hand work items to a role with a short handoff message. Roles: " + codePackRoleList(p) +
			". The process rules are checked; a refusal names the rule and the reason. The role works after your turn ends; you get its report.",
	}, func(ctx tool.Context, args CodeProcessAssignArgs) (map[string]any, error) {
		h, refusal, err := codeOpAssign(ctx, ps, mainID, args.Role, args.Items, args.Handoff)
		switch {
		case err != nil:
			return map[string]any{"ok": false, "error": err.Error()}, nil
		case refusal != nil:
			return codeRefusalResult(refusal), nil
		}
		return map[string]any{"ok": true, "handoff": h.ID, "role": h.Role, "items": h.Items}, nil
	}))
	add(functiontool.New(functiontool.Config{
		Name: "process_status",
		Description: "Show the process board: items, roles, the handoffs not finished yet (attempt, whether a server restart interrupted them, " +
			"and for a working agent its elapsed time, latest actions and workspace changes), " +
			"the latest reports, the approval gates (pending ones wait for the user's decision on the approval card) and whether delivery is allowed. A handoff marked interrupted re-runs by itself: wait for its report and never assign its items again.",
	}, func(ctx tool.Context, _ CodeProcessStatusArgs) (map[string]any, error) {
		run, rec, err := codeLoadRun(ctx, ps, mainID)
		if err != nil || run == nil {
			return map[string]any{"ok": false, "error": errCodeNoOpenRun.Error()}, nil
		}
		return codeStatusResult(run, rec), nil
	}))
	add(functiontool.New(functiontool.Config{
		Name: "process_cancel_items",
		Description: "Cancel work items that are no longer needed (for example a duplicate, or work the user dropped), with a reason. " +
			"Cancelled items count as closed for delivery. Items being worked on cannot be cancelled. " +
			"Do not use it for a handoff interrupted by a server restart: interrupted handoffs re-run by themselves.",
	}, func(ctx tool.Context, args CodeProcessCancelArgs) (map[string]any, error) {
		cancelled, refused, err := codeOpCancelItems(ctx, ps, mainID, args.Items, args.Reason)
		switch {
		case err != nil:
			return map[string]any{"ok": false, "error": err.Error()}, nil
		case refused != "":
			return map[string]any{"ok": false, "refused": true, "reason": refused}, nil
		}
		return map[string]any{"ok": true, "cancelled": cancelled}, nil
	}))
	add(functiontool.New(functiontool.Config{
		Name: "process_interrupt",
		Description: "Stop or redirect an agent that is working right now (a running handoff). Check process_status first (elapsed time, actions, changes). " +
			"Use mode redirect when the direction is wrong (a misread or changed requirement, a wrong approach, superseded work): the agent stops and re-runs the handoff with your reason as a correction, continuing from the workspace. " +
			"Use mode stop when the work is no longer needed: the handoff fails and its items can be reassigned or cancelled. " +
			"If the work only needs additions or small fixes, let it finish and add a follow-up item instead. The agent stops within seconds; you are told the outcome in the next report.",
	}, func(ctx tool.Context, args CodeProcessInterruptArgs) (map[string]any, error) {
		refusal, err := codeOpInterrupt(ctx, ps, mainID, args.Handoff, args.Mode, args.Reason)
		switch {
		case err != nil:
			return map[string]any{"ok": false, "error": err.Error()}, nil
		case refusal != nil:
			return codeRefusalResult(refusal), nil
		}
		return map[string]any{"ok": true, "handoff": args.Handoff, "mode": args.Mode, "stopping": true}, nil
	}))
	add(functiontool.New(functiontool.Config{
		Name:        "process_deliver",
		Description: "Deliver the work (commit and open the pull request for project sessions). Refused until the pack's delivery rule passes.",
	}, func(ctx tool.Context, args CodeProcessDeliverArgs) (map[string]any, error) {
		refusal, err := codeOpDeliver(ctx, ps, mainID, args.Summary)
		switch {
		case err != nil:
			return map[string]any{"ok": false, "error": err.Error()}, nil
		case refusal != nil:
			return codeRefusalResult(refusal), nil
		}
		return map[string]any{"ok": true, "delivering": true}, nil
	}))
	return out
}

func codeRoleReportTool(ps store.CodeProjectStore, tr codeTurnRole) tool.Tool {
	t, err := functiontool.New(functiontool.Config{
		Name:        "role_report",
		Description: "End your turn with a report to the Orchestrator: status done, blocked (with questions, each tagged with the role id that can answer) or findings (reviews: findings and a verdict). Call it exactly once, as your last action.",
	}, func(ctx tool.Context, args CodeRoleReportArgs) (map[string]any, error) {
		_, _, err := codeUpdateRun(ctx, ps, tr.Main, func(run *process.Run) (bool, error) {
			return true, run.SubmitReport(tr.Handoff, tr.Attempt, args.report())
		})
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}, nil
		}
		return map[string]any{"ok": true, "note": "Report recorded. Finish your turn now."}, nil
	})
	if err != nil {
		slog.Warn("code role_report tool", "error", err)
		return nil
	}
	return t
}

// --- scripted Orchestrator and roles (test routes only) ---------------------

// codeScriptStep is one step of a scripted Orchestrator. Item refs are
// labels set by earlier create steps, or literal item ids.
type codeScriptStep struct {
	Op     string          `json:"op"` // create, assign, expect_refusal, deliver, expect_deliver_refused, wait
	Label  string          `json:"label,omitempty"`
	Kind   string          `json:"kind,omitempty"`
	Title  string          `json:"title,omitempty"`
	Detail string          `json:"detail,omitempty"`
	Owner  string          `json:"owner,omitempty"`
	Parent string          `json:"parent,omitempty"`
	Role   string          `json:"role,omitempty"`
	Items  []string        `json:"items,omitempty"`
	Text   string          `json:"text,omitempty"`
	Expect string          `json:"expect,omitempty"`
	Report *process.Report `json:"report,omitempty"`
	// Delay (a Go duration) overrides how long this assign's scripted role
	// turn takes, so restart checks can kill the daemon mid-turn.
	Delay string `json:"delay,omitempty"`
	// Writes are extra feature documents (bare name → content) the scripted
	// role writes after its turn.
	Writes map[string]string `json:"writes,omitempty"`
}

// codeScriptOps: wait_gates ends the turn while a gate is pending (the
// step is retried next turn); on_changes is the scripted owner's report for
// a "request changes" re-run of its item (never played by the Orchestrator).
var codeScriptOps = map[string]bool{"create": true, "assign": true, "expect_refusal": true, "deliver": true, "expect_deliver_refused": true, "wait": true,
	"wait_gates": true, "on_changes": true}

func codeParseScript(raw json.RawMessage) ([]codeScriptStep, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var steps []codeScriptStep
	if err := json.Unmarshal(raw, &steps); err != nil {
		return nil, err
	}
	for i, s := range steps {
		if !codeScriptOps[s.Op] {
			return nil, fmt.Errorf("steps[%d]: unknown op %q", i, s.Op)
		}
		if s.Op == "assign" && s.Report == nil {
			return nil, fmt.Errorf("steps[%d]: assign needs a report for the scripted role", i)
		}
		if s.Op == "on_changes" && (len(s.Items) != 1 || s.Report == nil) {
			return nil, fmt.Errorf("steps[%d]: on_changes needs one item and a report", i)
		}
		for name := range s.Writes {
			if name == "" || name == ".." || strings.Contains(name, "/") {
				return nil, fmt.Errorf("steps[%d]: writes: %q is not a bare file name", i, name)
			}
		}
	}
	return steps, nil
}

func codeScriptRef(run *process.Run, ref string) string {
	if id, ok := run.ScriptLabels[ref]; ok {
		return id
	}
	return ref
}

func codeScriptRefs(run *process.Run, refs []string) []string {
	out := make([]string, len(refs))
	for i, r := range refs {
		out[i] = codeScriptRef(run, r)
	}
	return out
}

// scriptedOrchestrator plays script steps from the run's cursor up to the
// next wait. It persists the turn into the main session like a model turn.
func (e *codeProcessEnv) scriptedOrchestrator(ctx context.Context, msg string) codeTurnResult {
	select {
	case <-ctx.Done():
		return codeTurnResult{Err: ctx.Err()}
	case <-time.After(codeScriptedStageDelay):
	}
	run, _, err := codeLoadRun(ctx, e.ps, e.sessionID)
	if err != nil || run == nil {
		return codeTurnResult{Err: fmt.Errorf("scripted orchestrator: %v", err)}
	}
	steps, err := codeParseScript(run.Script)
	if err != nil {
		return codeTurnResult{Err: err}
	}
	if e.persist != nil {
		e.persist(ctx, e.sessionID, "user", msg)
	}
	var log []string
	fail := func(err error) codeTurnResult {
		log = append(log, "script failed: "+err.Error())
		if e.persist != nil {
			e.persist(ctx, e.sessionID, "model", strings.Join(log, "\n"))
		}
		_, _, _ = codeUpdateRun(ctx, e.ps, e.sessionID, func(cur *process.Run) (bool, error) {
			if !cur.Status.Open() && cur.Status != process.RunRunning {
				return false, nil
			}
			return cur.Fail("scripted orchestrator: "+err.Error(), time.Now()) == nil, nil
		})
		return codeTurnResult{Err: err}
	}
	pos := run.ScriptPos
	advance := func(to int) {
		_, _, _ = codeUpdateRun(ctx, e.ps, e.sessionID, func(cur *process.Run) (bool, error) {
			cur.ScriptPos = to
			return true, nil
		})
	}
	// stopped reports a step that hit a run paused or cancelled meanwhile:
	// the step is retried after a resume.
	stopped := func(err error) bool { return errors.Is(err, errCodeNoOpenRun) }
	for pos < len(steps) {
		s := steps[pos]
		if s.Op == "wait" {
			advance(pos + 1)
			break
		}
		if s.Op == "on_changes" {
			pos++
			advance(pos)
			continue
		}
		if s.Op == "wait_gates" {
			cur, _, err := codeLoadRun(ctx, e.ps, e.sessionID)
			if err != nil || cur == nil {
				return fail(fmt.Errorf("load run: %v", err))
			}
			if len(cur.PendingGates()) > 0 {
				log = append(log, "Waiting for the user's approval.")
				break // retried next turn
			}
			pos++
			advance(pos)
			continue
		}
		cur, _, err := codeLoadRun(ctx, e.ps, e.sessionID)
		if err != nil || cur == nil {
			return fail(fmt.Errorf("load run: %v", err))
		}
		if !cur.Status.Open() {
			return codeTurnResult{Err: errCodeNoOpenRun}
		}
		switch s.Op {
		case "create":
			parent := ""
			if s.Parent != "" {
				parent = codeScriptRef(cur, s.Parent)
			}
			created, err := codeOpCreateItems(ctx, e.ps, e.sessionID, []CodeProcessItemArg{{Kind: s.Kind, Title: s.Title, Detail: s.Detail, Owner: s.Owner, Parent: parent}})
			if stopped(err) {
				return codeTurnResult{Err: err}
			}
			if err != nil {
				return fail(fmt.Errorf("step %d create: %w", pos, err))
			}
			id := created[0].ID
			if s.Label != "" {
				_, _, _ = codeUpdateRun(ctx, e.ps, e.sessionID, func(cur *process.Run) (bool, error) {
					if cur.ScriptLabels == nil {
						cur.ScriptLabels = map[string]string{}
					}
					cur.ScriptLabels[s.Label] = id
					return true, nil
				})
			}
			log = append(log, fmt.Sprintf("process_create_items → %s %s", id, s.Title))
		case "assign", "expect_refusal":
			ids := codeScriptRefs(cur, s.Items)
			h, refusal, err := codeOpAssign(ctx, e.ps, e.sessionID, s.Role, ids, s.Text)
			if stopped(err) {
				return codeTurnResult{Err: err}
			}
			if err != nil {
				return fail(fmt.Errorf("step %d assign: %w", pos, err))
			}
			if s.Op == "expect_refusal" {
				if refusal == nil || !strings.Contains(refusal.Reason, s.Expect) {
					return fail(fmt.Errorf("step %d: expected a refusal containing %q, got %+v", pos, s.Expect, refusal))
				}
				log = append(log, fmt.Sprintf("process_assign %s %v → refused (%s): %s", s.Role, ids, refusal.Rule, refusal.Reason))
				break
			}
			if refusal != nil {
				return fail(fmt.Errorf("step %d: assign refused: %s", pos, refusal.Reason))
			}
			step := pos
			_, _, _ = codeUpdateRun(ctx, e.ps, e.sessionID, func(cur *process.Run) (bool, error) {
				if cur.ScriptLabels == nil {
					cur.ScriptLabels = map[string]string{}
				}
				cur.ScriptLabels["handoff:"+h.ID] = strconv.Itoa(step)
				return true, nil
			})
			log = append(log, fmt.Sprintf("process_assign %s %v → %s", s.Role, ids, h.ID))
		case "deliver", "expect_deliver_refused":
			refusal, err := codeOpDeliver(ctx, e.ps, e.sessionID, s.Text)
			if stopped(err) {
				return codeTurnResult{Err: err}
			}
			if err != nil {
				return fail(fmt.Errorf("step %d deliver: %w", pos, err))
			}
			if s.Op == "expect_deliver_refused" {
				if refusal == nil || !strings.Contains(refusal.Reason, s.Expect) {
					return fail(fmt.Errorf("step %d: expected delivery refused with %q, got %+v", pos, s.Expect, refusal))
				}
				log = append(log, "process_deliver → refused: "+refusal.Reason)
				break
			}
			if refusal != nil {
				return fail(fmt.Errorf("step %d: delivery refused: %s", pos, refusal.Reason))
			}
			log = append(log, "process_deliver → delivering")
		}
		pos++
		advance(pos)
	}
	if len(log) == 0 {
		log = append(log, "Nothing to do.")
	}
	if e.persist != nil {
		e.persist(ctx, e.sessionID, "model", strings.Join(log, "\n"))
	}
	return codeTurnResult{FinalText: strings.Join(log, "\n")}
}

// scriptedRole plays a role turn: it writes the documents the items
// produce, records code work, persists the handoff and a reply in the role
// session, and returns the script's report.
func (e *codeProcessEnv) scriptedRole(ctx context.Context, run *process.Run, h *process.Handoff, sid, msg string) (*process.Report, error) {
	steps, err := codeParseScript(run.Script)
	if err != nil {
		return nil, err
	}
	idx, err := strconv.Atoi(run.ScriptLabels["handoff:"+h.ID])
	if err != nil && h.Gate != "" && len(h.Items) > 0 {
		// A re-run the user's "request changes" queued: the last on_changes
		// step for this item scripts it.
		idx = -1
		for i, s := range steps {
			if s.Op == "on_changes" && codeScriptRef(run, s.Items[0]) == h.Items[0] {
				idx = i
			}
		}
		if idx >= 0 {
			err = nil
		}
	}
	if err != nil || idx < 0 || idx >= len(steps) || steps[idx].Report == nil {
		return nil, fmt.Errorf("no scripted report for %s", h.ID)
	}
	delay := codeScriptedStageDelay
	if d, err := time.ParseDuration(steps[idx].Delay); err == nil && d >= 0 {
		delay = d
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(delay):
	}
	rep := *steps[idx].Report
	if e.persist != nil {
		e.persist(ctx, sid, "user", msg)
	}
	for _, id := range h.Items {
		it := run.Item(id)
		if it == nil {
			continue
		}
		k := run.Pack.Kind(it.Kind)
		if k == nil {
			continue
		}
		if k.Produces != "" && rep.Status != process.ReportBlocked {
			content := "# " + k.Label + "\n\n" + run.Request + "\n\n" + it.Title + "\n"
			if k.Review {
				content = "Verdict: " + string(rep.Verdict) + "\n\n" + rep.Summary + "\n"
			}
			if err := e.write(ctx, run.FeatureDir+"/"+k.Produces, content); err != nil {
				return nil, err
			}
		}
		if k.Work && rep.Status == process.ReportDone {
			if err := e.appendLine(ctx, "SCRIPTED.md", fmt.Sprintf("%s %s: %s", run.Feature, it.ID, it.Title)); err != nil {
				return nil, err
			}
		}
	}
	names := make([]string, 0, len(steps[idx].Writes))
	for name := range steps[idx].Writes {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if err := e.write(ctx, run.FeatureDir+"/"+name, steps[idx].Writes[name]); err != nil {
			return nil, err
		}
	}
	reply := "role_report · " + string(rep.Status) + ": " + rep.Summary
	if codeScriptedStreamEnabled() {
		codeScriptedStream(ctx, sid, run.Pack.RoleName(h.Role)+" is working on "+strings.Join(h.Items, ", ")+"… "+reply)
	}
	if e.persist != nil {
		e.persist(ctx, sid, "model", reply)
	}
	return &rep, nil
}

// codeScriptedStreamEnabled reports whether scripted role turns stream
// through a registered runner (test-only: the UI live-attach check).
func codeScriptedStreamEnabled() bool {
	return codeTestRoutesEnabled() && os.Getenv("ASTONISH_CODE_PROCESS_SCRIPTED_STREAM") == "1"
}

// codeScriptedStreamDuration is how long a scripted role turn streams.
var codeScriptedStreamDuration = 6 * time.Second

// codeScriptedStream registers a runner for sessionID that streams text
// for a few seconds, so a browser watching the session attaches to it
// exactly as to a model turn.
func codeScriptedStream(ctx context.Context, sessionID, text string) {
	runner := newChatRunner(sessionID, "", codeTurnAppName, false)
	reg := getChatRunnerRegistry()
	if reg.Get(sessionID) != nil {
		return
	}
	reg.Register(sessionID, runner)
	defer reg.Unregister(sessionID)
	words := strings.Fields(text)
	step := codeScriptedStreamDuration / time.Duration(max(1, len(words)))
	for i, w := range words {
		if i > 0 {
			w = " " + w
		}
		runner.emitEvent("text", map[string]any{"text": w})
		select {
		case <-ctx.Done():
		case <-time.After(step):
		}
	}
	runner.emitEvent("done", map[string]any{"done": true})
	runner.doneMu.Lock()
	runner.done = true
	runner.doneMu.Unlock()
	close(runner.titleDone)
	runner.closeSubscribers()
}
