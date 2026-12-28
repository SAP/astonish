package process

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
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
	// SessionID is the role's session for items without a work (legacy runs,
	// Code Cloud: the only session).
	SessionID string `json:"sessionId,omitempty"`
	// Sessions maps a work to the role's session for it (Bots).
	Sessions map[string]string `json:"sessions,omitempty"`
	// Work is the work of the role's last started turn.
	Work   string     `json:"work,omitempty"`
	Status RoleStatus `json:"status"`
	Usage  Usage      `json:"usage"`
	Turns  int        `json:"turns"`
}

// SessionFor returns the role's session for work ("" = SessionID).
func (s *RoleState) SessionFor(work string) string {
	if work == "" {
		return s.SessionID
	}
	return s.Sessions[work]
}

// SetSession records the role's session for work.
func (s *RoleState) SetSession(work, id string) {
	if work == "" {
		s.SessionID = id
		return
	}
	if s.Sessions == nil {
		s.Sessions = map[string]string{}
	}
	s.Sessions[work] = id
}

// AllSessions lists every session of the role, deduplicated and sorted.
func (s *RoleState) AllSessions() []string {
	seen := map[string]bool{}
	var out []string
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	add(s.SessionID)
	for _, id := range s.Sessions {
		add(id)
	}
	sort.Strings(out)
	return out
}

// RunOwner is the user a run acts for, and the tenant it belongs to.
type RunOwner struct {
	UserID   string `json:"userId"`
	OrgSlug  string `json:"orgSlug,omitempty"`
	TeamSlug string `json:"teamSlug,omitempty"`
}

// MaxRecoveries is how many times one handoff is re-run after being cut off
// by a server restart before it fails.
const MaxRecoveries = 2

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
	OrchPending bool `json:"orchPending,omitempty"`
	// OrchActive is set while an Orchestrator turn runs. Its inputs (the
	// results, inbox entries and notices it was given) are consumed only
	// when it ends, so a turn cut off by a restart is repeated with them.
	OrchActive      bool     `json:"orchActive,omitempty"`
	OrchSeenPending []string `json:"orchSeenPending,omitempty"`
	OrchInboxN      int      `json:"orchInboxN,omitempty"`
	OrchNoticesN    int      `json:"orchNoticesN,omitempty"`
	// Owner is who started the run; recovery continues it as this user.
	Owner *RunOwner `json:"owner,omitempty"`
	// RecoveredAt and Recoveries record recoveries after server restarts.
	RecoveredAt *time.Time `json:"recoveredAt,omitempty"`
	Recoveries  int        `json:"recoveries,omitempty"`
	Status      RunStatus  `json:"status"`

	Items    []Item                `json:"items"`
	Seq      map[KindID]int        `json:"seq"`
	Roles    map[RoleID]*RoleState `json:"roles"`
	Handoffs []Handoff             `json:"handoffs"`
	// Prior holds the kinds done in earlier deliveries of this run.
	Prior map[KindID]bool `json:"prior,omitempty"`
	// DoneSeq orders item completions (for review-after-work checks).
	DoneSeq int `json:"doneSeq"`
	// DeliveredSeq is the DoneSeq covered by the last delivery: items done
	// at or before it were already delivered.
	DeliveredSeq int `json:"deliveredSeq,omitempty"`

	Delivered        bool   `json:"delivered,omitempty"`
	DeliverRequested bool   `json:"deliverRequested,omitempty"`
	DeliverSummary   string `json:"deliverSummary,omitempty"`
	PRURL            string `json:"prUrl,omitempty"`
	// Deliveries counts completed deliveries; Dossier summarizes the last
	// one (built by MarkDelivered, kept when the run reopens).
	Deliveries int      `json:"deliveries,omitempty"`
	Dossier    *Dossier `json:"dossier,omitempty"`
	// Conversation is the session's chat transcript a run took over
	// ("Take it from here"); only the Orchestrator's first message reads it.
	Conversation string `json:"conversation,omitempty"`
	// FromConversation marks a run started from the conversation; it stays
	// set after Conversation is dropped (when the first Orchestrator turn
	// ends, its only reader).
	FromConversation bool `json:"fromConversation,omitempty"`
	// DossierPosted is the delivery whose chat summary was posted; a lost
	// post is repeated by the next driver pass.
	DossierPosted int         `json:"dossierPosted,omitempty"`
	LastRefusal   *RuleError  `json:"lastRefusal,omitempty"`
	Refusals      []RuleError `json:"refusals,omitempty"`
	Inbox         []string    `json:"inbox,omitempty"`
	// RoleProposals are roles the Orchestrator proposed for the team and
	// the user's decision on each (Bots).
	RoleProposals []RoleProposal `json:"roleProposals,omitempty"`
	// Events is a short log of things that reached the run from outside a
	// turn (routine runs, handoffs from other teams), newest last.
	Events []RunEvent `json:"events,omitempty"`
	// Requesters are other teams waiting for this run's delivery (a Bot
	// that handed work here, a Bot that asked for a Code Cloud run). They
	// are told the result on delivery.
	Requesters []ExternalRef `json:"requesters,omitempty"`
	Error      string        `json:"error,omitempty"`
	Usage      Usage         `json:"usage"`
	// Epoch changes on every pause, interrupt, resume, reopen and cancel,
	// so a driver can tell that the turn it ran was superseded.
	Epoch int `json:"epoch"`
	// Gates are the raised approval gates; Approvals the approved document
	// content per gate spec; Risk the highest risk any role reported in
	// the run (shown to the user; risk gates use the latest report of
	// their own kind's items, Item.Risk).
	Gates     []Gate               `json:"gates,omitempty"`
	Approvals map[string]*Approval `json:"approvals,omitempty"`
	Risk      RiskLevel            `json:"risk,omitempty"`
	// GateSyncDue: an item finished without the gated documents being
	// read (a report applied on recovery, a failed read); the driver syncs
	// the gates before it starts more work.
	GateSyncDue bool `json:"gateSyncDue,omitempty"`
	// GatesOff: test-only scripted runs: the pack's gates are ignored.
	GatesOff   bool       `json:"gatesOff,omitempty"`
	StartedAt  time.Time  `json:"startedAt"`
	UpdatedAt  time.Time  `json:"updatedAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
	// Works are the run's works (Bots): a slug id and a title per work;
	// their status comes from the items (WorkSummaries).
	Works []Work `json:"works,omitempty"`
	// WorksRequired: every task created by the Orchestrator needs a work
	// (Bots). Code Cloud runs never set it.
	WorksRequired bool `json:"worksRequired,omitempty"`
	// WorkCleanups are deleted works whose files are still to be removed;
	// their ids stay reserved until then.
	WorkCleanups []WorkCleanup `json:"workCleanups,omitempty"`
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
	if r.Approvals == nil {
		r.Approvals = map[string]*Approval{}
	}
	// Runs delivered before deliveries were counted had one delivery.
	if r.Delivered && r.Deliveries == 0 {
		r.Deliveries = 1
	}
	r.backfillWorks()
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
		// A submitted report (h.Pending) is kept: Recover applies it.
		h.Status = HandoffPending
		h.StartedAt = nil
		h.StopRequest, h.Progress = nil, nil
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
	r.dropOrchTurn()
}

// BeginOrchTurn records the inputs an Orchestrator turn was given: the
// finished handoffs it reports and how many inbox entries and notices it
// shows. They are consumed by EndOrchTurn.
func (r *Run) BeginOrchTurn(seen []string, inboxN, noticesN int) {
	r.OrchActive = true
	r.OrchSeenPending = append([]string(nil), seen...)
	r.OrchInboxN, r.OrchNoticesN = inboxN, noticesN
}

// EndOrchTurn consumes the inputs of the Orchestrator turn that ended.
func (r *Run) EndOrchTurn() {
	if !r.OrchActive {
		return
	}
	r.MarkSeen(r.OrchSeenPending)
	// The conversation a run took over is read only by the first
	// Orchestrator turn; once a turn ended it is not needed again.
	r.Conversation = ""
	r.Inbox = append([]string(nil), r.Inbox[min(r.OrchInboxN, len(r.Inbox)):]...)
	r.Notices = append([]string(nil), r.Notices[min(r.OrchNoticesN, len(r.Notices)):]...)
	r.dropOrchTurn()
}

// dropOrchTurn forgets an Orchestrator turn without consuming its inputs.
func (r *Run) dropOrchTurn() {
	r.OrchActive = false
	r.OrchSeenPending = nil
	r.OrchInboxN, r.OrchNoticesN = 0, 0
}

// RecoverReport says what Recover did.
type RecoverReport struct {
	Applied      []string `json:"applied,omitempty"`
	Restarted    []string `json:"restarted,omitempty"`
	Failed       []string `json:"failed,omitempty"`
	Interrupted  []string `json:"interrupted,omitempty"`
	OrchRepeated bool     `json:"orchRepeated,omitempty"`
}

// Any reports whether Recover changed anything.
func (rr RecoverReport) Any() bool {
	return len(rr.Applied)+len(rr.Restarted)+len(rr.Failed)+len(rr.Interrupted) > 0 || rr.OrchRepeated
}

// Recover repairs a run whose driver is gone (a server restart). A handoff
// whose role already submitted its report gets the report applied; one cut
// off mid-turn goes back to pending, flagged Interrupted, unless it was cut
// off MaxRecoveries times already, in which case it fails. An Orchestrator
// turn that was running is repeated with the inputs it had. Every change
// becomes a notice for the next Orchestrator turn.
func (r *Run) Recover(now time.Time) RecoverReport {
	r.normalize()
	var rep RecoverReport
	name := func(h *Handoff) string { return fmt.Sprintf("%s (%s)", h.ID, r.Pack.RoleName(h.Role)) }
	for i := range r.Handoffs {
		h := &r.Handoffs[i]
		switch {
		case h.Pending != nil && (h.Status == HandoffRunning || h.Status == HandoffPending):
			// The report was submitted before the restart (or a pause):
			// apply it instead of redoing the work.
			h.Status = HandoffRunning
			if h.Attempt == 0 {
				h.Attempt = 1
			}
			if _, err := r.FinishHandoff(h.ID, h.Attempt, "", now); err != nil {
				_ = r.FailHandoff(h.ID, "the report could not be applied after a restart: "+err.Error(), now)
				rep.Failed = append(rep.Failed, h.ID)
				r.Notices = append(r.Notices, name(h)+" failed: its report could not be applied after a server restart: "+err.Error())
				continue
			}
			rep.Applied = append(rep.Applied, h.ID)
			r.GateSyncDue = r.GateSyncDue || len(r.Pack.Gates) > 0
			r.Notices = append(r.Notices, name(h)+" had finished before the server restart; its report was applied")
		case h.Status != HandoffRunning:
		case h.StopRequest != nil:
			// The Orchestrator asked to interrupt this turn before the
			// restart: honor it instead of restarting the turn. If that
			// fails, never leave the handoff running without a driver.
			_, err := r.ApplyInterrupt(h.ID, h.Attempt, now)
			if err == nil && h.Status != HandoffRunning {
				rep.Interrupted = append(rep.Interrupted, h.ID)
			} else if h.Status == HandoffRunning {
				why := "no state change"
				if err != nil {
					why = err.Error()
				}
				_ = r.FailHandoff(h.ID, "the Orchestrator's interrupt could not be applied after a server restart: "+why, now)
				rep.Failed = append(rep.Failed, h.ID)
				r.Notices = append(r.Notices, name(h)+" failed: the interrupt could not be applied after a server restart")
			}
		case h.Recoveries >= MaxRecoveries:
			_ = r.FailHandoff(h.ID, "interrupted repeatedly by server restarts", now)
			rep.Failed = append(rep.Failed, h.ID)
			r.Notices = append(r.Notices, name(h)+" failed: interrupted repeatedly by server restarts")
		default:
			h.Status, h.StartedAt = HandoffPending, nil
			h.Interrupted = true
			h.Recoveries++
			for _, id := range h.Items {
				if it := r.Item(id); it != nil && it.Status == ItemActive {
					it.Status, it.UpdatedAt = ItemAssigned, now
				}
			}
			rep.Restarted = append(rep.Restarted, h.ID)
			r.Notices = append(r.Notices, fmt.Sprintf("%s was interrupted by a server restart and restarted (attempt %d); do not assign it again", name(h), h.Attempt+1))
		}
	}
	for _, rs := range r.Roles {
		if rs.Status == RoleRunning {
			rs.Status = RoleIdle
		}
	}
	if r.OrchActive {
		r.dropOrchTurn()
		r.OrchPending = true
		rep.OrchRepeated = true
		r.Notices = append(r.Notices, "The previous Orchestrator turn was interrupted by a server restart and is repeated")
	}
	if rep.Any() {
		t := now
		r.RecoveredAt = &t
		r.Recoveries++
		r.UpdatedAt = now
	}
	return rep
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

// Interrupt marks a running run whose driver died; reason (optional) says
// why it cannot continue by itself.
func (r *Run) Interrupt(reason string) error {
	if r.Status != RunRunning {
		return ErrInvalidTransition
	}
	r.Status = RunInterrupted
	r.Error = reason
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
	r.Error = ""
	r.Epoch++
	return nil
}

// WaitUser parks a running run until the user replies to the Orchestrator.
func (r *Run) WaitUser() error {
	if r.Status != RunRunning || len(r.RunningHandoffs()) > 0 {
		// A run with a Running handoff never parks: a waiting run is not
		// recovered, so that attempt would be stranded.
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
	if r.Status == RunRunning && len(r.RunningHandoffs()) > 0 {
		// Never rests while a handoff is Running (its completion write may
		// have failed): the run stays Running so its driver, or the recovery
		// sweep, resolves the attempt. A waiting run is not recovered.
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
	r.DeliveredSeq = r.DoneSeq
	r.Deliveries++
	r.Status = RunDelivered
	t := now
	r.FinishedAt = &t
	r.UpdatedAt = now
	r.Dossier = BuildDossier(r, now)
	return nil
}

// RoleProposalStatus is the user's decision on a proposed role.
type RoleProposalStatus string

const (
	ProposalPending  RoleProposalStatus = "pending"
	ProposalApproved RoleProposalStatus = "approved"
	ProposalRejected RoleProposalStatus = "rejected"
)

// RoleProposal is a role the Orchestrator asked the user to add.
type RoleProposal struct {
	ID     string             `json:"id"`
	Role   RoleSpec           `json:"role"`
	Status RoleProposalStatus `json:"status"`
	At     time.Time          `json:"at"`
}

// RunEvent is one entry of Run.Events.
type RunEvent struct {
	At     time.Time `json:"at"`
	Kind   string    `json:"kind"`
	Ref    string    `json:"ref,omitempty"`
	Status string    `json:"status,omitempty"`
	Text   string    `json:"text,omitempty"`
}

// MaxRunEvents bounds Run.Events.
const MaxRunEvents = 50

// AddEvent appends an event, keeping the newest MaxRunEvents.
func (r *Run) AddEvent(e RunEvent) {
	r.Events = append(r.Events, e)
	if len(r.Events) > MaxRunEvents {
		r.Events = append([]RunEvent(nil), r.Events[len(r.Events)-MaxRunEvents:]...)
	}
}

// PendingProposal returns the newest pending role proposal, or nil.
func (r *Run) PendingProposal() *RoleProposal {
	for i := len(r.RoleProposals) - 1; i >= 0; i-- {
		if r.RoleProposals[i].Status == ProposalPending {
			return &r.RoleProposals[i]
		}
	}
	return nil
}

// Input queues a message for the Orchestrator and makes the run run: a
// delivered run is reopened, a waiting run woken. Paused, interrupted and
// closed runs refuse (ErrInvalidTransition).
func (r *Run) Input(text string) error {
	if r.Status == RunDelivered {
		if err := r.Reopen(); err != nil {
			return err
		}
	}
	if r.Status == RunWaitingUser {
		_ = r.Wake()
	}
	if r.Status != RunRunning {
		return ErrInvalidTransition
	}
	r.Inbox = append(r.Inbox, text)
	return nil
}

// AdoptPack takes the roles of p that the run's frozen pack does not have
// yet (a team that grew while the run was open). Nothing else of the frozen
// pack changes, so the rules a run started with stay in force.
func (r *Run) AdoptPack(p *Pack) ([]RoleID, error) {
	if p == nil {
		return nil, nil
	}
	var added []RoleID
	next := r.Pack.Clone()
	for _, rs := range p.Roles {
		if next.Role(rs.ID) != nil {
			continue
		}
		next.Roles = append(next.Roles, rs)
		added = append(added, rs.ID)
	}
	if len(added) == 0 {
		return nil, nil
	}
	if err := next.Validate(); err != nil {
		return nil, err
	}
	r.Pack = *next
	r.PackDigest = next.Digest()
	r.normalize()
	return added, nil
}

// TakeInbox returns and clears the queued user input.
func (r *Run) TakeInbox() []string {
	in := r.Inbox
	r.Inbox = nil
	return in
}
