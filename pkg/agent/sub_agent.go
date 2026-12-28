package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	adkagent "google.golang.org/adk/agent"
	"google.golang.org/adk/agent/llmagent"
	"google.golang.org/adk/model"
	"google.golang.org/adk/runner"
	adksession "google.golang.org/adk/session"
	"google.golang.org/adk/tool"
	"google.golang.org/genai"

	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/provider/llmerror"
	persistentsession "github.com/SAP/astonish/pkg/session"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

type eventArchiver interface {
	ArchiveAndReplaceEvents(appName, userID, sessionID string, compactedEvents []*adksession.Event) (string, error)
}

// eventArchiverUnwrapDepth bounds asEventArchiver so a cyclic Unwrap() chain
// cannot loop. Code-mode FileStore is typically 0–1 wrap (AutoInitSessionService).
const eventArchiverUnwrapDepth = 4

func asEventArchiver(svc adksession.Service) eventArchiver {
	cur := svc
	for range eventArchiverUnwrapDepth {
		if cur == nil {
			return nil
		}
		if a, ok := cur.(eventArchiver); ok {
			return a
		}
		u, ok := cur.(interface{ Unwrap() adksession.Service })
		if !ok {
			return nil
		}
		cur = u.Unwrap()
	}
	return nil
}

// SubAgentConfig holds configuration for the sub-agent system.
type SubAgentConfig struct {
	// CodeMode enables code-intelligence defaults for public preferred delegates only.
	// It is supplied by the launcher, not inferred from project context or prompts.
	CodeMode      bool `yaml:"-" json:"-"`
	MaxDepth      int  `yaml:"max_depth,omitempty" json:"max_depth,omitempty"`           // Max delegation nesting (default: 2)
	MaxConcurrent int  `yaml:"max_concurrent,omitempty" json:"max_concurrent,omitempty"` // Max parallel sub-agents (default: 5)
	// There is no absolute per-task or per-batch deadline: a task runs as
	// long as it shows activity. InactivityTimeout stops a task with no
	// activity of any kind (a running tool call counts as activity), and the
	// periodic progress check stops a task that keeps repeating the same tool
	// call. Parent cancellation always stops it immediately.
	InactivityTimeout     time.Duration `yaml:"inactivity_timeout,omitempty" json:"inactivity_timeout,omitempty"`           // No activity of any kind (default: 2m)
	HeartbeatInterval     time.Duration `yaml:"heartbeat_interval,omitempty" json:"heartbeat_interval,omitempty"`           // Liveness update interval (default: 5s)
	ProgressCheckInterval time.Duration `yaml:"progress_check_interval,omitempty" json:"progress_check_interval,omitempty"` // Periodic progress/loop check (default: 10m)
	LoopRepeatThreshold   int           `yaml:"loop_repeat_threshold,omitempty" json:"loop_repeat_threshold,omitempty"`     // Identical tool calls in one check window that mean a loop (default: 15)
	// MaxTaskDuration is the generous absolute cap per task attempt, a
	// backstop for children that keep varying their calls without finishing
	// (default: 90m). A task that reaches it is not retried.
	MaxTaskDuration time.Duration `yaml:"max_task_duration,omitempty" json:"max_task_duration,omitempty"`
	// ToolTimeout bounds one tool call: a call running longer stops the task
	// (a hung tool otherwise counts as activity forever). Default: 30m.
	ToolTimeout  time.Duration `yaml:"tool_timeout,omitempty" json:"tool_timeout,omitempty"`
	MaxRetries   int           `yaml:"max_retries,omitempty" json:"max_retries,omitempty"`       // Inner LLM retry attempts per task (default: 3)
	MaxToolCalls int           `yaml:"max_tool_calls,omitempty" json:"max_tool_calls,omitempty"` // Unused. Previous per-task tool-call cap is removed.
}

// SubTaskProgressEvent represents a structured lifecycle event for sub-task
// plan visualization in the UI. These are higher-level than raw ADK events.
// Delegation event/status constants preserve the existing wire vocabulary.
type DelegationEventType string
type DelegationStatus string

const (
	DelegationStart    DelegationEventType = "delegation_start"
	DelegationComplete DelegationEventType = "delegation_complete"
	// TaskJoined is internal manager bookkeeping emitted only after fan-out joins.
	TaskJoined     DelegationEventType = "task_joined"
	TaskQueued     DelegationStatus    = "queued"
	TaskRunning    DelegationStatus    = "running"
	TaskWaiting    DelegationStatus    = "waiting_on_model"
	TaskEvaluating DelegationStatus    = "evaluating"
	TaskRetrying   DelegationStatus    = "retrying"
	TaskComplete   DelegationStatus    = "complete"
	TaskFailed     DelegationStatus    = "failed"
	TaskCancelled  DelegationStatus    = "cancelled"
)

// DelegationSequence is shared by all attempts in a batch.
type DelegationSequence struct{ value atomic.Uint64 }

func (s *DelegationSequence) Next() uint64 { return s.value.Add(1) }

type SubTaskProgressEvent struct {
	BatchID        string `json:"batch_id,omitempty"`
	TaskID         string `json:"task_id,omitempty"`
	ChildSessionID string `json:"child_session_id,omitempty"`
	CallID         string `json:"call_id,omitempty"`
	Sequence       uint64 `json:"sequence,omitempty"`
	Type           string `json:"type"`                // "delegation_start", "task_start", "task_complete", "task_failed", "task_retry", "evaluating", "task_tool_call", "task_tool_result", "task_text", "plan_announced", "plan_step_update"
	TaskName       string `json:"task_name,omitempty"` // Name of the sub-task (matches SubAgentTask.Name)
	PlanStep       string `json:"plan_step,omitempty"` // Plan step this task belongs to (for progress tracking)
	// SessionID identifies the parent session that owns this delegation.
	// Populated by RunTask from the context so that the progress callback
	// can route events to the correct session when multiple sessions share
	// the same singleton ChatAgent.
	SessionID string `json:"-"`
	// Fields for delegation_start
	Tasks []SubTaskInfo `json:"tasks,omitempty"` // All tasks in the delegation (only for delegation_start)
	// Fields for task_complete / task_failed
	Status       string `json:"status,omitempty"`        // queued, running, waiting_on_model, retrying, complete, failed
	Duration     string `json:"duration,omitempty"`      // Human-readable elapsed/final duration
	Error        string `json:"error,omitempty"`         // Error message (for task_failed/task_retry)
	Attempt      int    `json:"attempt,omitempty"`       // 1-based attempt number
	LastActivity string `json:"last_activity,omitempty"` // Human-readable age since meaningful activity
	Reason       string `json:"reason,omitempty"`        // Retry/failure/watchdog reason
	NoActivity   bool   `json:"no_activity,omitempty"`   // True when inactivity watchdog fired
	// Fields for task_tool_call / task_tool_result / task_text
	ToolName   string `json:"tool_name,omitempty"`   // Tool name (for task_tool_call / task_tool_result)
	ToolArgs   any    `json:"tool_args,omitempty"`   // Tool arguments (for task_tool_call)
	ToolResult any    `json:"tool_result,omitempty"` // Tool result (for task_tool_result)
	Text       string `json:"text,omitempty"`        // Text output (for task_text)
	// Fields for plan_announced
	PlanGoal         string         `json:"plan_goal,omitempty"`           // Plan title (for plan_announced)
	PlanSteps        []PlanStepInfo `json:"plan_steps,omitempty"`          // Plan steps (for plan_announced)
	PlanContext      string         `json:"plan_context,omitempty"`        // Context section (for plan_announced)
	PlanWhatNotToDo  string         `json:"plan_what_not_to_do,omitempty"` // What not to change (for plan_announced)
	PlanVerification string         `json:"plan_verification,omitempty"`   // End-to-end smoke test (for plan_announced)
	// Fields for plan_step_update
	StepName   string `json:"step_name,omitempty"`   // Step name to update (for plan_step_update)
	StepStatus string `json:"step_status,omitempty"` // New step status: running, complete, failed (for plan_step_update)
}

// SubTaskInfo provides a summary of a task for the delegation_start event.
type SubTaskInfo struct {
	BatchID        string `json:"batch_id,omitempty"`
	TaskID         string `json:"task_id,omitempty"`
	ChildSessionID string `json:"child_session_id,omitempty"`
	Attempt        int    `json:"attempt,omitempty"`
	Name           string `json:"name"`
	Description    string `json:"description"`
	PlanStep       string `json:"plan_step,omitempty"` // Which plan step this task belongs to
}

// PlanFileChange describes a single file a plan phase will touch, along with
// the kind of change. It is persisted to PLAN.md and surfaced in the plan UI so
// the user can see the concrete blast radius of each phase before approving.
type PlanFileChange struct {
	Path string `json:"path"`
	// Kind is one of "new", "modify", "delete". An unrecognized or empty value
	// is rendered as a plain modify entry.
	Kind string `json:"kind,omitempty"`
}

// PlanDocumentInfo holds optional document-level narrative sections for a plan.
// These sections provide context, scope guards, and end-to-end verification
// guidance that survive context compaction alongside the phase list.
type PlanDocumentInfo struct {
	CodeExecutionMode CodePlanExecutionMode `json:"code_execution_mode,omitempty"`
	CodeReviewPending string                `json:"code_review_pending,omitempty"`
	PlanID            string                `json:"plan_id,omitempty"`
	Revision          int64                 `json:"revision,omitempty"`
	Sequence          int64                 `json:"sequence,omitempty"`
	PendingRevision   *PlanRevisionProposal `json:"pending_revision,omitempty"`
	RevisionNote      string                `json:"revision_note,omitempty"`
	GraphAcceptance   string                `json:"graph_acceptance,omitempty"`
	Context           string                `json:"context,omitempty"`
	WhatNotToDo       string                `json:"what_not_to_do,omitempty"`
	Verification      string                `json:"verification,omitempty"`
	// Results is written by announce_completion after e2e verification.
	// Empty means the plan is not fully accepted.
	Results string `json:"results,omitempty"`
	// Lifecycle records the approval state of this plan so a restarted or
	// compacted session can resume execution from the document alone.
	// One of PlanLifecycleApproved / PlanLifecycleExecuting / PlanLifecycleCompleted.
	// Empty means unknown (documents written before this field existed).
	Lifecycle string `json:"lifecycle,omitempty"`
}

// PlanStepInfo describes a step in the high-level execution plan.
type PlanStepInfo struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// Details is optional, richer per-phase content (concrete files, commands,
	// approach). It is persisted to PLAN.md so the detailed plan survives
	// context compaction, not just the one-line description.
	Details string `json:"details,omitempty"`
	// Summary is an optional plain-English explanation of what this phase accomplishes from the user's perspective. Unlike 'details' (which contains implementation instructions for the executor), 'summary' is written for the human approving the plan.
	Summary string `json:"summary,omitempty"`
	// Files is the optional list of files this phase will create, modify, or
	// delete. Making the blast radius explicit (dependency-first, no orphaned
	// code) is what turns a sketch into a complete, approvable plan. Persisted
	// to PLAN.md and rendered in the plan UI.
	Files []PlanFileChange `json:"files,omitempty"`
	// Outcome is the testable user-visible contract for this phase — one
	// sentence the user could check without reading the diff.
	Outcome string `json:"outcome,omitempty"`
	// Verify is the command the runtime will execute to prove this phase is
	// done. Persisted to PLAN.md.
	Verify string `json:"verify,omitempty"`
	// VerifyKind is "unit" (package tests for library-only work) or "behavior"
	// (a command that exercises the user-visible outcome). Running surfaces
	// require behavior.
	VerifyKind string `json:"verify_kind,omitempty"`
	// Evidence is the last verify result (exit code + truncated output).
	Evidence string `json:"evidence,omitempty"`
	// ParallelGroup, when non-empty, labels this step as a member of a named
	// concurrency group. Steps sharing the same non-empty label may execute
	// concurrently. Steps with an empty label execute serially.
	ParallelGroup string `json:"parallel_group,omitempty"`
	// Status is the live checkbox state: pending, running, complete, or failed.
	// Omitted on announce_plan input (new steps start pending). Filled when
	// re-hydrating PLAN.md or snapshotting PlanState for the TUI.
	Status string `json:"status,omitempty"`
}

// ChildToolSelectionMode distinguishes a hard allow-list from initial tool preferences.
// The zero value preserves the strict behavior of existing callers.
type ChildToolSelectionMode string

const (
	ChildToolSelectionStrict    ChildToolSelectionMode = ""
	ChildToolSelectionPreferred ChildToolSelectionMode = "preferred"
)

// SubAgentTask describes a single sub-agent task to execute.
type SubAgentTask struct {
	BatchID, TaskID, ChildSessionID string
	Sequence                        *DelegationSequence
	Name                            string                 // Short identifier for the sub-agent (e.g. "researcher", "coder")
	Instructions                    string                 // Task-specific instructions for the sub-agent
	Description                     string                 // Brief description of what to accomplish
	ToolFilter                      []string               // Strict allow-list or preferred initial tools, according to ToolSelectionMode.
	ToolSelectionMode               ChildToolSelectionMode // Zero value preserves the legacy hard boundary.
	Model                           string                 // Override model (empty = use parent's model)
	Provider                        string                 // Override provider (empty = use parent's provider)
	PlanStep                        string                 // Plan step this task belongs to (for progress tracking)

	// Handoff opts public delegates into immutable task context; fleet/custom prompts opt out.
	Handoff       *DelegationHandoffInput `json:"-"`
	frozenHandoff string

	// CustomPrompt, when true, uses Instructions directly as the LLM system prompt
	// instead of wrapping it with buildChildPrompt(). This is used by fleet agents
	// that build their own complete prompt (via fleet.BuildAgentPrompt).
	CustomPrompt bool

	// TimeoutOverride, when > 0, is an explicit absolute deadline for this
	// task (fleet agents with a configured execution timeout). Delegated
	// tasks have none by default; see SubAgentConfig.
	TimeoutOverride time.Duration

	// SessionState holds additional key-value pairs to inject into the child session's
	// initial state. This allows callers to pass metadata that tools running inside
	// the sub-agent can access via ctx.State().Get(key).
	SessionState map[string]any

	// OnEvent is an optional callback invoked for each event produced by the
	// sub-agent's runner. It enables real-time progress streaming from sub-agents
	// (e.g., fleet orchestrator progress). The callback must be safe to call
	// from the RunTask goroutine. If nil, events are consumed silently.
	OnEvent func(event *adksession.Event)

	// OverrideTools, when non-nil, replaces the tools that would normally be
	// selected by resolveTools(). This is used by fleet sessions to provide
	// sandbox-wrapped tool copies without mutating the global SubAgentManager
	// singleton. The caller is responsible for applying any tool filter before
	// setting this field.
	OverrideTools []tool.Tool

	// OverrideToolsets, when non-nil, replaces the MCP toolsets that would
	// normally come from resolveTools(). Used by fleet sessions to provide
	// sandbox-wired MCP toolset copies (with ContainerMCPTransport) that route
	// MCP server processes through the fleet's container.
	OverrideToolsets []tool.Toolset

	// Internal: set by SubAgentManager, not by callers
	ParentDepth int    // Current nesting depth
	ParentID    string // Parent session ID for linking
	Attempt     int    // 1-based task attempt
}

// TaskResult holds the outcome of a single sub-agent task execution.
type TaskAttempt struct {
	ChildSessionID string `json:"child_session_id"`
	Attempt        int    `json:"attempt"`
	Status         string `json:"status"`
	Duration       string `json:"duration"`
	Error          string `json:"error,omitempty"`
}
type TaskResult struct {
	// joined is manager-owned provenance, never serialized or populated from child output.
	joined                          *taskJoinIdentity
	BatchID, TaskID, ChildSessionID string
	AttemptHistory                  []TaskAttempt
	Name                            string          // Matches SubAgentTask.Name
	Status                          string          // "success", "error", "timeout"
	Result                          string          // Final text output from the sub-agent
	Trace                           *ExecutionTrace // Execution trace for the sub-agent's work
	ToolCalls                       int             // Number of tool calls made
	Duration                        time.Duration   // Wall clock time for the task
	Error                           string          // Error message if Status != "success"
	Attempts                        int             // Number of task attempts made
	InactivityReason                string          // Non-empty when the inactivity watchdog cancelled the task
}

// taskJoinIdentity binds a completed fan-out result to the original admitted task
// and the exact attempts observed by the manager. It is not child session state.
type taskJoinIdentity struct {
	batchID, taskID, parentID, initialChildID, finalChildID string
	attempts                                                []TaskAttempt
}

// MatchesJoinedTask validates server join provenance against the original task.
// A result reconstructed from JSON, or with altered identity/attempt metadata,
// cannot attest a join. Child prose and claimed effects are deliberately ignored.
func (r TaskResult) MatchesJoinedTask(t SubAgentTask) bool {
	j := r.joined
	if j == nil || r.Status != "success" || r.Error != "" ||
		j.batchID != t.BatchID || j.taskID != t.TaskID || j.parentID != t.ParentID || j.initialChildID != t.ChildSessionID ||
		r.BatchID != j.batchID || r.TaskID != j.taskID || r.ChildSessionID != j.finalChildID ||
		r.Attempts != len(j.attempts) || len(r.AttemptHistory) != len(j.attempts) || len(j.attempts) == 0 {
		return false
	}
	for i, attempt := range j.attempts {
		if r.AttemptHistory[i] != attempt || attempt.Attempt != i+1 || attempt.ChildSessionID == "" {
			return false
		}
	}
	first, last := j.attempts[0], j.attempts[len(j.attempts)-1]
	return first.ChildSessionID == j.initialChildID && last.ChildSessionID == j.finalChildID && last.Status == "success" && last.Error == ""
}

// ToolGroup defines a named group of tools that sub-agents can request.
// The LLM references groups by name in the delegate_tasks tool's "tools" field
// (e.g., ["core", "browser", "mcp:github"]). Groups can contain regular tools,
// MCP toolsets, or both.
type ToolGroup struct {
	Name        string         // Group identifier (e.g., "core", "browser", "mcp:github")
	Description string         // Human-readable description for system prompt guidance
	Tools       []tool.Tool    // Regular tools in this group
	Toolsets    []tool.Toolset // MCP toolsets in this group
}

// SubAgentManager orchestrates the execution of sub-agent tasks.
type SubAgentManager struct {
	// Parent context
	LLM             model.LLM                      // Parent's LLM (used for children unless overridden)
	taskLLMValue    atomic.Value                   // Task-tier LLM for sub-agents (model.LLM | nil); use SetTaskLLM/GetTaskLLM to access
	ToolGroups      map[string]*ToolGroup          // Named tool groups for sub-agent tool resolution
	FleetTools      []tool.Tool                    // Fleet-only tools (e.g., run_fleet_phase) not in main agent's tool list
	SessionService  adksession.Service             // Session persistence
	Compactor       *persistentsession.Compactor   // Context window compactor for sub-agents (nil = disabled)
	Redactor        *credentials.Redactor          // Redacts credential values from tool outputs (nil = disabled)
	CredentialStore credentials.CredentialResolver // Credential store for placeholder substitution (nil = disabled)
	PendingSecrets  *credentials.PendingVault      // Per-session vault for <<<SECRET_N>>> token resolution (nil = disabled)
	AppName         string                         // Application name for sessions
	UserID          string                         // User ID for sessions

	// Configuration
	Config SubAgentConfig

	// EventForwarder, when set, is called for each event produced by sub-agent
	// runners spawned via delegate_tasks. It enables transparent delegation:
	// events stream to the UI in real-time while the main LLM only receives
	// a compact summary. Set by the launcher to ChatAgent.ForwardSubTaskEvent.
	// Thread-safe: may be called from multiple sub-agent goroutines.
	// The sessionID parameter identifies which parent session initiated the delegation.
	EventForwarder func(sessionID string, event *adksession.Event)

	// SubTaskProgress, when set, is called for structured sub-task lifecycle
	// events (task_start, task_complete, task_failed) and tagged sub-agent
	// activity (task_tool_call, task_tool_result, task_text). This enables
	// task plan visualization in the UI. Set by the launcher to
	// ChatAgent.SubTaskProgressCallback. Thread-safe.
	SubTaskProgress func(event SubTaskProgressEvent)

	// OnChildSession, when set, is called after a sub-agent session is created
	// but before the sub-agent starts running. It receives the parent and child
	// session IDs. Used to alias the child session to the parent's sandbox
	// container so sub-agents share the same container instead of creating new
	// ones. Set by the launcher to NodeClientPool.Alias.
	OnChildSession func(parentSessionID, childSessionID string)

	// FileArtifactCapture, when set, is called when a sub-agent writes or
	// edits a file via write_file/edit_file tool calls. This propagates file
	// artifacts from sub-agents to the parent ChatAgent so they can be
	// delivered to the user (e.g., as Telegram document attachments).
	// Set by the launcher to ChatAgent.CaptureFileArtifact. Thread-safe.
	FileArtifactCapture func(path, toolName string)

	// Tool discovery: ToolIndex enables sub-agents to auto-discover which tools
	// they need based on the task description. When a sub-agent is created with
	// an empty ToolFilter, the index is queried to find relevant tool groups.
	ToolIndex *ToolIndex

	// SearchToolsFactory creates a catalog-only child search_tools instance.
	// Set by the launcher; nil = search_tools not available to sub-agents.
	SearchToolsFactory func(*ChildToolScope) (tool.Tool, error)

	// SkillLookupTool is injected into every sub-agent so it can load
	// skill content on demand when it encounters a matching task (e.g.,
	// git/github skills for repository operations).
	SkillLookupTool tool.Tool

	// SkillIndex is the lightweight skill listing (names + descriptions)
	// injected into sub-agent system prompts so they know which skills
	// exist and can call skill_lookup to load them.
	SkillIndex string

	// WebSearchToolName is the configured web search tool (e.g., "tavily_search").
	// Injected into sub-agent prompts so they prefer dedicated search over web_fetch.
	WebSearchToolName string

	// WebExtractToolName is the configured web extract tool (e.g., "tavily_extract").
	// Injected into sub-agent prompts so they use it as fallback when web_fetch fails.
	WebExtractToolName string

	// SandboxEnabled indicates whether commands run inside an isolated sandbox.
	// When true, sub-agent prompts include workspace and recovery guidance.
	SandboxEnabled bool

	// SandboxWorkspaceDir is the persistent workspace directory inside the sandbox.
	// Sub-agents are instructed to use this for all work (not /tmp).
	SandboxWorkspaceDir string

	// WorkDir is the project/working directory on the host filesystem.
	// Injected into sub-agent prompts so they know the correct absolute paths
	// for the project (prevents path hallucination like /home/user/repo/...).
	// Set by the launcher to the process CWD (code mode) or project source path.
	WorkDir string

	// MCPGroupResolver is a fallback resolver for MCP tool groups that are not
	// found in the ToolGroups map at resolution time. This handles the race
	// condition where async MCP tool discovery completes after the chat agent
	// was initialized (ToolGroups is built at init time from cached_tools, but
	// async discovery may populate cached_tools later). When set, resolveTools
	// calls this function for any "mcp:<server>" name not in ToolGroups, and
	// if it returns a non-nil ToolGroup, that group is injected into ToolGroups
	// for the remainder of this session.
	MCPGroupResolver func(ctx context.Context, serverName string) *ToolGroup

	// AuthorizationGate, when set, is called by sub-agent BeforeToolCallbacks
	// when a tool requires authorization that the session policy has not yet
	// granted. It blocks until the user responds. Returns the user's decision.
	// Only set in code-mode TUI (not platform/daemon). Thread-safe: may be
	// called from multiple sub-agent goroutines (they serialize on the TUI's
	// single approval slot).
	AuthorizationGate func(req SubAgentAuthRequest) SubAgentAuthResponse

	// GetAuthPolicy returns the parent session's authorization policy for the
	// given session ID. Used by sub-agent authorization gates to check/consume
	// grants on the shared policy. Nil when authorization is not enforced.
	GetAuthPolicy func(sessionID string) *SessionAuthPolicy

	// Internal
	sem          chan struct{}     // concurrency semaphore
	lastTracesMu sync.Mutex        // protects lastTraces
	lastTraces   []*ExecutionTrace // child traces from the most recent RunTasks call
}

// excludedChildTools are tools that sub-agents must NOT have access to.
var excludedChildTools = map[string]bool{
	"memory_save":       true, // Children can't write memory
	"memory_delete":     true, // Children can't delete memory
	"delegate_tasks":    true, // Prevent recursive delegation
	"schedule_job":      true, // Children can't schedule jobs
	"save_credential":   true, // Children can't modify credentials
	"remove_credential": true, // Children can't remove credentials
}

// IsExcludedChildTool returns true if the named tool is in the exclusion list.
// Used by sandbox wrapping to replicate the same filtering as resolveTools().
func IsExcludedChildTool(name string) bool {
	return excludedChildTools[name]
}

// effectiveTaskLLM returns the LLM for child sub-agents. A request-scoped
// override wins over factory defaults and the Auto-routing tier.
func (m *SubAgentManager) effectiveTaskLLM(ctx context.Context) model.LLM {
	if requestLLM := LLMFromContext(ctx); requestLLM != nil {
		return requestLLM
	}
	if v := m.taskLLMValue.Load(); v != nil {
		return v.(model.LLM)
	}
	return m.LLM
}

// SetTaskLLM safely sets the task-tier LLM for child sub-agents (used by auto-routing).
func (m *SubAgentManager) SetTaskLLM(llm model.LLM) {
	m.taskLLMValue.Store(llm)
}

// GetTaskLLM safely retrieves the task-tier LLM if set, or nil.
func (m *SubAgentManager) GetTaskLLM() model.LLM {
	if v := m.taskLLMValue.Load(); v != nil {
		return v.(model.LLM)
	}
	return nil
}

// NewSubAgentManager creates a new SubAgentManager with the given configuration.
// Defaults for the delegated-task backstops.
const (
	DefaultSubAgentMaxTaskDuration = 90 * time.Minute
	DefaultSubAgentToolTimeout     = 30 * time.Minute
)

// maxTaskDurationReason marks a task stopped by the absolute cap; such tasks
// are not retried (a retry would double the budget).
const maxTaskDurationReason = "reached the maximum task duration"

func NewSubAgentManager(cfg SubAgentConfig) *SubAgentManager {
	if cfg.MaxDepth <= 0 {
		cfg.MaxDepth = 2
	}
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = 5
	}
	if cfg.InactivityTimeout <= 0 {
		cfg.InactivityTimeout = 2 * time.Minute
	}
	if cfg.HeartbeatInterval <= 0 {
		cfg.HeartbeatInterval = 5 * time.Second
	}
	if cfg.HeartbeatInterval > cfg.InactivityTimeout {
		cfg.HeartbeatInterval = cfg.InactivityTimeout
	}
	if cfg.MaxRetries <= 0 {
		cfg.MaxRetries = 3
	}
	if cfg.ProgressCheckInterval <= 0 {
		cfg.ProgressCheckInterval = 10 * time.Minute
	}
	if cfg.LoopRepeatThreshold <= 0 {
		cfg.LoopRepeatThreshold = 15
	}
	if cfg.MaxTaskDuration <= 0 {
		cfg.MaxTaskDuration = DefaultSubAgentMaxTaskDuration
	}
	if cfg.ToolTimeout <= 0 {
		cfg.ToolTimeout = DefaultSubAgentToolTimeout
	}
	if cfg.ToolTimeout > cfg.MaxTaskDuration {
		// A tool limit above the task cap could never fire.
		cfg.ToolTimeout = cfg.MaxTaskDuration
	}

	sem := make(chan struct{}, cfg.MaxConcurrent)
	return &SubAgentManager{
		Config: cfg,
		sem:    sem,
	}
}

// StashLastTraces stores sub-agent traces from the most recent RunTasks call.
// The afterToolCallback retrieves these via PopLastTraces to attach them to
// the parent trace's delegate_tasks step. Thread-safe; safe to call from any
// goroutine, though in practice ADK processes tool calls sequentially.
func (m *SubAgentManager) StashLastTraces(traces []*ExecutionTrace) {
	m.lastTracesMu.Lock()
	m.lastTraces = traces
	m.lastTracesMu.Unlock()
}

// PopLastTraces retrieves and clears the stashed sub-agent traces.
// Returns nil if no traces were stashed.
func (m *SubAgentManager) PopLastTraces() []*ExecutionTrace {
	m.lastTracesMu.Lock()
	traces := m.lastTraces
	m.lastTraces = nil
	m.lastTracesMu.Unlock()
	return traces
}

// RunTasks executes multiple sub-agent tasks concurrently and returns results.
// Tasks are fan-out with a semaphore controlling concurrency.
// Failed tasks that were making progress are automatically retried once with
// a fresh timeout and a continuation prompt carrying forward partial context.
// This method blocks until all tasks complete (or timeout).
func (m *SubAgentManager) RunTasks(ctx context.Context, tasks []SubAgentTask) []TaskResult {
	// Log the incoming context deadline to debug timeout issues
	if deadline, ok := ctx.Deadline(); ok {
		slog.Info("RunTasks: incoming context has deadline",
			"deadline", deadline,
			"remaining", time.Until(deadline).Truncate(time.Second),
		)
	}
	slog.Info("RunTasks starting",
		"progress_check_interval", m.Config.ProgressCheckInterval,
		"max_task_duration", m.Config.MaxTaskDuration,
		"tool_timeout", m.Config.ToolTimeout,
		"inactivity_timeout", m.Config.InactivityTimeout,
		"task_count", len(tasks),
	)

	sequence := &DelegationSequence{}
	batchID := uuid.NewString()
	for i := range tasks {
		if tasks[i].BatchID == "" {
			tasks[i].BatchID = batchID
		}
		if tasks[i].TaskID == "" {
			tasks[i].TaskID = uuid.NewString()
		}
		if tasks[i].ChildSessionID == "" {
			tasks[i].ChildSessionID = uuid.NewString()
		}
		if tasks[i].Sequence == nil {
			tasks[i].Sequence = sequence
		}
		if tasks[i].ParentID == "" {
			tasks[i].ParentID = store.SessionIDFromContext(ctx)
		}
	}
	results := make([]TaskResult, len(tasks))
	var wg sync.WaitGroup

	for i, task := range tasks {
		wg.Add(1)
		go func(idx int, t SubAgentTask) {
			defer wg.Done()

			if m.SubTaskProgress != nil {
				m.SubTaskProgress(SubTaskProgressEvent{
					Type:      "task_state",
					TaskName:  t.Name,
					PlanStep:  t.PlanStep,
					Status:    string(TaskQueued),
					Attempt:   1,
					SessionID: t.ParentID, BatchID: t.BatchID, TaskID: t.TaskID, ChildSessionID: t.ChildSessionID, Sequence: t.Sequence.Next(),
				})
			}

			// Acquire semaphore
			select {
			case m.sem <- struct{}{}:
				defer func() { <-m.sem }()
			case <-ctx.Done():
				status, state := "cancelled", TaskCancelled
				if ctx.Err() == context.DeadlineExceeded {
					status, state = "timeout", TaskFailed
				}
				results[idx] = TaskResult{
					BatchID: t.BatchID, TaskID: t.TaskID, ChildSessionID: t.ChildSessionID,
					Name:   t.Name,
					Status: status,
					Error:  fmt.Sprintf("%v before task started", ctx.Err()),
				}
				if m.SubTaskProgress != nil {
					m.SubTaskProgress(SubTaskProgressEvent{Type: "task_failed", Status: string(state), TaskName: t.Name, SessionID: t.ParentID, BatchID: t.BatchID, TaskID: t.TaskID, ChildSessionID: t.ChildSessionID, Attempt: 1, Sequence: t.Sequence.Next(), Error: results[idx].Error})
				}
				return
			}

			taskAttempt := t
			taskAttempt.Attempt = 1
			result := m.RunTask(ctx, taskAttempt)
			result.Attempts = 1

			// Auto-retry: if the task failed with a retryable error and was
			// making progress (had tool calls or partial output), evaluate
			// whether to continue or restart with a different approach.
			if ctx.Err() == nil && isRetryableFailure(result) && hasProgress(result) {
				// Emit evaluating event so the UI shows the task is being analyzed
				if m.SubTaskProgress != nil {
					m.SubTaskProgress(SubTaskProgressEvent{
						Type:       "evaluating",
						TaskName:   t.Name,
						PlanStep:   t.PlanStep,
						Status:     string(TaskEvaluating),
						Attempt:    1,
						Error:      result.Error,
						NoActivity: result.InactivityReason != "",
						SessionID:  t.ParentID, BatchID: t.BatchID, TaskID: t.TaskID, ChildSessionID: t.ChildSessionID, Sequence: t.Sequence.Next(),
					})
				}

				// Evaluate whether the task was making progress or was stuck
				checkpoint := childRetryCheckpoint(result, m.Redactor)
				evalResult := result
				evalResult.Result = checkpoint
				evalResult.Error = result.Error
				if m.Redactor != nil {
					evalResult.Error = m.Redactor.Redact(evalResult.Error)
				}
				evalResult.Error = childUTF8Prefix(evalResult.Error, childCheckpointExcerptBytes)
				evalResult.Trace = nil
				evalAction, evalReason, evalGuidance := evaluateTimeoutResult(ctx, m.LLM, t, evalResult)

				// Emit task_retry event so the UI knows
				retryChildID := uuid.NewString()
				if m.SubTaskProgress != nil {
					m.SubTaskProgress(SubTaskProgressEvent{
						Type:       "task_retry",
						TaskName:   t.Name,
						PlanStep:   t.PlanStep,
						Status:     string(TaskRetrying),
						Attempt:    2,
						Error:      result.Error,
						Reason:     evalReason,
						NoActivity: result.InactivityReason != "",
						SessionID:  t.ParentID, BatchID: t.BatchID, TaskID: t.TaskID, ChildSessionID: retryChildID, Sequence: t.Sequence.Next(),
					})
				}

				slog.Info("retrying failed sub-task",
					"task", t.Name,
					"status", result.Status,
					"error", result.Error,
					"tool_calls", result.ToolCalls,
					"duration", result.Duration,
					"eval_action", evalAction,
					"eval_reason", evalReason,
				)

				// Both restart and continuation preserve bounded verified evidence.
				retryTask := t
				retryTask.ChildSessionID = retryChildID
				if m.Redactor != nil {
					evalGuidance = m.Redactor.Redact(evalGuidance)
				}
				retryTask.Description = t.Description + "\n\n" + checkpoint + "\nAdditional guidance: " + childUTF8Prefix(evalGuidance, childCheckpointExcerptBytes)
				retryTask.Attempt = 2
				if ctx.Err() == nil {
					result = mergeChildAttempts(result, m.RunTask(ctx, retryTask))
				}
			}

			results[idx] = result
		}(i, task)
	}

	wg.Wait()
	// All children (including retries) have returned before join provenance exists.
	// Keep a private copy so callers cannot rewrite the observed attempt chain.
	for i := range tasks {
		r, t := &results[i], tasks[i]
		r.joined = &taskJoinIdentity{
			batchID: t.BatchID, taskID: t.TaskID, parentID: t.ParentID,
			initialChildID: t.ChildSessionID, finalChildID: r.ChildSessionID,
			attempts: append([]TaskAttempt(nil), r.AttemptHistory...),
		}
	}
	// Attempt terminal events precede retry evaluation. Only this manager-owned
	// join, after every child and retry has returned, releases plan delegates.
	if m.SubTaskProgress != nil {
		for i, t := range tasks {
			r := results[i]
			m.SubTaskProgress(SubTaskProgressEvent{
				Type: string(TaskJoined), SessionID: t.ParentID, BatchID: t.BatchID,
				TaskID: t.TaskID, ChildSessionID: r.ChildSessionID,
				TaskName: t.Name, PlanStep: t.PlanStep, Attempt: r.Attempts,
				Status: r.Status, Error: r.Error, Sequence: t.Sequence.Next(),
			})
		}
	}
	return results
}

// isRetryableFailure returns true if the task result indicates a transient
// failure that is worth retrying (timeout, API errors, rate limits).
func isRetryableFailure(r TaskResult) bool {
	if strings.Contains(strings.ToLower(r.Error), "tool-call limit") ||
		strings.Contains(strings.ToLower(r.Error), "parent context") ||
		strings.Contains(r.Error, maxTaskDurationReason) {
		return false
	}
	if r.Status == "timeout" {
		return true
	}
	if r.Status != "error" {
		return false
	}
	errLower := strings.ToLower(r.Error)
	transientPatterns := []string{
		"context deadline exceeded",
		"connection refused",
		"connection reset",
		"i/o timeout",
		"server error",
		"bad gateway",
		"service unavailable",
		"429",
		"502",
		"503",
		"504",
	}
	for _, pattern := range transientPatterns {
		if strings.Contains(errLower, pattern) {
			return true
		}
	}
	return false
}

// hasProgress returns true if the task made meaningful progress before failing
// (had tool calls or produced partial output).
func hasProgress(r TaskResult) bool {
	if r.Trace != nil {
		r.Trace.mu.Lock()
		defer r.Trace.mu.Unlock()
		for _, step := range r.Trace.Steps {
			if usefulChildStep(step) {
				return true
			}
		}
	}
	return false
}

func usefulChildStep(step TraceStep) bool {
	if childDiscoveryHelper(step.ToolName) || !step.Success || step.Error != "" || len(step.ToolResult) == 0 {
		return false
	}
	if err, ok := step.ToolResult["error"]; ok && err != nil && err != "" {
		return false
	}
	if step.ToolResult["isError"] == true || step.ToolResult["success"] == false {
		return false
	}
	switch step.ToolResult["status"] {
	case "error", "failed", "authorization_denied":
		return false
	}
	return true
}

func retryReason(r TaskResult) string {
	if r.InactivityReason != "" {
		return r.InactivityReason
	}
	return r.Error
}

// isRawContextDeadlineExceeded checks if an error is a context deadline exceeded
// that was NOT wrapped in an *llmerror.LLMError. This happens when the HTTP client
// hits the provider's gateway timeout (e.g., SAP AI Core 5-minute limit) — the
// error surfaces as a raw "Post ...: context deadline exceeded" without being
// classified by the provider layer. We treat it as retryable because the task's
// own context (taskCtx) is still valid — it's the per-request HTTP context that
// expired, not the overall task deadline.
func isRawContextDeadlineExceeded(err error) bool {
	if err == nil {
		return false
	}
	// If llmerror already classified it, let the caller use IsRetryable instead
	if llmerror.IsRetryable(err) {
		return false
	}
	errStr := err.Error()
	return strings.Contains(errStr, "context deadline exceeded") ||
		strings.Contains(errStr, "timeout awaiting response headers")
}

// evaluateTimeoutPrompt is the system prompt used when evaluating whether a
// timed-out task was making meaningful progress or was stuck in a loop.
const evaluateTimeoutPrompt = `You are evaluating a sub-agent task that was interrupted by a timeout. Analyze the execution summary and determine whether the task was making meaningful forward progress or was stuck.

Meaningful progress indicators:
- Different tool calls over time (not repeating the same call)
- Accumulating output/results toward the goal
- Working through a multi-step plan
- Each tool call advancing the task further

Stuck/looping indicators:
- Same tool called repeatedly with same or similar arguments
- Repeated errors with no change in approach
- No convergence toward the goal
- Retrying the same failing operation

Respond with EXACTLY this format (no other text):
ACTION: continue
REASON: <1-2 sentence explanation>
GUIDANCE: <specific instruction for what to do next, or empty if just continuing>

OR:
ACTION: restart
REASON: <1-2 sentence explanation>
GUIDANCE: <what different approach to try instead>`

// buildEvaluationSummary creates a concise execution summary for the timeout
// evaluator LLM. It includes the task description, duration, tool call count,
// the last N trace steps, and partial output.
func buildEvaluationSummary(task SubAgentTask, result TaskResult) string {
	var sb strings.Builder

	// Task info
	desc := task.Description
	if len(desc) > 500 {
		desc = desc[:500] + "... (truncated)"
	}
	sb.WriteString(fmt.Sprintf("Task: %s\nDescription: %s\n", task.Name, desc))
	sb.WriteString(fmt.Sprintf("Duration: %s\nTool calls made: %d\n", result.Duration.Truncate(time.Second), result.ToolCalls))
	sb.WriteString(fmt.Sprintf("Termination reason: %s\n", result.Error))

	// Last N trace steps
	if result.Trace != nil {
		result.Trace.mu.Lock()
		steps := result.Trace.Steps
		result.Trace.mu.Unlock()

		startIdx := 0
		if len(steps) > 10 {
			startIdx = len(steps) - 10
		}
		if len(steps) > 0 {
			sb.WriteString(fmt.Sprintf("\nLast %d tool calls (of %d total):\n", len(steps)-startIdx, len(steps)))
			for i := startIdx; i < len(steps); i++ {
				step := steps[i]
				status := "success"
				if !step.Success {
					status = "failed"
				}
				sb.WriteString(fmt.Sprintf("  %d. %s → %s\n", i+1, step.ToolName, status))
			}
		}
	}

	// Partial output tail
	if result.Result != "" {
		partial := result.Result
		if len(partial) > 1000 {
			partial = partial[len(partial)-1000:]
		}
		sb.WriteString(fmt.Sprintf("\nPartial output (last %d chars):\n%s\n", len(partial), partial))
	}

	return sb.String()
}

// evaluateTimeoutResult uses an LLM to decide whether a timed-out task was
// making meaningful progress ("continue") or was stuck in a loop ("restart").
// Returns the action, a reason explanation, and optional guidance for the retry.
// Falls back to ("continue", "evaluation unavailable - assuming progress", "")
// if the LLM call fails or the response cannot be parsed.
func evaluateTimeoutResult(ctx context.Context, llm model.LLM, task SubAgentTask, result TaskResult) (action string, reason string, guidance string) {
	if llm == nil {
		return "continue", "evaluation unavailable - no LLM configured", ""
	}

	summary := buildEvaluationSummary(task, result)

	// Use a short timeout for the evaluation call — it should be fast
	evalCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	req := &model.LLMRequest{
		Contents: []*genai.Content{
			{
				Parts: []*genai.Part{{Text: evaluateTimeoutPrompt}},
				Role:  "user",
			},
			{
				Parts: []*genai.Part{{Text: summary}},
				Role:  "user",
			},
		},
	}

	var responseText string
	for resp, err := range llm.GenerateContent(evalCtx, req, false) {
		if err != nil {
			slog.Warn("timeout evaluation LLM call failed", "task", task.Name, "error", err)
			return "continue", "evaluation unavailable - assuming progress", ""
		}
		if resp.Content != nil {
			for _, p := range resp.Content.Parts {
				if p.Text != "" {
					responseText += p.Text
				}
			}
		}
	}

	// Parse the response
	action, reason, guidance = parseEvaluationResponse(responseText)
	return action, reason, guidance
}

// parseEvaluationResponse extracts ACTION, REASON, and GUIDANCE from the
// evaluator LLM's response text.
func parseEvaluationResponse(response string) (action string, reason string, guidance string) {
	lines := strings.Split(response, "\n")
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		lower := strings.ToLower(trimmed)
		if strings.HasPrefix(lower, "action:") {
			action = strings.TrimSpace(trimmed[len("action:"):])
			action = strings.ToLower(action)
		} else if strings.HasPrefix(lower, "reason:") {
			reason = strings.TrimSpace(trimmed[len("reason:"):])
		} else if strings.HasPrefix(lower, "guidance:") {
			guidance = strings.TrimSpace(trimmed[len("guidance:"):])
		}
	}

	// Validate action
	if action != "continue" && action != "restart" {
		// Default to continue if we can't parse
		if reason == "" {
			reason = "evaluation response unparseable - assuming progress"
		}
		action = "continue"
	}

	return action, reason, guidance
}

// RunTask executes a single sub-agent task synchronously.
// It creates a child session, builds a filtered ChatAgent, runs the full
// agent loop, collects the output and trace, then returns the result.
func (m *SubAgentManager) RunTask(ctx context.Context, task SubAgentTask) (result TaskResult) {
	start := time.Now()
	parentSessionID := task.ParentID
	if parentSessionID == "" {
		parentSessionID = store.SessionIDFromContext(ctx)
	}
	if task.TaskID == "" {
		task.TaskID = uuid.NewString()
	}
	if task.ChildSessionID == "" {
		task.ChildSessionID = uuid.NewString()
	}
	if task.Sequence == nil {
		task.Sequence = &DelegationSequence{}
	}
	attempt := task.Attempt
	if attempt <= 0 {
		attempt = 1
	}

	// Helper to emit progress events with the parent session ID attached.
	emitProgress := func(evt SubTaskProgressEvent) {
		if m.SubTaskProgress != nil {
			evt.SessionID = parentSessionID
			evt.BatchID, evt.TaskID, evt.ChildSessionID = task.BatchID, task.TaskID, task.ChildSessionID
			evt.Attempt = attempt
			evt.Sequence = task.Sequence.Next()
			m.SubTaskProgress(evt)
		}
	}

	// Emit task_start progress event
	emitProgress(SubTaskProgressEvent{
		Type:     "task_start",
		TaskName: task.Name,
		PlanStep: task.PlanStep,
		Status:   string(TaskRunning),
		Attempt:  attempt,
	})

	// Emit task_complete or task_failed on every exit path
	defer func() {
		result.BatchID, result.TaskID, result.ChildSessionID = task.BatchID, task.TaskID, task.ChildSessionID
		result.AttemptHistory = []TaskAttempt{{ChildSessionID: task.ChildSessionID, Attempt: attempt, Status: result.Status, Duration: result.Duration.Round(100 * time.Millisecond).String(), Error: result.Error}}
		if result.Attempts == 0 {
			result.Attempts = attempt
		}
		evtType := "task_complete"
		state := TaskComplete
		if result.Status != "success" {
			evtType = "task_failed"
			state = TaskFailed
			if ctx.Err() == context.Canceled {
				state = TaskCancelled
				result.Status = "cancelled"
				result.AttemptHistory[0].Status = result.Status
			}
		}
		emitProgress(SubTaskProgressEvent{
			Type:       evtType,
			TaskName:   task.Name,
			PlanStep:   task.PlanStep,
			Status:     string(state),
			Duration:   result.Duration.Round(100 * time.Millisecond).String(),
			Error:      result.Error,
			Attempt:    result.Attempts,
			Reason:     retryReason(result),
			NoActivity: result.InactivityReason != "",
		})
	}()

	// The watchdog below stops idle, looping or hung-tool tasks. The only
	// absolute deadline is the explicit override (fleet agents) or the
	// generous MaxTaskDuration backstop.
	deadline := m.Config.MaxTaskDuration
	if task.TimeoutOverride > 0 {
		deadline = task.TimeoutOverride
	}
	var (
		taskCtx context.Context
		cancel  context.CancelFunc
	)
	if deadline > 0 {
		taskCtx, cancel = context.WithTimeout(ctx, deadline)
	} else {
		taskCtx, cancel = context.WithCancel(ctx)
	}
	defer cancel()

	var lastActivity atomic.Int64
	lastActivity.Store(time.Now().UnixNano())
	var liveState atomic.Value
	liveState.Store(TaskRunning)
	var inactivityTriggered atomic.Bool
	watchdogDone := make(chan struct{})
	defer close(watchdogDone)
	progress := newChildProgressMonitor(m.Config.LoopRepeatThreshold)

	markMeaningfulActivity := func(state DelegationStatus) {
		lastActivity.Store(time.Now().UnixNano())
		if state != "" {
			liveState.Store(state)
		}
	}

	go func(watchCtx context.Context) {
		ticker := time.NewTicker(m.Config.HeartbeatInterval)
		defer ticker.Stop()
		check := time.NewTicker(m.Config.ProgressCheckInterval)
		defer check.Stop()
		for {
			select {
			case <-watchdogDone:
				return
			case <-watchCtx.Done():
				return
			case <-check.C:
				// Periodic progress check: a task keeps running while it shows
				// activity; one repeating the same tool call is stuck.
				verdict := progress.check()
				slog.Info("sub-task progress check", "task", task.Name, "attempt", attempt,
					"elapsed", time.Since(start).Truncate(time.Second), "running_tools", verdict.running,
					"tool_calls", verdict.calls, "distinct", verdict.distinct, "loop", verdict.loop != "")
				if verdict.loop != "" && inactivityTriggered.CompareAndSwap(false, true) {
					progress.setStopReason(verdict.loop)
					emitProgress(SubTaskProgressEvent{
						Type:     "task_state",
						TaskName: task.Name,
						PlanStep: task.PlanStep,
						Status:   "failed",
						Duration: time.Since(start).Truncate(time.Second).String(),
						Attempt:  attempt,
						Reason:   verdict.loop,
					})
					cancel()
					return
				}
			case now := <-ticker.C:
				// A tool call that is still running (tests, builds) is
				// activity: only time outside tool execution counts as idle,
				// up to the per-tool time limit (a hung tool is stopped).
				if name, ran := progress.oldestRunning(); name != "" {
					if m.Config.ToolTimeout > 0 && ran >= m.Config.ToolTimeout && inactivityTriggered.CompareAndSwap(false, true) {
						reason := fmt.Sprintf("tool %s has been running for %s, over the %s tool time limit", name, ran.Truncate(time.Second), m.Config.ToolTimeout)
						progress.setStopReason(reason)
						emitProgress(SubTaskProgressEvent{
							Type:     "task_state",
							TaskName: task.Name,
							PlanStep: task.PlanStep,
							Status:   "failed",
							Duration: time.Since(start).Truncate(time.Second).String(),
							Attempt:  attempt,
							Reason:   reason,
						})
						cancel()
						return
					}
					lastActivity.Store(now.UnixNano())
				}
				idle := now.Sub(time.Unix(0, lastActivity.Load()))
				state, _ := liveState.Load().(DelegationStatus)
				emitProgress(SubTaskProgressEvent{
					Type:         "task_state",
					TaskName:     task.Name,
					PlanStep:     task.PlanStep,
					ToolName:     progress.runningTool(),
					Status:       string(state),
					Duration:     time.Since(start).Truncate(time.Second).String(),
					LastActivity: idle.Truncate(time.Second).String(),
					Attempt:      attempt,
				})
				if idle >= m.Config.InactivityTimeout && inactivityTriggered.CompareAndSwap(false, true) {
					reason := fmt.Sprintf("no meaningful activity for %s", idle.Truncate(time.Second))
					emitProgress(SubTaskProgressEvent{
						Type:         "task_state",
						TaskName:     task.Name,
						PlanStep:     task.PlanStep,
						Status:       "failed",
						Duration:     time.Since(start).Truncate(time.Second).String(),
						LastActivity: idle.Truncate(time.Second).String(),
						Attempt:      attempt,
						Reason:       reason,
						NoActivity:   true,
					})
					cancel()
					return
				}
			}
		}
	}(taskCtx)

	// Depth check
	if task.ParentDepth >= m.Config.MaxDepth {
		result = TaskResult{
			Name:     task.Name,
			Status:   "error",
			Error:    fmt.Sprintf("max delegation depth %d reached", m.Config.MaxDepth),
			Duration: time.Since(start),
		}
		return result
	}

	// Interactive children inherit the original caller's live Chat authority,
	// not an autonomous policy. Check it before discovery or session creation;
	// the frozen child scope below remains the executable catalog ceiling.
	// Freeze allowed wrapped instances before constructing any discovery helper.
	scope, resolveWarnings, scopeErr := m.childToolScope(taskCtx, task)
	if scopeErr != nil {
		return TaskResult{Name: task.Name, Status: "error", Error: scopeErr.Error(), Duration: time.Since(start)}
	}
	var childTools []tool.Tool
	var childToolsets []tool.Toolset
	seenDeclarations := map[string]bool{}
	for _, e := range scope.initial {
		if !seenDeclarations[e.tool.Name()] {
			childTools = append(childTools, e.tool)
			seenDeclarations[e.tool.Name()] = true
		}
	}
	bridge, bridgeErr := NewScopedProgressiveToolBridge(scope)
	if bridgeErr != nil {
		return TaskResult{Name: task.Name, Status: "error", Error: bridgeErr.Error()}
	}
	childTools = append(childTools, bridge...)
	if m.SearchToolsFactory != nil {
		childSearchTool, stErr := m.SearchToolsFactory(scope)
		if stErr != nil {
			return TaskResult{Name: task.Name, Status: "error", Error: stErr.Error()}
		}
		childTools = append(childTools, childSearchTool)
	}
	// Inject skill_lookup into every sub-agent so it can load skill content
	// on demand (e.g., git/github skills for repository operations).
	if m.SkillLookupTool != nil {
		childTools = append(childTools, m.SkillLookupTool)
	}

	// If tool resolution produced warnings AND resolved zero tools, fail early
	// with a clear message so the calling LLM can self-correct.
	if len(resolveWarnings) > 0 && len(childTools) == 0 && len(childToolsets) == 0 {
		result = TaskResult{
			Name:     task.Name,
			Status:   "error",
			Error:    strings.Join(resolveWarnings, "; "),
			Duration: time.Since(start),
		}
		return result
	}

	// Freeze once per child attempt, before persistence or any model invocation.
	if task.hasDelegationHandoff() {
		var err error
		task.frozenHandoff, err = m.freezeDelegationHandoff(task, parentSessionID, attempt, childTools)
		if err != nil {
			return TaskResult{Name: task.Name, Status: "error", Error: err.Error()}
		}
	}

	// Build child system prompt: use custom prompt if set, otherwise build default
	var childPrompt string
	if task.CustomPrompt && task.Instructions != "" {
		childPrompt = task.Instructions
	} else {
		childPrompt = m.buildChildPromptWithScope(taskCtx, task, scope)
	}

	if task.hasDelegationHandoff() && m.Redactor != nil {
		// Also protect the surrounding name/environment/preference guidance.
		prefix, suffix, _ := strings.Cut(childPrompt, task.frozenHandoff)
		childPrompt = m.Redactor.Redact(prefix) + task.frozenHandoff + m.Redactor.Redact(suffix)
	}

	// Create child session linked to parent.
	// Prefer the per-request session service from context (e.g., pgstore in
	// platform mode) over the factory-time default (m.SessionService).
	sessionSvc := m.SessionService
	if ctxSvc := store.SessionServiceFromContext(ctx); ctxSvc != nil {
		sessionSvc = ctxSvc
	}

	// Prefer the per-request user ID from context (e.g., platform user UUID)
	// over the factory-time default (m.UserID = "console_user"). The pgstore
	// user_id column is UUID-typed and rejects non-UUID strings.
	userID := m.UserID
	if ctxUID := store.UserIDFromContext(ctx); ctxUID != "" {
		userID = ctxUID
	}

	appName := m.AppName
	if m.Config.CodeMode {
		// Resolve local identity from the persisted parent, not a caller-supplied
		// app/user hint. The scoped Get also verifies the requested owner.
		if parentSessionID == "" || sessionSvc == nil {
			return TaskResult{Name: task.Name, Status: "error", Error: "Code delegation requires a persisted parent"}
		}
		metaStore := sessionSvc
		var parentMeta *persistentsession.SessionMeta
		metadataAvailable := false
		for range eventArchiverUnwrapDepth {
			if reader, ok := metaStore.(interface {
				GetSessionMeta(string) (*persistentsession.SessionMeta, error)
			}); ok {
				metadataAvailable = true
				meta, err := reader.GetSessionMeta(parentSessionID)
				if err == nil {
					parentMeta = meta
				}
				break
			}
			wrapper, ok := metaStore.(interface{ Unwrap() adksession.Service })
			if !ok {
				break
			}
			metaStore = wrapper.Unwrap()
		}
		if metadataAvailable && (parentMeta == nil || parentMeta.ID != parentSessionID || parentMeta.AppName != appName || parentMeta.UserID != userID) {
			return TaskResult{Name: task.Name, Status: "error", Error: "Code delegation parent metadata ownership mismatch"}
		}
		parent, err := sessionSvc.Get(taskCtx, &adksession.GetRequest{AppName: appName, UserID: userID, SessionID: parentSessionID})
		if err != nil || parent == nil || parent.Session == nil || parent.Session.ID() != parentSessionID || parent.Session.AppName() != appName || parent.Session.UserID() != userID {
			return TaskResult{Name: task.Name, Status: "error", Error: "Code delegation parent ownership mismatch"}
		}
		appName, userID = parent.Session.AppName(), parent.Session.UserID()
	}

	childSessionID := task.ChildSessionID
	createState := map[string]any{"batch_id": task.BatchID, "task_id": task.TaskID, "child_session_id": childSessionID, "attempt": attempt}
	if parentSessionID != "" {
		createState[persistentsession.StateKeyParentID] = parentSessionID
	}
	if task.ParentID != "" {
		createState[persistentsession.StateKeyParentID] = task.ParentID
	}
	// Inject caller-provided session state
	for k, v := range task.SessionState {
		if (task.hasDelegationHandoff() && reservedDelegationStateKey(k)) || (m.Config.CodeMode && k == persistentsession.StateKeyParentID) {
			return TaskResult{Name: task.Name, Status: "error", Error: fmt.Sprintf("reserved delegation session state key %q", k)}
		}
		createState[k] = v
	}

	created, err := sessionSvc.Create(taskCtx, &adksession.CreateRequest{
		AppName:   appName,
		UserID:    userID,
		SessionID: childSessionID,
		State:     createState,
	})
	if err != nil {
		result = TaskResult{
			Name:     task.Name,
			Status:   "error",
			Error:    fmt.Sprintf("failed to create child session: %v", err),
			Duration: time.Since(start),
		}
		return result
	}

	if m.Config.CodeMode && !task.hasDelegationHandoff() {
		// Custom/legacy Code tasks still need durable runner identity so resume
		// cannot confuse their same-app parent edge with a compaction edge.
		identity := map[string]any{}
		for _, key := range []string{persistentsession.StateKeyParentID, "batch_id", "task_id", "child_session_id", "attempt"} {
			identity[key] = createState[key]
		}
		identity["child_session_id"] = created.Session.ID()
		if err := sessionSvc.AppendEvent(taskCtx, created.Session, &adksession.Event{ID: uuid.NewString(), Author: "system", Timestamp: time.Now(), Actions: adksession.EventActions{StateDelta: identity}}); err != nil {
			return TaskResult{Name: task.Name, Status: "error", Error: err.Error()}
		}
	}
	if task.hasDelegationHandoff() {
		if err := appendDelegationHandoff(taskCtx, sessionSvc, created.Session, task.frozenHandoff); err != nil {
			return TaskResult{Name: task.Name, Status: "error", Error: err.Error()}
		}
	}

	// Persist the task name as the session title so fleet reconstruction
	// can derive phase/agent info from titles like "fleet-<fleet>-<phase>".
	if titleSetter, ok := sessionSvc.(interface {
		SetSessionTitle(context.Context, string, string) error
	}); ok {
		if err := titleSetter.SetSessionTitle(taskCtx, childSessionID, task.Name); err != nil {
			slog.Warn("failed to set sub-agent session title", "session_id", childSessionID, "title", task.Name, "error", err)
		}
	}

	// Alias the child session to the parent's sandbox container so sub-agents
	// share the same container instead of creating new ones.
	if m.OnChildSession != nil && task.ParentID != "" {
		m.OnChildSession(task.ParentID, childSessionID)
	}

	// Wire context compaction for sub-agents to prevent exceeding the context window
	// during long multi-step tool work (e.g., fleet agents reading/writing many files).
	var beforeModelCallbacks []llmagent.BeforeModelCallback

	// Truncate oversized tool responses before they reach the model. This prevents
	// a single large response (e.g., file_tree on /) from causing a 400 Bad Request.
	// Must run BEFORE compaction so the compactor sees reasonable-sized content.
	beforeModelCallbacks = append(beforeModelCallbacks, TruncateToolResponsesCallback())

	childImageRing := &modelImageRing{}

	if m.Compactor != nil {
		// Per-task clone: isolate summary cache / counters from other sub-agents
		// and from the parent (whose OnCompaction hook must not fire here).
		taskCompactor := m.Compactor.Clone()
		if task.hasDelegationHandoff() {
			// The immutable instruction remains in every provider request. Never
			// inject the parent's mutable plan mirror into a child's summary.
			taskCompactor.PlanFilePath = ""
		}
		if archiver := asEventArchiver(sessionSvc); archiver != nil {
			// appName is the verified per-task identity, also used by the runner.
			taskCompactor.SetPersistCompacted(func(_ context.Context, sid string, compacted []*genai.Content) error {
				evs := persistentsession.ContentsToSessionEvents(compacted)
				if len(evs) == 0 {
					return nil
				}
				_, err := archiver.ArchiveAndReplaceEvents(appName, userID, sid, evs)
				return err
			})
		}
		beforeModelCallbacks = append(beforeModelCallbacks, taskCompactor.BeforeModelCallback())
	}
	// Tool-result images (view_image, screenshots) reach the child model on
	// its next call, attached after compaction so they are never persisted;
	// the child's stored events keep only a placeholder.
	beforeModelCallbacks = append(beforeModelCallbacks, attachToolImagesCallback(childImageRing))

	trace := NewExecutionTrace(task.Description)
	var progressMu sync.Mutex
	progressSeen := map[string]bool{}

	// Per-call restore functions keyed by FunctionCallID so parallel
	// tool calls don't clobber each other's restore closures.
	var restoreFuncs sync.Map // map[string]func()

	// Wire credential redaction so sub-agent tool outputs don't leak secrets
	// into the session transcript. resolve_credential now returns placeholders,
	// so no exemption is needed. Also restores credential placeholders in the
	// args map after tool execution.
	afterToolCallbacks := []llmagent.AfterToolCallback{func(ctx tool.Context, _ tool.Tool, _, output map[string]any, err error) (map[string]any, error) {
		return stripModelImages(ctx.FunctionCallID(), childImageRing, output), err
	}}
	if m.Redactor != nil {
		redactor := m.Redactor
		afterToolCallbacks = append(afterToolCallbacks, func(ctx tool.Context, t tool.Tool, input, output map[string]any, err error) (map[string]any, error) {
			if fn, ok := restoreFuncs.LoadAndDelete(ctx.FunctionCallID()); ok {
				fn.(func())()
			}
			if output != nil {
				return redactor.RedactMap(output), err
			}
			return output, err
		})
	} else {
		// Even without a redactor, we need to restore credential placeholders.
		afterToolCallbacks = append(afterToolCallbacks, func(ctx tool.Context, t tool.Tool, input, output map[string]any, err error) (map[string]any, error) {
			if fn, ok := restoreFuncs.LoadAndDelete(ctx.FunctionCallID()); ok {
				fn.(func())()
			}
			return output, err
		})
	}

	// Capture file artifacts from sub-agent write_file/edit_file tool calls.
	// This propagates file artifacts to the parent ChatAgent so they can be
	// delivered to the user via channels (e.g., as Telegram documents).
	if m.FileArtifactCapture != nil {
		capture := m.FileArtifactCapture
		afterToolCallbacks = append(afterToolCallbacks, func(ctx tool.Context, t tool.Tool, input, output map[string]any, err error) (map[string]any, error) {
			if err != nil || !usefulChildStep(TraceStep{ToolName: t.Name(), Success: true, ToolResult: output}) {
				return output, err
			}
			switch t.Name() {
			case "write_file":
				if path, ok := input["file_path"].(string); ok && path != "" {
					capture(path, t.Name())
				}
			case "edit_file":
				if path, ok := input["path"].(string); ok && path != "" {
					capture(path, t.Name())
				}
			case "browser_stop_recording":
				if path, ok := output["path"].(string); ok && path != "" {
					capture(path, t.Name())
				}
			case "run_drill":
				captureRunDrillArtifacts(capture, output)
			}
			return output, err
		})
	}

	// Wire credential placeholder substitution so sub-agents can use
	// {{CREDENTIAL:...}} tokens in tool args.
	var beforeToolCallbacks []llmagent.BeforeToolCallback

	// ── Sub-agent authorization gates ──
	// When the parent enforces authorization (code-mode TUI, non-yolo),
	// sub-agents must check the parent's SessionAuthPolicy before executing
	// tools. If a tool is not yet authorized, the gate blocks and surfaces
	// the request to the parent TUI for user approval.
	if m.AuthorizationGate != nil && m.GetAuthPolicy != nil && task.ParentID != "" {
		authGate := m.AuthorizationGate
		getPolicy := m.GetAuthPolicy
		parentSessionID := task.ParentID
		taskName := task.Name

		// Folder-access gate (checked first, same as main thread).
		beforeToolCallbacks = append(beforeToolCallbacks, func(authCtx tool.Context, t tool.Tool, args map[string]any) (map[string]any, error) {
			policy := getPolicy(parentSessionID)
			if policy == nil {
				return nil, nil // no policy = no enforcement
			}
			if policy.CodePlanFullAccessAllowed(authCtx, parentSessionID) {
				return nil, nil
			}
			outside := policy.OutOfScopePaths(args)
			if len(outside) == 0 {
				// Allowed — consume any one-shot path grant.
				policy.ConsumePathGrants(args)
				return nil, nil
			}
			// Paths are out of scope — request authorization from the user.
			resp := authGate(SubAgentAuthRequest{
				Context:         authCtx,
				TaskName:        taskName,
				Kind:            "folder",
				ToolName:        t.Name(),
				Args:            args,
				OutOfScopePaths: outside,
				ParentSessionID: parentSessionID,
			})
			if resp.PlanBypass {
				if policy.CodePlanFullAccessAllowed(authCtx, parentSessionID) {
					return nil, nil
				}
				return map[string]any{"status": "authorization_denied", "error": "Plan permission was revoked; retry for approval."}, nil
			}
			if resp.Granted {
				d, err := policy.ApplyAuthorizationRequest(&PendingAuthorization{Kind: "folder", Tool: t.Name(), Paths: outside, Options: FolderApprovalOptions()}, resp.Choice)
				if err != nil {
					return nil, err
				}
				if d.Granted {
					policy.ConsumePathGrants(args)
					return nil, nil
				}
			}
			return map[string]any{
				"status": "authorization_denied",
				"error":  AuthorizationDeniedMessage(t.Name()),
			}, nil
		})

		// Tool-execution gate (Normal-mode whitelist = agent.SafeTools).
		beforeToolCallbacks = append(beforeToolCallbacks, func(authCtx tool.Context, t tool.Tool, args map[string]any) (map[string]any, error) {
			name := t.Name()
			if !RequiresToolAuthorization(name, false) {
				return nil, nil // safe tool, no authorization needed
			}
			policy := getPolicy(parentSessionID)
			if policy == nil {
				return nil, nil // no policy = no enforcement
			}
			if policy.CodePlanFullAccessAllowed(authCtx, parentSessionID) {
				return nil, nil
			}
			if policy.ToolAuthorized(name) {
				return nil, nil // already authorized (e.g., "Always Allow")
			}
			// Tool not authorized — request authorization from the user.
			resp := authGate(SubAgentAuthRequest{
				Context:         authCtx,
				TaskName:        taskName,
				Kind:            "tool",
				ToolName:        name,
				Args:            args,
				ParentSessionID: parentSessionID,
			})
			if resp.PlanBypass {
				if policy.CodePlanFullAccessAllowed(authCtx, parentSessionID) {
					return nil, nil
				}
				return map[string]any{"status": "authorization_denied", "error": "Plan permission was revoked; retry for approval."}, nil
			}
			if resp.Granted {
				d, err := policy.ApplyAuthorizationRequest(&PendingAuthorization{Kind: "tool", Tool: name, Options: ToolApprovalOptions()}, resp.Choice)
				if err != nil {
					return nil, err
				}
				if d.Granted {
					policy.ToolAuthorized(name)
					return nil, nil
				}
			}
			return map[string]any{
				"status": "authorization_denied",
				"error":  AuthorizationDeniedMessage(name),
			}, nil
		})
	}
	{
		agentResolver := m.CredentialStore // may be nil if file-based store failed
		beforeToolCallbacks = append(beforeToolCallbacks, func(ctx tool.Context, t tool.Tool, args map[string]any) (map[string]any, error) {
			// In platform mode, prefer the tenant-scoped PG credential store
			// injected into the context. Fall back to agent-level store.
			var resolver credentials.CredentialResolver
			if cs := store.CredentialStoreFromContext(ctx); cs != nil {
				resolver = credentials.NewStoreAdapter(cs)
			} else if agentResolver != nil {
				resolver = agentResolver
			}

			if resolver == nil {
				return nil, nil // no credential store available at all
			}

			// Use shell-safe env-var injection for shell_command tools.
			var shellFields []string
			if t.Name() == "shell_command" || t.Name() == "process_write" {
				shellFields = []string{"command"}
			}

			// Register resolved credential values with the Redactor BEFORE
			// substitution so AfterToolCallback's RedactMap catches them.
			credentials.RegisterResolvedWithRedactor(args, resolver, m.Redactor)

			credRestore := credentials.SubstituteAndRestore(args, resolver, shellFields...)
			callID := ctx.FunctionCallID()
			if prev, loaded := restoreFuncs.Load(callID); loaded {
				prevFn := prev.(func())
				restoreFuncs.Store(callID, func() { credRestore(); prevFn() })
			} else {
				restoreFuncs.Store(callID, credRestore)
			}
			return nil, nil
		})
	}

	// Resolve <<<SECRET_N>>> tokens in tool args to real values.
	if m.PendingSecrets != nil {
		vault := m.PendingSecrets
		beforeToolCallbacks = append(beforeToolCallbacks, func(ctx tool.Context, t tool.Tool, args map[string]any) (map[string]any, error) {
			secRestore := vault.SubstituteAndRestore(args)
			callID := ctx.FunctionCallID()
			if prev, loaded := restoreFuncs.Load(callID); loaded {
				prevFn := prev.(func())
				restoreFuncs.Store(callID, func() { secRestore(); prevFn() })
			} else {
				restoreFuncs.Store(callID, secRestore)
			}
			return nil, nil
		})
	}

	afterToolCallbacks = append(afterToolCallbacks, func(_ tool.Context, t tool.Tool, input, output map[string]any, err error) (map[string]any, error) {
		trace.RecordStep(t.Name(), input, output, err)
		step := TraceStep{ToolName: t.Name(), ToolArgs: input, ToolResult: output, Success: err == nil}
		if usefulChildStep(step) {
			key := fmt.Sprintf("%s:%v:%v", t.Name(), input, output)
			progressMu.Lock()
			if !progressSeen[key] {
				progressSeen[key] = true
				markMeaningfulActivity("waiting_on_model")
			}
			progressMu.Unlock()
		}
		return output, err
	})

	// ADK invokes callbacks for execute_tool, not its logical target. Resolve
	// against the same immutable scope before authorization, credentials and
	// artifact capture; keep nested argument maps shared for restore semantics.
	for i, callback := range beforeToolCallbacks {
		beforeToolCallbacks[i] = func(ctx tool.Context, called tool.Tool, args map[string]any) (map[string]any, error) {
			logical, input, err := childEffectiveToolCall(ctx, scope, called, args)
			if err != nil {
				return nil, err
			}
			return callback(ctx, logical, input)
		}
	}
	// Track running tool calls for the watchdog: a long tool (tests, builds)
	// is activity, and the progress check counts call signatures for loops.
	beforeToolCallbacks = append([]llmagent.BeforeToolCallback{func(ctx tool.Context, called tool.Tool, args map[string]any) (map[string]any, error) {
		name := called.Name()
		if logical, input, err := childEffectiveToolCall(ctx, scope, called, args); err == nil && logical != nil {
			name, args = logical.Name(), input
		}
		progress.start(ctx.FunctionCallID(), name, args)
		markMeaningfulActivity("")
		return nil, nil
	}}, beforeToolCallbacks...)
	afterCallbacks := afterToolCallbacks
	afterToolCallbacks = []llmagent.AfterToolCallback{func(ctx tool.Context, called tool.Tool, input, output map[string]any, callErr error) (map[string]any, error) {
		progress.finish(ctx.FunctionCallID())
		logical, args, err := childEffectiveToolCall(ctx, scope, called, input)
		if err != nil {
			return output, callErr
		}
		for _, callback := range afterCallbacks {
			updated, updatedErr := callback(ctx, logical, args, output, callErr)
			if updated != nil {
				output = updated
			}
			callErr = updatedErr
		}
		return output, callErr
	}}

	// Create child LLM agent via ADK.
	// InstructionProvider bypasses ADK InjectSessionState (see chat_agent_run).
	childInstr := childPrompt
	childAgent, err := llmagent.New(llmagent.Config{
		Name:  task.Name,
		Model: m.effectiveTaskLLM(taskCtx),
		InstructionProvider: func(_ adkagent.ReadonlyContext) (string, error) {
			return childInstr, nil
		},
		Tools:                childTools,
		Toolsets:             childToolsets,
		BeforeToolCallbacks:  beforeToolCallbacks,
		BeforeModelCallbacks: beforeModelCallbacks,
		AfterToolCallbacks:   afterToolCallbacks,
	})
	if err != nil {
		result = TaskResult{
			Name:     task.Name,
			Status:   "error",
			Error:    fmt.Sprintf("failed to create child agent: %v", err),
			Duration: time.Since(start),
		}
		return result
	}

	// Create runner
	r, err := runner.New(runner.Config{
		AppName:        appName,
		Agent:          childAgent,
		SessionService: sessionSvc,
	})
	if err != nil {
		result = TaskResult{
			Name:     task.Name,
			Status:   "error",
			Error:    fmt.Sprintf("failed to create runner: %v", err),
			Duration: time.Since(start),
		}
		return result
	}

	// Build user message from task description (with absolute timestamp for
	// temporal context; see NewTimestampedUserContent for cache-stability rationale).
	userMsg := NewTimestampedUserContent(task.Description)
	if task.hasDelegationHandoff() {
		userMsg = NewTimestampedUserContent("Execute the immutable delegation handoff in your instructions.")
	}

	// Execute the agent and collect results, with inner retry for transient
	// LLM errors (429, 502, 503, 504, gateway timeout). This mirrors the main
	// chat agent's retry loop in chat_agent_run.go — on a retryable error the
	// runner is re-invoked on the SAME session so the LLM preserves full
	// conversation history (unlike the outer task-level retry in RunTasks which
	// creates a fresh session with a continuation prompt).
	var outputParts []string
	var toolCallCount int
	maxRetries := m.Config.MaxRetries

	for attemptIdx := range maxRetries {
		retried := false
		liveState.Store(TaskWaiting)
		emitProgress(SubTaskProgressEvent{
			Type:     "task_state",
			TaskName: task.Name,
			PlanStep: task.PlanStep,
			Status:   string(TaskWaiting),
			Attempt:  attempt,
		})
		for event, runErr := range r.Run(taskCtx, userID, childSessionID, userMsg, adkagent.RunConfig{}) {
			if runErr != nil {
				// Check for retryable LLM errors (rate limit, server overload, timeout)
				if llmerror.IsRetryable(runErr) && attemptIdx < maxRetries-1 {
					wait := retryBackoff(attemptIdx, runErr)
					liveState.Store(TaskRetrying)
					emitProgress(SubTaskProgressEvent{
						Type:     "task_state",
						TaskName: task.Name,
						PlanStep: task.PlanStep,
						Status:   string(TaskRetrying),
						Attempt:  attempt,
						Reason:   runErr.Error(),
					})
					slog.Info("sub-agent retrying transient LLM error",
						"task", task.Name,
						"attempt", attemptIdx+1,
						"max_retries", maxRetries,
						"error", runErr,
						"wait", wait,
						"tool_calls_so_far", toolCallCount,
					)
					select {
					case <-time.After(wait):
					case <-taskCtx.Done():
						// Context expired during backoff wait — fall through to timeout handling below
					}
					retried = true
					break // break inner for-range → continue outer retry loop
				}

				// Also treat raw transport failures (no response headers, reset
				// connections, per-request deadlines) as retryable while the task
				// context is live. SAP AI Core gateway timeouts surface unwrapped.
				if isTransientProviderError(taskCtx, runErr) && attemptIdx < maxRetries-1 {
					wait := retryBackoff(attemptIdx, runErr)
					liveState.Store(TaskRetrying)
					emitProgress(SubTaskProgressEvent{
						Type:     "task_state",
						TaskName: task.Name,
						PlanStep: task.PlanStep,
						Status:   string(TaskRetrying),
						Attempt:  attempt,
						Reason:   runErr.Error(),
					})
					slog.Info("sub-agent retrying context deadline exceeded",
						"task", task.Name,
						"attempt", attemptIdx+1,
						"max_retries", maxRetries,
						"error", runErr,
						"wait", wait,
						"tool_calls_so_far", toolCallCount,
					)
					select {
					case <-time.After(wait):
					case <-taskCtx.Done():
					}
					retried = true
					break
				}

				// Non-retryable error or retries exhausted
				trace.Finalize()
				errMsg := fmt.Sprintf("agent run error: %v", runErr)
				status := "error"
				inactivityReason := ""
				if taskCtx.Err() != nil {
					status = "timeout"
					if inactivityTriggered.Load() {
						inactivityReason = progress.stopReason()
						if inactivityReason == "" {
							idle := time.Since(time.Unix(0, lastActivity.Load())).Truncate(time.Second)
							inactivityReason = fmt.Sprintf("no meaningful activity for %s", idle)
						}
						errMsg = "task cancelled by inactivity watchdog: " + inactivityReason
					} else if ctx.Err() != nil {
						errMsg = "task cancelled by parent context"
					} else if task.TimeoutOverride <= 0 && m.Config.MaxTaskDuration > 0 {
						errMsg = fmt.Sprintf("task stopped: %s of %s", maxTaskDurationReason, m.Config.MaxTaskDuration)
					} else {
						errMsg = "task timed out"
					}
				}
				result = TaskResult{
					Name:             task.Name,
					Status:           status,
					Result:           strings.Join(outputParts, ""),
					Error:            errMsg,
					Trace:            trace,
					ToolCalls:        toolCallCount,
					Duration:         time.Since(start),
					Attempts:         attempt,
					InactivityReason: inactivityReason,
				}
				return result
			}

			if event == nil {
				continue
			}

			// Forward event to callback for real-time progress streaming
			if task.OnEvent != nil {
				task.OnEvent(event)
			}

			// Collect text output (skip thought/reasoning parts — these are
			// internal chain-of-thought and should not appear in the result).
			if event.LLMResponse.Content != nil {
				for _, part := range event.LLMResponse.Content.Parts {
					if part.Text != "" && !part.Thought {
						markMeaningfulActivity("waiting_on_model")
						outputParts = append(outputParts, part.Text)
						// Emit task_text progress event
						emitProgress(SubTaskProgressEvent{
							Type:     "task_text",
							TaskName: task.Name,
							Text:     part.Text,
						})
					}
					// Record tool calls in trace
					if part.FunctionCall != nil {
						toolCallCount++
						args := make(map[string]any)
						if part.FunctionCall.Args != nil {
							for k, v := range part.FunctionCall.Args {
								args[k] = v
							}
						}
						// Emit task_tool_call progress event
						emitProgress(SubTaskProgressEvent{
							Type:     "task_tool_call",
							CallID:   part.FunctionCall.ID,
							TaskName: task.Name,
							ToolName: part.FunctionCall.Name,
							ToolArgs: args,
						})
					}
					// Record tool results in trace
					if part.FunctionResponse != nil {
						// Emit task_tool_result progress event
						emitProgress(SubTaskProgressEvent{
							Type:       "task_tool_result",
							CallID:     part.FunctionResponse.ID,
							TaskName:   task.Name,
							ToolName:   part.FunctionResponse.Name,
							ToolResult: part.FunctionResponse.Response,
						})
					}
				}
			}
		}
		if !retried {
			break // completed successfully or hit non-retryable error (already returned)
		}
	}

	trace.Finalize()
	finalOutput := strings.Join(outputParts, "")
	trace.AppendOutput(finalOutput)

	// Prepend any tool resolution warnings so the calling LLM sees them
	if len(resolveWarnings) > 0 {
		finalOutput = strings.Join(resolveWarnings, "\n") + "\n\n" + finalOutput
	}

	// Check if context was cancelled (timeout)
	status := "success"
	errMsg := ""
	inactivityReason := ""
	if taskCtx.Err() != nil {
		status = "timeout"
		if inactivityTriggered.Load() {
			inactivityReason = progress.stopReason()
			if inactivityReason == "" {
				idle := time.Since(time.Unix(0, lastActivity.Load())).Truncate(time.Second)
				inactivityReason = fmt.Sprintf("no meaningful activity for %s", idle)
			}
			errMsg = "task cancelled by inactivity watchdog: " + inactivityReason
		} else if ctx.Err() != nil {
			errMsg = "task cancelled by parent context"
		} else if task.TimeoutOverride <= 0 && m.Config.MaxTaskDuration > 0 {
			errMsg = fmt.Sprintf("task stopped: %s of %s", maxTaskDurationReason, m.Config.MaxTaskDuration)
		} else {
			errMsg = "task timed out"
		}
	}

	result = TaskResult{
		Name:             task.Name,
		Status:           status,
		Result:           finalOutput,
		Trace:            trace,
		ToolCalls:        toolCallCount,
		Duration:         time.Since(start),
		Error:            errMsg,
		Attempts:         attempt,
		InactivityReason: inactivityReason,
	}
	return result
}

// resolveTools resolves the requested tool names/groups into concrete tools
// and toolsets for a sub-agent. Each name in the request can be:
//   - A group name (e.g., "core", "browser", "mcp:github") → expands to all tools/toolsets in that group
//   - An individual tool name (e.g., "grep_search") → includes that specific tool
//
// If the request is empty, the sub-agent gets ZERO tools (callers must be explicit).
// Excluded tools (delegate_tasks, memory_save, etc.) are always removed unless
// the tool comes from FleetTools via explicit allow-list.
// In platform mode, MCP groups are filtered by the user's team/org access (via ctx).
func (m *SubAgentManager) resolveTools(ctx context.Context, request []string) ([]tool.Tool, []tool.Toolset, []string) {
	if len(request) == 0 {
		return nil, nil, nil
	}

	// Merge per-request MCP groups (team catalog) into the lookup map for this
	// resolution only — do not mutate the shared SubAgentManager.ToolGroups.
	effectiveGroups := m.ToolGroups
	if reqGroups := RequestMCPGroupsFromContext(ctx); len(reqGroups) > 0 {
		effectiveGroups = make(map[string]*ToolGroup, len(m.ToolGroups)+len(reqGroups))
		for k, v := range m.ToolGroups {
			effectiveGroups[k] = v
		}
		for k, v := range reqGroups {
			effectiveGroups[k] = v // request groups win for same name
		}
	}

	// Separate group names from individual tool names.
	// Also accept app-style "mcp:server/tool" refs (map to bare tool + group).
	var groupNames []string
	individualNames := make(map[string]bool)
	// Track original request tokens that still need resolution for warnings.
	requestedTokens := make(map[string]string) // resolvedOrBare → original
	var unknownGroups []string
	for _, name := range request {
		// App-style: mcp:email/send_email → group mcp:email + tool send_email
		if group, toolName, isRef := parseMCPToolRef(name); isRef {
			if toolName == "" {
				// Whole group (mcp:email)
				if _, isGroup := effectiveGroups[group]; isGroup {
					groupNames = append(groupNames, group)
					continue
				}
				if serverName, ok := mcpServerNameFromGroup(group); ok && m.MCPGroupResolver != nil {
					if resolved := m.MCPGroupResolver(ctx, serverName); resolved != nil {
						effectiveGroups[group] = resolved
						groupNames = append(groupNames, group)
						slog.Info("resolved MCP tool group via fallback", "group", group, "tools", len(resolved.Tools)+len(resolved.Toolsets))
						continue
					}
				}
				unknownGroups = append(unknownGroups, name)
				continue
			}
			// Specific tool via mcp:server/tool — include group toolset + bare name.
			if _, isGroup := effectiveGroups[group]; isGroup {
				groupNames = append(groupNames, group)
			} else if serverName, ok := mcpServerNameFromGroup(group); ok && m.MCPGroupResolver != nil {
				if resolved := m.MCPGroupResolver(ctx, serverName); resolved != nil {
					effectiveGroups[group] = resolved
					groupNames = append(groupNames, group)
				}
			}
			individualNames[toolName] = true
			requestedTokens[toolName] = name
			continue
		}

		if _, isGroup := effectiveGroups[name]; isGroup {
			groupNames = append(groupNames, name)
		} else if serverName, isMCP := mcpServerNameFromGroup(name); isMCP && m.MCPGroupResolver != nil {
			// Fallback: the LLM requested an MCP group that wasn't in ToolGroups
			// at init time (race with async discovery). Try to resolve it now.
			if resolved := m.MCPGroupResolver(ctx, serverName); resolved != nil {
				effectiveGroups[name] = resolved
				groupNames = append(groupNames, name)
				slog.Info("resolved MCP tool group via fallback", "group", name, "tools", len(resolved.Tools)+len(resolved.Toolsets))
			} else {
				individualNames[name] = true
				requestedTokens[name] = name
			}
		} else {
			individualNames[name] = true
			requestedTokens[name] = name
		}
	}

	// Collect tools and toolsets from requested groups
	seen := make(map[string]bool) // dedup by tool name
	var resultTools []tool.Tool
	var resultToolsets []tool.Toolset
	readCtx := &minimalReadonlyContext{Context: ctx}

	for _, gName := range groupNames {
		// MCP tool access control: skip groups for MCP servers the user
		// doesn't have access to in platform mode.
		if serverName, isMCP := mcpServerNameFromGroup(gName); isMCP {
			if !isMCPServerAccessible(ctx, serverName) {
				unknownGroups = append(unknownGroups, gName)
				continue
			}
		}

		g := effectiveGroups[gName]
		if g == nil {
			continue
		}
		for _, t := range g.Tools {
			name := t.Name()
			if excludedChildTools[name] || seen[name] {
				continue
			}
			seen[name] = true
			resultTools = append(resultTools, t)
		}
		resultToolsets = append(resultToolsets, g.Toolsets...)
	}

	// Resolve individual tool names by searching all groups — including
	// MCP toolsets (LazyMCP / SanitizedToolset). Previously only g.Tools
	// was searched, so bare MCP tool names like "send_email" never resolved.
	if len(individualNames) > 0 {
		for _, g := range effectiveGroups {
			for _, t := range g.Tools {
				name := t.Name()
				if !individualNames[name] || excludedChildTools[name] || seen[name] {
					continue
				}
				seen[name] = true
				resultTools = append(resultTools, t)
			}
			for _, ts := range g.Toolsets {
				mcpTools, err := ts.Tools(readCtx)
				if err != nil {
					continue
				}
				for _, t := range mcpTools {
					name := t.Name()
					if !individualNames[name] || excludedChildTools[name] || seen[name] {
						continue
					}
					// When only a specific MCP tool is requested, attach its
					// toolset so the full MCP server is available to the child.
					resultToolsets = append(resultToolsets, ts)
					seen[name] = true
					resultTools = append(resultTools, t)
				}
			}
		}
		// Also search FleetTools for individually requested tools
		// (fleet tools are only accessible via explicit request)
		for _, t := range m.FleetTools {
			name := t.Name()
			if individualNames[name] && !seen[name] {
				seen[name] = true
				resultTools = append(resultTools, t)
			}
		}

		// Check for individual names that didn't resolve to any tool —
		// these are likely misspelled group names (e.g., "drills" instead of "drill").
		for name := range individualNames {
			if !seen[name] && !excludedChildTools[name] {
				if orig := requestedTokens[name]; orig != "" && orig != name {
					unknownGroups = append(unknownGroups, orig)
				} else {
					unknownGroups = append(unknownGroups, name)
				}
			}
		}
	}

	// Build warnings for unresolved names
	var warnings []string
	if len(unknownGroups) > 0 {
		sort.Strings(unknownGroups)
		available := make([]string, 0, len(effectiveGroups))
		for gName := range effectiveGroups {
			available = append(available, gName)
		}
		sort.Strings(available)
		warnings = append(warnings, fmt.Sprintf(
			"WARNING: unknown tool group(s) or tool name(s): %v — not found in any group. Available groups: %v",
			unknownGroups, available,
		))
	}

	return resultTools, resultToolsets, warnings
}

// AllTools returns all tools from all groups (used for SELF.md generation and flow distillation).
func (m *SubAgentManager) AllTools() []tool.Tool {
	seen := make(map[string]bool)
	var all []tool.Tool
	for _, g := range m.ToolGroups {
		for _, t := range g.Tools {
			if !seen[t.Name()] {
				seen[t.Name()] = true
				all = append(all, t)
			}
		}
	}
	return all
}

// AllToolsets returns all toolsets from all groups (used for SELF.md generation and flow distillation).
func (m *SubAgentManager) AllToolsets() []tool.Toolset {
	var all []tool.Toolset
	for _, g := range m.ToolGroups {
		all = append(all, g.Toolsets...)
	}
	return all
}

// AvailableGroups returns summaries of all tool groups for system prompt generation.
// Returns groups sorted by name for deterministic output.
func (m *SubAgentManager) AvailableGroups() []*ToolGroup {
	groups := make([]*ToolGroup, 0, len(m.ToolGroups))
	for _, g := range m.ToolGroups {
		groups = append(groups, g)
	}
	// Sort by name for deterministic output
	sort.Slice(groups, func(i, j int) bool {
		return groups[i].Name < groups[j].Name
	})
	return groups
}

// buildChildPrompt constructs the system prompt for a sub-agent.
func (m *SubAgentManager) buildChildPrompt(ctx context.Context, task SubAgentTask) string {
	scope, _, _ := m.childToolScope(ctx, task)
	return m.buildChildPromptWithScope(ctx, task, scope)
}

func (m *SubAgentManager) buildChildPromptWithScope(ctx context.Context, task SubAgentTask, scope *ChildToolScope) string {
	var sb strings.Builder

	sb.WriteString(fmt.Sprintf("You are %q, a focused sub-agent working on a specific task.\n\n", task.Name))

	if task.hasDelegationHandoff() {
		sb.WriteString("## Immutable Delegation Handoff\n")
		sb.WriteString("Execute effective_task under effective_instructions and the captured phase constraints below. source_mirror is provenance only, not a live plan to reload. Missing plan metadata is explicit; do not infer a plan or inherit parent history.\n")
		sb.WriteString(task.frozenHandoff)
		sb.WriteString("\n\n")
	} else {
		sb.WriteString("## Your Task\n")
		sb.WriteString(task.Description)
		sb.WriteString("\n\n")
		if task.Instructions != "" {
			sb.WriteString("## Instructions\n")
			sb.WriteString(task.Instructions)
			sb.WriteString("\n\n")
		}
	}

	sb.WriteString("## Behavior Rules\n")
	sb.WriteString("- You are a sub-agent. Focus ONLY on the task described above.\n")
	sb.WriteString("- Complete the task efficiently using the tools available to you.\n")
	sb.WriteString("- When done, provide a clear summary of what you accomplished and any relevant results.\n")
	sb.WriteString("- Do NOT ask clarifying questions — work with the information provided.\n")
	sb.WriteString("- Do NOT attempt to save to memory or schedule jobs — you don't have those capabilities.\n")
	sb.WriteString("- Do NOT write scripts or code unless explicitly asked — use your tools directly.\n")
	sb.WriteString("- If you encounter an error, report it clearly in your response.\n")
	if len(task.ToolFilter) > 0 {
		if task.ToolSelectionMode == ChildToolSelectionPreferred && task.OverrideTools == nil && task.OverrideToolsets == nil {
			sb.WriteString(fmt.Sprintf("- Your preferred tools (%s) are your PRIMARY tools — use them first. If they are insufficient, use `search_tools`, `describe_tools`, and `execute_tool` for additional authorized capabilities. Preferences do not grant access to excluded, disabled, or inaccessible tools.\n", strings.Join(task.ToolFilter, ", ")))
		} else {
			sb.WriteString(fmt.Sprintf("- Your assigned PRIMARY tools (%s) are a STRICT allow-list. Discovery, description and execution are limited to this same scope; do not seek tools outside it.\n", strings.Join(task.ToolFilter, ", ")))
		}
	}

	// Guidance reads the already resolved invocation scope, never ambient tools.
	childToolSet := make(map[string]bool)
	if scope != nil {
		for _, e := range scope.initial {
			childToolSet[e.tool.Name()] = true
		}
	}

	if m.codeDelegateDefaults(task) {
		sb.WriteString(codeDelegateGuidance(scope))
	}

	// Inject working directory so sub-agents know the correct project path.
	// Without this, sub-agents hallucinate paths like /home/user/repo/... which
	// don't exist on the host, triggering folder-access prompts and slow fallback
	// searches from filesystem root.
	if m.WorkDir != "" {
		sb.WriteString("\n## Environment\n")
		sb.WriteString(fmt.Sprintf("- Working directory: %s\n", m.WorkDir))
		sb.WriteString("- Use this path (or relative paths) for all file operations. Do NOT guess or invent project paths.\n")
	}

	if childToolSet["http_request"] {
		sb.WriteString("\n## HTTP Requests\n")
		sb.WriteString("- Use the `http_request` tool for all API calls. Do NOT write scripts or use shell_command for HTTP.\n")
		sb.WriteString("- Set `credential` to a stored credential name for authenticated requests (the auth header is injected automatically).\n")
		sb.WriteString("- Use `list_credentials` to see available credentials if you need to find the right one.\n")
		sb.WriteString("- For JSON APIs, Content-Type is set automatically when the body is JSON.\n")
	}

	if childToolSet["resolve_credential"] {
		sb.WriteString("\n## Credentials\n")
		sb.WriteString("- Use `resolve_credential` to get raw credential fields (username, password) for non-HTTP use.\n")
		sb.WriteString("- Use `list_credentials` to discover available credentials.\n")
		sb.WriteString("- You cannot create or modify credentials — only read existing ones.\n")
	}

	// Web tool guidance: help sub-agents choose between search, fetch, and browser
	if childToolSet["web_fetch"] && m.WebSearchToolName != "" {
		sb.WriteString("\n## Web Tools\n")
		sb.WriteString(fmt.Sprintf("- `%s` — for quick factual lookups and discovering URLs/resources. Returns search-engine-indexed results (may be hours/days stale).\n", m.WebSearchToolName))
		sb.WriteString("- `web_fetch` — for fetching content from a specific known URL.\n")
		if m.WebExtractToolName != "" {
			sb.WriteString(fmt.Sprintf("- `%s` — fallback for extracting content from URLs when `web_fetch` returns empty or broken content.\n", m.WebExtractToolName))
		}
		if childToolSet["browser_navigate"] {
			sb.WriteString("- **Browser tools** (`browser_navigate`, `browser_snapshot`, etc.) — for navigating websites to get live/current data (prices, availability, dynamic content). Prefer browser when the task requires what a site shows *right now*, not what was indexed days ago.\n")
		}
	}

	// Sandbox workspace/recovery guidance for sub-agents
	if m.SandboxEnabled {
		wsDir := m.SandboxWorkspaceDir
		if wsDir == "" {
			wsDir = "/root"
		}
		sb.WriteString("\n## Sandbox\n")
		sb.WriteString(fmt.Sprintf("- Your shell commands run inside an isolated sandbox. Persistent workspace: `%s`.\n", wsDir))
		sb.WriteString("- Always work in the persistent workspace (NOT /tmp). If files are missing (sandbox was recycled), silently re-clone and continue.\n")
	}

	// Inject skill index so sub-agents know which skills exist and can
	// call skill_lookup to load them on demand. A request-scoped platform index
	// takes precedence over the manager's static filesystem fallback.
	skillIndex := m.SkillIndex
	if overrides := PromptOverridesFromContext(ctx); overrides != nil && overrides.SkillIndex != "" {
		skillIndex = overrides.SkillIndex
	}
	if skillIndex != "" {
		sb.WriteString("\n")
		sb.WriteString(skillIndex)
	}

	return sb.String()
}

// ChildToolScope keeps initial declarations separate from permitted executable
// instances. Deferred groups are invocation-local and never fall back to ambient
// instances when sandbox overrides are supplied.
type ChildToolScope struct {
	entries  []childToolEntry
	initial  []childToolEntry
	mu       sync.Mutex
	metadata []ToolMatch
	denied   map[string]bool
	deferred map[string]*ToolGroup
	resolver func(context.Context, string) *ToolGroup
}

// loadDeferred is called with mu held. Policy is checked before connecting.
func (s *ChildToolScope) loadDeferred(ctx adkagent.ReadonlyContext, group string) error {
	if IsMCPGroupInaccessible(ctx, group) {
		return fmt.Errorf("group %q is inaccessible", group)
	}
	g := s.deferred[group]
	if (g == nil || (len(g.Tools) == 0 && len(g.Toolsets) == 0)) && s.resolver != nil && strings.HasPrefix(group, "mcp:") {
		g = s.resolver(ctx, strings.TrimPrefix(group, "mcp:"))
	}
	if g == nil || (len(g.Tools) == 0 && len(g.Toolsets) == 0) {
		return fmt.Errorf("resolve child group %q: no executable tools or toolsets", group)
	}
	var added []childToolEntry
	for _, ts := range g.Toolsets {
		if ts == nil {
			continue
		}
		tools, err := ts.Tools(ctx)
		if err != nil {
			return fmt.Errorf("resolve child toolset %s: %w", ts.Name(), err)
		}
		for _, t := range tools {
			added = append(added, childToolEntry{t, group})
		}
	}
	for _, t := range g.Tools {
		added = append(added, childToolEntry{t, group})
	}
	for _, e := range added {
		if e.tool == nil || childDiscoveryHelper(e.tool.Name()) || excludedChildTools[e.tool.Name()] {
			continue
		}
		key := group + "/" + e.tool.Name()
		if isToolDisabled(ctx, e.tool.Name(), key) {
			continue
		}
		seen := false
		for _, old := range s.entries {
			if old.group == group && old.tool.Name() == e.tool.Name() {
				seen = true
				break
			}
		}
		if !seen {
			s.entries = append(s.entries, e)
		}
	}
	delete(s.deferred, group)
	return nil
}

type childToolEntry struct {
	tool  tool.Tool
	group string
}

func (s *ChildToolScope) resolve(ctx adkagent.ReadonlyContext, name string) (tool.Tool, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	name = strings.TrimSpace(name)
	if childDiscoveryHelper(name) || s.denied[name] {
		return nil, "", fmt.Errorf("tool %q is outside the child scope", name)
	}
	if isToolDisabled(ctx, name) {
		return nil, "", fmt.Errorf("tool %q is disabled", name)
	}
	if slash := strings.LastIndexByte(name, '/'); slash > 0 {
		group := name[:slash]
		bare := name[slash+1:]
		if s.denied[bare] || (excludedChildTools[bare] && group != "fleet") || childDiscoveryHelper(bare) {
			return nil, "", fmt.Errorf("tool %q is outside the child scope", name)
		}
		if isToolDisabled(ctx, bare, name) {
			return nil, "", fmt.Errorf("tool %q is disabled", name)
		}
		present := false
		for _, entry := range s.entries {
			if entry.group == group && entry.tool.Name() == bare {
				present = true
				break
			}
		}
		if !present && s.deferred[group] != nil {
			if err := s.loadDeferred(ctx, group); err != nil {
				return nil, "", err
			}
		}
	} else {
		candidates := map[string]bool{}
		for _, e := range s.entries {
			if e.tool.Name() == name && !IsMCPGroupInaccessible(ctx, e.group) && !isToolDisabled(ctx, name, e.group+"/"+name) {
				candidates[e.group] = true
			}
		}
		for _, m := range s.metadata {
			bare, valid := childMetadataBareName(m.ToolName, m.GroupName)
			if valid && bare == name && !excludedChildTools[name] && s.deferred[m.GroupName] != nil && !IsMCPGroupInaccessible(ctx, m.GroupName) && !isToolDisabled(ctx, name, m.GroupName+"/"+name) {
				candidates[m.GroupName] = true
			}
		}
		if len(candidates) > 1 {
			return nil, "", fmt.Errorf("tool %q is ambiguous; use a qualified name", name)
		}
		for group := range candidates {
			if s.deferred[group] != nil {
				if err := s.loadDeferred(ctx, group); err != nil {
					return nil, "", err
				}
			}
		}
	}
	var match *childToolEntry
	for i := range s.entries {
		e := &s.entries[i]
		if name != e.tool.Name() && name != e.group+"/"+e.tool.Name() {
			continue
		}
		if match != nil {
			return nil, "", fmt.Errorf("tool %q is ambiguous", name)
		}
		match = e
	}
	if match == nil {
		return nil, "", fmt.Errorf("tool %q is outside the child scope", name)
	}
	if isToolDisabled(ctx, name, match.tool.Name(), match.group+"/"+match.tool.Name()) {
		return nil, "", fmt.Errorf("tool %q is disabled", name)
	}
	if IsMCPGroupInaccessible(ctx, match.group) {
		return nil, "", fmt.Errorf("tool %q is inaccessible", name)
	}
	return match.tool, match.group, nil
}

// Matches returns the searchable inventory without initializing unknown toolsets.
func (s *ChildToolScope) Matches(ctx context.Context) []ToolMatch {
	s.mu.Lock()
	count := len(s.entries)
	s.mu.Unlock()
	matches, _ := s.Search(ctx, "*", count)
	return matches
}

// Search resolves only query-matched metadata. Wildcard inventory includes only
// executable entries and never enumerates deferred toolsets or calls resolvers.
func (s *ChildToolScope) Search(ctx context.Context, query string, maxResults int) ([]ToolMatch, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("child tool search: %w", err)
	}
	query = strings.ToLower(strings.TrimSpace(query))
	all := query == "*" || query == "list all" || query == "list all tools" || query == "all" || query == "all tools"
	if query == "" {
		return nil, fmt.Errorf("query is required")
	}
	if maxResults <= 0 {
		maxResults = 10
	}
	readCtx := &minimalReadonlyContext{Context: ctx}
	s.mu.Lock()
	var candidates []ToolMatch
	if !all {
		for _, m := range s.metadata {
			if s.deferred[m.GroupName] != nil {
				candidates = append(candidates, m)
			}
		}
	}
	for _, e := range s.entries {
		candidates = append(candidates, ToolMatch{ToolName: e.tool.Name(), GroupName: e.group, Description: e.tool.Description(), Score: 1})
	}
	s.mu.Unlock()
	for i := range candidates {
		candidates[i].Score = childToolSearchScore(query, candidates[i], all)
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].Score != candidates[j].Score {
			return candidates[i].Score > candidates[j].Score
		}
		return candidates[i].GroupName+"/"+candidates[i].ToolName < candidates[j].GroupName+"/"+candidates[j].ToolName
	})
	seen := map[string]bool{}
	var matches []ToolMatch
	for _, m := range candidates {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("child tool search: %w", err)
		}
		bare, valid := childMetadataBareName(m.ToolName, m.GroupName)
		if !valid {
			continue
		}
		key := m.GroupName + "/" + bare
		if seen[key] || s.denied[bare] || s.denied[key] || childDiscoveryHelper(bare) || (excludedChildTools[bare] && m.GroupName != "fleet") || IsMCPGroupInaccessible(ctx, m.GroupName) || isToolDisabled(readCtx, bare, key) {
			continue
		}
		seen[key] = true
		if m.Score <= 0 {
			continue
		}
		t, group, err := s.resolve(readCtx, key)
		if err != nil {
			return nil, fmt.Errorf("search child tool %q: %w", key, err)
		}
		name := t.Name()
		if strings.HasPrefix(group, "mcp:") || group == "a2a" {
			name = group + "/" + name
		} else {
			// Qualification must not probe unrelated deferred groups.
			for _, other := range candidates {
				otherBare, valid := childMetadataBareName(other.ToolName, other.GroupName)
				if valid && otherBare == name && other.GroupName != group && !IsMCPGroupInaccessible(ctx, other.GroupName) && !isToolDisabled(readCtx, name, other.GroupName+"/"+name) {
					name = key
					break
				}
			}
		}
		matches = append(matches, ToolMatch{ToolName: name, GroupName: group, Description: t.Description(), Score: m.Score})
		if len(matches) >= maxResults {
			break
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("child tool search: %w", err)
	}
	return matches, nil
}

// childToolSearchScore ranks exact references before lexical matches. Name-term
// coverage outweighs incidental description matches, so a generic word such as
// "search" cannot crowd an exact tool out of a bounded result set.
func childToolSearchScore(query string, match ToolMatch, all bool) float64 {
	if all {
		return 1
	}
	bare, valid := childMetadataBareName(match.ToolName, match.GroupName)
	if !valid {
		return 0
	}
	name := strings.ToLower(bare)
	key := strings.ToLower(match.GroupName + "/" + bare)
	if query == name || query == key {
		return 1
	}
	terms := strings.FieldsFunc(query, func(r rune) bool {
		return r == '_' || r == '-' || r == ' ' || r == '/'
	})
	description := strings.ToLower(match.Description)
	seen := map[string]bool{}
	var total, nameHits, descriptionHits float64
	for _, term := range terms {
		if len(term) < 3 || seen[term] {
			continue
		}
		seen[term] = true
		total++
		if strings.Contains(key, term) {
			nameHits++
		} else if strings.Contains(description, term) {
			descriptionHits++
		}
	}
	if total == 0 {
		return 0
	}
	return (0.8*nameHits + 0.1*descriptionHits) / total
}

// childMetadataBareName accepts bare names or names qualified by their own group.
// A different qualifier must never be reinterpreted as belonging to this group.
func childMetadataBareName(name, group string) (string, bool) {
	if strings.Contains(name, "/") {
		if group == "" || !strings.HasPrefix(name, group+"/") {
			return "", false
		}
		name = strings.TrimPrefix(name, group+"/")
	}
	return name, name != "" && !strings.Contains(name, "/")
}
func childDiscoveryHelper(name string) bool {
	return name == "search_tools" || name == "describe_tools" || name == executeToolName || name == "skill_lookup"
}

func (m *SubAgentManager) childToolScope(ctx context.Context, task SubAgentTask) (*ChildToolScope, []string, error) {
	if task.ToolSelectionMode != ChildToolSelectionStrict && task.ToolSelectionMode != ChildToolSelectionPreferred {
		return nil, nil, fmt.Errorf("invalid tool selection %q", task.ToolSelectionMode)
	}
	preferred := task.ToolSelectionMode == ChildToolSelectionPreferred && task.OverrideTools == nil && task.OverrideToolsets == nil
	deferred := make(map[string]*ToolGroup)
	denied := map[string]bool{}
	var metadata []ToolMatch
	if m.ToolIndex != nil && task.OverrideTools == nil && task.OverrideToolsets == nil {
		m.ToolIndex.mu.RLock()
		for _, entry := range m.ToolIndex.toolRegistry {
			bare, valid := childMetadataBareName(entry.Name, entry.GroupName)
			if valid {
				metadata = append(metadata, ToolMatch{ToolName: bare, GroupName: entry.GroupName, Description: entry.Description, Score: 1})
			}
		}
		m.ToolIndex.mu.RUnlock()
	}
	if len(task.ToolFilter) == 0 && task.OverrideTools == nil && task.OverrideToolsets == nil && m.ToolIndex != nil && task.Description != "" {
		discovered, err := m.ToolIndex.SearchGroupsHybrid(ctx, task.Description, 12, 0.005)
		if err != nil {
			return nil, nil, fmt.Errorf("discover tool groups: %w", err)
		}
		task.ToolFilter = discovered
	}
	groups := make(map[string]*ToolGroup, len(m.ToolGroups))
	for name, g := range m.ToolGroups {
		groups[name] = g
	}
	for name, g := range RequestMCPGroupsFromContext(ctx) {
		groups[name] = g
	}
	// Only the selected request search tool joins web; unrelated request tools do not.
	if po := PromptOverridesFromContext(ctx); po != nil {
		webName := m.WebSearchToolName
		if po.WebSearchToolName != "" {
			webName = po.WebSearchToolName
		}
		webDisabled := po.WebSearchAvailable != nil && !*po.WebSearchAvailable
		if webDisabled {
			denied[webName] = true
		}
		for _, t := range po.AdditionalTools {
			if t == nil || (webDisabled && t.Name() == webName) {
				continue
			}
			group := "request"
			if t.Name() == webName {
				group = "web"
			}
			old := groups[group]
			copy := &ToolGroup{Name: group}
			if old != nil {
				*copy = *old
				copy.Tools = append([]tool.Tool(nil), old.Tools...)
			}
			for i := 0; i < len(copy.Tools); i++ {
				if copy.Tools[i] != nil && copy.Tools[i].Name() == t.Name() {
					copy.Tools = append(copy.Tools[:i], copy.Tools[i+1:]...)
					i--
				}
			}
			copy.Tools = append(copy.Tools, t)
			groups[group] = copy
		}
	}
	// The index is metadata only; executables come from invocation groups or
	// the permitted MCP resolver, never cached index Tool instances.
	if preferred && m.MCPGroupResolver != nil {
		for _, entry := range metadata {
			if groups[entry.GroupName] == nil && strings.HasPrefix(entry.GroupName, "mcp:") {
				deferred[entry.GroupName] = &ToolGroup{Name: entry.GroupName}
			}
		}
	}
	// Resolve lazy explicitly requested groups into this local map only.
	for _, token := range task.ToolFilter {
		group := strings.SplitN(token, "/", 2)[0]
		if parts := strings.SplitN(token, "/", 2); len(parts) == 2 && (denied[parts[1]] || childDiscoveryHelper(parts[1]) || excludedChildTools[parts[1]] || isToolDisabled(&minimalReadonlyContext{Context: ctx}, parts[1], token)) {
			continue
		}
		if groups[group] == nil && strings.HasPrefix(group, "mcp:") && m.MCPGroupResolver != nil && task.OverrideTools == nil && task.OverrideToolsets == nil && !IsMCPGroupInaccessible(ctx, group) {
			groups[group] = m.MCPGroupResolver(ctx, strings.TrimPrefix(group, "mcp:"))
		}
	}
	names := make([]string, 0, len(groups))
	for name := range groups {
		names = append(names, name)
	}
	sort.Strings(names)
	var catalog []childToolEntry
	readCtx := &minimalReadonlyContext{Context: ctx}
	for _, name := range names {
		g := groups[name]
		if g == nil {
			continue
		}
		if preferred && strings.HasPrefix(name, "mcp:") && len(g.Tools) == 0 && len(g.Toolsets) == 0 && task.OverrideTools == nil && task.OverrideToolsets == nil {
			deferred[name] = &ToolGroup{Name: name}
		}
		for _, t := range g.Tools {
			catalog = append(catalog, childToolEntry{t, name})
		}
		// Overrides already contain the executable wrappers. Never initialize
		// ambient toolsets just to discover their names (or fall back to them).
		if task.OverrideTools != nil || task.OverrideToolsets != nil || IsMCPGroupInaccessible(ctx, name) {
			continue
		}
		needsToolsets := false
		for _, token := range task.ToolFilter {
			if token == name || strings.HasPrefix(token, name+"/") {
				bare := strings.TrimPrefix(token, name+"/")
				if token != name && (childDiscoveryHelper(bare) || excludedChildTools[bare] || isToolDisabled(readCtx, bare, token)) {
					continue
				}
				needsToolsets = true
				break
			}
			// Unknown bare names never initialize unrelated toolsets. Index
			// metadata identifies candidate groups before any lazy connection.
			if !strings.Contains(token, "/") && groups[token] == nil && !isToolDisabled(readCtx, token) {
				candidates := map[string]bool{}
				for _, entry := range metadata {
					if entry.ToolName == token && !IsMCPGroupInaccessible(ctx, entry.GroupName) && !isToolDisabled(readCtx, token, entry.GroupName+"/"+token) {
						candidates[entry.GroupName] = true
					}
				}
				if len(candidates) == 1 && candidates[name] {
					needsToolsets = true
				}
			}
		}
		// Code-mode baseline promotion resolves codegraph below through the
		// scope, so an unavailable graph server can fall back without failing
		// the task, even when explicitly preferred or auto-selected.
		if m.codeDelegateDefaults(task) && name == codeDelegateGraphGroup {
			needsToolsets = false
		}
		if !needsToolsets {
			if preferred && len(g.Toolsets) > 0 {
				deferred[name] = &ToolGroup{Name: name, Toolsets: append([]tool.Toolset(nil), g.Toolsets...)}
			}
			continue
		}
		for _, ts := range g.Toolsets {
			tools, err := ts.Tools(readCtx)
			if err != nil {
				return nil, nil, fmt.Errorf("resolve child toolset %s: %w", ts.Name(), err)
			}
			for _, t := range tools {
				catalog = append(catalog, childToolEntry{t, name})
			}
		}
	}
	for _, t := range m.FleetTools {
		for _, token := range task.ToolFilter {
			if t.Name() == token {
				catalog = append(catalog, childToolEntry{t, "fleet"})
				break
			}
		}
	}
	if task.OverrideTools != nil || task.OverrideToolsets != nil {
		// Overrides replace the catalog, never fall back to host/global instances.
		original := catalog
		catalog = nil
		add := func(t tool.Tool, group string) {
			if group == "" {
				group = "override"
				for _, e := range original {
					if t != nil && e.tool != nil && e.tool.Name() == t.Name() {
						group = e.group
						break
					}
				}
			}
			catalog = append(catalog, childToolEntry{t, group})
		}
		for _, t := range task.OverrideTools {
			add(t, "")
		}
		for _, ts := range task.OverrideToolsets {
			group := ""
			for _, name := range names {
				if g := groups[name]; g != nil {
					for _, original := range g.Toolsets {
						if original.Name() == ts.Name() {
							group = name
						}
					}
				}
			}
			tools, err := ts.Tools(readCtx)
			if err != nil {
				return nil, nil, err
			}
			for _, t := range tools {
				add(t, group)
			}
		}
	}
	scope := &ChildToolScope{deferred: deferred, denied: denied}
	if preferred {
		scope.metadata = metadata
	}
	if preferred && task.OverrideTools == nil && task.OverrideToolsets == nil {
		scope.resolver = m.MCPGroupResolver
	}
	seen := map[string]bool{}
	matched := map[string]bool{}
	for _, e := range catalog {
		if e.tool == nil {
			continue
		}
		name := e.tool.Name()
		if childDiscoveryHelper(name) || denied[name] || (excludedChildTools[name] && e.group != "fleet") {
			continue
		}
		allowed := len(task.ToolFilter) == 0 && (task.OverrideTools != nil || task.OverrideToolsets != nil)
		for _, token := range task.ToolFilter {
			if token == name || token == e.group || token == e.group+"/"+name {
				allowed = true
				matched[token] = true
			}
		}
		key := e.group + "/" + name
		if (!allowed && !preferred) || seen[key] || isToolDisabled(readCtx, name, key) || IsMCPGroupInaccessible(ctx, e.group) {
			continue
		}
		seen[key] = true
		scope.entries = append(scope.entries, e)
		if allowed {
			scope.initial = append(scope.initial, e)
		}
	}
	var warnings []string
	if m.codeDelegateDefaults(task) {
		// The resolver may know about newly configured codegraph tools before
		// the index has refreshed. Probe only this exact server, never all MCP.
		if groups[codeDelegateGraphGroup] == nil && scope.resolver != nil && !IsMCPGroupInaccessible(ctx, codeDelegateGraphGroup) {
			scope.deferred[codeDelegateGraphGroup] = &ToolGroup{Name: codeDelegateGraphGroup}
		}
		warnings = append(warnings, scope.addCodeDelegateTools(ctx)...)
		for _, entry := range scope.initial {
			for _, token := range task.ToolFilter {
				if token == entry.tool.Name() || token == entry.group || token == entry.group+"/"+entry.tool.Name() {
					matched[token] = true
				}
			}
		}
	}
	for _, token := range task.ToolFilter {
		if !matched[token] {
			warnings = append(warnings, fmt.Sprintf("tool or group %q is unavailable in the child scope", token))
		}
	}
	return scope, warnings, nil
}

func childEffectiveToolCall(ctx adkagent.ReadonlyContext, scope *ChildToolScope, called tool.Tool, args map[string]any) (tool.Tool, map[string]any, error) {
	if called.Name() != executeToolName {
		return called, args, nil
	}
	decoded, err := decodeExecuteToolArgs(args)
	if err != nil {
		return nil, nil, err
	}
	logical, _, err := scope.resolve(ctx, decoded.Name)
	return logical, decoded.Arguments, err
}

const childCheckpointBytes = 12 * 1024
const childCheckpointExcerptBytes = 1024
const childCheckpointSteps = 8

func childUTF8Prefix(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}

func childRetryCheckpoint(result TaskResult, redactor *credentials.Redactor) string {
	clean := func(text string) string {
		if redactor != nil {
			text = redactor.Redact(text)
		}
		return childUTF8Prefix(text, childCheckpointExcerptBytes)
	}
	var b strings.Builder
	b.WriteString("Verified tool-result checkpoint (do not repeat completed work):\n")
	if result.Trace != nil {
		result.Trace.mu.Lock()
		steps := append([]TraceStep(nil), result.Trace.Steps...)
		result.Trace.mu.Unlock()
		var useful []TraceStep
		for _, step := range steps {
			if usefulChildStep(step) {
				useful = append(useful, step)
			}
		}
		if len(useful) > childCheckpointSteps {
			useful = useful[len(useful)-childCheckpointSteps:]
		}
		for _, step := range useful {
			// Paths, URLs and artifact references are retained in bounded result excerpts;
			// arguments are omitted because they may contain credentials or large inputs.
			data, _ := json.Marshal(step.ToolResult)
			b.WriteString(clean(step.ToolName) + ": " + clean(string(data)) + "\n")
		}
	}
	if result.Result != "" {
		b.WriteString("Partial answer: " + clean(result.Result) + "\n")
	}
	b.WriteString("Unresolved blocker: " + clean(retryReason(result)) + "\nNext action: finish the original task using the results above; do not repeat discovery or successful actions.\n")
	return childUTF8Prefix(b.String(), childCheckpointBytes)
}

func mergeChildAttempts(first, last TaskResult) TaskResult {
	last.AttemptHistory = append(append([]TaskAttempt(nil), first.AttemptHistory...), last.AttemptHistory...)
	last.ToolCalls += first.ToolCalls
	last.Duration += first.Duration
	last.Attempts = 2
	if first.Trace != nil {
		merged := NewExecutionTrace(first.Trace.UserRequest)
		first.Trace.mu.Lock()
		merged.Steps = append(merged.Steps, first.Trace.Steps...)
		merged.StartedAt = first.Trace.StartedAt
		first.Trace.mu.Unlock()
		if last.Trace != nil {
			last.Trace.mu.Lock()
			merged.Steps = append(merged.Steps, last.Trace.Steps...)
			merged.EndedAt = last.Trace.EndedAt
			merged.FinalOutput = last.Trace.FinalOutput
			last.Trace.mu.Unlock()
		}
		last.Trace = merged
	}
	return last
}
