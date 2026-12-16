package tools

import (
	"strings"

	"github.com/SAP/astonish/pkg/agent"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
)

// planProgressCallback is set by the launcher to emit plan events through
// the same SubTaskProgress pipeline used by delegate_tasks. This allows
// plan events to flow through ChatAgent.SubTaskProgressCallback → ChatRunner
// → SSE → frontend without any new callback wiring.
var planProgressCallback func(event agent.SubTaskProgressEvent)

// planStateCallback is set by the launcher to store the announced plan in
// ChatAgent.PlanState, enabling both automatic sub-task progression and
// explicit model-driven updates via update_plan.
// planStateCallback returns whether the announcement was accepted. A false
// result means the active approved plan won a lifecycle race and must remain.
var planStateCallback func(goal string, doc agent.PlanDocumentInfo, steps []agent.PlanStepInfo) bool

// planStepUpdateCallback is set by the launcher to apply an explicit step
// status transition from the update_plan tool onto the active PlanState. It
// returns the canonical (name, status) actually applied, or ("", "") if there
// is no active plan or the named step was not found.
var planStepUpdateCallback func(step, status string) agent.PlanStepApplyResult

// planKnownStepsCallback returns the active plan's exact step names so
// update_plan can tell the model which identifiers are valid on a miss.
var planKnownStepsCallback func() []string

// SetPlanProgressCallback sets the callback used by plan tools to emit SSE events.
func SetPlanProgressCallback(fn func(event agent.SubTaskProgressEvent)) {
	planProgressCallback = fn
}

// SetPlanStateCallback sets the callback used by announce_plan to store the
// plan in ChatAgent for progression.
func SetPlanStateCallback(fn func(goal string, doc agent.PlanDocumentInfo, steps []agent.PlanStepInfo) bool) {
	planStateCallback = fn
}

// SetPlanStepUpdateCallback sets the callback used by update_plan to apply an
// explicit step status transition onto the active plan.
func SetPlanStepUpdateCallback(fn func(step, status string) agent.PlanStepApplyResult) {
	planStepUpdateCallback = fn
}

// SetPlanKnownStepsCallback sets the callback used by update_plan to list
// valid step names when the requested step is not found.
func SetPlanKnownStepsCallback(fn func() []string) {
	planKnownStepsCallback = fn
}

// --- announce_plan tool ---

// PlanFileChangeInput describes a single file a plan phase will touch.
type PlanFileChangeInput struct {
	Path string `json:"path" jsonschema:"Path to the file this phase will touch (relative to the repo root or absolute)."`
	Kind string `json:"kind,omitempty" jsonschema:"How the file changes: 'new' (created), 'modify' (edited), or 'delete' (removed). Defaults to 'modify' when omitted."`
}

// PlanStepInput describes a single step in a plan.
type PlanStepInput struct {
	Name          string                `json:"name" jsonschema:"Short identifier for this step (e.g., 'explore-repos', 'analyze-implementations', 'write-report'). Use this exact value as the 'step' argument to update_plan."`
	Description   string                `json:"description" jsonschema:"Human-readable label for this phase (e.g., 'Explore both repository structures and dependencies')."`
	Details       string                `json:"details" jsonschema:"REQUIRED. Self-contained implementation spec for this phase: exact function/type/method names, signature changes, call-site updates, and test names. Execution must proceed from this text without re-investigating the repo. Persisted to PLAN.md."`
	Summary       string                `json:"summary,omitempty" jsonschema:"REQUIRED. 1-2 sentence plain-English explanation of what this phase accomplishes from the user's perspective. Plans with steps missing summaries are rejected."`
	Outcome       string                `json:"outcome,omitempty" jsonschema:"REQUIRED. One sentence the user could check without reading the diff (e.g. 'docker inspect shows astonish-session-* and WaitForSessionReady returns'). Not a file list."`
	Files         []PlanFileChangeInput `json:"files" jsonschema:"REQUIRED. The files this phase will create, modify, or delete — the concrete blast radius. List every affected file (the symbol AND its callers, tests, generated code, migrations, docs) so the plan is complete and has no orphaned code. Order phases dependency-first. Persisted to PLAN.md and shown in the plan UI."`
	Verify        string                `json:"verify,omitempty" jsonschema:"REQUIRED. The command the runtime will execute to prove this phase is done. For library-only work this is a scoped package test. For running surfaces (cmd, API, launcher, daemon, sandbox, TUI, browser, web) it must exercise the user-visible outcome, not only go test/go build."`
	VerifyKind    string                `json:"verify_kind,omitempty" jsonschema:"REQUIRED. 'unit' (package tests for library-only changes) or 'behavior' (a command that exercises the user-visible outcome). Running surfaces require 'behavior'."`
	ParallelGroup string                `json:"parallel_group,omitempty" jsonschema:"Optional concurrency group label. Steps sharing the same non-empty label may execute concurrently. Steps touching different file subtrees with no shared interfaces can share a group. Steps that produce types or files consumed by other steps must remain serial (leave this empty or use distinct labels)."`
}

// AnnouncePlanArgs is the input schema for the announce_plan tool.
type AnnouncePlanArgs struct {
	Goal         string          `json:"goal" jsonschema:"A concise title for the overall plan (e.g., 'Source-Level GitHub Comparison: astonish vs openclaw'). Displayed as the plan header."`
	Steps        []PlanStepInput `json:"steps" jsonschema:"Ordered list of steps to complete the goal. Each step represents a distinct phase of work. Keep it to 3-7 phases; put concrete per-phase detail in the 'details' field."`
	Context      string          `json:"context,omitempty" jsonschema:"REQUIRED design-document preamble. Structure it with these markdown sub-sections (use '## ' — they are preserved as content, not parsed as plan sections): '## Problem' (what's wrong in the user's terms), '## Root causes' (bulleted, cite files as path:line), '## Approach' (architectural decisions, not file lists), an optional fenced flow diagram (triple-backtick block) showing the end-to-end path, an optional markdown | Component | Change | table distributing the work across files, and '## Boundaries' (what stays unchanged). Aim for the richness of a short design doc. Plans without context are rejected."`
	WhatNotToDo  string          `json:"what_not_to_do,omitempty" jsonschema:"REQUIRED scope guard listing what must NOT change during this plan. Name the specific interfaces, files, and behaviors that must remain untouched. Persisted to PLAN.md."`
	Verification string          `json:"verification,omitempty" jsonschema:"REQUIRED end-to-end acceptance story that proves the user-visible outcome after all phases complete. This is narrative for the human reviewing the plan — it is NOT executed. When the plan touches a running surface, the same sequence must also exist as a phase with verify_kind=behavior. Must include the acceptance sequence recorded at gplan_finalize when Graph-Optimized Plan was used. Persisted to PLAN.md."`
}

// AnnouncePlanResult is the output of the announce_plan tool.
type AnnouncePlanResult struct {
	Snapshot *agent.PlanSnapshot `json:"snapshot,omitempty"`
	Status   string              `json:"status"`
	Message  string              `json:"message,omitempty"`
}

func announcePlan(ctx tool.Context, args AnnouncePlanArgs) (result AnnouncePlanResult, err error) {
	callbacks := scopedPlanCallbacks(ctx)
	defer func() {
		if callbacks.Snapshot != nil {
			s := callbacks.Snapshot()
			result.Snapshot = &s
		}
	}()
	planStateCallback, planProgressCallback, graphPlanAcceptanceLookup := callbacks.State, callbacks.Progress, callbacks.Acceptance
	if planStateCallback == nil && callbacks.Announce == nil {
		return AnnouncePlanResult{Status: "no_active_plan"}, nil
	}
	// Defense in depth: the ChatAgent BeforeTool gate normally rejects this call,
	// but checking the request-scoped flag here prevents a stale/racing invocation
	// from replacing PlanState even if it reaches the function body directly.
	if ctx != nil {
		if po := agent.PromptOverridesFromContext(ctx); po != nil && po.ApprovedPlanExecution {
			return AnnouncePlanResult{Status: "blocked_approved_plan_execution"}, nil
		}
	}

	steps := make([]agent.PlanStepInfo, len(args.Steps))
	for i, s := range args.Steps {
		files := make([]agent.PlanFileChange, 0, len(s.Files))
		for _, f := range s.Files {
			if f.Path == "" {
				continue
			}
			files = append(files, agent.PlanFileChange{Path: f.Path, Kind: f.Kind})
		}
		steps[i] = agent.PlanStepInfo{
			Name:          s.Name,
			Description:   s.Description,
			Details:       s.Details,
			Summary:       s.Summary,
			Outcome:       s.Outcome,
			Files:         files,
			Verify:        s.Verify,
			VerifyKind:    s.VerifyKind,
			ParallelGroup: s.ParallelGroup,
		}
	}

	doc := agent.PlanDocumentInfo{
		Context:      args.Context,
		WhatNotToDo:  args.WhatNotToDo,
		Verification: args.Verification,
	}

	if msg := agent.ValidateAnnouncedPlan(doc, steps); msg != "" {
		return AnnouncePlanResult{Status: "incomplete_plan", Message: msg}, nil
	}
	graphMode := false
	if ctx != nil {
		if po := agent.PromptOverridesFromContext(ctx); po != nil && po.GraphPlanMode {
			graphMode = true
		}
	}
	acc := ""
	if gp := agent.GraphPlanStateFromContext(toolContext(ctx)); gp != nil {
		acc = gp.Acceptance()
	} else if graphPlanAcceptanceLookup != nil {
		acc = graphPlanAcceptanceLookup()
	}
	if msg := agent.GraphPlanAnnounceMessage(graphMode, args.Verification, acc); msg != "" {
		return AnnouncePlanResult{Status: "incomplete_plan", Message: msg}, nil
	}

	if graphMode {
		doc.GraphAcceptance = acc
	}

	// Store the plan in ChatAgent for progression + PLAN.md persistence. A
	// lifecycle rejection is a no-op: do not emit another approval event.
	if callbacks.Announce != nil {
		if err := callbacks.Announce(args.Goal, doc, steps); err != nil {
			return AnnouncePlanResult{Status: agent.PlanRuntimeErrorCode(err), Message: err.Error()}, nil
		}
	}
	if planStateCallback != nil && !planStateCallback(args.Goal, doc, steps) {
		return AnnouncePlanResult{Status: "blocked_active_approved_plan"}, nil
	}

	// Emit SSE event for frontend rendering.
	if planProgressCallback != nil {
		planProgressCallback(agent.SubTaskProgressEvent{
			Type:             "plan_announced",
			PlanGoal:         args.Goal,
			PlanSteps:        steps,
			PlanContext:      args.Context,
			PlanWhatNotToDo:  args.WhatNotToDo,
			PlanVerification: args.Verification,
		})
	}

	return AnnouncePlanResult{Status: "ok"}, nil
}

var graphPlanAcceptanceLookup func() string

func SetGraphPlanAcceptanceLookup(fn func() string) {
	graphPlanAcceptanceLookup = fn
}

// NewAnnouncePlanTool creates the announce_plan tool.
func NewAnnouncePlanTool() (tool.Tool, error) {
	return functiontool.New(functiontool.Config{
		Name: "announce_plan",
		Description: `Announce a structured execution plan before starting multi-step work. The plan appears as a visible checklist in the UI and is persisted to a session PLAN.md that survives context compaction. Keep phases high-level (3-7) — each phase is a distinct chunk of work, not an individual tool call. Order phases dependency-first (shared types/interfaces before their consumers).

Document-level sections (set once for the whole plan):
- 'context': REQUIRED — plans without context are rejected. Write it as a short design doc using markdown sub-sections: '## Problem', '## Root causes' (cite files as path:line), '## Approach', an optional fenced flow diagram, an optional markdown | Component | Change | table, and '## Boundaries'. These '## ' sub-headings are preserved as content, not parsed as plan sections.
- 'what_not_to_do': REQUIRED scope guard — name the specific interfaces, files, and behaviors that must NOT change.
- 'verification': REQUIRED end-to-end acceptance story that proves the user-visible outcome after all phases complete. This is narrative for the human reviewing the plan — it is NOT executed. When the plan touches a running surface, the same sequence must also exist as a phase with verify_kind=behavior. In Graph-Optimized Plan mode this must include the 'acceptance' sequence from gplan_finalize.

Make each phase complete, not a sketch. 'details' and 'files' are required:
- 'files': list every file the phase touches, each marked 'new'/'modify'/'delete'. Include the symbol AND its callers, tests, generated code, migrations, and docs so nothing is left orphaned or unwired.
- 'details': a self-contained implementation spec — exact symbols, signature changes, call-site updates, test names. Execution must proceed from this text without re-investigating the repo.
- 'summary': REQUIRED — plans with steps missing summaries are rejected. 1-2 sentence explanation of what this phase accomplishes from the USER's perspective.
- 'outcome': REQUIRED. One sentence the user could check without reading the diff.
- 'verify': REQUIRED. The command the runtime will run. Library-only work: a scoped package test. Running surfaces (cmd, API, launcher, daemon, sandbox, TUI, browser, web): a command that exercises the outcome, not only go test/go build.
- 'verify_kind': REQUIRED. 'unit' or 'behavior'. Running surfaces and deletes of running surfaces require 'behavior'. Slice by user-visible capability, not by layer.
- 'parallel_group': Structure the plan in waves. Before submitting, group phases by which ones can start simultaneously — a phase can start when it has no dependency on an unfinished phase's output (types, files, compiled symbols). Assign all phases in the same wave the same label (e.g. 'wave-1', 'wave-2'). Serial phases — where one phase produces something another phase needs — get no label or a distinct label. Most plans have at least two waves; a plan where every phase is unlabeled should only happen when every phase strictly depends on the previous one. Independence is about type/file dependencies, not package boundaries: two phases in the same package can be in the same wave if they touch disjoint files and neither produces a symbol the other consumes.

Completeness and design quality:
Before calling announce_plan, verify you have covered: (1) both frontend and backend if the change crosses the boundary, (2) terminal TUI if you changed Studio Chat rendering, (3) docs/architecture/ if the subsystem has documentation, (4) tests for every file you modify, (5) any breaking changes surfaced explicitly.
For UI changes, specify behavior per mode and per state (empty, error, populated). For state machines, define every transition. Use typed constants over string comparisons.

Validation budget:
Choose scoped commands that prove the required outcome within a practical runtime budget. Reserve broad regressions for risk-appropriate final checks; do not widen scope to repair unrelated baseline failures. Keep the acceptance bar and required running-surface behavior proof intact. The runtime owns each phase's verify gate. Do not manually repeat the same command immediately before marking the phase complete, or rerun unchanged phases with valid recorded evidence without a concrete reason (changed implementation, changed contract, or suspect evidence).

Tracking progress:
- For work you do yourself on the main thread (edit_file, shell_command, etc.), call update_plan to mark each phase 'running' when you start it and 'complete' when you are ready for the runtime to run that phase's verify. complete is rejected unless verify exits 0.
- For delegated work, set the plan_step field on each delegate_tasks task; those phases stay running until verify passes. Sub-agent finish is not completion.
- After every phase is complete, call announce_completion. It writes ## Results from the verify evidence each phase already recorded; it does not run plan-level commands. Execution mode ends only when PLAN.md has a Results section.

After a context summary, re-read PLAN.md to recover the plan and mark the next phase running.`,
	}, announcePlan)
}

// --- update_plan tool ---

// UpdatePlanArgs is the input schema for the update_plan tool.
type UpdatePlanAction string

const (
	UpdatePlanStatus UpdatePlanAction = "status"
	UpdatePlanRevise UpdatePlanAction = "revise"
)

type UpdatePlanArgs struct {
	Action   UpdatePlanAction           `json:"action,omitempty" jsonschema:"status (default) updates progress; revise applies a definition-only revision immediately in Normal, Plan or Graph-Optimized Plan mode."`
	Step     string                     `json:"step,omitempty" jsonschema:"Exact phase name for action=status."`
	Status   string                     `json:"status,omitempty" jsonschema:"running, complete, or failed for action=status."`
	Revision *agent.PlanRevisionRequest `json:"revision,omitempty" jsonschema:"Definition-only revision request for action=revise. Mutually exclusive with step and status. Use step_patches for field-only changes to existing named phases; omitted fields and phases stay unchanged. Use steps for full replacement (adding, removing, renaming or reordering phases). steps and step_patches are mutually exclusive."`
}

// UpdatePlanResult is the output of the update_plan tool.
type UpdatePlanResult struct {
	Snapshot *agent.PlanSnapshot `json:"snapshot,omitempty"`
	Status   string              `json:"status"`
	Step     string              `json:"step,omitempty"`
	Applied  string              `json:"applied,omitempty"`
	Message  string              `json:"message,omitempty"`
	Steps    []string            `json:"steps,omitempty"`
}

func updatePlan(ctx tool.Context, args UpdatePlanArgs) (result UpdatePlanResult, err error) {
	callbacks := scopedPlanCallbacks(ctx)
	defer func() {
		if callbacks.Snapshot != nil {
			s := callbacks.Snapshot()
			result.Snapshot = &s
		}
	}()
	action := args.Action
	if action == "" {
		action = UpdatePlanStatus
	}
	if ctx != nil {
		if code := agent.RevisionToolBlocked(agent.PromptOverridesFromContext(ctx), "update_plan", map[string]any{"action": string(action)}); code != "" {
			return UpdatePlanResult{Status: code}, nil
		}
	}
	if action == UpdatePlanRevise {
		if args.Revision == nil || args.Step != "" || args.Status != "" {
			return UpdatePlanResult{Status: "invalid_arguments", Message: "revise requires revision and forbids step/status"}, nil
		}
		if callbacks.Revise == nil {
			return UpdatePlanResult{Status: "no_active_plan"}, nil
		}
		res, err := callbacks.Revise(*args.Revision)
		if err != nil {
			return UpdatePlanResult{Status: agent.PlanRuntimeErrorCode(err), Message: err.Error()}, nil
		}
		return UpdatePlanResult{Status: string(res.Kind)}, nil
	}
	if action != UpdatePlanStatus || args.Revision != nil || args.Step == "" || args.Status == "" {
		return UpdatePlanResult{Status: "invalid_arguments", Message: "status requires step and running/complete/failed; revision is forbidden"}, nil
	}
	planStepUpdateCallback, planKnownStepsCallback, planProgressCallback := callbacks.Update, callbacks.KnownSteps, callbacks.Progress
	if planStepUpdateCallback == nil {
		return UpdatePlanResult{Status: "no_active_plan"}, nil
	}
	res := planStepUpdateCallback(args.Step, args.Status)
	if res.Name == "" {
		var names []string
		if planKnownStepsCallback != nil {
			names = planKnownStepsCallback()
		}
		msg := "step not found; use the exact 'name' from announce_plan / PLAN.md"
		if len(names) > 0 {
			msg = "step not found; valid names: " + strings.Join(names, ", ")
		}
		return UpdatePlanResult{Status: "step_not_found", Message: msg, Steps: names}, nil
	}
	if res.Code != "" && res.Code != agent.PlanStepOK {
		return UpdatePlanResult{
			Status:  res.Code,
			Step:    res.Name,
			Applied: res.Applied,
			Message: res.Message,
		}, nil
	}
	applied := res.Applied
	if applied == "" {
		applied = res.Code
	}
	if planProgressCallback != nil {
		planProgressCallback(agent.SubTaskProgressEvent{
			Type:       "plan_step_update",
			StepName:   res.Name,
			StepStatus: applied,
		})
	}
	return UpdatePlanResult{Status: "ok", Step: res.Name, Applied: applied, Message: res.Message}, nil
}

type AnnounceCompletionArgs struct {
	OutcomeObserved string `json:"outcome_observed" jsonschema:"REQUIRED. What the user can now do, in their terms — the proven capability, not a file list."`
	Unverified      string `json:"unverified,omitempty" jsonschema:"What was not exercised. Empty only if nothing is left unverified."`
}

type AnnounceCompletionResult struct {
	Snapshot *agent.PlanSnapshot `json:"snapshot,omitempty"`
	Status   string              `json:"status"`
	Message  string              `json:"message,omitempty"`
	Log      string              `json:"log,omitempty"`
}

var planCompletionCallback func(outcomeObserved, unverified string) agent.PlanCompletionResult

func SetPlanCompletionCallback(fn func(outcomeObserved, unverified string) agent.PlanCompletionResult) {
	planCompletionCallback = fn
}

func announceCompletion(ctx tool.Context, args AnnounceCompletionArgs) (result AnnounceCompletionResult, err error) {
	callbacks := scopedPlanCallbacks(ctx)
	defer func() {
		if callbacks.Snapshot != nil {
			s := callbacks.Snapshot()
			result.Snapshot = &s
		}
	}()
	if ctx != nil {
		if code := agent.RevisionToolBlocked(agent.PromptOverridesFromContext(ctx), "announce_completion", nil); code != "" {
			return AnnounceCompletionResult{Status: code}, nil
		}
	}
	planCompletionCallback := callbacks.Complete
	if planCompletionCallback == nil {
		return AnnounceCompletionResult{Status: "no_active_plan"}, nil
	}
	if strings.TrimSpace(args.OutcomeObserved) == "" {
		return AnnounceCompletionResult{Status: "incomplete", Message: "outcome_observed is required — describe the proven user-visible capability"}, nil
	}
	res := planCompletionCallback(args.OutcomeObserved, args.Unverified)
	return AnnounceCompletionResult{Status: res.Code, Message: res.Message, Log: res.Log}, nil
}

func NewAnnounceCompletionTool() (tool.Tool, error) {
	return functiontool.New(functiontool.Config{
		Name:        "announce_completion",
		Description: `Record that an approved execution plan is actually done. Requires every phase to be complete — each phase's verify already ran when you marked it complete. This writes ## Results from that recorded evidence and ends execution mode; it does not run new commands. State anything you did not verify in 'unverified'. Do not claim the plan is done in prose instead of this tool.`,
	}, announceCompletion)
}

func NewUpdatePlanTool() (tool.Tool, error) {
	return functiontool.New(functiontool.Config{
		Name:        "update_plan",
		Description: `Update the active plan. action=status (default) preserves existing step/status progress calls. action=revise applies a definition-only revision immediately in Normal, Plan or Graph-Optimized Plan mode, including scope, goal, files, phase order, outcomes and verification changes; it does not execute verification. Prefer revision.step_patches for field-only changes to existing named phases: send only changed definition fields, leaving omitted fields and phases unchanged. Use revision.steps for full replacement when adding, removing, renaming or reordering phases; steps and step_patches are mutually exclusive. Normal-mode revisions need no new approval; successful Plan/Graph-Optimized Plan revisions are re-presented with the normal plan approval choices and wait for execution approval. Use the returned snapshot's identity, revision and phase states. In Plan and Graph-Optimized Plan modes only action=revise is allowed; status changes and completion must wait for Normal mode. Mark a phase 'running' when you start it. Mark 'complete' only when you are ready for the runtime to run that phase's verify command — complete is rejected unless verify exits 0. Mark 'failed' if you cannot finish. Delegated work does not complete the phase; verify still has to pass.`,
	}, updatePlan)
}
