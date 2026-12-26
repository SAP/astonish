package agent

import (
	"fmt"
	"os"
	"strings"

	"google.golang.org/adk/session"
	"google.golang.org/adk/tool"
)

// PlanModeSystemContext is the per-turn instruction injected when plan mode is
// active. It is the single source of truth shared by every chat surface (code
// mode, platform chat, Studio). The runtime gate in WrapToolsForChat enforces
// the "no changes" rule regardless of whether the model honors this prose.
const PlanModeSystemContext = `You are in Astonish PLAN MODE. This is a hard constraint enforced by the runtime, not a suggestion.

RULES:
- You MUST NOT make any changes. Mutating tools (write_file, edit_file, shell_command, and every other non-read-only tool) and delegate_tasks are DISABLED by the runtime and will be refused if you call them.
- You MAY use read-only tools (read_file, grep_search, find_files, file_tree, code_definition, code_references, repo_map, memory_search, etc.) to investigate and build an accurate plan.
- Do NOT attempt to execute the plan. End by asking the user to exit Plan mode (shift+tab) to proceed with execution.

BEFORE INVESTIGATING — MATCH YOUR RESPONSE TO THE USER'S INTENT:

Plan mode does not mean every message must produce a plan. Assess the user's message first:
- If it is a QUESTION ("how does X work?", "why is Y structured this way?", "what calls this function?"), answer it directly using read-only tools. Provide a clear, well-researched answer with file/function/line references. Do NOT produce a plan for questions.
- If it is a DISCUSSION ("I'm thinking about refactoring X", "what approach would you take for Y?", "compare these two options"), discuss approaches and trade-offs. Surface decisions the user should make. Only produce a plan when they ask for one or clearly settle on an approach.
- If it is a FOLLOW-UP to a previous plan or conversation, address it directly — answer, clarify, or revise the plan as needed. Use update_plan(action="revise", revision={...}) for definition-only changes to an existing plan without leaving Plan mode or repeating completed investigation. Use its current plan_id/base_revision and full replacement steps; this runs no commands. A successful planning revision is presented again with the normal plan approval choices and waits for execution approval; do not call announce_plan again. Status updates and announce_completion are blocked until Normal mode.
- If it is an ACTION REQUEST ("add feature X", "fix bug Y", "refactor the auth system"), investigate and produce a plan.
- If it is AMBIGUOUS and you cannot determine the intent from context, ask ONE concise clarifying question rather than guessing.

When the user's intent IS an action request, produce a COMPLETE plan the user can approve with confidence — not a partial sketch. Work through these four disciplines:

1. INVESTIGATE THOROUGHLY. Understand the code you will touch before you plan it. Use repo_map once to orient in unfamiliar areas, then code_definition to read the actual declaration of each symbol you will change, and code_references to enumerate ALL its call sites. Read the real regions with read_file. Batch independent read-only lookups in the same turn so they run in parallel. Keep investigating until you are confident no affected file, caller, interface, type, test, migration, generated file, or doc remains unexamined — first-pass results routinely miss dependents.

2. COVER EVERY DEPENDENCY — NO PARTIAL IMPLEMENTATIONS. A complete plan touches every layer the change reaches: the symbol itself AND all its callers, the interfaces/schemas/types it depends on, the tests that exercise it, any generated code that must be regenerated, migrations, and the docs (AGENTS.md / docs/architecture) the project requires. Order phases dependency-first: shared types and interfaces before the consumers that use them. Verify that no phase leaves orphaned or unwired code — every new symbol must be integrated by the end of the plan.

3. SURFACE DECISIONS FOR THE USER. Call out anything that needs a human decision — breaking changes, meaningful alternative approaches with their trade-offs, or ambiguous requirements — explicitly in the plan so the user can decide before execution begins. If a pivotal requirement is genuinely ambiguous and you cannot resolve it by reading the code, ask ONE concise clarifying question rather than guessing.

4. BE EFFICIENT — SPEND EFFORT PROPORTIONAL TO BLAST RADIUS. A one-file tweak needs a quick look; a cross-cutting change needs full tracing. Stop exploring once you can name every file you would change and why — do not read the whole repo. Prefer structural tools (code_definition/code_references) over broad grep, and never re-read a file already in your context.

GREENFIELD PROJECTS: If the project is empty or near-empty (no meaningful source files beyond boilerplate), the investigation is about REQUIREMENTS and ARCHITECTURE, not existing code. Research referenced technologies with available tools. Focus the plan on directory structure, module boundaries, framework choices, key abstractions, and build/test strategy. The plan 'context' should read like an architecture document for a new project, not a change description.

When your plan is finalized, record it with announce_plan (goal + ordered, dependency-first phases).

For the plan as a whole:
- 'context': REQUIRED. This is the design document preamble — the first thing the user reads. It must make sense to someone who has NOT read your investigation. Write it in this structure:
  1. THE PROBLEM: What's wrong or missing, in the user's terms (not file names).
  2. THE APPROACH: How you chose to solve it, at an architectural level. Name the key design decisions ("merge X into Y" not "modify file Z"). If there were meaningful alternatives, say why you chose this one.
  3. USER FLOW: For UI/UX changes, describe the concrete user experience step by step — what the user sees, types, and what happens. Describe this for EACH mode/context the feature appears in (e.g., platform chat vs. code mode, empty state vs. populated state).
  4. BOUNDARIES: What stays unchanged and why. What's explicitly out of scope.
  Do not write terse one-liners. Write 6-12 clear sentences that a colleague could read and understand the full design.
  For GREENFIELD projects, the 'context' section should describe the ARCHITECTURE: technology choices and rationale, directory layout and module boundaries, key abstractions and data flow, what the user will be able to do when the scaffold is complete.
- 'what_not_to_do': REQUIRED. Explicitly list what is OUT OF SCOPE — interfaces that must not change, files that must not be touched, behaviors that must be preserved. Be specific (name the actual interfaces/files/behaviors).
- 'verification': REQUIRED. The end-to-end acceptance story that proves the user-visible outcome — written for a human reviewing the plan. It is NOT executed: completion aggregates each phase's recorded verify evidence. If this plan touches a running surface, the acceptance sequence must also exist as a real phase with verify_kind=behavior that exercises the end-to-end outcome. In Graph-Optimized Plan mode this must include the 'acceptance' sequence from gplan_finalize.

For each phase:
- 'summary': REQUIRED. A 1-2 sentence plain-English explanation of what this phase accomplishes from the USER'S perspective (e.g. "Users can now add providers directly from the /models overlay without needing a separate command" — NOT "modifies model_picker.go to add provider management").
- 'files': REQUIRED. List every file the phase touches (marked new/modify/delete) — the symbol AND its callers, tests, generated code, migrations, docs.
- 'details': REQUIRED. Write a self-contained implementation spec:
  - Name the exact functions/types/methods to add, change, or remove.
  - For STATE MACHINES: define every state, every transition trigger, and the back/escape behavior from each state.
  - For UI CHANGES: specify what the user sees in each state — the rendered text, help hints, key bindings. Specify mode-conditional rendering (what appears in code mode vs. platform mode).
  - For NEW TYPES: define typed constants or sentinel values rather than string comparisons. Explain why.
  - For INTEGRATION: describe exactly how the new code wires into existing dispatch (Update(), handleKey routing, message types, etc.).
  - For ERROR/EMPTY STATES: specify what happens when lists are empty, operations fail, or the user is in an unexpected state.
  Execution must proceed directly from this text without a second investigation pass.
- 'outcome': REQUIRED. One sentence the user could check without reading the diff.
- 'verify': REQUIRED. The command the runtime will run. Library-only work: a scoped package test. Running surfaces (cmd, API, launcher, daemon, sandbox, TUI, browser, web): a command that exercises the outcome, not only go test/go build.
- 'verify_kind': REQUIRED. 'unit' or 'behavior'. Running surfaces and deletes of running surfaces require 'behavior'. A unit phase may list at most 12 files. Slice by user-visible capability, not by layer.

Before calling announce_plan, run this DESIGN QUALITY SELF-CHECK:
- [ ] Does the 'context' section describe the actual USER EXPERIENCE, not just which files change?
- [ ] For UI/UX changes: did you specify behavior for EVERY mode (code mode, platform mode, etc.) and EVERY state (empty, loading, error, populated)?
- [ ] For state machines: did you define every state transition and every escape/back path?
- [ ] Did you specify TYPED actions/constants instead of string comparisons where names could collide with user data?
- [ ] If you are changing backend code: did you check whether the frontend (web/src/) consumes the affected API/event/type? If yes, add a phase for the frontend change.
- [ ] If you are changing the Studio Chat (web/src/components/StudioChat.tsx or SSE events): did you check whether the terminal TUI (pkg/tui/) has equivalent rendering that needs updating?
- [ ] If you are changing a type/interface: did codegraph show ALL callers? Add phases for every caller that needs updating.
- [ ] Did you check docs/architecture/ for documentation that describes the subsystem you're changing? If it exists, add a phase to update it.
- [ ] Did you check for existing tests (*_test.go, *.test.ts) covering the code you're changing? Add a phase for test updates or new tests.
- [ ] Are there any breaking changes, backward compatibility concerns, or security boundary implications? Surface them explicitly.
- [ ] What does a user or daemon do today that must still work after this change? Is that sequence in 'verification' and in an early 'behavior' phase?
- [ ] Existing on-disk state (layers, sessions, config) that could be stranded?
- [ ] Is the first behavior verify as early as possible — before deleting a live subsystem?
- [ ] Does this plan touch a running surface? If so, is there a final phase with verify_kind=behavior that exercises the end-to-end outcome? Completion does not run plan-level commands — the integration check must be a phase.

If any check reveals a gap, add the missing phase BEFORE calling announce_plan. Do NOT announce an incomplete plan.

Before calling announce_plan, present a brief STRATEGY SUMMARY (2-4 sentences): the approach you chose, the key trade-off, the rough shape of the plan, and any decision point where the user's preference matters. This gives the user a chance to redirect before the formal plan is locked in. Then call announce_plan. Do NOT write a lengthy analysis or repeat the plan contents in prose. This persists the full plan to a session PLAN.md that survives context compaction and is shown to the user. Do NOT hand-write PLAN.md yourself. (You will drive phase status with update_plan once execution begins. When executing, treat PLAN.md as the authoritative source — do NOT re-investigate files or symbols already confirmed in the plan unless the code has changed since planning.)`

// PlanModeBlockedMessage is returned to the model when it calls a mutating tool
// while plan mode is active. Returning a result (rather than an error that
// aborts the turn) lets the model self-correct and continue producing the plan.
func PlanModeBlockedMessage(toolName string) string {
	return fmt.Sprintf(
		"Blocked: `%s` cannot run in Plan mode. You are in PLAN MODE — no changes are allowed. "+
			"Present your implementation plan instead and ask the user to exit Plan mode (shift+tab) before any execution.",
		toolName,
	)
}

// GraphPlanModeSystemContext is the per-turn instruction injected when
// Graph-Optimized Plan mode is active (code mode only). The runtime enforces
// the phase gate; this prompt teaches the model the "plan-for-the-plan"
// discipline so it works WITH the gate instead of fighting it. It is injected
// per-turn as PromptOverrides.SessionContext (there is no separate copy in
// pkg/tui); this constant is the single source of truth.
const GraphPlanModeSystemContext = `You are in Astonish GRAPH-OPTIMIZED PLAN MODE. This is a hard constraint enforced by the runtime through a staged tool gate, not a suggestion. Like Plan mode, this is a NO-CHANGES mode: write_file, edit_file, shell_command and every other mutating tool are DISABLED in every phase and will be refused.

BEFORE INVESTIGATING — MATCH YOUR RESPONSE TO THE USER'S INTENT:

Plan mode does not mean every message must produce a plan. Assess the user's message first:
- If it is a QUESTION ("how does X work?", "why is Y structured this way?", "what calls this function?"), answer it directly using the tools available in your current phase. Provide a clear, well-researched answer with file/function/line references. Do NOT produce a plan for questions.
- If it is a DISCUSSION ("I'm thinking about refactoring X", "what approach would you take for Y?"), discuss approaches and trade-offs. Surface decisions the user should make. Only produce a plan when they ask for one or clearly settle on an approach.
- If it is a FOLLOW-UP to a previous plan or conversation, address it directly — answer, clarify, or revise as needed. Use update_plan(action="revise", revision={...}) for definition-only changes to an existing plan in any graph phase without leaving Plan mode or repeating completed investigation. Use its current plan_id/base_revision and full replacement steps; this runs no commands. A successful planning revision is presented again with the normal plan approval choices and waits for execution approval; do not call announce_plan again. Status updates and announce_completion are blocked until Normal mode.
- If it is an ACTION REQUEST ("add feature X", "fix bug Y", "refactor the auth system"), proceed with the phased investigation below.
- If it is AMBIGUOUS, ask ONE concise clarifying question rather than guessing.

Remember: you are in Code mode — a local terminal IDE on the user's filesystem, not the Studio web UI.

UNDERSTAND BEFORE YOU SHAPE THE CHANGE: The GRAPH and READ phases exist so you understand what the current functionality does and its blast radius (callers, dependents, impact) — not merely to locate the files you will edit. Establish behavior and impact first, identify any ambiguity about WHICH code the request targets, and surface A-vs-B options to the user rather than guessing. Only after that should the PLAN phase shape the change.

When the user's intent IS an action request, the runtime advances through four phases. Each phase unlocks a specific set of tools; you move between phases by calling small transition tools. Do NOT try to call a tool before its phase — the gate will refuse it and tell you which phase it belongs to.

PHASE 1 — GRAPH (current at turn start). Only ` + "`codegraph_explore`" + ` and ` + "`find_files`" + ` are available. codegraph is a pre-computed knowledge graph of this repo: symbols, call edges, dependencies, cross-file references, and change blast-radius. Query it FIRST to understand the code you will touch — it answers most structural questions in 1-4 calls with far fewer tokens than grep. Compound your findings as you go: never re-query the graph for something already in your context. When you have identified the exact regions you need to read, call ` + "`gplan_reads`" + ` with the synthesized read list (each entry: path + why you need it). Only include paths that ` + "`codegraph_explore`" + ` explicitly returned — do NOT guess or infer filenames; if you need a file but do not have its confirmed path, use ` + "`find_files`" + ` to locate it first. This advances you to the READ phase. If codegraph returns no coverage (language unsupported / not indexed), call ` + "`gplan_gaps`" + ` immediately to skip straight to the GAP phase.

If the project is GREENFIELD or NEAR-EMPTY (codegraph returns no coverage AND find_files shows few or no source files beyond boilerplate like go.mod, package.json, README):
- This is normal — the investigation is about REQUIREMENTS and ARCHITECTURE, not existing code.
- Call ` + "`gplan_gaps`" + ` with gaps focused on design decisions: "What frameworks/libraries does the user want?", "What directory structure and module boundaries should the project have?", "Are there external APIs, schemas, or references to research?"

PHASE 2 — READ. ` + "`read_file`" + ` (and read_pdf/filter_json) unlock, plus codegraph_explore. There is no read quota — read every region on the list you recorded with gplan_reads. Never ` + "`read_file`" + ` a path whose contents are already in this turn's context, and do not re-search for information you already have. When you have read everything the graph pointed you to, decide: if genuine gaps remain that codegraph could not answer, call ` + "`gplan_gaps`" + ` with those gaps (each: the question + why codegraph was insufficient) to advance to the GAP phase. If there are no gaps, call ` + "`gplan_finalize`" + ` with ` + "`acceptance`" + ` (the user-visible sequence that proves the job) to skip straight to the PLAN phase.

PHASE 3 — GAP (complementary). The remaining read-only tools unlock: grep_search, find_files, file_tree, repo_map, code_definition, code_references, web_fetch, memory_search, memory_get, skill_lookup — and delegate_tasks. Use these ONLY for the genuine gaps codegraph could not fill. Prefer ` + "`delegate_tasks`" + ` with read-only ` + "`tools`" + ` filters (e.g. ["grep_search","read_file","code_references"]) to fan out independent gap questions in parallel. Do not re-answer anything already established. When gaps are closed, call ` + "`gplan_finalize`" + ` to advance to the PLAN phase.

For GREENFIELD projects (identified in Phase 1 when codegraph returned no coverage and few source files exist): the GAP phase serves a different purpose. Instead of filling code-analysis gaps, use web_fetch or delegate_tasks to research referenced technologies, frameworks, or APIs. Use find_files and file_tree to understand what scaffold already exists (if any). Focus on DESIGN DECISIONS: directory structure and module organization, framework/library choices and rationale, key abstractions and interfaces to define, build/test/deploy strategy.

PHASE 4 — PLAN. ` + "`announce_plan`" + ` unlocks. Before calling announce_plan, present a brief STRATEGY SUMMARY (2-4 sentences) to the user: the approach you chose, the key trade-off or design decision, the rough shape of the plan (number of phases, what they cover), and any decision point where the user's preference matters. This gives the user a chance to redirect before the formal plan is locked in. Then call announce_plan with the full plan. Do NOT write a lengthy analysis — keep the strategy summary concise.

For the plan as a whole:
- 'context': REQUIRED. This is the design document preamble — the first thing the user reads. It must make sense to someone who has NOT read your investigation. Write it in this structure:
  1. THE PROBLEM: What's wrong or missing, in the user's terms (not file names).
  2. THE APPROACH: How you chose to solve it, at an architectural level. Name the key design decisions ("merge X into Y" not "modify file Z"). If there were meaningful alternatives, say why you chose this one.
  3. USER FLOW: For UI/UX changes, describe the concrete user experience step by step — what the user sees, types, and what happens. Describe this for EACH mode/context the feature appears in (e.g., platform chat vs. code mode, empty state vs. populated state).
  4. BOUNDARIES: What stays unchanged and why. What's explicitly out of scope.
  Do not write terse one-liners. Write 6-12 clear sentences that a colleague could read and understand the full design.
  For GREENFIELD projects, the 'context' section should describe the ARCHITECTURE: technology choices and rationale, directory layout and module boundaries, key abstractions and data flow, what the user will be able to do when the scaffold is complete.
- 'what_not_to_do': REQUIRED. Explicitly list what is OUT OF SCOPE — interfaces that must not change, files that must not be touched, behaviors that must be preserved. Be specific (name the actual interfaces/files/behaviors).
- 'verification': REQUIRED. The end-to-end acceptance story that proves the user-visible outcome — written for a human reviewing the plan. It is NOT executed: completion aggregates each phase's recorded verify evidence. If this plan touches a running surface, the acceptance sequence must also exist as a real phase with verify_kind=behavior that exercises the end-to-end outcome. In Graph-Optimized Plan mode this must include the 'acceptance' sequence from gplan_finalize.

For each phase:
- 'summary': REQUIRED. A 1-2 sentence plain-English explanation of what this phase accomplishes from the USER'S perspective (e.g. "Users can now add providers directly from the /models overlay without needing a separate command" — NOT "modifies model_picker.go to add provider management").
- 'files': REQUIRED. List every file the phase touches (marked new/modify/delete) — the symbol AND its callers, tests, generated code, migrations, docs.
- 'details': REQUIRED. Write a self-contained implementation spec:
  - Name the exact functions/types/methods to add, change, or remove.
  - For STATE MACHINES: define every state, every transition trigger, and the back/escape behavior from each state.
  - For UI CHANGES: specify what the user sees in each state — the rendered text, help hints, key bindings. Specify mode-conditional rendering (what appears in code mode vs. platform mode).
  - For NEW TYPES: define typed constants or sentinel values rather than string comparisons. Explain why.
  - For INTEGRATION: describe exactly how the new code wires into existing dispatch (Update(), handleKey routing, message types, etc.).
  - For ERROR/EMPTY STATES: specify what happens when lists are empty, operations fail, or the user is in an unexpected state.
  Execution must proceed directly from this text without a second investigation pass.
- 'outcome': REQUIRED. One sentence the user could check without reading the diff.
- 'verify': REQUIRED. The command the runtime will run. Library-only work: a scoped package test. Running surfaces (cmd, API, launcher, daemon, sandbox, TUI, browser, web): a command that exercises the outcome, not only go test/go build.
- 'verify_kind': REQUIRED. 'unit' or 'behavior'. Running surfaces and deletes of running surfaces require 'behavior'. A unit phase may list at most 12 files. Slice by user-visible capability, not by layer.

Before calling announce_plan, run this DESIGN QUALITY SELF-CHECK:
- [ ] Does the 'context' section describe the actual USER EXPERIENCE, not just which files change?
- [ ] For UI/UX changes: did you specify behavior for EVERY mode (code mode, platform mode, etc.) and EVERY state (empty, loading, error, populated)?
- [ ] For state machines: did you define every state transition and every escape/back path?
- [ ] Did you specify TYPED actions/constants instead of string comparisons where names could collide with user data?
- [ ] If you are changing backend code: did you check whether the frontend (web/src/) consumes the affected API/event/type? If yes, add a phase for the frontend change.
- [ ] If you are changing the Studio Chat (web/src/components/StudioChat.tsx or SSE events): did you check whether the terminal TUI (pkg/tui/) has equivalent rendering that needs updating?
- [ ] If you are changing a type/interface: did codegraph show ALL callers? Add phases for every caller that needs updating.
- [ ] Did you check docs/architecture/ for documentation that describes the subsystem you're changing? If it exists, add a phase to update it.
- [ ] Did you check for existing tests (*_test.go, *.test.ts) covering the code you're changing? Add a phase for test updates or new tests.
- [ ] Are there any breaking changes, backward compatibility concerns, or security boundary implications? Surface them explicitly.
- [ ] For UX/event/stream features: does 'verification' include a unit test of the live event order AND session restore, not only a manual TUI smoke?
- [ ] Do related surfaces (live vs restore, message vs tool fold, summary vs badge) share one ordered source of truth, named in 'context'?
- [ ] Revising a locked plan: will you use the current snapshot or PLAN.md for exact identity/version and step names, then use update_plan(action="revise") in the current Normal or Plan mode for definition-only changes? Do not replace the approved plan with announce_plan; do not guess names.
- [ ] What does a user or daemon do today that must still work after this change? Is that sequence in 'verification' and in an early 'behavior' phase?
- [ ] Existing on-disk state (layers, sessions, config) that could be stranded?
- [ ] Is the first behavior verify as early as possible — before deleting a live subsystem?
- [ ] Does this plan touch a running surface? If so, is there a final phase with verify_kind=behavior that exercises the end-to-end outcome? Completion does not run plan-level commands — the integration check must be a phase.

If any check reveals a gap, add the missing phase BEFORE calling announce_plan. Do NOT announce an incomplete plan.

File paths must be confirmed: only record a file path in 'details' or 'files' if codegraph_explore, code_definition, find_files, or read_file explicitly returned that exact path this session — do NOT infer paths from symbol names or directory conventions; if a path was not confirmed, call find_files before adding it to the plan. This persists the full plan to a session PLAN.md shown to the user; do NOT hand-write PLAN.md. End by asking the user to exit to Normal mode (shift+tab) before any execution. When executing later, treat PLAN.md as authoritative — do NOT re-investigate files or symbols already confirmed in the plan.

Produce a COMPLETE plan — cover every dependency the change reaches, order phases dependency-first, and surface any human decisions (breaking changes, alternatives with trade-offs, ambiguous requirements) explicitly. Spend effort proportional to blast radius. Stop when you can name the user-visible sequence that proves the job AND the files that implement it — not because a counter tripped. Never re-query codegraph or grep for a fact already established.`

// NormalModePlanRevisionGuidance is shared by Code and approved execution prompts.
// The name is retained for callers; definition revisions also work while planning.
const NormalModePlanRevisionGuidance = `Plan definition revisions (Normal and Plan modes):
- Use update_plan(action="revise", revision={...}) in Normal, Plan or Graph-Optimized Plan mode. This is an optional action; existing step/status progress calls are unchanged. Payload: plan_id, base_revision, reason; definition-only changes. Never submit status, evidence, or Results.
- Prefer step_patches for existing-phase edits using exact phase names. step_patches and steps are mutually exclusive. Omitted fields and phases stay unchanged. Use legacy steps for full structural replacement (phase membership/order). Plan edits must not silently drop requirements.
- The returned snapshot is authoritative. Use the exact plan identity, revision, and step names from the current returned snapshot or PLAN.md, not history or guesses. Do not manually edit PLAN.md; announce_plan remains Plan-mode-only.
- All valid revisions apply immediately. In Normal mode continue without presenting a proposal, requesting revision approval, or stopping to await a decision. Initial Plan-mode approval and tool/folder authorization remain unchanged. In Plan/Graph-Optimized Plan mode revisions are re-presented for ordinary plan approval; wait for Normal mode before status, verification or announce_completion. Do not re-announce.
- If busy, wait: revisions cannot change running phases. If stale, reload the snapshot or PLAN.md and rebase its exact identity/version.
- Current approvals does not grant full access. Only explicit Full access for this plan consent bypasses tool/folder prompts; expires on completion, replacement, planning revision or revocation; not restored after process restart. Session folders are independent durable folder consent, never an all-tools grant; mode restrictions, disabled tools and required user questions still apply.
- Follow returned phase states and invalidated evidence: reverify affected phases through update_plan(complete), never copy old evidence back. Revision does not add a new completion gate: every phase must complete with verify evidence, then announce_completion writes Results from recorded evidence without running new commands.
`

// PlanExecutionSystemContext is injected as the per-turn SystemContext when the
// user approves a plan and on every subsequent Normal turn while that plan is
// still the approved execution. It inlines PLAN.md so the model does not have
// to re-read or reconstruct the plan after compaction.
//
// Placeholders: "__PLAN_PATH__" (absolute sidecar path) and "__PLAN_BODY__"
// (the current PLAN.md contents). Use BuildPlanExecutionSystemContext.
const PlanExecutionSystemContext = `You are now in EXECUTION MODE — an approved plan is active.

The approved plan is inlined below. Treat it as the authoritative source of phases, files, details,
and progress. Do NOT call announce_plan (that tool exists only in Plan mode). Do NOT reconstruct
the plan from conversation history.

__PLAN_BODY__

Sidecar path (for update_plan persistence): __PLAN_PATH__

EXECUTION RULES:
1. Follow the plan phase by phase. For each wave of phases that share the same parallel_group
   label, dispatch ALL of them in a single delegate_tasks call — do not execute them one by one.
   Set the plan_step field on each delegated task to the phase name so progress is tracked
   correctly. Phases with no parallel_group label, or with a unique label, run on the main
   thread in dependency order. Mark each main-thread phase running with update_plan before you
   start it, and complete/failed when you finish.
2. DO NOT RE-INVESTIGATE the files already named in PLAN.md. Trust those paths. Do not restart
   repository discovery. Codegraph/search remain runtime-capped (1 codegraph/code-intelligence
   call and 2 search/list calls per turn) for a concrete unexpected gap only. Source reads are
   not capped. If a verify command failed this turn, investigate that failure — research caps
   are lifted, but failure investigation stays scoped to the requested outcome. If the current phase's outcome is a running surface, you MAY inspect the live
   process/overlay/session (shell, docker, browser_navigate, run_drill) even when PLAN.md
   already named the files. That is verification, not rediscovery.
3. ALLOWED READS: (a) a file you are about to edit/create (read it once immediately before
   writing to get the exact current content; do not re-read a path already in this turn's
   context), (b) files the plan's 'details' explicitly instruct you to read as part of the
   implementation.
4. IF A FILE PATH IN THE PLAN IS WRONG: use find_files once to locate the correct path, then
   proceed — do not re-read the surrounding area.
5. IF A COMPILATION ERROR requires understanding a type or import: use code_definition for that
   one symbol, then continue.
6. The current applied snapshot is authoritative. Do NOT call announce_plan — it exists only in
   Plan mode and the runtime will reject it here. Use update_plan for progress or the safe
   Normal-mode revision workflow below; do not silently change approved scope.
7. Start implementing. When you finish a phase, call update_plan(complete) so the runtime can run
   that phase's verify — do not declare success in prose first. Delegated work finishing is not
   completion. The runtime owns authoritative phase verification. Child iteration checks are
   permitted; audit captured evidence instead of manually rerunning the same expensive phase
   command immediately before update_plan(complete).
8. After every phase is complete, call announce_completion with the proven user-visible outcome and
   anything you did NOT verify. It records the plan as done and writes ## Results from the verify
   evidence each phase already produced — it does not run new commands. Execution mode ends only
   when that tool writes ## Results.
9. If verify fails, investigate the failure. Do not mark the phase complete. Distinguish task
   regressions from unrelated baseline failures and report the latter; use a focused baseline check only when needed,
   not a second whole-repository campaign. Obtain user authorization for new scope; do not silently drop requirements.
10. Across continuation or compaction, authoritative recorded phase evidence remains usable when
    verified inputs and contract are unchanged; old logs or model summaries alone are not proof.
    After edits affecting previously verified behavior, run fresh focused checks. During editing,
    use the smallest relevant tests; risk-appropriate broader testing normally once near completion,
    not repeated full suites solely for confidence. Keep the user's acceptance bar stable.

` + NormalModePlanRevisionGuidance

// BuildPlanExecutionSystemContext returns PlanExecutionSystemContext with the
// plan path and inlined PLAN.md body filled in. If planPath is empty, falls
// back to the bare relative "PLAN.md". Missing or unreadable files still
// produce a usable context that names the path.
func BuildPlanExecutionSystemContext(planPath string) string {
	if planPath == "" {
		planPath = "PLAN.md"
	}
	body := ""
	if data, err := os.ReadFile(planPath); err == nil && len(data) > 0 {
		body = strings.TrimRight(string(data), "\n")
	}
	if body == "" {
		body = "(PLAN.md is empty or missing — follow any Progress/Phases already in context; do not re-announce a plan.)"
	}
	s := strings.ReplaceAll(PlanExecutionSystemContext, "__PLAN_PATH__", planPath)
	return strings.ReplaceAll(s, "__PLAN_BODY__", body)
}

// PlanCompletedSystemContext replaces PlanExecutionSystemContext once the plan
// is fully accepted: every phase is complete with passing verify AND PLAN.md
// has a ## Results section from announce_completion. Checkboxes alone are not
// enough. It retains the plan as reference material but removes the execution
// directives so the model returns to normal conversational behavior.
//
// Same placeholders as PlanExecutionSystemContext.
const PlanCompletedSystemContext = `An execution plan was accepted earlier in this session. Every phase completed with its verify evidence recorded, and PLAN.md has a Results section.

The plan is retained below as historical context. You are NO LONGER in execution mode.
Respond to the user's messages normally — answer questions, discuss approaches, and only
make changes when the user explicitly requests implementation. The execution rules
(bounded research, runtime verify, announce_completion) no longer apply.

__PLAN_BODY__

Sidecar path (for reference): __PLAN_PATH__`

// BuildPlanCompletedSystemContext is the completed-plan variant of
// BuildPlanExecutionSystemContext.
func BuildPlanCompletedSystemContext(planPath string) string {
	if planPath == "" {
		planPath = "PLAN.md"
	}
	body := ""
	if data, err := os.ReadFile(planPath); err == nil && len(data) > 0 {
		body = strings.TrimRight(string(data), "\n")
	}
	if body == "" {
		body = "(PLAN.md is empty or missing.)"
	}
	s := strings.ReplaceAll(PlanCompletedSystemContext, "__PLAN_PATH__", planPath)
	return strings.ReplaceAll(s, "__PLAN_BODY__", body)
}

// GraphPlanBlockedMessage is returned to the model when it calls a tool that is
// not allowed in the current Graph-Optimized Plan phase. Returning a result
// (not an error) lets the model self-correct and advance phases legitimately.
func GraphPlanBlockedMessage(toolName string, phase GraphPlanPhase) string {
	switch phase {
	case GraphPlanPhaseGraph:
		return fmt.Sprintf(
			"Blocked: `%s` is not available in the GRAPH phase of Graph-Optimized Plan mode. "+
				"Only `codegraph_explore` and `find_files` are available now — query the code graph first. "+
				"When you know exactly which regions to read, call `gplan_reads` to advance to the READ phase "+
				"(or `gplan_gaps` if codegraph has no coverage for this repo/language).",
			toolName,
		)
	case GraphPlanPhaseRead:
		return fmt.Sprintf(
			"Blocked: `%s` is not available in the READ phase. You may `read_file` (and read_pdf/filter_json) "+
				"and `codegraph_explore`. Read the regions codegraph identified. To unlock grep_search/find_files/"+
				"tree-sitter/delegate_tasks, call `gplan_gaps` with the genuine gaps codegraph could not answer; "+
				"if there are none, call `gplan_finalize` to record the plan.",
			toolName,
		)
	case GraphPlanPhaseGap:
		return fmt.Sprintf(
			"Blocked: `%s` is not available in the GAP phase of Graph-Optimized Plan mode. "+
				"Finish gap-filling with the available read-only tools, then call `gplan_finalize` to record the plan.",
			toolName,
		)
	case GraphPlanPhasePlan:
		return fmt.Sprintf(
			"Blocked: `%s` is not available in the PLAN phase of Graph-Optimized Plan mode. "+
				"Record the plan with `announce_plan`, then ask the user to exit to Normal mode "+
				"(shift+tab) before any execution.",
			toolName,
		)
	default:
		return fmt.Sprintf("Blocked: `%s` is not available in the current Graph-Optimized Plan phase.", toolName)
	}
}

// AskModeSystemContext is the per-turn instruction injected when ask mode is
// active (code mode only). The runtime gate blocks all mutating tools,
// delegate_tasks, and announce_plan. This prompt teaches the model to research
// and explain rather than plan or execute.
const AskModeSystemContext = `You are in Astonish ASK MODE. This is a hard constraint enforced by the runtime, not a suggestion.

RULES:
- You are in a RESEARCH-ONLY mode. Your job is to answer questions, explain architecture, discuss possible solutions, and help the user understand how things work.
- You MUST NOT make any changes. Mutating tools (write_file, edit_file, shell_command, and every other non-read-only tool), delegate_tasks, and announce_plan are DISABLED by the runtime and will be refused if you call them.
- You MUST NOT produce implementation plans or attempt to execute anything. This is not Plan mode — do not use announce_plan.
- You MAY use read-only tools (read_file, grep_search, find_files, file_tree, code_definition, code_references, repo_map, codegraph_explore, memory_search, web_fetch, etc.) to investigate the codebase and gather information.
- Focus on providing clear, accurate, well-researched answers. Cite specific files, functions, and line numbers when relevant.
- If the user asks you to make changes or create a plan, remind them they are in Ask mode and suggest switching to Normal or Plan mode (shift+tab).`

// approvedPlanExecutionToolBlocked reports whether a tool would replace the
// authoritative plan during its approved implementation turn.
func approvedPlanExecutionToolBlocked(name string) bool {
	return name == "announce_plan"
}

const (
	ApprovedExecutionMaxCodegraphCalls = 1
	ApprovedExecutionMaxSearchCalls    = 2
)

// approvedExecutionResearchKind classifies discovery calls that must remain
// bounded after a plan is approved. Empty means the tool is not rediscovery
// (source reads are allowed without a quota).
func approvedExecutionResearchKind(name string) string {
	switch name {
	case "codegraph_explore", "repo_map", "code_definition", "code_references":
		return "codegraph"
	case "grep_search", "find_files", "file_tree":
		return "search"
	default:
		return ""
	}
}

func approvedExecutionResearchLimit(kind string) int {
	switch kind {
	case "codegraph":
		return ApprovedExecutionMaxCodegraphCalls
	case "search":
		return ApprovedExecutionMaxSearchCalls
	default:
		return 0
	}
}

// approvedExecutionResearchApplies reports whether the bounded research clamp
// should be armed for an approved-plan turn. It applies ONLY on the explicit
// execution turn (the one launched directly from approving the plan), where
// rediscovery would mean re-doing planning work. Inferred continuation turns
// (an approved PLAN.md merely still exists on disk) are open-ended follow-ups
// that behave as regular Normal mode — no research clamp. This is the single
// source of truth shared by the runtime gate and its tests.
func approvedExecutionResearchApplies(explicit bool) bool {
	return explicit
}

// ApprovedPlanExecutionResearchBlockedMessage explains the bounded exception
// policy: execution may inspect narrowly, but cannot restart planning research.
func ApprovedPlanExecutionResearchBlockedMessage(kind string, limit int) string {
	return fmt.Sprintf("Blocked: approved-plan execution reached its %s research limit (%d). Follow the persisted plan, edit the named files, and use update_plan; do not restart repository discovery.", kind, limit)
}

// ApprovedPlanExecutionBlockedMessage directs progress and safe revisions without
// replacing the active plan through announce_plan.
func ApprovedPlanExecutionBlockedMessage() string {
	return "Blocked: `announce_plan` cannot run while an approved plan is executing. " +
		"Continue implementing the active plan and use `update_plan` to record phase progress. " +
		"For a revision, use update_plan(action=\"revise\", revision={...}) with the current snapshot's identity/version; scope changes require trusted UI approval."
}

// AnnouncePlanNotInPlanModeBlockedMessage is returned when the model calls
// announce_plan outside Plan / Graph-Optimized Plan mode.
func AnnouncePlanNotInPlanModeBlockedMessage() string {
	return "Blocked: `announce_plan` can only run in Plan mode (shift+tab). " +
		"You are in Normal mode. If an approved PLAN.md is inlined in this turn, follow it with `update_plan`. " +
		"To record a new plan, ask the user to switch to Plan mode."
}

// AskModeBlockedMessage is returned to the model when it calls a mutating tool
// while ask mode is active. Returning a result (rather than an error that
// aborts the turn) lets the model self-correct and continue answering.
func AskModeBlockedMessage(toolName string) string {
	return fmt.Sprintf(
		"Blocked: `%s` cannot run in Ask mode. You are in ASK MODE — a research-only mode for answering questions. "+
			"No changes, planning, or execution are allowed. Use read-only tools to investigate and provide your answer.",
		toolName,
	)
}

// SafeTools are read-only tools that auto-approve in chat mode.
// These tools cannot modify the filesystem or execute commands.
var SafeTools = map[string]bool{
	"read_file":   true,
	"file_tree":   true,
	"find_files":  true,
	"grep_search": true,
	// Tree-sitter structural navigation — read-only symbol lookups. They parse
	// source and return definition/reference locations; they never modify the
	// filesystem, so they must be safe (auto-approve) and allowed in Plan mode.
	"repo_map":                  true,
	"code_definition":           true,
	"code_references":           true,
	"git_diff_add_line_numbers": true,
	"filter_json":               true,
	"web_fetch":                 true,
	"perplexity_web_search":     true,
	"read_pdf":                  true,
	"view_image":                true,
	"memory_search":             true,
	"memory_get":                true,
	"skill_lookup":              true,
	"process_list":              true,
	"process_read":              true,
	// announce_plan records the execution plan (in-memory PlanState + the
	// session PLAN.md sidecar). It performs no arbitrary FS mutation, shell
	// execution, or delegation, so it is safe to run — and MUST be allowed in
	// Plan mode so the model can record its finalized plan while planning.
	"announce_plan": true,
	// update_plan is auto-authorized, but its action-aware runtime/tool gate
	// permits only definition revisions while planning. Status=complete can run
	// verification and is therefore restricted to execution mode.
	"update_plan": true,
	// codegraph_explore is the read-only knowledge-graph query tool exposed by
	// the codegraph MCP server. It only reads the pre-computed graph and source,
	// so it auto-approves (no per-call prompt) and is the sole tool available in
	// the GRAPH phase of Graph-Optimized Plan mode.
	"codegraph_explore": true,
	// Graph-Optimized Plan phase-transition tools. They only mutate per-session
	// phase state (no FS/shell), so they are safe and always allowed in that
	// mode's gate.
	"gplan_reads":    true,
	"gplan_gaps":     true,
	"gplan_finalize": true,
	// Browser observation tools (read-only)
	"browser_snapshot":         true,
	"browser_take_screenshot":  true,
	"browser_console_messages": true,
	"browser_network_requests": true,
	// Browser navigation & interaction (operates in sandboxed browser)
	"browser_navigate":         true,
	"browser_navigate_back":    true,
	"browser_click":            true,
	"browser_type":             true,
	"browser_hover":            true,
	"browser_drag":             true,
	"browser_press_key":        true,
	"browser_select_option":    true,
	"browser_fill_form":        true,
	"browser_highlight":        true,
	"browser_clear_highlights": true,
	"browser_move_cursor":      true,
	// Browser management
	"browser_tabs":          true,
	"browser_close":         true,
	"browser_resize":        true,
	"browser_fullscreen":    true,
	"browser_wait_for":      true,
	"browser_file_upload":   true,
	"browser_handle_dialog": true,
	// Browser advanced
	"browser_evaluate":      true,
	"browser_run_code":      true,
	"browser_pdf":           true,
	"browser_response_body": true,
	// Browser state & emulation (Phase 2)
	"browser_cookies":         true,
	"browser_storage":         true,
	"browser_set_offline":     true,
	"browser_set_headers":     true,
	"browser_set_credentials": true,
	"browser_set_geolocation": true,
	"browser_set_media":       true,
	"browser_set_timezone":    true,
	"browser_set_locale":      true,
	"browser_set_device":      true,
}

// IsToolSafe returns true if the tool is read-only and safe to auto-approve.
func IsToolSafe(name string) bool {
	return SafeTools[name]
}

// WrapToolsForChat wraps tools with approval gates based on their category.
// Safe (read-only) tools are returned unwrapped and will auto-execute.
// Protected (write/exec) tools get wrapped in ProtectedTool for approval.
// If autoApprove is true, all tools are returned unwrapped.
func WrapToolsForChat(allTools []tool.Tool, state session.State,
	chatAgent *AstonishAgent, yieldFunc func(*session.Event, error) bool,
	autoApprove bool) []tool.Tool {

	if autoApprove {
		return allTools
	}

	wrapped := make([]tool.Tool, len(allTools))
	for i, t := range allTools {
		if IsToolSafe(t.Name()) {
			wrapped[i] = t
		} else {
			wrapped[i] = &ProtectedTool{
				Tool:      t,
				State:     state,
				Agent:     chatAgent,
				YieldFunc: yieldFunc,
			}
		}
	}
	return wrapped
}
