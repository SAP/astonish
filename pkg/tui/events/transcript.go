package events

import (
	"fmt"
	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/store"
	"path/filepath"
	"strings"
	"time"
)

// ItemKind classifies a rendered transcript item.
type ItemKind string

const (
	ItemUser          ItemKind = "user"
	ItemAgent         ItemKind = "agent"
	ItemThinking      ItemKind = "thinking"
	ItemActivity      ItemKind = "activity"
	ItemFileDiff      ItemKind = "file_diff"  // main-thread editor-style file change
	ItemDelegation    ItemKind = "delegation" // inline sub-task delegation tracker
	ItemPlan          ItemKind = "plan"       // execution plan document (distinct visual treatment)
	ItemSystem        ItemKind = "system"
	ItemError         ItemKind = "error"
	ItemApproval      ItemKind = "approval"
	ItemNetworkDenial ItemKind = "network_denial"
	ItemArtifact      ItemKind = "artifact"
	ItemCompaction    ItemKind = "compaction"
)

// ToolStep is one paired tool call/result inside an activity fold.
type ToolStep struct {
	Name   string
	ID     string
	Args   map[string]any
	Result any
	// Status: running | complete | error
	Status string
}

// Item is one visual block in the transcript.
type Item struct {
	BotArtifactReady   *store.BotArtifactReady
	BotFilePublication *store.BotFilePublication
	PlanSnapshot       *agent.PlanSnapshot
	InvocationID       string // canonical publication boundary, when present
	EventID            string // stable persisted publication row
	BotOperationID     string
	Kind               ItemKind
	Content            string

	// Activity fold fields (ItemActivity).
	Steps   []ToolStep
	Summary string
	// Expanded is UI state; the reducer leaves it false by default.
	Expanded bool

	// Provisional marks interstitial agent text during a tool loop.
	// Shown as "Thinking" until KindDone finalizes it as the response.
	// Matches Studio sticky-agent: only one agent bubble per soft+tool run.
	Provisional bool

	// RoutingModel is the model name used for this item (Auto routing).
	// Stamped on ItemAgent, ItemPlan, and ItemActivity items when Auto
	// routing is active so live and restored transcripts show the same badge.
	RoutingModel    string
	RoutingIsStrong bool
	RoutingTier     string // "strong", "medium", or "weak"

	// Approval fields.
	ToolName string
	Args     map[string]any
	Options  []string
	// ApprovalKind: "" generic, "tool", "folder" (code-mode authorization), or "plan".
	ApprovalKind string
	// Paths: requested out-of-project paths (folder approvals).
	Paths []string
	// Plan document narrative sections (plan approvals).
	PlanContext      string
	PlanWhatNotToDo  string
	PlanVerification string
	PlanStatus       PlanStatus

	// Network denial fields.
	NetworkDenials []NetworkDenial
	SandboxName    string
	SessionID      string

	// Artifact / file-diff path.
	Path string
	// Artifacts holds one or more generated files shown as a compact file list.
	Artifacts []Artifact

	// Compaction fields (ItemCompaction).
	Compaction *CompactionInfo

	// FileDiff fields (ItemFileDiff) — single-gutter editor view on the main thread.
	// DiffVerification is preferred (tool verification_context). Args hold
	// old_string/new_string/content for fallback while streaming or if context is empty.
	DiffVerification string
	// ToolName identifies edit_file vs write_file for fallback rendering.

	// Delegation fields (ItemDelegation).
	DelegationTasks []DelegationTaskState
}

// DelegationTaskState tracks the live status of one delegated sub-task.
type DelegationTaskState struct {
	BatchID        string
	TaskID         string
	ChildSessionID string
	Sequence       int64
	Name           string
	Description    string
	Status         string    // queued, running, waiting_on_model, retrying, complete, failed
	StartedAt      time.Time // when the task was delegated (for live timer)
	Duration       string    // latest elapsed/final duration
	LastActivity   string    // age since meaningful activity
	Error          string    // failure/retry reason
	Attempt        int       // 1-based attempt
	NoActivity     bool      // inactivity watchdog warning
	// Activity log: tool calls and text output from this sub-task.
	Activity []DelegationActivity
}

// DelegationActivity is one activity entry for a delegated sub-task.
type DelegationActivity struct {
	CallID   string
	Sequence int64
	Type     string         // "tool_call", "tool_result", "text"
	ToolName string         // for tool_call/tool_result
	Args     map[string]any // for tool_call
	Result   any            // for tool_result
	Text     string         // for text
}

// Transcript is the reduced UI state built from a stream of Events.
type Transcript struct {
	BotID         string
	BotOperations map[string]store.BotOperationView
	BotRunStates  map[string]store.BotRunState
	Items         []Item
	SessionID     string
	Title         string
	Status        string // live status line (Thinking…, Running X…)
	Streaming     bool
	Provider      string
	Model         string
	LastUsage     *Usage
	// ContextTokens is the current context-window occupancy: the token count of
	// the most recent LLM request/response in the latest turn (input + output).
	// Unlike LastUsage (which accumulates across the whole session), this tracks
	// "how full is the context right now" — the number that matters when coding.
	ContextTokens int64
	Awaiting      bool // waiting for approval response
	ApprovalIdx   int  // index of open approval item, or -1
	// ApprovalCursor is the highlighted option index in the open approval
	// overlay (0-based). Defaults to 0 (the first option, e.g. "Allow") when a
	// prompt opens, so pressing Enter accepts the safe default immediately.
	ApprovalCursor int

	// nextTextReplaces: after tool call/result, the next agent text starts a new
	// sticky utterance (replaces provisional content) instead of appending.
	// Matches Studio "latest agent replaces bubble" mid-run behavior.
	nextTextReplaces bool

	// LinearThread renders the conversation as a chronological thread: each run
	// of agent text becomes its own permanent message (never provisional, never
	// replaced), and a message between tool groups starts a fresh tool fold so
	// the layout is message → tools → message → tools as events arrive. Used by
	// `astonish code`, where the full reasoning trail matters. When false
	// (Studio/platform chat), the default sticky-agent behavior applies: one
	// agent bubble per tool run, interstitial text collapsed for a cleaner chat.
	LinearThread bool

	// Delegation state: tracks active delegated sub-tasks for the TUI panel.
	Delegation       []DelegationTaskState
	DelegationActive bool

	// Routing state for Auto mode per-turn badges.
	LastRoutingModel      string
	LastRoutingIsStrong   bool
	RoutingStrongPct      float64
	RoutingWeakPct        float64
	RoutingTotal          int64
	RoutingStrongName     string
	RoutingWeakName       string
	RoutingMediumName     string
	RoutingMediumPct      float64
	LastRoutingTier       string  // "strong", "medium", or "weak"
	RoutingCostSavingsPct float64 // 0-100, % saved vs all-strong

	// RoutingSummary holds the end-of-turn routing summary line. It is set
	// when a KindDone event carries a non-empty RoutingSummary field, and is
	// cleared by the TUI after it displays it (only on final turn completion).
	RoutingSummary string

	// delegationItemIdx is the index in Items of the current ItemDelegation
	// block (-1 when no delegation is active). Used by applyDelegation to
	// update the inline item in-place as task lifecycle events arrive.
	delegationItemIdx int
}

// upsertPlanSnapshot updates a durable plan in place. A higher pending revision
// is re-presented for plan approval; old/replayed sequences cannot roll state back.
func (t *Transcript) upsertPlanSnapshot(snapshot *agent.PlanSnapshot) {
	if snapshot == nil || snapshot.PlanID == "" {
		return
	}
	s := snapshot.Clone()
	s.Document.PlanID, s.Document.Revision, s.Document.Sequence = s.PlanID, s.Revision, s.Sequence
	s.Document.PendingRevision = s.PendingRevision.Clone()
	idx := -1
	presentRevision := false
	for i := range t.Items {
		it := &t.Items[i]
		if it.Kind != ItemPlan {
			continue
		}
		if it.PlanSnapshot != nil && it.PlanSnapshot.PlanID == s.PlanID {
			if it.PlanSnapshot.Sequence >= s.Sequence {
				return
			}
			presentRevision = s.Revision > it.PlanSnapshot.Revision && s.Document.Lifecycle == "" && s.PendingRevision == nil
			idx = i
			break
		}
		if it.PlanSnapshot == nil {
			idx = i
		}
	}
	if idx < 0 {
		status := PlanApproved
		if s.Document.Lifecycle == "" && s.PendingRevision == nil {
			status = PlanPending
		}
		t.Items = append(t.Items, Item{Kind: ItemPlan, PlanStatus: status, ApprovalKind: "plan"})
		idx = len(t.Items) - 1
		t.copyLastRouting(&t.Items[idx])
	}
	if presentRevision {
		// Re-present the same plan at the current conversation position. Keep one
		// authoritative card, not a detached approval for a card far above it.
		item := t.Items[idx]
		copy(t.Items[idx:], t.Items[idx+1:])
		t.Items[len(t.Items)-1] = item
		if t.delegationItemIdx > idx {
			t.delegationItemIdx--
		}
		if t.ApprovalIdx == idx {
			t.ClearApproval()
		} else if t.ApprovalIdx > idx {
			t.ApprovalIdx--
		}
		idx = len(t.Items) - 1
		t.Items[idx].PlanStatus = PlanPending
		t.Items[idx].Expanded = true
	}
	it := &t.Items[idx]
	it.PlanSnapshot = &s
	it.Content = agent.NewPlanState(s.Goal, s.Document, s.Steps).RenderMarkdown()
	it.PlanContext, it.PlanWhatNotToDo, it.PlanVerification = s.Document.Context, s.Document.WhatNotToDo, s.Document.Verification
	if it.PlanStatus == PlanPending && s.Document.Lifecycle == "" && s.PendingRevision == nil && !t.Awaiting {
		it.ApprovalKind, it.Options = "plan", PlanApprovalOptions()
		t.Awaiting, t.ApprovalIdx, t.ApprovalCursor = true, idx, 0
	}
	if s.Document.Lifecycle != "" || s.PendingRevision != nil {
		it.PlanStatus = PlanApproved
		it.ApprovalKind, it.Options = "plan", nil
		if t.ApprovalIdx == idx {
			t.ClearApproval()
		}
	}

}

// NewTranscript returns an empty transcript ready for reduction.
func NewTranscript() *Transcript {
	return &Transcript{
		ApprovalIdx:       -1,
		delegationItemIdx: -1,
	}
}

// Apply reduces a single event into the transcript. It is pure aside from
// mutating t; safe to call from the bubbletea Update path.
func (t *Transcript) Apply(ev Event) {
	defer t.restoreBotOperationState()
	defer t.restoreBotRunState()
	if ev.Kind == KindBotOperation {
		t.applyBotOperation(ev.BotOperation)
		return
	}
	if ev.Kind == KindBotRunState {
		t.applyBotRunState(ev.BotRunState)
		return
	}
	switch ev.Kind {
	case KindBotFinalOutcome:
		t.applyBotFinalOutcome(ev)
	case KindBotArtifactReady:
		t.appendBotArtifactReady(ev)
	case KindBotReport:
		t.appendBotReport(ev)
	case KindSession:
		if ev.SessionID != "" {
			t.SessionID = ev.SessionID
		}
	case KindSessionTitle:
		if ev.Title != "" {
			t.Title = ev.Title
		}
		if ev.SessionID != "" {
			t.SessionID = ev.SessionID
		}
	case KindUser:
		t.Items = append(t.Items, Item{Kind: ItemUser, Content: ev.Text})
		t.Streaming = true
		t.Status = "Thinking…"
		// Do not inherit the previous turn's model onto this turn's first
		// bubble; the next routing_info (or history stamp) sets it.
		t.LastRoutingModel = ""
		t.LastRoutingIsStrong = false
		t.LastRoutingTier = ""
	case KindText:
		t.appendAgentText(ev.Text)
		t.Streaming = true
	case KindThinking:
		// Prefer status line over stacking thinking items mid-turn.
		t.Status = firstNonEmpty(ev.Text, "Thinking…")
		t.Streaming = true
	case KindStatus:
		t.Status = ev.Text
	case KindToolCall:
		t.appendToolCall(ev)
		t.Status = "Running " + firstNonEmpty(ev.ToolName, "tool") + "…"
		t.Streaming = true
	case KindToolResult:
		t.appendToolResult(ev)
		// Between tools, show Thinking until next text/tool.
		if t.Streaming && !t.hasRunningTools() {
			t.Status = "Thinking…"
		}
	case KindPlanSnapshot:
		t.upsertPlanSnapshot(ev.PlanSnapshot)
	case KindPlan:
		if len(ev.Options) == 0 {
			ev.Options = PlanApprovalOptions()
		}
		status := ev.PlanStatus
		if status == "" {
			status = PlanPending
		}
		plan := Item{
			Kind:             ItemPlan,
			Content:          ev.Text,
			ToolName:         firstNonEmpty(ev.ToolName, "announce_plan"),
			Options:          defaultOptions(ev.Options),
			ApprovalKind:     "plan",
			PlanContext:      ev.PlanContext,
			PlanWhatNotToDo:  ev.PlanWhatNotToDo,
			PlanVerification: ev.PlanVerification,
			PlanStatus:       status,
		}
		t.copyLastRouting(&plan)
		t.Items = append(t.Items, plan)
		if status == PlanPending && !t.Awaiting {
			t.Awaiting = true
			t.ApprovalIdx = len(t.Items) - 1
			t.ApprovalCursor = 0
			t.Status = "Waiting for plan approval…"
		}
	case KindApproval:
		// Legacy/platform plan approval events are attached to the latest plan
		// item instead of creating a detached approval item.
		if ev.ApprovalKind == "plan" {
			if len(ev.Options) == 0 {
				ev.Options = PlanApprovalOptions()
			}
			for i := len(t.Items) - 1; i >= 0; i-- {
				if t.Items[i].Kind != ItemPlan {
					continue
				}
				t.Items[i].Options = defaultOptions(ev.Options)
				t.Items[i].ApprovalKind = "plan"
				t.Items[i].PlanStatus = PlanPending
				t.Items[i].PlanContext = ev.PlanContext
				t.Items[i].PlanWhatNotToDo = ev.PlanWhatNotToDo
				t.Items[i].PlanVerification = ev.PlanVerification
				t.Awaiting = true
				t.ApprovalIdx = i
				t.ApprovalCursor = 0
				t.Status = "Waiting for plan approval…"
				return
			}
		}
		content := "Approve " + firstNonEmpty(ev.ToolName, "tool") + "?"
		switch ev.ApprovalKind {
		case "folder":
			content = "Allow " + firstNonEmpty(ev.ToolName, "tool") + " to access files outside the project?"
		case "tool":
			content = "Authorize " + firstNonEmpty(ev.ToolName, "tool") + "?"
		}
		t.Items = append(t.Items, Item{
			Kind:             ItemApproval,
			ToolName:         ev.ToolName,
			Args:             ev.Args,
			Options:          defaultOptions(ev.Options),
			ApprovalKind:     ev.ApprovalKind,
			Paths:            ev.Paths,
			PlanContext:      ev.PlanContext,
			PlanWhatNotToDo:  ev.PlanWhatNotToDo,
			PlanVerification: ev.PlanVerification,
			Content:          content,
		})
		// Only activate this approval if no other approval is already pending.
		// When multiple approvals arrive in the same turn (e.g., edit_file auth
		// followed by announce_plan approval), the first must be resolved before
		// the next becomes active — otherwise the later one overwrites the
		// overlay and the earlier one is orphaned/auto-denied.
		if !t.Awaiting {
			t.ApprovalIdx = len(t.Items) - 1
			t.ApprovalCursor = 0
		}
		t.Awaiting = true
		t.Status = "Waiting for approval…"
	case KindNetworkDenial:
		t.Awaiting = true
		t.Items = append(t.Items, Item{
			Kind:           ItemNetworkDenial,
			Content:        "Network access blocked",
			NetworkDenials: ev.NetworkDenials,
			SandboxName:    ev.SandboxName,
			SessionID:      ev.SessionID,
		})
		t.ApprovalIdx = len(t.Items) - 1
		t.Status = "Waiting for network authorization…"
	case KindAutoApproved:
		// Soft process note — status only, no extra transcript clutter.
		t.Status = "Auto-approved " + firstNonEmpty(ev.ToolName, "tool")
	case KindReportMarker:
		t.markArtifactReport(ev)
	case KindArtifact:
		artifact := Artifact{}
		if ev.Artifact != nil {
			artifact = *ev.Artifact
		}
		if artifact.Path == "" {
			artifact.Path = ev.Text
		}
		if artifact.Path == "" && ev.Meta != nil {
			if p, ok := ev.Meta["path"].(string); ok {
				artifact.Path = p
			}
		}
		if artifact.ToolName == "" && ev.Meta != nil {
			if tool, ok := ev.Meta["tool"].(string); ok {
				artifact.ToolName = tool
			}
		}
		if artifact.FileName == "" {
			artifact.FileName = artifactBaseName(artifact.Path)
		}
		if artifact.FileType == "" {
			artifact.FileType = artifactTypeFromPath(artifact.Path)
		}
		if artifact.Path == "" {
			return
		}
		t.appendArtifact(artifact)
	case KindUsage:
		t.addUsage(ev.Usage)
	case KindError:
		t.Items = append(t.Items, Item{Kind: ItemError, Content: ev.Text})
		t.Streaming = false
		t.Status = ""
		t.finalizeProvisionalAgents()
	case KindErrorInfo:
		msg := ev.ErrorTitle
		if ev.ErrorReason != "" {
			if msg != "" {
				msg += ": "
			}
			msg += ev.ErrorReason
		}
		if msg == "" {
			msg = ev.Text
		}
		t.Items = append(t.Items, Item{Kind: ItemError, Content: msg})
		t.Streaming = false
		t.Status = ""
		t.finalizeProvisionalAgents()
	case KindSystem:
		t.Items = append(t.Items, Item{Kind: ItemSystem, Content: ev.Text})
	case KindCompaction:
		content := compactionContent(ev.Compaction)
		t.Items = append(t.Items, Item{Kind: ItemCompaction, Content: content, Compaction: ev.Compaction})
	case KindSubagent:
		name := firstNonEmpty(ev.ToolName, ev.Text)
		if ev.ToolName != "" {
			t.Status = "Subagent: " + ev.ToolName
		} else {
			t.Status = "↳ " + name
		}
	case KindDelegation:
		t.applyDelegation(ev)
	case KindModelChanged:
		if ev.Provider != "" {
			t.Provider = ev.Provider
		}
		if ev.Model != "" {
			t.Model = ev.Model
		}
	case KindRoutingInfo:
		t.LastRoutingModel = ev.RoutingModel
		t.LastRoutingIsStrong = ev.RoutingIsStrong
		t.RoutingStrongPct = ev.RoutingStrongPct
		t.RoutingWeakPct = ev.RoutingWeakPct
		t.RoutingTotal = ev.RoutingTotal
		t.RoutingStrongName = ev.RoutingStrongName
		t.RoutingWeakName = ev.RoutingWeakName
		t.RoutingMediumName = ev.RoutingMediumName
		t.RoutingMediumPct = ev.RoutingMediumPct
		t.LastRoutingTier = ev.RoutingTier
		t.RoutingCostSavingsPct = ev.RoutingCostSavingsPct
		t.stampCurrentCall(ev)
	case KindDone:
		t.Streaming = false
		t.Status = ""
		t.DelegationActive = false
		t.Delegation = nil
		t.delegationItemIdx = -1
		t.finalizeRunningSteps()
		// Promote sticky provisional agent text to the final response.
		t.finalizeProvisionalAgents()
		// Capture routing summary if the done event carries one.
		if ev.RoutingSummary != "" {
			t.RoutingSummary = ev.RoutingSummary
		}
	}
}

// copyLastRouting copies the current turn's routing decision onto an item so
// newly created agent bubbles and tool folds show the Auto-mode badge as soon
// as they appear (routing_info may have arrived before any text or tools).
func (t *Transcript) copyLastRouting(it *Item) {
	if it == nil {
		return
	}
	if t.LastRoutingModel == "" && t.LastRoutingTier == "" {
		return
	}
	it.RoutingModel = t.LastRoutingModel
	it.RoutingIsStrong = t.LastRoutingIsStrong
	it.RoutingTier = t.LastRoutingTier
}

func stampItemRouting(it *Item, model string, isStrong bool, tier string) {
	if it == nil {
		return
	}
	it.RoutingModel = model
	it.RoutingIsStrong = isStrong
	it.RoutingTier = tier
}

func itemHasRouting(it Item) bool {
	return it.RoutingModel != "" || it.RoutingTier != ""
}

// stampCurrentCall attaches a routing_info decision to the items produced by
// the current LLM call without rewriting earlier calls in the same turn.
//
//   - If the last item is still the agent/plan bubble, always update it
//     (LinearThread may merge consecutive text-only calls into one bubble).
//   - Otherwise stamp unstamped trailing tool folds and an unstamped agent
//     immediately before them (text + tools from one response). Already-
//     stamped items belong to a prior call and are left alone.
func (t *Transcript) stampCurrentCall(ev Event) {
	n := len(t.Items)
	if n == 0 {
		return
	}
	last := &t.Items[n-1]
	if last.isBotPublication() {
		return
	}
	if last.Kind == ItemAgent || last.Kind == ItemPlan {
		stampItemRouting(last, ev.RoutingModel, ev.RoutingIsStrong, ev.RoutingTier)
		return
	}
	for i := n - 1; i >= 0; i-- {
		it := &t.Items[i]
		if it.isBotPublication() {
			return
		}
		switch it.Kind {
		case ItemUser:
			return
		case ItemActivity:
			if !itemHasRouting(*it) {
				stampItemRouting(it, ev.RoutingModel, ev.RoutingIsStrong, ev.RoutingTier)
			}
		case ItemAgent, ItemPlan:
			if !itemHasRouting(*it) {
				stampItemRouting(it, ev.RoutingModel, ev.RoutingIsStrong, ev.RoutingTier)
			}
			return
		}
	}
}

// applyLoadedRouting stamps (or clears) routing on the most recent matching
// item after a history entry is replayed. Clearing prevents LastRouting
// inherit from leaking a previous call's badge onto an unstamped entry.
func (t *Transcript) applyLoadedRouting(e HistoryMsg, kinds ...ItemKind) {
	for i := len(t.Items) - 1; i >= 0; i-- {
		k := t.Items[i].Kind
		if k == ItemUser {
			return
		}
		match := false
		for _, want := range kinds {
			if k == want {
				match = true
				break
			}
		}
		if !match {
			continue
		}
		if e.RoutingTier != "" || e.RoutingModel != "" {
			stampItemRouting(&t.Items[i], e.RoutingModel, e.RoutingIsStrong, e.RoutingTier)
			t.LastRoutingTier = e.RoutingTier
			t.LastRoutingModel = e.RoutingModel
			t.LastRoutingIsStrong = e.RoutingIsStrong
		} else if t.Items[i].Content == e.Text {
			// Brand-new bubble with no persisted tier: drop LastRouting inherit.
			// If this entry was merged into an earlier bubble (LinearThread
			// consecutive agent text), leave that bubble's stamp alone.
			stampItemRouting(&t.Items[i], "", false, "")
		}
		return
	}
}

// applyDelegation handles KindDelegation events to maintain both the inline
// ItemDelegation transcript block and the Transcript-level status fields.
func (t *Transcript) applyDelegation(ev Event) {
	defer t.refreshDelegationSummary()
	switch ev.DelegationType {
	case "start":
		now := time.Now()
		tasks := make([]DelegationTaskState, len(ev.DelegationTasks))
		for i, task := range ev.DelegationTasks {
			tasks[i] = DelegationTaskState{
				Name:    task.Name,
				BatchID: firstNonEmpty(task.BatchID, ev.DelegationBatchID), TaskID: task.TaskID, ChildSessionID: task.ChildSessionID,
				Description: task.Description,
				Status:      "queued",
				StartedAt:   now,
				Attempt:     max(1, task.Attempt),
			}
		}
		// Insert the inline item into the transcript thread.
		t.Items = append(t.Items, Item{
			Kind:            ItemDelegation,
			DelegationTasks: tasks,
		})
		t.delegationItemIdx = len(t.Items) - 1
		// Summary is derived from all inline batches below.
		t.Status = "Delegating tasks…"
	case "task_start", "task_state", "task_retry", "evaluating":
		t.updateDelegationTask(ev, func(task *DelegationTaskState) {
			if task.StartedAt.IsZero() {
				task.StartedAt = time.Now()
			}
			if ev.DelegationStatus != "" {
				task.Status = ev.DelegationStatus
			} else if ev.DelegationType == "task_start" {
				task.Status = "running"
			} else if ev.DelegationType == "task_retry" {
				task.Status = "retrying"
			}
			if ev.DelegationDuration != "" {
				task.Duration = ev.DelegationDuration
			}
			if ev.DelegationLastActivity != "" {
				task.LastActivity = ev.DelegationLastActivity
			}
			if ev.DelegationError != "" {
				task.Error = ev.DelegationError
			}
			if ev.DelegationAttempt > 0 {
				task.Attempt = ev.DelegationAttempt
			}
			task.NoActivity = ev.DelegationNoActivity
		})
	case "task_complete":
		t.updateDelegationTask(ev, func(task *DelegationTaskState) {
			task.Status = "complete"
			task.Duration = ev.DelegationDuration
			task.LastActivity = ev.DelegationLastActivity
			if ev.DelegationAttempt > 0 {
				task.Attempt = ev.DelegationAttempt
			}
			task.Error = ""
			task.NoActivity = false
		})
	case "task_failed":
		t.updateDelegationTask(ev, func(task *DelegationTaskState) {
			task.Status = "failed"
			task.Duration = ev.DelegationDuration
			task.LastActivity = ev.DelegationLastActivity
			task.Error = ev.DelegationError
			if ev.DelegationAttempt > 0 {
				task.Attempt = ev.DelegationAttempt
			}
			task.NoActivity = ev.DelegationNoActivity
		})
	case "task_tool_call":
		t.updateDelegationTask(ev, func(task *DelegationTaskState) {
			task.Activity = append(task.Activity, DelegationActivity{
				CallID: ev.DelegationCallID, Sequence: ev.DelegationSequence,
				Type: "tool_call", ToolName: ev.DelegationToolName, Args: ev.DelegationToolArgs,
			})
		})
	case "task_tool_result":
		t.updateDelegationTask(ev, func(task *DelegationTaskState) {
			task.Activity = append(task.Activity, DelegationActivity{
				CallID: ev.DelegationCallID, Sequence: ev.DelegationSequence,
				Type: "tool_result", ToolName: ev.DelegationToolName, Result: ev.DelegationToolResult,
			})
		})
	case "task_text":
		t.updateDelegationTask(ev, func(task *DelegationTaskState) {
			task.Activity = append(task.Activity, DelegationActivity{
				CallID: ev.DelegationCallID, Sequence: ev.DelegationSequence,
				Type: "text", Text: ev.DelegationText,
			})
		})
	case "done":
		for i := range t.Items {
			for j := range t.Items[i].DelegationTasks {
				task := &t.Items[i].DelegationTasks[j]
				if ev.DelegationBatchID != "" && task.BatchID != ev.DelegationBatchID {
					continue
				}
				if delegationPending(task.Status) {
					task.Status = "interrupted"
				}
			}
		}
	}
}

func delegationPending(status string) bool {
	switch status {
	case "complete", "success", "failed", "cancelled", "interrupted":
		return false
	default:
		return true
	}
}

// refreshDelegationSummary derives the status bar from all batches and their latest attempts.
func (t *Transcript) refreshDelegationSummary() {
	t.Delegation = nil
	t.DelegationActive = false
	for _, item := range t.Items {
		latest := make(map[string]int)
		for _, task := range item.DelegationTasks {
			key := task.TaskID
			if key == "" {
				key = task.Name
			}
			if idx, ok := latest[key]; ok {
				if task.Attempt >= t.Delegation[idx].Attempt {
					t.Delegation[idx] = task
				}
			} else {
				latest[key] = len(t.Delegation)
				t.Delegation = append(t.Delegation, task)
			}
		}
	}
	for _, task := range t.Delegation {
		if delegationPending(task.Status) {
			t.DelegationActive = true
		}
	}
}

// updateDelegationTask targets an immutable batch/task/attempt. Legacy name-only
// events are accepted only when they identify one row unambiguously.
func (t *Transcript) updateDelegationTask(ev Event, fn func(*DelegationTaskState)) {
	itemIdx, taskIdx := -1, -1
	for i := range t.Items {
		if t.Items[i].Kind != ItemDelegation {
			continue
		}
		for j := range t.Items[i].DelegationTasks {
			task := &t.Items[i].DelegationTasks[j]
			if ev.DelegationBatchID != "" && task.BatchID != ev.DelegationBatchID {
				continue
			}
			if ev.DelegationTaskID != "" {
				if task.TaskID != ev.DelegationTaskID {
					continue
				}
			} else if task.Name != ev.DelegationTaskName {
				continue
			}
			if ev.DelegationTaskID != "" && ev.DelegationAttempt > 0 && task.Attempt != ev.DelegationAttempt {
				continue
			}
			if itemIdx >= 0 {
				return
			}
			itemIdx, taskIdx = i, j
		}
	}
	// A retry adds an attempt rather than overwriting the earlier attempt's log.
	if itemIdx < 0 && ev.DelegationTaskID != "" && ev.DelegationAttempt > 0 {
		for i := range t.Items {
			for j := range t.Items[i].DelegationTasks {
				old := t.Items[i].DelegationTasks[j]
				if old.BatchID == ev.DelegationBatchID && old.TaskID == ev.DelegationTaskID {
					old.Attempt = ev.DelegationAttempt
					old.Activity = nil
					old.Sequence = 0
					old.ChildSessionID = ""
					old.Status = "queued"
					old.StartedAt = time.Time{}
					old.Duration, old.Error, old.LastActivity = "", "", ""
					old.NoActivity = false
					t.Items[i].DelegationTasks = append(t.Items[i].DelegationTasks, old)
					itemIdx, taskIdx = i, len(t.Items[i].DelegationTasks)-1
					break
				}
			}
			if itemIdx >= 0 {
				break
			}
		}
	}
	if itemIdx < 0 {
		return
	}
	task := &t.Items[itemIdx].DelegationTasks[taskIdx]
	if ev.DelegationSequence > 0 && ev.DelegationSequence <= task.Sequence {
		return
	}
	if ev.DelegationChildSessionID != "" {
		task.ChildSessionID = ev.DelegationChildSessionID
	}
	fn(task)
	if ev.DelegationSequence > 0 {
		task.Sequence = ev.DelegationSequence
	}
}

func (t *Transcript) addUsage(usage *Usage) {
	if usage == nil {
		return
	}
	if t.LastUsage == nil {
		t.LastUsage = &Usage{}
	}
	// Estimated readings represent the full current context (not a per-call
	// delta), so accumulating them into cumulative usage would over-count.
	// They only update the context-occupancy figure below.
	if !usage.Estimated {
		t.LastUsage.Input += usage.Input
		t.LastUsage.Output += usage.Output
		t.LastUsage.Total += usage.Total
	}

	// Context occupancy figure.
	ctx := usage.Total
	if ctx == 0 {
		ctx = usage.Input + usage.Output
	}
	if usage.Estimated {
		// Estimated readings are authoritative snapshots of the *whole current
		// context* (e.g. computed after compaction). They must be able to move
		// the figure DOWN — otherwise a compaction that shrinks the context
		// would never be reflected in the header. Take the latest non-zero
		// estimate as-is.
		if ctx > 0 {
			t.ContextTokens = ctx
		}
	} else if ctx > t.ContextTokens {
		// Provider per-call usage: the prompt grows across a multi-call tool
		// loop, so the largest reading reflects current fill. Tracking the max
		// avoids brief zero-usage events resetting the displayed value.
		t.ContextTokens = ctx
	}
}

// turnStart returns the index of the first item in the current soft run
// (after the last hard-break item). Hard breaks: user, error, approval, network denial, artifact, system, plan.
// File diffs stay inside the soft turn (do not hard-break).
func (t *Transcript) turnStart() int {
	for i := len(t.Items) - 1; i >= 0; i-- {
		if t.Items[i].isBotPublication() {
			return i + 1
		}
		switch t.Items[i].Kind {
		case ItemUser, ItemError, ItemApproval, ItemNetworkDenial, ItemArtifact, ItemSystem, ItemPlan, ItemCompaction:
			return i + 1
		}
	}
	return 0
}

func (t *Transcript) lastAgentInTurn() int {
	start := t.turnStart()
	for i := len(t.Items) - 1; i >= start; i-- {
		if t.Items[i].Kind == ItemAgent {
			return i
		}
	}
	return -1
}

func (t *Transcript) lastActivityInTurn() int {
	start := t.turnStart()
	for i := len(t.Items) - 1; i >= start; i-- {
		if t.Items[i].Kind == ItemActivity {
			return i
		}
	}
	return -1
}

func (t *Transcript) hasRunningTools() bool {
	for i := t.turnStart(); i < len(t.Items); i++ {
		if t.Items[i].Kind != ItemActivity {
			continue
		}
		for _, s := range t.Items[i].Steps {
			if s.Status == "running" {
				return true
			}
		}
	}
	return false
}

// isPlanContent returns true if content looks like a rendered PLAN.md document.
func isPlanContent(content string) bool {
	return strings.HasPrefix(content, "# Execution Plan\n") ||
		strings.HasPrefix(content, "# Execution Plan\r\n")
}

// appendAgentText implements Studio sticky-agent:
// one agent bubble per tool run; text after tools replaces prior interstitial content;
// remains Provisional (rendered as Thinking) until KindDone.
func (t *Transcript) appendAgentText(text string) {
	if text == "" {
		return
	}
	t.Status = "Thinking…"

	// Linear thread (code mode): each run of agent text is its own permanent
	// message. Append only while the same message is still streaming (the agent
	// bubble is the very last item); once a tool fold or anything else follows,
	// start a NEW message so the thread reads message → tools → message → tools
	// chronologically. Never provisional, never reordered below tools.
	if t.LinearThread {
		t.nextTextReplaces = false
		// Snapshot-backed plans are complete structured records, not text
		// streams. Following prose must remain a separate answer.
		if n := len(t.Items); n > 0 && !t.Items[n-1].isBotPublication() && (t.Items[n-1].Kind == ItemAgent || (t.Items[n-1].Kind == ItemPlan && t.Items[n-1].PlanSnapshot == nil)) {
			// If the new text is a plan document but the last item is plain
			// agent text, start a fresh ItemPlan instead of appending. The plan
			// is a distinct visual block, not a continuation of prior prose.
			// Without this, intermittent LLM preamble ("I'll announce the plan…")
			// causes the plan to be buried inside an ItemAgent whose accumulated
			// content no longer starts with "# Execution Plan\n".
			if t.Items[n-1].Kind == ItemAgent && isPlanContent(text) {
				plan := Item{Kind: ItemPlan, Content: text}
				t.copyLastRouting(&plan)
				t.Items = append(t.Items, plan)
				return
			}
			t.Items[n-1].Content += text
			// Promote to ItemPlan if the accumulated content is a plan document.
			if t.Items[n-1].Kind == ItemAgent && isPlanContent(t.Items[n-1].Content) {
				t.Items[n-1].Kind = ItemPlan
			}
			t.copyLastRouting(&t.Items[n-1])
			return
		}
		kind := ItemAgent
		if isPlanContent(text) {
			kind = ItemPlan
		}
		item := Item{Kind: kind, Content: text}
		t.copyLastRouting(&item)
		t.Items = append(t.Items, item)
		return
	}

	replace := t.nextTextReplaces
	t.nextTextReplaces = false

	// Sticky agent already at end (common after tools reordered layout).
	if n := len(t.Items); n > 0 && !t.Items[n-1].isBotPublication() && t.Items[n-1].Kind == ItemAgent {
		if replace {
			t.Items[n-1].Content = text
		} else {
			t.Items[n-1].Content += text
		}
		t.Items[n-1].Provisional = true
		t.copyLastRouting(&t.Items[n-1])
		t.ensureAgentAfterActivity()
		return
	}

	// Sticky agent earlier in the turn (tools after agent not yet reordered).
	if idx := t.lastAgentInTurn(); idx >= 0 {
		if replace {
			t.Items[idx].Content = text
		} else {
			t.Items[idx].Content += text
		}
		t.Items[idx].Provisional = true
		t.copyLastRouting(&t.Items[idx])
		t.ensureAgentAfterActivity()
		return
	}

	// First agent text in this turn.
	item := Item{
		Kind:        ItemAgent,
		Content:     text,
		Provisional: true,
	}
	t.copyLastRouting(&item)
	t.Items = append(t.Items, item)
	t.ensureAgentAfterActivity()
}

// ensureAgentAfterActivity keeps layout: … → activity → file_diff(s) → sticky agent.
func (t *Transcript) ensureAgentAfterActivity() {
	agentIdx := t.lastAgentInTurn()
	actIdx := t.lastActivityInTurn()
	if agentIdx < 0 || actIdx < 0 {
		return
	}
	// Target: immediately after the last file_diff in the turn, else after activity.
	insertAt := actIdx + 1
	start := t.turnStart()
	for i := start; i < len(t.Items); i++ {
		if t.Items[i].Kind == ItemFileDiff {
			insertAt = i + 1
		}
	}
	if agentIdx >= insertAt {
		// Agent is already after activity / file diffs (or is the insert point).
		// If agentIdx == insertAt-1 only when insertAt points past agent wrongly —
		// require agent strictly after the last non-agent tool surface.
		if agentIdx > actIdx {
			// Still may sit between activity and a later file_diff; fix if any
			// file_diff is after the agent.
			for i := agentIdx + 1; i < len(t.Items); i++ {
				if t.Items[i].Kind == ItemFileDiff || t.Items[i].Kind == ItemActivity {
					goto move
				}
			}
			return
		}
	}
move:
	// Move agent after activity and any file diffs.
	agent := t.Items[agentIdx]
	t.Items = append(t.Items[:agentIdx], t.Items[agentIdx+1:]...)
	// Recompute insert after removal.
	insertAt = 0
	actIdx = t.lastActivityInTurn()
	if actIdx >= 0 {
		insertAt = actIdx + 1
	}
	start = t.turnStart()
	for i := start; i < len(t.Items); i++ {
		if t.Items[i].Kind == ItemFileDiff {
			insertAt = i + 1
		}
	}
	if insertAt > len(t.Items) {
		insertAt = len(t.Items)
	}
	t.Items = append(t.Items[:insertAt], append([]Item{agent}, t.Items[insertAt:]...)...)
}

func (t *Transcript) markArtifactReport(ev Event) {
	path := ev.Text
	if path == "" && ev.Artifact != nil {
		path = ev.Artifact.Path
	}
	if path == "" && ev.Meta != nil {
		if p, ok := ev.Meta["path"].(string); ok {
			path = p
		}
	}
	if path == "" {
		return
	}
	title := ""
	if ev.Artifact != nil {
		title = ev.Artifact.ReportTitle
	}
	if title == "" && ev.Meta != nil {
		if s, ok := ev.Meta["title"].(string); ok {
			title = s
		}
	}
	for i := range t.Items {
		if t.Items[i].Kind != ItemArtifact {
			continue
		}
		changed := false
		for j := range t.Items[i].Artifacts {
			if filepath.Clean(t.Items[i].Artifacts[j].Path) != filepath.Clean(path) {
				continue
			}
			t.Items[i].Artifacts[j].IsReport = true
			if title != "" {
				t.Items[i].Artifacts[j].ReportTitle = title
			}
			changed = true
		}
		if changed {
			t.Items[i].Content = artifactListContent(t.Items[i].Artifacts)
		}
	}
}

func (t *Transcript) appendArtifact(artifact Artifact) {
	if artifact.Path == "" {
		return
	}
	// Consecutive artifact events in the same turn render as one file list.
	if n := len(t.Items); n > 0 && t.Items[n-1].Kind == ItemArtifact {
		for _, existing := range t.Items[n-1].Artifacts {
			if existing.Path == artifact.Path {
				return
			}
		}
		t.Items[n-1].Artifacts = append(t.Items[n-1].Artifacts, artifact)
		t.Items[n-1].Path = t.Items[n-1].Artifacts[0].Path
		t.Items[n-1].Content = artifactListContent(t.Items[n-1].Artifacts)
		return
	}
	t.Items = append(t.Items, Item{
		Kind:      ItemArtifact,
		Path:      artifact.Path,
		Content:   artifactListContent([]Artifact{artifact}),
		Artifacts: []Artifact{artifact},
	})
}

func artifactListContent(artifacts []Artifact) string {
	paths := make([]string, 0, len(artifacts))
	for _, a := range artifacts {
		if a.Path != "" {
			paths = append(paths, a.Path)
		}
	}
	return strings.Join(paths, "\n")
}

// compactionContent renders a human-readable summary from CompactionInfo.
func compactionContent(info *CompactionInfo) string {
	if info == nil {
		return "📦 Context compacted."
	}
	if info.BeforeTokens > 0 && info.AfterTokens > 0 {
		s := "📦 Context compacted: " + formatTokens(info.BeforeTokens) + " → " + formatTokens(info.AfterTokens) + " tokens"
		if info.Strategy != "" {
			s += " (" + info.Strategy + ")"
		}
		if info.MessageCount > 0 {
			s += ". " + fmt.Sprintf("%d", info.MessageCount) + " messages summarized."
		}
		return s
	}
	if info.SummaryPreview != "" {
		return "📦 " + info.SummaryPreview
	}
	return "📦 Context compacted."
}

func formatTokens(n int) string {
	if n >= 1000 {
		return fmt.Sprintf("%dk", n/1000)
	}
	return fmt.Sprintf("%d", n)
}

func artifactBaseName(path string) string {
	base := filepath.Base(path)
	if base == "." || base == string(filepath.Separator) {
		return path
	}
	return base
}

func artifactTypeFromPath(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".md", ".markdown", ".mdown", ".mkd":
		return "Markdown"
	case ".go":
		return "Go"
	case ".js", ".jsx":
		return "JavaScript"
	case ".ts", ".tsx":
		return "TypeScript"
	case ".py":
		return "Python"
	case ".json":
		return "JSON"
	case ".yaml", ".yml":
		return "YAML"
	case ".html", ".htm":
		return "HTML"
	case ".css":
		return "CSS"
	case ".txt", ".log":
		return "Text"
	default:
		return "File"
	}
}

func (t *Transcript) appendToolCall(ev Event) {
	step := ToolStep{
		Name:   ev.ToolName,
		ID:     ev.ToolID,
		Args:   ev.Args,
		Status: "running",
	}

	// Linear thread (code mode): tools group into a fold, but a message between
	// tool groups breaks the group — so a fold is reusable only when it is the
	// last item in the turn (nothing, not even an agent message, after it). New
	// folds append chronologically at the end; no reordering below the agent.
	if t.LinearThread {
		if actIdx := t.trailingActivityInTurn(); actIdx >= 0 {
			t.Items[actIdx].Steps = append(t.Items[actIdx].Steps, step)
			t.Items[actIdx].Summary = summarizeSteps(t.Items[actIdx].Steps)
			t.copyLastRouting(&t.Items[actIdx])
			return
		}
		act := Item{
			Kind:    ItemActivity,
			Steps:   []ToolStep{step},
			Summary: summarizeSteps([]ToolStep{step}),
		}
		t.copyLastRouting(&act)
		t.Items = append(t.Items, act)
		return
	}

	t.nextTextReplaces = true

	// Reuse the current activity fold only when no file diff has been emitted
	// after it. Once a diff is shown, later tools must start a NEW fold so they
	// render chronologically *after* the diff — not merged back into the fold
	// that sits above it. Layout becomes: activity → file_diff → activity → …
	if actIdx := t.reusableActivityInTurn(); actIdx >= 0 {
		t.Items[actIdx].Steps = append(t.Items[actIdx].Steps, step)
		t.Items[actIdx].Summary = summarizeSteps(t.Items[actIdx].Steps)
		t.copyLastRouting(&t.Items[actIdx])
		t.ensureAgentAfterActivity()
		return
	}

	act := Item{
		Kind:    ItemActivity,
		Steps:   []ToolStep{step},
		Summary: summarizeSteps([]ToolStep{step}),
	}
	t.copyLastRouting(&act)
	// Insert the new fold after the last tool surface (file diff / activity) in
	// the turn, but before a trailing sticky agent so the agent stays last.
	insertAt := t.newActivityInsertIndex()
	if insertAt >= len(t.Items) {
		t.Items = append(t.Items, act)
	} else {
		t.Items = append(t.Items[:insertAt], append([]Item{act}, t.Items[insertAt:]...)...)
	}
	t.ensureAgentAfterActivity()
}

// trailingActivityInTurn returns the index of the current turn's activity fold
// only when it is the very last item in the turn — i.e. tools are still running
// consecutively with nothing (no agent message, file diff, or other surface)
// after them. Used by linear-thread mode so a message between tool groups
// breaks the group and forces a fresh fold.
func (t *Transcript) trailingActivityInTurn() int {
	if n := len(t.Items); n > 0 && t.Items[n-1].Kind == ItemActivity {
		if n-1 >= t.turnStart() {
			return n - 1
		}
	}
	return -1
}

// reusableActivityInTurn returns the index of the current turn's last activity
// fold, but only when no ItemFileDiff appears after it. When a diff follows the
// last fold, -1 is returned so a fresh fold is started (keeping tools that run
// after a code change visually below that change).
func (t *Transcript) reusableActivityInTurn() int {
	start := t.turnStart()
	actIdx := -1
	diffAfterLastAct := false
	for i := start; i < len(t.Items); i++ {
		switch t.Items[i].Kind {
		case ItemActivity:
			actIdx = i
			// A fresh fold — any earlier diff is irrelevant now.
			diffAfterLastAct = false
		case ItemFileDiff:
			if actIdx >= 0 {
				diffAfterLastAct = true
			}
		}
	}
	if actIdx >= 0 && !diffAfterLastAct {
		return actIdx
	}
	return -1
}

// newActivityInsertIndex returns where a freshly started activity fold should be
// inserted: after the last tool surface (file diff or activity) in the turn,
// otherwise before a trailing sticky agent, otherwise at the end.
func (t *Transcript) newActivityInsertIndex() int {
	start := t.turnStart()
	lastSurface := -1
	agentIdx := -1
	for i := start; i < len(t.Items); i++ {
		switch t.Items[i].Kind {
		case ItemFileDiff, ItemActivity:
			lastSurface = i
		case ItemAgent:
			agentIdx = i
		}
	}
	if lastSurface >= 0 {
		return lastSurface + 1
	}
	if agentIdx >= 0 {
		return agentIdx
	}
	return len(t.Items)
}

func (t *Transcript) appendToolResult(ev Event) {
	if !t.LinearThread {
		t.nextTextReplaces = true
	}
	// Find matching running step in current turn activity (by ID, then name FIFO).
	start := t.turnStart()
	for i := len(t.Items) - 1; i >= start; i-- {
		if t.Items[i].Kind != ItemActivity {
			continue
		}
		steps := t.Items[i].Steps
		for j := range steps {
			if steps[j].Status != "running" {
				continue
			}
			if ev.ToolID != "" && steps[j].ID != "" && steps[j].ID != ev.ToolID {
				continue
			}
			if ev.ToolName != "" && steps[j].Name != "" && steps[j].Name != ev.ToolName {
				continue
			}
			steps[j].Result = ev.Result
			steps[j].Status = "complete"
			if isResultError(ev.Result) {
				steps[j].Status = "error"
			}
			t.Items[i].Steps = steps
			t.Items[i].Summary = summarizeSteps(steps)
			t.maybeAppendFileDiff(steps[j].Name, steps[j].Args, steps[j].Result, steps[j].Status)
			return
		}
	}
	// Orphan result — attach to the reusable turn activity or create one.
	status := "complete"
	if isResultError(ev.Result) {
		status = "error"
	}
	step := ToolStep{Name: ev.ToolName, ID: ev.ToolID, Args: ev.Args, Result: ev.Result, Status: status}
	if actIdx := t.reusableActivityInTurn(); actIdx >= 0 {
		t.Items[actIdx].Steps = append(t.Items[actIdx].Steps, step)
		t.Items[actIdx].Summary = summarizeSteps(t.Items[actIdx].Steps)
		t.copyLastRouting(&t.Items[actIdx])
		t.maybeAppendFileDiff(step.Name, step.Args, step.Result, step.Status)
		return
	}
	act := Item{
		Kind:    ItemActivity,
		Steps:   []ToolStep{step},
		Summary: summarizeSteps([]ToolStep{step}),
	}
	t.copyLastRouting(&act)
	insertAt := t.newActivityInsertIndex()
	if insertAt >= len(t.Items) {
		t.Items = append(t.Items, act)
	} else {
		t.Items = append(t.Items[:insertAt], append([]Item{act}, t.Items[insertAt:]...)...)
	}
	t.maybeAppendFileDiff(step.Name, step.Args, step.Result, step.Status)
}

// maybeAppendFileDiff promotes successful edit_file/write_file results to a
// main-thread ItemFileDiff (single-gutter editor view). Failed writes/edits never
// produce a main-thread diff — only results that include verification_context
// (set only after a successful apply) are shown.
func (t *Transcript) maybeAppendFileDiff(toolName string, args map[string]any, result any, status string) {
	name := strings.ToLower(strings.TrimSpace(toolName))
	if name != "edit_file" && name != "write_file" {
		return
	}
	if status == "error" || isResultError(result) {
		return
	}
	// verification_context is only present after a successful disk write/edit.
	// Do not fall back to args alone — that would show a diff for failed tools
	// that still carry old_string/new_string/content in the call args.
	vc := toolResultString(result, "verification_context")
	if vc == "" {
		return
	}
	// edit_file also sets success=true; respect an explicit false.
	if m, ok := result.(map[string]any); ok {
		if v, ok := m["success"].(bool); ok && !v {
			return
		}
	}
	path := pathFromToolArgs(args)
	if path == "" {
		path = toolResultString(result, "path")
	}
	item := Item{
		Kind:             ItemFileDiff,
		Path:             path,
		ToolName:         name,
		Args:             args,
		DiffVerification: vc,
	}
	// Insert after the last file_diff in the turn, else after activity, else before agent.
	insertAt := t.fileDiffInsertIndex()
	if insertAt >= len(t.Items) {
		t.Items = append(t.Items, item)
		return
	}
	t.Items = append(t.Items[:insertAt], append([]Item{item}, t.Items[insertAt:]...)...)
}

// fileDiffInsertIndex returns where a new ItemFileDiff should land: immediately
// after the latest tool surface in the turn (whichever of the last activity fold
// or last file diff comes later), so diffs interleave chronologically with the
// activity folds that produced them. Falls back to before a trailing sticky
// agent, otherwise the end.
func (t *Transcript) fileDiffInsertIndex() int {
	start := t.turnStart()
	lastSurface := -1 // max(lastDiff, lastActivity)
	agentIdx := -1
	for i := start; i < len(t.Items); i++ {
		switch t.Items[i].Kind {
		case ItemFileDiff, ItemActivity:
			lastSurface = i
		case ItemAgent:
			agentIdx = i
		}
	}
	if lastSurface >= 0 {
		return lastSurface + 1
	}
	if agentIdx >= 0 {
		return agentIdx // insert before agent
	}
	return len(t.Items)
}

func pathFromToolArgs(args map[string]any) string {
	if args == nil {
		return ""
	}
	for _, k := range []string{"path", "file_path"} {
		if v, ok := args[k].(string); ok && strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func toolResultString(result any, key string) string {
	if result == nil {
		return ""
	}
	m, ok := result.(map[string]any)
	if !ok {
		return ""
	}
	s, _ := m[key].(string)
	return strings.TrimSpace(s)
}

func (t *Transcript) finalizeRunningSteps() {
	for i := range t.Items {
		if t.Items[i].Kind != ItemActivity {
			continue
		}
		for j := range t.Items[i].Steps {
			if t.Items[i].Steps[j].Status == "running" {
				t.Items[i].Steps[j].Status = "complete"
			}
		}
		t.Items[i].Summary = summarizeSteps(t.Items[i].Steps)
	}
}

func (t *Transcript) finalizeProvisionalAgents() {
	for i := range t.Items {
		if t.Items[i].Kind == ItemAgent {
			t.Items[i].Provisional = false
			// Promote finalized agent text to ItemPlan if it's a plan document.
			if isPlanContent(t.Items[i].Content) {
				t.Items[i].Kind = ItemPlan
			}
		}
	}
}

// ToggleExpand flips Expanded on the item at idx for kinds that support it
// (activity folds, long user bubbles).
func (t *Transcript) ToggleExpand(idx int) {
	if idx < 0 || idx >= len(t.Items) {
		return
	}
	switch t.Items[idx].Kind {
	case ItemActivity, ItemUser:
		t.Items[idx].Expanded = !t.Items[idx].Expanded
	}
}

// ToggleLastActivity expands/collapses the most recent activity item.
func (t *Transcript) ToggleLastActivity() {
	for i := len(t.Items) - 1; i >= 0; i-- {
		if t.Items[i].Kind == ItemActivity {
			t.Items[i].Expanded = !t.Items[i].Expanded
			return
		}
	}
}

// ToggleLastUser expands/collapses the most recent user bubble.
func (t *Transcript) ToggleLastUser() {
	for i := len(t.Items) - 1; i >= 0; i-- {
		if t.Items[i].Kind == ItemUser {
			t.Items[i].Expanded = !t.Items[i].Expanded
			return
		}
	}
}

// ResolvePlan updates the active plan in place, then advances any queued
// generic approval. The plan document remains in the transcript permanently.
func (t *Transcript) ResolvePlan(status PlanStatus) {
	idx := t.ApprovalIdx
	if idx < 0 || idx >= len(t.Items) || t.Items[idx].Kind != ItemPlan {
		return
	}
	t.Items[idx].PlanStatus = status
	t.ClearApproval()
}

// ClearApproval marks the current approval as resolved (caller sends the
// response). If another approval item was queued after the resolved one,
// it becomes the new active approval so the user sees it next.
func (t *Transcript) ClearApproval() {
	resolvedIdx := t.ApprovalIdx
	t.Awaiting = false
	t.ApprovalIdx = -1
	t.ApprovalCursor = 0

	// Check for a queued approval after the one we just resolved.
	if resolvedIdx >= 0 {
		for i := resolvedIdx + 1; i < len(t.Items); i++ {
			if t.Items[i].Kind == ItemApproval || t.Items[i].Kind == ItemNetworkDenial ||
				(t.Items[i].Kind == ItemPlan && t.Items[i].PlanStatus == PlanPending) {
				t.Awaiting = true
				t.ApprovalIdx = i
				t.ApprovalCursor = 0
				t.Status = "Waiting for approval…"
				return
			}
		}
	}
}

// Reset clears transcript items and turn state (used for /new and session switch).
func (t *Transcript) Reset() {
	t.BotID = ""
	t.BotOperations = nil
	t.BotRunStates = nil
	t.Items = nil
	t.Title = ""
	t.Status = ""
	t.Streaming = false
	t.LastUsage = nil
	t.ContextTokens = 0
	t.Awaiting = false
	t.ApprovalIdx = -1
	t.ApprovalCursor = 0
	t.nextTextReplaces = false
	t.LastRoutingModel = ""
	t.LastRoutingIsStrong = false
	t.LastRoutingTier = ""
	t.RoutingStrongPct = 0
	t.RoutingWeakPct = 0
	t.RoutingMediumPct = 0
	t.RoutingTotal = 0
	t.RoutingStrongName = ""
	t.RoutingWeakName = ""
	t.RoutingMediumName = ""
	t.RoutingCostSavingsPct = 0
	t.RoutingSummary = ""
}

// HistoryMsg is a finalized transcript entry loaded when resuming a session.
type HistoryMsg struct {
	Delegation *Event
	Kind       string // user | agent | tool_call | tool_result | system | thinking | artifact
	Text       string
	ToolName   string
	ToolID     string
	Args       map[string]any
	Result     any
	Artifact   *Artifact
	// Plan fields are present when Kind is "plan".
	PlanStatus       PlanStatus
	Options          []string
	PlanContext      string
	PlanWhatNotToDo  string
	PlanVerification string
	// Routing fields for badge reconstruction on session reload.
	RoutingTier     string
	RoutingModel    string
	RoutingIsStrong bool
}

// LoadHistory applies session history using the same sticky-agent / tool-fold
// rules as live events, then freezes everything as non-provisional.
func (t *Transcript) LoadHistory(entries []HistoryMsg) {
	t.Reset()
	for _, e := range entries {
		if e.Delegation != nil {
			t.Apply(*e.Delegation)
			continue
		}
		switch e.Kind {
		case "user":
			t.Apply(NewUser(e.Text))
		case "agent":
			// Full historical agent messages replace sticky content within a
			// turn (Studio). In linear mode each historical agent message stays
			// its own bubble, matching the live thread on resume.
			if !t.LinearThread {
				t.nextTextReplaces = true
			}
			t.Apply(NewText(e.Text))
			// Stamp the persisted tier, or clear inherit from a previous
			// entry so unstamped historical bubbles do not pick up a badge.
			t.applyLoadedRouting(e, ItemAgent, ItemPlan)
		case "thinking":
			t.Apply(Event{Kind: KindThinking, Text: e.Text})
		case "system":
			t.Apply(NewSystem(e.Text))
		case "tool_call":
			t.Apply(NewToolCall(e.ToolName, e.ToolID, e.Args))
			// Explicit routing on the history entry wins; otherwise the
			// fold keeps whatever copyLastRouting inherited from Last*.
			if e.RoutingTier != "" || e.RoutingModel != "" {
				t.applyLoadedRouting(e, ItemActivity)
			}
		case "tool_result":
			t.Apply(NewToolResult(e.ToolName, e.ToolID, e.Result))
		case "plan":
			ev := NewPlan(e.Text, e.PlanStatus)
			ev.Options = e.Options
			ev.PlanContext = e.PlanContext
			ev.PlanWhatNotToDo = e.PlanWhatNotToDo
			ev.PlanVerification = e.PlanVerification
			t.Apply(ev)
		case "artifact":
			t.Apply(Event{Kind: KindArtifact, Text: e.Text, Artifact: e.Artifact})
		}
	}
	// Restored unfinished attempts are interrupted, not active workers.
	for i := range t.Items {
		for j := range t.Items[i].DelegationTasks {
			task := &t.Items[i].DelegationTasks[j]
			if delegationPending(task.Status) {
				task.Status = "interrupted"
			}
		}
	}
	t.refreshDelegationSummary()
	t.finalizeRunningSteps()
	t.finalizeProvisionalAgents()
	t.Streaming = false
	t.Status = ""
	t.nextTextReplaces = false
	// If the transcript ends with a pending plan approval that was never
	// resolved but events followed it (user messages, tool calls, agent
	// text), clear the stale awaiting state. There is no live backend
	// waiting for the response. A truly pending plan (last item, nothing
	// after it) is left alone so the user can resume the decision.
	if t.Awaiting && t.ApprovalIdx >= 0 {
		for i := t.ApprovalIdx + 1; i < len(t.Items); i++ {
			k := t.Items[i].Kind
			if k == ItemUser || k == ItemAgent || k == ItemActivity || k == ItemSystem {
				t.Awaiting = false
				t.ApprovalIdx = -1
				t.ApprovalCursor = 0
				break
			}
		}
	}
}

func summarizeSteps(steps []ToolStep) string {
	if len(steps) == 0 {
		return "Tools"
	}
	running := false
	names := make([]string, 0, len(steps))
	for _, s := range steps {
		if s.Status == "running" {
			running = true
		}
		if s.Name != "" {
			names = append(names, s.Name)
		}
	}
	if running && len(steps) == 1 {
		return "Running " + firstNonEmpty(steps[0].Name, "tool") + "…"
	}
	if len(names) == 1 {
		return names[0]
	}
	return strings.Join(uniquePreserve(names), ", ")
}

func uniquePreserve(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

func isResultError(result any) bool {
	if result == nil {
		return false
	}
	if s, ok := result.(string); ok {
		head := strings.ToLower(strings.TrimSpace(s))
		if len(head) > 300 {
			head = head[:300]
		}
		// Tool errors often surface as plain Go error strings, not "Error: …".
		return strings.HasPrefix(head, "error:") ||
			strings.HasPrefix(head, "error ") ||
			strings.Contains(head, "\nerror:") ||
			strings.HasPrefix(head, "failed ") ||
			strings.HasPrefix(head, "failed:") ||
			strings.Contains(head, "permission denied") ||
			strings.Contains(head, "access denied") ||
			strings.Contains(head, "not found") && strings.Contains(head, "failed")
	}
	if m, ok := result.(map[string]any); ok {
		if v, ok := m["success"].(bool); ok && !v {
			return true
		}
		if v, ok := m["ok"].(bool); ok && !v {
			return true
		}
		if e, ok := m["error"]; ok && e != nil && e != "" {
			return true
		}
	}
	return false
}

func defaultOptions(opts []string) []string {
	if len(opts) == 0 {
		return []string{"Yes", "No"}
	}
	return opts
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
