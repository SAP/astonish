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

	"github.com/SAP/astonish/pkg/agentteam"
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
	Owner  string `json:"owner,omitempty" jsonschema:"Role id. Required for kinds listed with \"needs an owner\" in this tool's description (the role that does or answers it); other kinds have a fixed owner."`
	Parent string `json:"parent,omitempty" jsonschema:"Id of a related item (e.g. the work item a review checks)."`
	Work   string `json:"work,omitempty" jsonschema:"Bots: the work this task belongs to (a short slug such as market-report); required unless parent is set. Reuse an active work for a follow-up or change; use a new slug for a new request. A task with a parent inherits its work."`
	// WorkTitle names a new work (Bots).
	WorkTitle string `json:"work_title,omitempty" jsonschema:"Bots: a readable title when this task starts a new work (e.g. 'Q3 market report')."`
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
	Status    string                `json:"status" jsonschema:"done, blocked or findings."`
	Summary   string                `json:"summary" jsonschema:"What you did or found, for the Orchestrator. For a question you were asked: the answer."`
	Questions []process.Question    `json:"questions,omitempty" jsonschema:"When blocked: one question per topic, each with the role id that can answer it."`
	Findings  []process.Finding     `json:"findings,omitempty" jsonschema:"When reviewing: one finding per problem, each with severity blocking (must be fixed before delivery; the default) or minor (worth noting, no fix round)."`
	Verdict   string                `json:"verdict,omitempty" jsonschema:"When reviewing: approved (no blocking findings; minor findings may be listed) or changes_requested (at least one blocking finding)."`
	Docs      []string              `json:"docs,omitempty" jsonschema:"Working documents you wrote (paths relative to the feature or outputs folder): records, ledgers, notes. Kept in the workspace, not sent to the user."`
	Risk      string                `json:"risk,omitempty" jsonschema:"Optional: low, medium or high — the risk of the change you assessed (e.g. migrations, authentication)."`
	Artifacts []process.ArtifactRef `json:"artifacts,omitempty" jsonschema:"Only the files the user should receive from this step (at an approval gate: the single review document); name is the path relative to the outputs folder (e.g. gpt-ada/GPT-Ada.review.md)."`
	Unmet     []string              `json:"unmet,omitempty" jsonschema:"Requirements of the request or of the user's process that you could not meet, one per entry. Empty when everything was met."`
}

func (a CodeRoleReportArgs) report() process.Report {
	return process.Report{Status: process.ReportStatus(a.Status), Summary: a.Summary, Questions: a.Questions,
		Findings: a.Findings, Verdict: process.Verdict(a.Verdict), Docs: a.Docs, Risk: process.RiskLevel(a.Risk),
		Artifacts: a.Artifacts, Unmet: a.Unmet}
}

// --- shared operations (tools and the scripted Orchestrator) -----------------

var errCodeNoOpenRun = agentteam.ErrNoOpenRun

func codeItemArgs(items []CodeProcessItemArg) []agentteam.ItemArg {
	out := make([]agentteam.ItemArg, len(items))
	for i, a := range items {
		out[i] = agentteam.ItemArg{Kind: a.Kind, Title: a.Title, Detail: a.Detail, Owner: a.Owner, Parent: a.Parent, Work: a.Work, WorkTitle: a.WorkTitle}
	}
	return out
}

func codeOpCreateItems(ctx context.Context, ps store.CodeProjectStore, mainID string, items []CodeProcessItemArg) ([]process.Item, error) {
	return agentteam.CreateItems(ctx, codeRunStore{ps: ps}, mainID, codeItemArgs(items))
}

// codeOpAssign hands items to a role. A rule refusal is returned as the
// *process.RuleError and is recorded on the run.
func codeOpAssign(ctx context.Context, ps store.CodeProjectStore, mainID, role string, ids []string, text string) (*process.Handoff, *process.RuleError, error) {
	return agentteam.Assign(ctx, codeRunStore{ps: ps}, mainID, role, ids, text)
}

func codeOpDeliver(ctx context.Context, ps store.CodeProjectStore, mainID, summary string) (*process.RuleError, error) {
	return agentteam.Deliver(ctx, codeRunStore{ps: ps}, mainID, summary)
}

// codeOpCancelItems closes items that are no longer needed.
func codeOpCancelItems(ctx context.Context, ps store.CodeProjectStore, mainID string, ids []string, reason string) ([]string, string, error) {
	return agentteam.CancelItems(ctx, codeRunStore{ps: ps}, mainID, ids, reason)
}

// codeOpInterrupt records the Orchestrator's request to redirect or stop a
// running handoff.
func codeOpInterrupt(ctx context.Context, ps store.CodeProjectStore, mainID, handoff, mode, reason string) (*process.RuleError, error) {
	return agentteam.Interrupt(ctx, codeRunStore{ps: ps}, mainID, handoff, mode, reason)
}

func codeRefusalResult(r *process.RuleError) map[string]any { return agentteam.RefusalResult(r) }

func codeStatusResult(run *process.Run, rec *store.CodeProcessRecord) map[string]any {
	var out map[string]any
	if rec == nil {
		out = agentteam.StatusResult(run, nil)
	} else {
		live := codeLeaseLive(rec, time.Now())
		out = agentteam.StatusResult(run, &live)
	}
	if gates := codeStatusGates(run); len(gates) > 0 {
		out["gates"] = gates
		out["pendingGates"] = len(run.PendingGates())
	}
	if run.Risk != "" {
		out["risk"] = run.Risk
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
		if k.Clarification || k.AnyOwner {
			s += ", needs an owner"
		} else {
			s += ", owner " + string(k.Owner)
		}
		parts = append(parts, s+")")
	}
	return strings.Join(parts, ", ")
}

func codeOrchestratorTools(ps store.CodeProjectStore, mainID string, p *process.Pack) []tool.Tool {
	// Code roles keep one session for the run: work labels are dropped.
	return teamOrchestratorTools(codeRunStore{ps: ps}, mainID, p, false,
		"Deliver the work (commit and open the pull request for project sessions). Refused until the pack's delivery rule passes.",
		func(ctx context.Context) map[string]any {
			run, rec, err := codeLoadRun(ctx, ps, mainID)
			if err != nil || run == nil {
				return map[string]any{"ok": false, "error": errCodeNoOpenRun.Error()}
			}
			return codeStatusResult(run, rec)
		})
}

// teamOrchestratorTools builds the Orchestrator tools over any run store.
// works keeps the items' work labels (Bots); without it they are dropped.
func teamOrchestratorTools(rs agentteam.RunStore, mainID string, p *process.Pack, works bool, deliverDesc string, status func(context.Context) map[string]any) []tool.Tool {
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
		created, err := agentteam.CreateItemsWithWork(ctx, rs, mainID, codeItemArgs(args.Items), works)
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
		h, refusal, err := agentteam.Assign(ctx, rs, mainID, args.Role, args.Items, args.Handoff)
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
		return status(ctx), nil
	}))
	add(functiontool.New(functiontool.Config{
		Name: "process_cancel_items",
		Description: "Cancel work items that are no longer needed (for example a duplicate, or work the user dropped), with a reason. " +
			"Cancelled items count as closed for delivery. Items being worked on cannot be cancelled. " +
			"Do not use it for a handoff interrupted by a server restart: interrupted handoffs re-run by themselves.",
	}, func(ctx tool.Context, args CodeProcessCancelArgs) (map[string]any, error) {
		cancelled, refused, err := agentteam.CancelItems(ctx, rs, mainID, args.Items, args.Reason)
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
		refusal, err := agentteam.Interrupt(ctx, rs, mainID, args.Handoff, args.Mode, args.Reason)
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
		Description: deliverDesc,
	}, func(ctx tool.Context, args CodeProcessDeliverArgs) (map[string]any, error) {
		refusal, err := agentteam.Deliver(ctx, rs, mainID, args.Summary)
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
	return teamRoleReportTool(codeRunStore{ps: ps}, tr)
}

// teamRoleReportTool is role_report over any run store.
func teamRoleReportTool(rs agentteam.RunStore, tr codeTurnRole) tool.Tool {
	t, err := functiontool.New(functiontool.Config{
		Name:        "role_report",
		Description: "End your turn with a report to the Orchestrator: status done, blocked (with questions, each tagged with the role id that can answer) or findings (reviews: findings and a verdict). A review is approved when it has no blocking findings (minor findings may be listed with it) and changes_requested when at least one finding is blocking. Call it exactly once, as your last action.",
	}, func(ctx tool.Context, args CodeRoleReportArgs) (map[string]any, error) {
		if err := agentteam.SubmitReport(ctx, rs, tr.Main, tr.Handoff, tr.Attempt, args.report()); err != nil {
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
	// RoleSpec is the role a propose_role step proposes (Bots).
	RoleSpec *process.RoleSpec `json:"roleSpec,omitempty"`
	// Bot and Project name the target of a bot_handoff / code_request step
	// (Bots); Text is the request.
	Bot     string `json:"bot,omitempty"`
	Project string `json:"project,omitempty"`
	// Target, Mode and Process are a code_request step's choices (Bots):
	// "new" or a project, normal or factory, and the Factory process.
	Target  string `json:"target,omitempty"`
	Mode    string `json:"mode,omitempty"`
	Process string `json:"process,omitempty"`
	// Writes are extra feature documents (relative path → content) the
	// scripted role writes after its turn.
	Writes map[string]string `json:"writes,omitempty"`
	// Work and WorkTitle label a create step's item (Bots).
	Work      string `json:"work,omitempty"`
	WorkTitle string `json:"workTitle,omitempty"`
}

// codeScriptDefaultWork is the work of a scripted Bot create step that names
// none (and has no parent): Bot tasks always need a work.
const codeScriptDefaultWork = "general"

// codeScriptOps: wait_gates ends the turn while a gate is pending (the
// step is retried next turn); on_changes is the scripted owner's report for
// a "request changes" re-run of its item (never played by the Orchestrator).
var codeScriptOps = map[string]bool{"library_add": true, "create": true, "assign": true, "expect_refusal": true, "deliver": true, "expect_deliver_refused": true, "wait": true,
	"wait_gates": true, "on_changes": true, "propose_role": true, "reply": true, "bot_handoff": true, "code_request": true}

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
			if !process.ValidArtifactPath(name) {
				return nil, fmt.Errorf("steps[%d]: writes: %q is not a relative file path", i, name)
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
	run, _, err := e.loadRunRec(ctx)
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
	if e.orchWhileWorking && !run.OrchPending && len(run.UnseenResults()) == 0 && len(run.Inbox) > 0 && len(run.PendingHandoffs())+teamRunningHandoffs(run) > 0 {
		// A message while the team works (Bots): answer it without moving
		// the script on; the script continues with the agents' reports.
		reply := "Got it. The team is still working; I will report back when they are done."
		if e.persist != nil {
			e.persist(ctx, e.sessionID, "model", reply)
		}
		return codeTurnResult{FinalText: reply}
	}
	var log []string
	fail := func(err error) codeTurnResult {
		log = append(log, "script failed: "+err.Error())
		if e.persist != nil {
			e.persist(ctx, e.sessionID, "model", strings.Join(log, "\n"))
		}
		_, _ = e.updateRun(ctx, func(cur *process.Run) (bool, error) {
			if !cur.Status.Open() && cur.Status != process.RunRunning {
				return false, nil
			}
			return cur.Fail("scripted orchestrator: "+err.Error(), time.Now()) == nil, nil
		})
		return codeTurnResult{Err: err}
	}
	pos := run.ScriptPos
	advance := func(to int) {
		_, _ = e.updateRun(ctx, func(cur *process.Run) (bool, error) {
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
			cur, _, err := e.loadRunRec(ctx)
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
		cur, _, err := e.loadRunRec(ctx)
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
			work := s.Work
			if e.sessionPerWork && work == "" && parent == "" {
				work = codeScriptDefaultWork
			}
			created, err := agentteam.CreateItemsWithWork(ctx, e.store(), e.sessionID, []agentteam.ItemArg{{Kind: s.Kind, Title: s.Title, Detail: s.Detail, Owner: s.Owner, Parent: parent, Work: work, WorkTitle: s.WorkTitle}}, e.sessionPerWork)
			if stopped(err) {
				return codeTurnResult{Err: err}
			}
			if err != nil {
				return fail(fmt.Errorf("step %d create: %w", pos, err))
			}
			id := created[0].ID
			if s.Label != "" {
				_, _ = e.updateRun(ctx, func(cur *process.Run) (bool, error) {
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
			h, refusal, err := agentteam.Assign(ctx, e.store(), e.sessionID, s.Role, ids, s.Text)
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
			_, _ = e.updateRun(ctx, func(cur *process.Run) (bool, error) {
				if cur.ScriptLabels == nil {
					cur.ScriptLabels = map[string]string{}
				}
				cur.ScriptLabels["handoff:"+h.ID] = strconv.Itoa(step)
				return true, nil
			})
			log = append(log, fmt.Sprintf("process_assign %s %v → %s", s.Role, ids, h.ID))
		case "deliver", "expect_deliver_refused":
			refusal, err := agentteam.Deliver(ctx, e.store(), e.sessionID, s.Text)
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
		case "reply":
			if e.persist != nil {
				e.persist(ctx, e.sessionID, "model", s.Text)
			}
			log = append(log, "reply")
		case "library_add":
			if e.libraryAdd == nil {
				return fail(fmt.Errorf("step %d: library_add is not available here", pos))
			}
			if err := e.libraryAdd(ctx, s.Text, s.Title, s.Detail); err != nil {
				return fail(fmt.Errorf("step %d library_add: %w", pos, err))
			}
			log = append(log, "library_add → "+BotLibraryDir+"/"+s.Title)
		case "propose_role":
			if e.propose == nil || s.RoleSpec == nil {
				return fail(fmt.Errorf("step %d: propose_role is not available here", pos))
			}
			if err := e.propose(ctx, *s.RoleSpec); err != nil {
				return fail(fmt.Errorf("step %d propose_role: %w", pos, err))
			}
			log = append(log, "team_propose_role → "+string(s.RoleSpec.ID))
		case "bot_handoff":
			if e.handoff == nil {
				return fail(fmt.Errorf("step %d: bot_handoff is not available here", pos))
			}
			if err := e.handoff(ctx, s.Bot, s.Text); err != nil {
				return fail(fmt.Errorf("step %d bot_handoff: %w", pos, err))
			}
			log = append(log, "bot_handoff → "+s.Bot)
		case "code_request":
			if e.codeRequest == nil {
				return fail(fmt.Errorf("step %d: code_request is not available here", pos))
			}
			if err := e.codeRequest(ctx, s); err != nil {
				return fail(fmt.Errorf("step %d code_request: %w", pos, err))
			}
			log = append(log, "code_request → "+strings.TrimSpace(s.Target+" "+s.Project))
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
		codeScriptedStream(ctx, sid, run.Pack.RoleName(h.Role)+" is working on "+strings.Join(h.Items, ", ")+"… "+reply, e.app())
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
func codeScriptedStream(ctx context.Context, sessionID, text string, app string) {
	runner := newChatRunner(sessionID, "", app, false)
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

// teamRunningHandoffs counts the handoffs a role works on right now.
func teamRunningHandoffs(run *process.Run) int {
	n := 0
	for _, h := range run.Handoffs {
		if h.Status == process.HandoffRunning {
			n++
		}
	}
	return n
}
