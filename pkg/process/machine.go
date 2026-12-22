package process

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// RunVersion is the run record version written by this engine. Older
// records (the stage-list runs) decode as ErrLegacyRun.
const RunVersion = 2

// RunStatus is the lifecycle state of a run.
type RunStatus string

const (
	RunRunning     RunStatus = "running"
	RunWaitingUser RunStatus = "waiting_user"
	RunPaused      RunStatus = "paused"
	RunInterrupted RunStatus = "interrupted"
	RunFailed      RunStatus = "failed"
	RunDelivered   RunStatus = "delivered"
	RunCancelled   RunStatus = "cancelled"
)

// Terminal reports whether the run is over. A delivered run can still be
// reopened by a follow-up (Reopen).
func (s RunStatus) Terminal() bool {
	return s == RunFailed || s == RunDelivered || s == RunCancelled
}

// Open reports whether the Orchestrator may change the board: the run is
// being driven or waits for the user.
func (s RunStatus) Open() bool { return s == RunRunning || s == RunWaitingUser }

// Usage is the measured cost of a turn, a role or a run.
type Usage struct {
	InputTokens  int64   `json:"inputTokens"`
	OutputTokens int64   `json:"outputTokens"`
	Seconds      float64 `json:"seconds"`
}

// Add accumulates o into u.
func (u *Usage) Add(o Usage) {
	u.InputTokens += o.InputTokens
	u.OutputTokens += o.OutputTokens
	u.Seconds += o.Seconds
}

// RoleStatus is the state of a role's session.
type RoleStatus string

const (
	RoleIdle    RoleStatus = "idle"
	RoleRunning RoleStatus = "running"
	RoleFailed  RoleStatus = "failed"
)

// RoleState is one role's persistent session and its cost.
type RoleState struct {
	SessionID string     `json:"sessionId,omitempty"`
	Status    RoleStatus `json:"status"`
	Usage     Usage      `json:"usage"`
	Turns     int        `json:"turns"`
}

// Run is one request carried through a frozen pack.
type Run struct {
	Version     int    `json:"version"`
	ID          string `json:"id"`
	PackID      string `json:"packId"`
	PackVersion string `json:"packVersion"`
	PackDigest  string `json:"packDigest"`
	// Pack is frozen at start: a later change of the source pack never
	// affects this run.
	Pack       Pack            `json:"pack"`
	Request    string          `json:"request"`
	Track      TrackID         `json:"track"`
	Flags      map[FlagID]bool `json:"flags"`
	Feature    string          `json:"feature"`
	FeatureDir string          `json:"featureDir"`
	Branch     string          `json:"branch,omitempty"`
	// Scripted replaces model turns with a deterministic script (tests only;
	// the API honours it only when test routes are enabled).
	Scripted bool            `json:"scripted,omitempty"`
	Script   json.RawMessage `json:"script,omitempty"`
	// ScriptPos and ScriptLabels are the scripted Orchestrator's cursor and
	// its label → item / handoff → step map (tests only).
	ScriptPos    int               `json:"scriptPos,omitempty"`
	ScriptLabels map[string]string `json:"scriptLabels,omitempty"`
	// Notices are driver messages for the next Orchestrator turn (for
	// example a failed delivery).
	Notices []string `json:"notices,omitempty"`
	// OrchTurns counts Orchestrator turns the driver started.
	OrchTurns int `json:"orchTurns"`
	// OrchPending asks the driver for an Orchestrator turn (a new request).
	OrchPending bool      `json:"orchPending,omitempty"`
	Status      RunStatus `json:"status"`

	Items    []Item                `json:"items"`
	Seq      map[KindID]int        `json:"seq"`
	Roles    map[RoleID]*RoleState `json:"roles"`
	Handoffs []Handoff             `json:"handoffs"`
	// Prior holds the kinds done in earlier deliveries of this run.
	Prior map[KindID]bool `json:"prior,omitempty"`
	// DoneSeq orders item completions (for review-after-work checks).
	DoneSeq int `json:"doneSeq"`

	Delivered        bool        `json:"delivered,omitempty"`
	DeliverRequested bool        `json:"deliverRequested,omitempty"`
	DeliverSummary   string      `json:"deliverSummary,omitempty"`
	PRURL            string      `json:"prUrl,omitempty"`
	LastRefusal      *RuleError  `json:"lastRefusal,omitempty"`
	Refusals         []RuleError `json:"refusals,omitempty"`
	Inbox            []string    `json:"inbox,omitempty"`
	Error            string      `json:"error,omitempty"`
	Usage            Usage       `json:"usage"`
	// Epoch changes on every pause, interrupt, resume, reopen and cancel,
	// so a driver can tell that the turn it ran was superseded.
	Epoch      int        `json:"epoch"`
	StartedAt  time.Time  `json:"startedAt"`
	UpdatedAt  time.Time  `json:"updatedAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
}

// ErrInvalidTransition is returned for a lifecycle call from a wrong status.
var ErrInvalidTransition = errors.New("process: invalid transition")

// ErrLegacyRun is returned by DecodeRun for a pre-v2 (stage list) record.
var ErrLegacyRun = errors.New("process: legacy run")

// NewRun freezes p and starts an empty board.
func NewRun(p *Pack, id, request string, track TrackID, flags map[FlagID]bool, feature string, now time.Time) *Run {
	fl := map[FlagID]bool{}
	for k, v := range flags {
		if v && p.HasFlag(k) {
			fl[k] = true
		}
	}
	frozen := p.Clone()
	r := &Run{
		Version:     RunVersion,
		ID:          id,
		PackID:      p.ID,
		PackVersion: p.Version,
		PackDigest:  p.Digest(),
		Pack:        *frozen,
		Request:     request,
		Track:       track,
		Flags:       fl,
		Feature:     feature,
		Status:      RunRunning,
		Items:       []Item{},
		Seq:         map[KindID]int{},
		Roles:       map[RoleID]*RoleState{},
		Handoffs:    []Handoff{},
		Prior:       map[KindID]bool{},
		StartedAt:   now,
		UpdatedAt:   now,
	}
	for _, rs := range r.Pack.Roles {
		r.Roles[rs.ID] = &RoleState{Status: RoleIdle}
	}
	return r
}

// DecodeRun decodes a run record; pre-v2 records return ErrLegacyRun.
func DecodeRun(data []byte) (*Run, error) {
	var head struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return nil, fmt.Errorf("decode process run: %w", err)
	}
	if head.Version < RunVersion {
		return nil, ErrLegacyRun
	}
	if head.Version > RunVersion {
		return nil, fmt.Errorf("decode process run: version %d is newer than this server (%d)", head.Version, RunVersion)
	}
	var r Run
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("decode process run: %w", err)
	}
	r.normalize()
	return &r, nil
}

func (r *Run) normalize() {
	if r.Flags == nil {
		r.Flags = map[FlagID]bool{}
	}
	if r.Seq == nil {
		r.Seq = map[KindID]int{}
	}
	if r.Roles == nil {
		r.Roles = map[RoleID]*RoleState{}
	}
	for _, rs := range r.Pack.Roles {
		if r.Roles[rs.ID] == nil {
			r.Roles[rs.ID] = &RoleState{Status: RoleIdle}
		}
	}
	if r.Prior == nil {
		r.Prior = map[KindID]bool{}
	}
	if r.Items == nil {
		r.Items = []Item{}
	}
	if r.Handoffs == nil {
		r.Handoffs = []Handoff{}
	}
}

// Role returns the state of role id (nil when the pack has no such role).
func (r *Run) Role(id RoleID) *RoleState {
	if r.Pack.Role(id) == nil {
		return nil
	}
	r.normalize()
	return r.Roles[id]
}

// AddUsage records a turn's cost for role (empty role: the Orchestrator).
func (r *Run) AddUsage(role RoleID, u Usage) {
	r.Usage.Add(u)
	if rs := r.Role(role); rs != nil {
		rs.Usage.Add(u)
	}
}

// revertRunning puts handoffs that were running back to pending.
func (r *Run) revertRunning() {
	for i := range r.Handoffs {
		h := &r.Handoffs[i]
		if h.Status != HandoffRunning {
			continue
		}
		h.Status = HandoffPending
		h.StartedAt = nil
		h.Pending = nil
		for _, id := range h.Items {
			if it := r.Item(id); it != nil && it.Status == ItemActive {
				it.Status = ItemAssigned
			}
		}
	}
	for _, rs := range r.Roles {
		if rs.Status == RoleRunning {
			rs.Status = RoleIdle
		}
	}
}

// Recover puts handoffs left running by a driver that is gone back to
// pending (a new driver calls it before it starts work).
func (r *Run) Recover() bool {
	n := len(r.RunningHandoffs())
	r.revertRunning()
	return n > 0
}

// Pause stops a running (or waiting) run; running handoffs re-run later.
func (r *Run) Pause() error {
	if r.Status != RunRunning && r.Status != RunWaitingUser {
		return ErrInvalidTransition
	}
	r.Status = RunPaused
	r.revertRunning()
	r.Epoch++
	return nil
}

// Interrupt marks a running run whose driver died.
func (r *Run) Interrupt() error {
	if r.Status != RunRunning {
		return ErrInvalidTransition
	}
	r.Status = RunInterrupted
	r.revertRunning()
	r.Epoch++
	return nil
}

// Resume continues a paused or interrupted run.
func (r *Run) Resume() error {
	if r.Status != RunPaused && r.Status != RunInterrupted {
		return ErrInvalidTransition
	}
	r.Status = RunRunning
	r.Epoch++
	return nil
}

// WaitUser parks a running run until the user replies to the Orchestrator.
func (r *Run) WaitUser() error {
	if r.Status != RunRunning {
		return ErrInvalidTransition
	}
	r.Status = RunWaitingUser
	return nil
}

// Wake continues a run that waited for the user.
func (r *Run) Wake() error {
	if r.Status != RunWaitingUser {
		return ErrInvalidTransition
	}
	r.Status = RunRunning
	return nil
}

// Reopen opens a delivered run for a follow-up from the user; it waits
// for the user's turn to finish (Wake) before the driver continues.
func (r *Run) Reopen() error {
	if r.Status != RunDelivered {
		return ErrInvalidTransition
	}
	r.Status = RunWaitingUser
	r.DeliverRequested = false
	r.DeliverSummary = ""
	r.FinishedAt = nil
	r.Error = ""
	r.Epoch++
	return nil
}

// RevertReopen undoes Reopen when the user's turn that reopened the run
// never started (rejected before admission). It applies only while the run
// is still in the state Reopen left it in (same epoch).
func (r *Run) RevertReopen(epoch int, now time.Time) error {
	if r.Status != RunWaitingUser || !r.Delivered || r.Epoch != epoch {
		return ErrInvalidTransition
	}
	r.Status = RunDelivered
	r.Epoch++
	t := now
	r.FinishedAt = &t
	return nil
}

// Rest ends a driver pass with nothing left to do: a delivered run whose
// board is closed goes back to delivered, anything else waits for the user.
func (r *Run) Rest(now time.Time) {
	if !r.Status.Open() {
		return
	}
	if r.Delivered && r.OpenItems() == 0 && len(r.PendingHandoffs()) == 0 && !r.DeliverRequested {
		r.Status = RunDelivered
		t := now
		r.FinishedAt = &t
		return
	}
	r.Status = RunWaitingUser
}

// Cancel ends a non-terminal run.
func (r *Run) Cancel(now time.Time) error {
	if r.Status.Terminal() {
		return ErrInvalidTransition
	}
	r.revertRunning()
	r.Status = RunCancelled
	r.Epoch++
	t := now
	r.FinishedAt = &t
	r.UpdatedAt = now
	return nil
}

// Fail ends a non-terminal run with an error.
func (r *Run) Fail(reason string, now time.Time) error {
	if r.Status.Terminal() {
		return ErrInvalidTransition
	}
	r.revertRunning()
	r.Status = RunFailed
	r.Error = reason
	r.Epoch++
	t := now
	r.FinishedAt = &t
	r.UpdatedAt = now
	return nil
}

// MarkDelivered records a completed delivery: the done kinds become Prior
// so follow-ups can rely on them.
func (r *Run) MarkDelivered(prURL string, now time.Time) error {
	if !r.Status.Open() || !r.DeliverRequested {
		return ErrInvalidTransition
	}
	r.normalize()
	for _, it := range r.Items {
		if it.Status == ItemDone {
			r.Prior[it.Kind] = true
		}
	}
	if prURL != "" {
		r.PRURL = prURL
	}
	r.Delivered = true
	r.DeliverRequested = false
	r.Status = RunDelivered
	t := now
	r.FinishedAt = &t
	r.UpdatedAt = now
	return nil
}

// TakeInbox returns and clears the queued user input.
func (r *Run) TakeInbox() []string {
	in := r.Inbox
	r.Inbox = nil
	return in
}
