// Package sessionhost runs one local Code session behind a private Unix
// socket for the Astonish desktop app. It owns the turn runner (event log,
// subscribers, reattach, stop, pending approval) and is independent of the
// concrete agent: pkg/launcher plugs in the real local Code backend, tests
// plug in a scripted fake.
package sessionhost

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"
)

// Event is one raw Studio-shaped SSE payload: the event type and its JSON
// data, exactly as the agent produced it.
type Event struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

// Attachment is one file sent with a turn. Data is base64 (standard).
type Attachment struct {
	Filename string `json:"filename"`
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

// MaxAttachments bounds the attachments of one turn.
const MaxAttachments = 8

// TurnRequest is one user turn.
type TurnRequest struct {
	Message               string `json:"message"`
	GraphPlanMode         bool   `json:"graphPlanMode"`
	ApprovedPlanExecution bool   `json:"approvedPlanExecution"`
	AutoApprove           bool   `json:"autoApprove"`
	// Attachments are images pasted into the composer, sent to the model
	// with the message (like pasted images in astonish code).
	Attachments []Attachment `json:"attachments,omitempty"`
	// PendingApproval is the approval the previous run ended with, if any.
	// Set by the Host (never decoded from a client) so the agent can tell an
	// approval reply from a fresh message.
	PendingApproval *Approval `json:"-"`
}

// Info describes the hosted session.
type Info struct {
	SessionID  string `json:"sessionId"`
	WorkingDir string `json:"workingDir"`
	Branch     string `json:"branch"`
	Title      string `json:"title"`
	Provider   string `json:"provider"`
	Model      string `json:"model"`
	Configured bool   `json:"configured"`
	// Mode is the code mode (normal, plan, factory) whose model Provider and
	// Model report.
	Mode string `json:"mode"`
	// Modes holds the session's per-mode model pins. A mode without a pin
	// uses the normal pin.
	Modes map[string]ModelPinInfo `json:"modes,omitempty"`
	// Workspace is set when the session works in a managed workspace (an
	// isolated checkout on its own astonish/ws-* branch).
	Workspace *WorkspaceInfo `json:"workspace,omitempty"`
}

// ModelPinInfo is the model a session uses for one mode.
type ModelPinInfo struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

// WorkspaceInfo describes the managed workspace a session works in.
type WorkspaceInfo struct {
	ID           string `json:"id"`
	Path         string `json:"path"`
	Branch       string `json:"branch"`
	SourceBranch string `json:"sourceBranch"`
}

// ReintegrateStep is one step of bringing a workspace back into its source
// branch (the same steps as the TUI's /reintegrate).
type ReintegrateStep string

const (
	// ReintegratePrepare merges the source branch into the workspace and
	// reports conflicts or readiness.
	ReintegratePrepare ReintegrateStep = "prepare"
	// ReintegrateFinish squashes the workspace into the source branch.
	ReintegrateFinish ReintegrateStep = "finish"
	// ReintegrateStashPop restores stashed changes of the original checkout
	// after the user resolved restore conflicts.
	ReintegrateStashPop ReintegrateStep = "stash-pop"
)

// ReintegratePhase mirrors backend.ReintegrationPhase.
type ReintegratePhase string

// Reintegration is the state after a reintegration step.
type Reintegration struct {
	Phase           ReintegratePhase `json:"phase"`
	SourceBranch    string           `json:"sourceBranch"`
	WorkspaceBranch string           `json:"workspaceBranch"`
	SourceTip       string           `json:"sourceTip,omitempty"`
	Conflicts       []string         `json:"conflicts,omitempty"`
	TargetDirty     []string         `json:"targetDirty,omitempty"`
	CommitSHA       string           `json:"commitSha,omitempty"`
	Subject         string           `json:"subject,omitempty"`
	NeedsStash      bool             `json:"needsStash,omitempty"`
}

// Reintegrator is optionally implemented by an Agent whose session owns a
// managed workspace. The reintegrate route answers 501 without it.
type Reintegrator interface {
	Reintegrate(ctx context.Context, step ReintegrateStep, allowStash bool, expectedSourceTip string) (Reintegration, error)
}

// ErrReintegrateConflict wraps a reintegration error that reflects the state
// of the checkouts (wrong branch, workspace busy, no workspace) rather than a
// failure: the route answers 409 for it and 500 for anything else.
var ErrReintegrateConflict = errors.New("reintegration conflict")

// ErrReintegrateSourceMoved is returned by Reintegrate when the source
// branch advanced since the prepare step (prepare again).
var ErrReintegrateSourceMoved = errors.New("source_moved")

// Approval is the approval request a run is waiting on.
type Approval struct {
	Kind     string   `json:"kind,omitempty"`
	Tool     string   `json:"tool,omitempty"`
	Paths    []string `json:"paths,omitempty"`
	Options  []string `json:"options,omitempty"`
	SubAgent bool     `json:"subAgent,omitempty"`
}

// Agent is the session backend driven by the Host.
type Agent interface {
	// Turn runs one turn, emitting raw events until it returns.
	Turn(ctx context.Context, req TurnRequest, emit func(Event)) error
	// RespondSubAgent answers a sub-agent approval the running turn is
	// blocked on. It returns false when no sub-agent approval is pending.
	RespondSubAgent(choice string) bool
	// History returns the session transcript as a JSON array of StudioMessage.
	History(ctx context.Context) (json.RawMessage, error)
	Info() Info
	Close() error
}

// TitleSetter is optionally implemented by an Agent that can rename its
// session. The title route answers 501 when the agent does not implement it.
type TitleSetter interface {
	// SetTitle renames the session. It returns an error wrapping
	// ErrInvalidTitle when the title is empty or too long.
	SetTitle(ctx context.Context, title string) error
}

// ModelSetter is optionally implemented by an Agent that can switch the
// session's model between turns. The model route answers 501 without it.
type ModelSetter interface {
	// SetModel switches this session's model for mode (normal when empty)
	// to provider/model, reloading the shared config, and returns the
	// session info. It never changes the configured default model. It
	// wraps ErrModelUnavailable when the session cannot switch models.
	SetModel(ctx context.Context, mode, provider, model string) (Info, error)
}

// ModeSelector is optionally implemented by an Agent whose model depends on
// the code mode. SelectMode makes mode active (applying that mode's model)
// and returns the session info. The model/mode route answers 501 without it.
type ModeSelector interface {
	SelectMode(ctx context.Context, mode string) (Info, error)
}

// PendingRestorer is optionally implemented by an Agent whose session can
// be resumed while it waits for an approval answer. RestoredApproval returns
// that request (nil when none), so the Host treats the next message as the
// answer, exactly as if the approval had been asked in this process.
type PendingRestorer interface {
	RestoredApproval() *Approval
}

// HandoffSummarizer is optionally implemented by an Agent that can write a
// handoff summary of its session for an agent continuing on branch. The
// handoff-summary route answers 501 without it.
type HandoffSummarizer interface {
	// HandoffSummary returns a redacted markdown summary. It wraps
	// ErrNoModel when no model is configured and ErrNothingToSummarize when
	// the session has no conversation yet.
	HandoffSummary(ctx context.Context, branch string) (string, error)
}

// ErrNoModel is wrapped by HandoffSummary when no model is configured.
var ErrNoModel = errors.New("no_model")

// ErrNothingToSummarize is wrapped by HandoffSummary for an empty session.
var ErrNothingToSummarize = errors.New("empty")

// ErrModelUnavailable is wrapped by SetModel when the session cannot switch.
var ErrModelUnavailable = errors.New("unavailable")

// Code modes a session keeps a model for.
const (
	ModeNormal  = "normal"
	ModePlan    = "plan"
	ModeFactory = "factory"
)

// normalizeMode maps an empty mode to ModeNormal and reports whether mode is
// one of the known modes.
func normalizeMode(mode string) (string, bool) {
	switch m := strings.ToLower(strings.TrimSpace(mode)); m {
	case "":
		return ModeNormal, true
	case ModeNormal, ModePlan, ModeFactory:
		return m, true
	default:
		return "", false
	}
}

// PermissionScope is one session permission the app can change.
type PermissionScope string

const (
	PermissionAllFolders     PermissionScope = "all_folders"
	PermissionAllTools       PermissionScope = "all_tools"
	PermissionPlanFullAccess PermissionScope = "plan_full_access"
)

// Permissions is the session's current permission grants.
type Permissions struct {
	AllFolders     bool   `json:"allFolders"`
	AllTools       bool   `json:"allTools"`
	PlanFullAccess bool   `json:"planFullAccess"`
	CLIOverride    bool   `json:"cliOverride"`
	Source         string `json:"source"`
}

// PermissionsController is optionally implemented by an Agent whose session
// permissions can be viewed and changed. The routes answer 501 without it.
type PermissionsController interface {
	Permissions(ctx context.Context) (Permissions, error)
	// SetPermission grants or revokes scope. Plan full access can only be
	// revoked. It wraps ErrPermissionLocked while auto-approve overrides.
	SetPermission(ctx context.Context, scope PermissionScope, allow bool) (Permissions, error)
}

// ErrPermissionLocked is wrapped by SetPermission while auto-approve is on.
var ErrPermissionLocked = errors.New("locked")

// ErrInvalidTitle is wrapped by TitleSetter.SetTitle for a rejected title.
var ErrInvalidTitle = errors.New("invalid title")

// ErrBusy is returned by StartTurn while another turn is running (or an
// exclusive operation outlasts exclusiveWait).
var ErrBusy = errors.New("busy")

// subscriberBuffer bounds each subscriber channel. A subscriber that falls
// this far behind is dropped; the client reattaches and gets a replay.
const subscriberBuffer = 256

type run struct {
	id       int
	events   []Event
	done     bool
	doneData json.RawMessage // last agent-emitted done payload, held back
	cancel   context.CancelFunc
	finished chan struct{}
	subs     map[chan Event]struct{}
}

// Host runs turns for one Agent. All methods are safe for concurrent use.
type Host struct {
	agent Agent

	mu      sync.Mutex
	nextID  int
	run     *run
	pending *Approval
	// exclusive is set while an operation that must not overlap a turn
	// (reintegration, a model or mode switch, a handoff summary) runs.
	// exclusiveDone is closed when it ends; StartTurn waits for it.
	exclusive     bool
	exclusiveDone chan struct{}
}

// exclusiveWait bounds how long StartTurn waits for a short exclusive
// operation (a mode switch the app makes as a session opens) before it
// answers ErrBusy.
var exclusiveWait = 30 * time.Second

// RunExclusive runs fn while no turn runs and no turn can start: it fails
// with ErrBusy when a turn is running or another exclusive operation is in
// progress. A turn started meanwhile waits until fn returns (up to
// exclusiveWait) and then runs.
func (h *Host) RunExclusive(fn func() error) error {
	h.mu.Lock()
	if (h.run != nil && !h.run.done) || h.exclusive {
		h.mu.Unlock()
		return ErrBusy
	}
	h.exclusive = true
	done := make(chan struct{})
	h.exclusiveDone = done
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		h.exclusive = false
		h.exclusiveDone = nil
		h.mu.Unlock()
		close(done)
	}()
	return fn()
}

// waitExclusiveLocked waits, with h.mu held on entry and on return, until no
// exclusive operation runs. It returns false when one is still running after
// exclusiveWait. It does not watch the request context: a turn runs on its
// own context anyway (a client that disconnects reattaches to the run), and
// the wait is bounded. Another exclusive operation may start while a turn
// waits; the bound still applies.
func (h *Host) waitExclusiveLocked() bool {
	deadline := time.NewTimer(exclusiveWait)
	defer deadline.Stop()
	for h.exclusive {
		done := h.exclusiveDone
		h.mu.Unlock()
		select {
		case <-done:
			h.mu.Lock()
		case <-deadline.C:
			h.mu.Lock()
			return !h.exclusive
		}
	}
	return true
}

// NewHost returns a Host driving agent.
func NewHost(agent Agent) *Host {
	h := &Host{agent: agent}
	if pr, ok := agent.(PendingRestorer); ok {
		h.pending = pr.RestoredApproval()
	}
	return h
}

// Subscription is a view of one run: the events so far plus a live channel.
// C is nil when the run was already done at attach time. C is closed when the
// run ends or when the subscriber is dropped for falling behind.
type Subscription struct {
	RunID  int
	Replay []Event
	C      <-chan Event
	Done   bool

	h  *Host
	r  *run
	ch chan Event
}

// Close detaches the subscription. Safe to call more than once.
func (s *Subscription) Close() {
	if s == nil || s.h == nil || s.ch == nil {
		return
	}
	s.h.mu.Lock()
	defer s.h.mu.Unlock()
	if _, ok := s.r.subs[s.ch]; ok {
		delete(s.r.subs, s.ch)
		close(s.ch)
	}
}

// subscribeLocked attaches to r. Caller holds h.mu.
func (h *Host) subscribeLocked(r *run) *Subscription {
	sub := &Subscription{RunID: r.id, Replay: append([]Event(nil), r.events...), Done: r.done, h: h, r: r}
	if !r.done {
		ch := make(chan Event, subscriberBuffer)
		r.subs[ch] = struct{}{}
		sub.ch, sub.C = ch, ch
	}
	return sub
}

// StartTurn starts a new run, or — when a run is active and the message
// answers a pending sub-agent approval — resumes the active run. It returns a
// subscription to the run the caller should stream.
func (h *Host) StartTurn(req TurnRequest) (*Subscription, error) {
	h.mu.Lock()
	// A turn sent while a short exclusive operation runs (the app selects
	// the composer's mode as a new session opens) waits for it instead of
	// failing with busy.
	if !h.waitExclusiveLocked() {
		h.mu.Unlock()
		return nil, ErrBusy
	}
	if r := h.run; r != nil && !r.done {
		h.mu.Unlock()
		// Never call into the agent under h.mu: RespondSubAgent may block
		// briefly on the agent's own locks while it emits.
		if !h.agent.RespondSubAgent(req.Message) {
			return nil, ErrBusy
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.run != r || r.done {
			// The run ended between the check and the answer; nothing to attach.
			return h.subscribeLocked(r), nil
		}
		h.pending = nil
		data, _ := json.Marshal(map[string]any{"content": "Approval: " + req.Message})
		h.emitLocked(r, Event{Type: "system", Data: data})
		return h.subscribeLocked(r), nil
	}
	req.PendingApproval = h.pending
	h.pending = nil
	h.nextID++
	ctx, cancel := context.WithCancel(context.Background())
	r := &run{id: h.nextID, cancel: cancel, finished: make(chan struct{}), subs: map[chan Event]struct{}{}}
	h.run = r
	sub := h.subscribeLocked(r)
	h.mu.Unlock()

	go func() {
		defer cancel()
		err := h.agent.Turn(ctx, req, func(ev Event) { h.emit(r, ev) })
		h.finish(r, err)
	}()
	return sub, nil
}

// emit appends ev to r's log and fans it out to subscribers.
func (h *Host) emit(r *run, ev Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.emitLocked(r, ev)
}

func (h *Host) emitLocked(r *run, ev Event) {
	if r.done {
		return
	}
	if len(ev.Data) == 0 {
		ev.Data = json.RawMessage("{}")
	}
	if ev.Type == "done" {
		// Hold back agent-emitted done so the run ends with exactly one done,
		// after any trailing error.
		r.doneData = append(json.RawMessage(nil), ev.Data...)
		return
	}
	if ev.Type == "approval" && h.run == r {
		h.pending = decodeApproval(ev.Data)
	}
	h.broadcastLocked(r, ev)
}

func (h *Host) broadcastLocked(r *run, ev Event) {
	r.events = append(r.events, ev)
	for ch := range r.subs {
		select {
		case ch <- ev:
		default:
			// Slow subscriber: drop it; it reattaches for a replay.
			delete(r.subs, ch)
			close(ch)
		}
	}
}

// finish ends r: optional error, then exactly one done, then closes subscribers.
func (h *Host) finish(r *run, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r.done {
		return
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		data, _ := json.Marshal(map[string]any{"error": err.Error()})
		h.broadcastLocked(r, Event{Type: "error", Data: data})
	}
	done := r.doneData
	if len(done) == 0 {
		done = json.RawMessage(`{"done":true}`)
	}
	h.broadcastLocked(r, Event{Type: "done", Data: done})
	r.done = true
	for ch := range r.subs {
		delete(r.subs, ch)
		close(ch)
	}
	close(r.finished)
}

func decodeApproval(data json.RawMessage) *Approval {
	var raw struct {
		Kind     string   `json:"kind"`
		Tool     string   `json:"tool"`
		Name     string   `json:"name"`
		Paths    []string `json:"paths"`
		Options  []string `json:"options"`
		SubAgent bool     `json:"sub_agent"`
	}
	_ = json.Unmarshal(data, &raw)
	tool := raw.Tool
	if tool == "" {
		tool = raw.Name
	}
	return &Approval{Kind: raw.Kind, Tool: tool, Paths: raw.Paths, Options: raw.Options, SubAgent: raw.SubAgent}
}

// Attach subscribes to the current run. ok is false when no run exists.
func (h *Host) Attach() (sub *Subscription, ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.run == nil {
		return nil, false
	}
	return h.subscribeLocked(h.run), true
}

// Stop cancels the active run, if any. The run still ends with done.
func (h *Host) Stop() {
	h.mu.Lock()
	r := h.run
	h.mu.Unlock()
	if r != nil && !r.done {
		r.cancel()
	}
}

// Wait blocks until the active run (if any) has finished or timeout elapses.
// It reports whether no run remains active.
func (h *Host) Wait(timeout time.Duration) bool {
	h.mu.Lock()
	r := h.run
	h.mu.Unlock()
	if r == nil {
		return true
	}
	select {
	case <-r.finished:
		return true
	case <-time.After(timeout):
		return false
	}
}

// Running reports whether a turn is in progress.
func (h *Host) Running() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.run != nil && !h.run.done
}

// Pending returns the approval the session is waiting on, or nil.
func (h *Host) Pending() *Approval {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.pending == nil {
		return nil
	}
	cp := *h.pending
	return &cp
}
