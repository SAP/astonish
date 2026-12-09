package store

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"strings"

	"github.com/google/uuid"
	"google.golang.org/adk/session"
)

// A separate private ledger: the historical five-phase v1 trace is unchanged.
const BotPrivateWorkerControlKey = "bot_private_worker_control_v1"
const BotWorkerControlSchemaVersion = 1
const BotWorkerControlMaxMessageBytes = 32768
const BotWorkerControlMaxIDBytes = 256
const BotWorkerControlMaxEnvelopeBytes = 65536

type BotWorkerLifecycle string

const (
	BotWorkerQueued          BotWorkerLifecycle = "queued"
	BotWorkerRunning         BotWorkerLifecycle = "running"
	BotWorkerParked          BotWorkerLifecycle = "parked"
	BotWorkerWaitingApproval BotWorkerLifecycle = "waiting_approval"
	BotWorkerStopRequested   BotWorkerLifecycle = "stop_requested"
	BotWorkerStopped         BotWorkerLifecycle = "stopped"
	BotWorkerCompleted       BotWorkerLifecycle = "completed"
	BotWorkerFailed          BotWorkerLifecycle = "failed"
	BotWorkerFenced          BotWorkerLifecycle = "fenced"
)

type BotWorkerSettlement string

const (
	BotWorkerEffectsKnown     BotWorkerSettlement = "known"
	BotWorkerEffectsUnsettled BotWorkerSettlement = "unsettled"
	BotWorkerEffectsUnknown   BotWorkerSettlement = "unknown"
)

type BotWorkerControlEvent string

const (
	BotWorkerStartAccepted     BotWorkerControlEvent = "start_accepted"
	BotWorkerDispatchStarted   BotWorkerControlEvent = "dispatch_started"
	BotWorkerProgress          BotWorkerControlEvent = "progress"
	BotWorkerBoundaryJoined    BotWorkerControlEvent = "boundary_joined"
	BotWorkerApprovalWaiting   BotWorkerControlEvent = "approval_waiting"
	BotWorkerSteerAccepted     BotWorkerControlEvent = "steer_accepted"
	BotWorkerSteerApplied      BotWorkerControlEvent = "steer_applied"
	BotWorkerStopAccepted      BotWorkerControlEvent = "stop_accepted"
	BotWorkerStopJoined        BotWorkerControlEvent = "stop_joined"
	BotWorkerDispatchCompleted BotWorkerControlEvent = "dispatch_completed"
	BotWorkerDispatchFailed    BotWorkerControlEvent = "dispatch_failed"
	BotWorkerContinueAccepted  BotWorkerControlEvent = "continue_accepted"
	BotWorkerDispatchFenced    BotWorkerControlEvent = "dispatch_fenced"
)

// CommandID is the original trusted FunctionCallID, never a model argument.
// RequestDigest binds canonical conversational input, including expected sequence.
type BotWorkerCommandReceipt struct {
	CommandID     string `json:"command_id"`
	RequestDigest string `json:"request_digest"`
	ReceiptID     string `json:"receipt_id"`
	Sequence      int64  `json:"sequence"`
}
type BotPrivateWorkerControlEnvelope struct {
	SchemaVersion       int                      `json:"schema_version"`
	BotID               BotID                    `json:"bot_id"`
	RunID               RunID                    `json:"run_id"`
	WorkerID            string                   `json:"worker_id"`
	DispatchID          string                   `json:"dispatch_id"`
	Fence               int64                    `json:"fence"`
	Sequence            int64                    `json:"sequence"`
	Event               BotWorkerControlEvent    `json:"event"`
	Settlement          BotWorkerSettlement      `json:"settlement"`
	Command             *BotWorkerCommandReceipt `json:"command,omitempty"`
	InstructionRef      string                   `json:"instruction_ref,omitempty"`
	ResultRef           string                   `json:"result_ref,omitempty"`
	ProgressFingerprint string                   `json:"progress_fingerprint,omitempty"`
	ApprovalID          uuid.UUID                `json:"approval_id,omitempty"`
	ActionDigest        string                   `json:"action_digest,omitempty"`
}

func workerIDValid(s string) bool {
	return strings.TrimSpace(s) != "" && len(s) <= BotWorkerControlMaxIDBytes
}
func workerDigestValid(s string) bool {
	b, e := hex.DecodeString(s)
	return e == nil && len(b) == sha256.Size && s == strings.ToLower(s)
}
func (e BotPrivateWorkerControlEnvelope) Validate() error {
	if e.SchemaVersion != BotWorkerControlSchemaVersion {
		return ErrBotUnsupported
	}
	if e.BotID == uuid.Nil || e.RunID == uuid.Nil || !workerIDValid(e.WorkerID) || !workerIDValid(e.DispatchID) || e.Fence < 1 || e.Sequence < 1 {
		return ErrBotInvalid
	}
	switch e.Event {
	case BotWorkerStartAccepted, BotWorkerDispatchStarted, BotWorkerProgress, BotWorkerBoundaryJoined, BotWorkerApprovalWaiting, BotWorkerSteerAccepted, BotWorkerSteerApplied, BotWorkerStopAccepted, BotWorkerStopJoined, BotWorkerDispatchCompleted, BotWorkerDispatchFailed, BotWorkerContinueAccepted, BotWorkerDispatchFenced:
	default:
		return ErrBotInvalid
	}
	switch e.Settlement {
	case BotWorkerEffectsKnown, BotWorkerEffectsUnsettled, BotWorkerEffectsUnknown:
	default:
		return ErrBotInvalid
	}
	command := e.Event == BotWorkerStartAccepted || e.Event == BotWorkerSteerAccepted || e.Event == BotWorkerSteerApplied || e.Event == BotWorkerStopAccepted || e.Event == BotWorkerContinueAccepted
	if command != (e.Command != nil) {
		return ErrBotInvalid
	}
	if e.Command != nil && (!workerIDValid(e.Command.CommandID) || !workerIDValid(e.Command.ReceiptID) || !workerDigestValid(e.Command.RequestDigest) || e.Command.Sequence < 1 || e.Command.Sequence > e.Sequence) {
		return ErrBotInvalid
	}
	if len(e.InstructionRef) > BotWorkerControlMaxIDBytes || len(e.ResultRef) > BotWorkerControlMaxIDBytes || len(e.ProgressFingerprint) > BotWorkerControlMaxIDBytes {
		return ErrBotInvalid
	}
	if (e.ApprovalID == uuid.Nil) != (e.ActionDigest == "") || e.ActionDigest != "" && !workerDigestValid(e.ActionDigest) || e.Event == BotWorkerApprovalWaiting && e.ApprovalID == uuid.Nil {
		return ErrBotInvalid
	}
	return nil
}
func decodeWorkerJSON(raw []byte, dst any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(dst) != nil || d.Decode(new(any)) != io.EOF {
		return ErrBotInvalid
	}
	return nil
}
func DecodeBotPrivateWorkerControl(e *session.Event) (BotPrivateWorkerControlEnvelope, bool, error) {
	var out BotPrivateWorkerControlEnvelope
	if e == nil {
		return out, false, nil
	}
	v, ok := e.Actions.StateDelta[BotPrivateWorkerControlKey]
	if !ok {
		return out, false, nil
	}
	if e.Author != "bot_runtime" || e.Content != nil || e.Partial || len(e.Actions.StateDelta) != 1 {
		return out, true, ErrBotInvalid
	}
	raw, err := json.Marshal(v)
	if err != nil || len(raw) > BotWorkerControlMaxEnvelopeBytes {
		return out, true, ErrBotInvalid
	}
	if err = decodeWorkerJSON(raw, &out); err != nil {
		return out, true, err
	}
	return out, true, out.Validate()
}

// These guards must be derived by the repository/runtime, not deserialized from
// StateDelta. ApprovalConsumed means the existing exact server-side consumption
// succeeded, not that an approval-shaped value was present in a transcript.
type BotWorkerControlGuard struct {
	AssignmentOpen   bool
	Authorized       bool
	CurrentFence     int64
	Joined           bool
	ApprovalConsumed bool
	ApprovalID       uuid.UUID
	ActionDigest     string
}
type BotWorkerControlState struct {
	BotID               BotID
	RunID               RunID
	WorkerID            string
	DispatchID          string
	Fence               int64
	Sequence            int64
	Lifecycle           BotWorkerLifecycle
	Settlement          BotWorkerSettlement
	ApprovalID          uuid.UUID
	ActionDigest        string
	InstructionRef      string
	ResultRef           string
	ProgressFingerprint string
	Accepted            map[string]BotWorkerCommandReceipt
	CommandKinds        map[string]BotWorkerControlEvent
	CommandInstructions map[string]string
	Applied             map[string]bool
	Events              map[int64]string
	Dispatches          map[string]bool
}

func BotWorkerRequestDigest(request any) (string, error) {
	raw, err := json.Marshal(request)
	if err != nil {
		return "", ErrBotInvalid
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}
func (s BotWorkerControlState) CommandReceipt(callID, digest string) (*BotWorkerCommandReceipt, error) {
	r, ok := s.Accepted[callID]
	if !ok {
		return nil, nil
	}
	if r.RequestDigest != digest {
		return nil, ErrBotConflict
	}
	return &r, nil
}
func cloneWorkerMap[K comparable, V any](in map[K]V) map[K]V {
	out := make(map[K]V, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// ReduceBotWorkerControl is pure: persist the accepted envelope before starting
// cancellation/dispatch/application. An exact event replay is harmless. Commands
// are deduplicated per run by the caller's run-wide CommandReceipt index as well
// as this worker ledger. No reducer result authorizes an effect by itself.
func ReduceBotWorkerControl(s BotWorkerControlState, e BotPrivateWorkerControlEnvelope, g BotWorkerControlGuard) (BotWorkerControlState, error) {
	fail := func() (BotWorkerControlState, error) { return s, ErrBotConflict }
	if err := e.Validate(); err != nil {
		return s, err
	}
	hash, _ := BotWorkerRequestDigest(e)
	if e.Sequence <= s.Sequence {
		if s.Events[e.Sequence] == hash {
			return s, nil
		}
		return fail()
	}
	if e.Sequence != s.Sequence+1 || !g.AssignmentOpen || g.CurrentFence != e.Fence {
		return fail()
	}
	if s.Sequence > 0 && (s.BotID != e.BotID || s.RunID != e.RunID || s.WorkerID != e.WorkerID || s.Fence != e.Fence) {
		return fail()
	}
	if s.Lifecycle == BotWorkerFenced && e.Event != BotWorkerDispatchFenced {
		return fail()
	}
	if e.Event != BotWorkerContinueAccepted && s.Sequence > 0 && e.DispatchID != s.DispatchID {
		return fail()
	}
	if e.Command != nil {
		prior, err := s.CommandReceipt(e.Command.CommandID, e.Command.RequestDigest)
		if err != nil {
			return s, err
		}
		if prior != nil && e.Event != BotWorkerSteerApplied {
			if *prior != *e.Command {
				return fail()
			}
			duplicate := e
			duplicate.Sequence = prior.Sequence
			duplicateHash, _ := BotWorkerRequestDigest(duplicate)
			if s.Events[prior.Sequence] != duplicateHash {
				return fail()
			}
			return s, nil
		}
		if e.Event == BotWorkerSteerApplied && (prior == nil || *prior != *e.Command || s.CommandKinds[e.Command.CommandID] != BotWorkerSteerAccepted || e.InstructionRef != "" && e.InstructionRef != s.CommandInstructions[e.Command.CommandID] || s.Applied[e.Command.CommandID]) {
			return fail()
		}
		if prior == nil && e.Command.Sequence != e.Sequence {
			return fail()
		}
	}
	next := s.Lifecycle
	knownJoined := g.Joined && e.Settlement == BotWorkerEffectsKnown
	switch e.Event {
	case BotWorkerStartAccepted:
		if s.Sequence != 0 || !g.Authorized || e.Settlement != BotWorkerEffectsKnown {
			return fail()
		}
		next = BotWorkerQueued
	case BotWorkerDispatchStarted:
		if s.Lifecycle != BotWorkerQueued || !g.Authorized || e.Settlement != BotWorkerEffectsUnsettled {
			return fail()
		}
		next = BotWorkerRunning
	case BotWorkerProgress:
		if s.Lifecycle != BotWorkerRunning || e.Settlement != s.Settlement {
			return fail()
		}
	case BotWorkerBoundaryJoined:
		if s.Lifecycle != BotWorkerRunning || !knownJoined {
			return fail()
		}
		next = BotWorkerParked
	case BotWorkerApprovalWaiting:
		if s.Lifecycle != BotWorkerRunning || !knownJoined {
			return fail()
		}
		next = BotWorkerWaitingApproval
	case BotWorkerSteerAccepted:
		if (s.Lifecycle != BotWorkerRunning && s.Lifecycle != BotWorkerParked) || !g.Authorized || e.Settlement != s.Settlement {
			return fail()
		}
	case BotWorkerSteerApplied:
		if s.Lifecycle != BotWorkerParked || !g.Authorized || !knownJoined {
			return fail()
		}
	case BotWorkerStopAccepted:
		if s.Lifecycle != BotWorkerQueued && s.Lifecycle != BotWorkerRunning && s.Lifecycle != BotWorkerParked && s.Lifecycle != BotWorkerWaitingApproval {
			return fail()
		}
		if e.Settlement != s.Settlement {
			return fail()
		}
		next = BotWorkerStopRequested
	case BotWorkerStopJoined:
		if s.Lifecycle != BotWorkerStopRequested || !knownJoined {
			return fail()
		}
		next = BotWorkerStopped
	case BotWorkerDispatchCompleted, BotWorkerDispatchFailed:
		if (s.Lifecycle != BotWorkerRunning && s.Lifecycle != BotWorkerParked) || !knownJoined {
			return fail()
		}
		next = BotWorkerCompleted
		if e.Event == BotWorkerDispatchFailed {
			next = BotWorkerFailed
		}
	case BotWorkerContinueAccepted:
		if !g.Authorized || s.Settlement != BotWorkerEffectsKnown || e.Settlement != BotWorkerEffectsKnown || e.DispatchID == s.DispatchID || s.Dispatches[e.DispatchID] {
			return fail()
		}
		switch s.Lifecycle {
		case BotWorkerParked, BotWorkerStopped, BotWorkerCompleted, BotWorkerFailed:
		case BotWorkerWaitingApproval:
			if !g.ApprovalConsumed || g.ApprovalID != s.ApprovalID || g.ActionDigest != s.ActionDigest {
				return fail()
			}
		default:
			return fail()
		}
		next = BotWorkerQueued
	case BotWorkerDispatchFenced:
		if s.Sequence == 0 || e.Settlement != BotWorkerEffectsUnknown {
			return fail()
		}
		next = BotWorkerFenced
	}
	if e.Settlement == BotWorkerEffectsUnknown && next != BotWorkerFenced {
		return fail()
	}
	s.Accepted = cloneWorkerMap(s.Accepted)
	s.CommandKinds = cloneWorkerMap(s.CommandKinds)
	s.CommandInstructions = cloneWorkerMap(s.CommandInstructions)
	s.Applied = cloneWorkerMap(s.Applied)
	s.Events = cloneWorkerMap(s.Events)
	s.Dispatches = cloneWorkerMap(s.Dispatches)
	s.BotID = e.BotID
	s.RunID = e.RunID
	s.WorkerID = e.WorkerID
	s.DispatchID = e.DispatchID
	s.Fence = e.Fence
	s.Sequence = e.Sequence
	s.Lifecycle = next
	s.Settlement = e.Settlement
	s.Events[e.Sequence] = hash
	s.Dispatches[e.DispatchID] = true
	if e.Command != nil {
		s.Accepted[e.Command.CommandID] = *e.Command
		if e.Event != BotWorkerSteerApplied {
			s.CommandKinds[e.Command.CommandID] = e.Event
			s.CommandInstructions[e.Command.CommandID] = e.InstructionRef
		}
	}
	if e.Event == BotWorkerSteerApplied {
		s.Applied[e.Command.CommandID] = true
	}
	if e.InstructionRef != "" && e.Event != BotWorkerSteerAccepted {
		s.InstructionRef = e.InstructionRef
	}
	if e.Event == BotWorkerSteerApplied {
		s.InstructionRef = s.CommandInstructions[e.Command.CommandID]
	}
	if e.ResultRef != "" {
		s.ResultRef = e.ResultRef
	}
	if e.ProgressFingerprint != "" {
		s.ProgressFingerprint = e.ProgressFingerprint
	}
	if e.Event == BotWorkerApprovalWaiting {
		s.ApprovalID = e.ApprovalID
		s.ActionDigest = e.ActionDigest
	}
	if e.Event == BotWorkerContinueAccepted || e.Event == BotWorkerStopJoined {
		s.ApprovalID = uuid.Nil
		s.ActionDigest = ""
	}
	return s, nil
}

// Restore never automatically replays a possibly active dispatch. Persist a
// dispatch_fenced event before allowing any recovery operation or new worker.
func RestoreBotWorkerControl(s BotWorkerControlState) BotWorkerControlState {
	if s.Lifecycle == BotWorkerRunning || s.Lifecycle == BotWorkerQueued || s.Lifecycle == BotWorkerStopRequested || s.Settlement != BotWorkerEffectsKnown {
		s.Lifecycle = BotWorkerFenced
		s.Settlement = BotWorkerEffectsUnknown
	}
	return s
}

// BotWorkerControlLedger enforces trusted-call idempotence across ALL independent
// workers in one run. Adapters should retain this run-wide view rather than only
// an individual worker state. It is rebuilt by reducing the durable transcript.
type BotWorkerControlLedger struct {
	BotID          BotID
	RunID          RunID
	Workers        map[string]BotWorkerControlState
	Commands       map[string]BotWorkerCommandReceipt
	CommandWorkers map[string]string
}

func (l BotWorkerControlLedger) CommandReceipt(callID, digest string) (*BotWorkerCommandReceipt, error) {
	r, ok := l.Commands[callID]
	if !ok {
		return nil, nil
	}
	if r.RequestDigest != digest {
		return nil, ErrBotConflict
	}
	return &r, nil
}
func ReduceBotWorkerControlLedger(l BotWorkerControlLedger, e BotPrivateWorkerControlEnvelope, g BotWorkerControlGuard) (BotWorkerControlLedger, error) {
	if err := e.Validate(); err != nil {
		return l, err
	}
	if l.RunID != uuid.Nil && (l.BotID != e.BotID || l.RunID != e.RunID) {
		return l, ErrBotConflict
	}
	if e.Command != nil {
		r, err := l.CommandReceipt(e.Command.CommandID, e.Command.RequestDigest)
		if err != nil {
			return l, err
		}
		if r != nil && (*r != *e.Command || l.CommandWorkers[e.Command.CommandID] != e.WorkerID) {
			return l, ErrBotConflict
		}
	}
	state, err := ReduceBotWorkerControl(l.Workers[e.WorkerID], e, g)
	if err != nil {
		return l, err
	}
	l.Workers = cloneWorkerMap(l.Workers)
	l.Commands = cloneWorkerMap(l.Commands)
	l.CommandWorkers = cloneWorkerMap(l.CommandWorkers)
	l.BotID = e.BotID
	l.RunID = e.RunID
	l.Workers[e.WorkerID] = state
	if e.Command != nil {
		l.Commands[e.Command.CommandID] = *e.Command
		l.CommandWorkers[e.Command.CommandID] = e.WorkerID
	}
	return l, nil
}
