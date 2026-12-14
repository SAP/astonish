package store

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
	"google.golang.org/adk/session"
)

func controlFixture() (BotWorkerControlState, BotPrivateWorkerControlEnvelope, BotWorkerControlGuard) {
	e := BotPrivateWorkerControlEnvelope{SchemaVersion: 1, BotID: uuid.New(), RunID: uuid.New(), WorkerID: "worker", DispatchID: "dispatch", Fence: 1, Sequence: 1, Event: BotWorkerStartAccepted, Settlement: BotWorkerEffectsKnown}
	digest, _ := BotWorkerRequestDigest(struct{ Message string }{"work"})
	e.Command = &BotWorkerCommandReceipt{CommandID: "call", RequestDigest: digest, ReceiptID: "receipt", Sequence: 1}
	return BotWorkerControlState{}, e, BotWorkerControlGuard{AssignmentOpen: true, Authorized: true, CurrentFence: 1, Joined: true}
}
func TestBotWorkerControlTransitionMatrix(t *testing.T) {
	states := []BotWorkerLifecycle{BotWorkerQueued, BotWorkerRunning, BotWorkerParked, BotWorkerWaitingApproval, BotWorkerStopRequested, BotWorkerStopped, BotWorkerCompleted, BotWorkerFailed, BotWorkerFenced}
	events := []BotWorkerControlEvent{BotWorkerStartAccepted, BotWorkerDispatchStarted, BotWorkerProgress, BotWorkerBoundaryJoined, BotWorkerApprovalWaiting, BotWorkerSteerAccepted, BotWorkerSteerApplied, BotWorkerStopAccepted, BotWorkerStopJoined, BotWorkerDispatchCompleted, BotWorkerDispatchFailed, BotWorkerContinueAccepted, BotWorkerDispatchFenced}
	allowed := map[BotWorkerControlEvent][]BotWorkerLifecycle{
		BotWorkerDispatchStarted: {BotWorkerQueued}, BotWorkerProgress: {BotWorkerRunning}, BotWorkerBoundaryJoined: {BotWorkerRunning}, BotWorkerApprovalWaiting: {BotWorkerRunning}, BotWorkerSteerAccepted: {BotWorkerRunning, BotWorkerParked}, BotWorkerSteerApplied: {BotWorkerParked}, BotWorkerStopAccepted: {BotWorkerQueued, BotWorkerRunning, BotWorkerParked, BotWorkerWaitingApproval}, BotWorkerStopJoined: {BotWorkerStopRequested}, BotWorkerDispatchCompleted: {BotWorkerRunning, BotWorkerParked}, BotWorkerDispatchFailed: {BotWorkerRunning, BotWorkerParked}, BotWorkerContinueAccepted: {BotWorkerParked, BotWorkerStopped, BotWorkerCompleted, BotWorkerFailed, BotWorkerWaitingApproval}, BotWorkerDispatchFenced: {BotWorkerQueued, BotWorkerRunning, BotWorkerParked, BotWorkerWaitingApproval, BotWorkerStopRequested, BotWorkerStopped, BotWorkerCompleted, BotWorkerFailed, BotWorkerFenced},
	}
	for _, state := range states {
		for _, event := range events {
			t.Run(string(state)+"/"+string(event), func(t *testing.T) {
				_, e, g := controlFixture()
				e.Sequence = 2
				e.Event = event
				e.Command = nil
				s := BotWorkerControlState{BotID: e.BotID, RunID: e.RunID, WorkerID: e.WorkerID, DispatchID: e.DispatchID, Fence: 1, Sequence: 1, Lifecycle: state, Settlement: BotWorkerEffectsKnown, Accepted: map[string]BotWorkerCommandReceipt{}, Applied: map[string]bool{}, Events: map[int64]string{}, Dispatches: map[string]bool{e.DispatchID: true}}
				if state == BotWorkerRunning || state == BotWorkerStopRequested {
					s.Settlement = BotWorkerEffectsUnsettled
				}
				if event == BotWorkerDispatchStarted {
					e.Settlement = BotWorkerEffectsUnsettled
				}
				if event == BotWorkerProgress || event == BotWorkerSteerAccepted || event == BotWorkerStopAccepted {
					e.Settlement = s.Settlement
				}
				if event == BotWorkerDispatchFenced {
					e.Settlement = BotWorkerEffectsUnknown
				}
				if event == BotWorkerStartAccepted || event == BotWorkerSteerAccepted || event == BotWorkerSteerApplied || event == BotWorkerStopAccepted || event == BotWorkerContinueAccepted {
					digest, _ := BotWorkerRequestDigest("instruction")
					e.Command = &BotWorkerCommandReceipt{CommandID: "next", RequestDigest: digest, ReceiptID: "next-receipt", Sequence: 2}
				}
				if event == BotWorkerSteerApplied {
					e.Command.Sequence = 1
					s.Accepted["next"] = *e.Command
					s.CommandKinds = map[string]BotWorkerControlEvent{"next": BotWorkerSteerAccepted}
				}
				if event == BotWorkerApprovalWaiting {
					e.ApprovalID = uuid.New()
					e.ActionDigest = strings.Repeat("a", 64)
				}
				if event == BotWorkerContinueAccepted {
					e.DispatchID = "new-dispatch"
					if state == BotWorkerWaitingApproval {
						s.ApprovalID = uuid.New()
						s.ActionDigest = strings.Repeat("a", 64)
						g.ApprovalConsumed = true
						g.ApprovalID = s.ApprovalID
						g.ActionDigest = s.ActionDigest
					}
				}
				want := false
				for _, v := range allowed[event] {
					want = want || v == state
				}
				_, err := ReduceBotWorkerControl(s, e, g)
				if (err == nil) != want {
					t.Fatalf("allowed=%v err=%v", want, err)
				}
			})
		}
	}
}
func TestBotWorkerControlReplayAndFences(t *testing.T) {
	s, e, g := controlFixture()
	next, err := ReduceBotWorkerControl(s, e, g)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := ReduceBotWorkerControl(next, e, g)
	if err != nil || !reflect.DeepEqual(next, replay) {
		t.Fatalf("replay %v", err)
	}
	changed := e
	changed.ResultRef = "different"
	if _, err = ReduceBotWorkerControl(next, changed, g); err == nil {
		t.Fatal("conflicting event replay")
	}
	if r, err := next.CommandReceipt("call", e.Command.RequestDigest); err != nil || r == nil || *r != *e.Command {
		t.Fatal("lost receipt")
	}
	if _, err = next.CommandReceipt("call", strings.Repeat("b", 64)); !errors.Is(err, ErrBotConflict) {
		t.Fatal("changed args")
	}
	for _, name := range []string{"gap", "stale", "closed", "unauthorized", "unjoined", "unknown"} {
		t.Run(name, func(t *testing.T) {
			event := e
			event.Sequence = 2
			event.Event = BotWorkerDispatchStarted
			event.Command = nil
			event.Settlement = BotWorkerEffectsUnsettled
			guard := g
			state := next
			switch name {
			case "gap":
				event.Sequence = 3
			case "stale":
				guard.CurrentFence = 2
			case "closed":
				guard.AssignmentOpen = false
			case "unauthorized":
				guard.Authorized = false
			case "unjoined":
				state.Lifecycle = BotWorkerRunning
				event.Event = BotWorkerBoundaryJoined
				event.Settlement = BotWorkerEffectsKnown
				guard.Joined = false
			case "unknown":
				event.Settlement = BotWorkerEffectsUnknown
			}
			if _, err := ReduceBotWorkerControl(state, event, guard); err == nil {
				t.Fatal("unsafe transition")
			}
		})
	}
	running := e
	running.Sequence = 2
	running.Event = BotWorkerDispatchStarted
	running.Command = nil
	running.Settlement = BotWorkerEffectsUnsettled
	active, err := ReduceBotWorkerControl(next, running, g)
	if err != nil {
		t.Fatal(err)
	}
	if len(next.Events) != 1 {
		t.Fatal("reducer mutated input map")
	}
	restored := RestoreBotWorkerControl(active)
	if restored.Lifecycle != BotWorkerFenced || restored.Settlement != BotWorkerEffectsUnknown {
		t.Fatal("loss replayed")
	}
	running.Sequence = 3
	if _, err = ReduceBotWorkerControl(restored, running, g); err == nil {
		t.Fatal("fence escaped")
	}
}
func TestBotWorkerControlStopApprovalAndSteer(t *testing.T) {
	s, e, g := controlFixture()
	s, _ = ReduceBotWorkerControl(s, e, g)
	apply := func(event BotWorkerControlEvent, settlement BotWorkerSettlement, command *BotWorkerCommandReceipt) {
		t.Helper()
		e.Sequence = s.Sequence + 1
		e.Event = event
		e.Settlement = settlement
		e.Command = command
		var err error
		s, err = ReduceBotWorkerControl(s, e, g)
		if err != nil {
			t.Fatalf("%s: %v", event, err)
		}
	}
	apply(BotWorkerDispatchStarted, BotWorkerEffectsUnsettled, nil)
	digest, _ := BotWorkerRequestDigest("fix")
	receipt := &BotWorkerCommandReceipt{CommandID: "steer", RequestDigest: digest, ReceiptID: "steer-receipt", Sequence: 3}
	e.InstructionRef = "instruction/fix"
	apply(BotWorkerSteerAccepted, BotWorkerEffectsUnsettled, receipt)
	if s.Applied["steer"] || s.InstructionRef == "instruction/fix" {
		t.Fatal("accept applied")
	}
	e.InstructionRef = ""
	apply(BotWorkerBoundaryJoined, BotWorkerEffectsKnown, nil)
	apply(BotWorkerSteerApplied, BotWorkerEffectsKnown, receipt)
	if !s.Applied["steer"] || s.InstructionRef != "instruction/fix" {
		t.Fatal("not applied")
	}
	receipt = &BotWorkerCommandReceipt{CommandID: "stop", RequestDigest: digest, ReceiptID: "stop-receipt", Sequence: s.Sequence + 1}
	apply(BotWorkerStopAccepted, BotWorkerEffectsKnown, receipt)
	e.Sequence = s.Sequence + 1
	e.Event = BotWorkerStopJoined
	e.Command = nil
	e.Settlement = BotWorkerEffectsUnknown
	if _, err := ReduceBotWorkerControl(s, e, g); err == nil {
		t.Fatal("uncertain stopped success")
	}
	apply(BotWorkerStopJoined, BotWorkerEffectsKnown, nil)
	e.DispatchID = "continuation"
	receipt = &BotWorkerCommandReceipt{CommandID: "continue", RequestDigest: digest, ReceiptID: "continue-receipt", Sequence: s.Sequence + 1}
	apply(BotWorkerContinueAccepted, BotWorkerEffectsKnown, receipt)
	apply(BotWorkerDispatchStarted, BotWorkerEffectsUnsettled, nil)
	e.ApprovalID = uuid.New()
	e.ActionDigest = digest
	apply(BotWorkerApprovalWaiting, BotWorkerEffectsKnown, nil)
	e.DispatchID = "resume"
	e.Sequence = s.Sequence + 1
	e.Event = BotWorkerContinueAccepted
	e.Command = &BotWorkerCommandReceipt{CommandID: "resume", RequestDigest: digest, ReceiptID: "resume-receipt", Sequence: e.Sequence}
	if _, err := ReduceBotWorkerControl(s, e, g); err == nil {
		t.Fatal("approval shape resumed")
	}
	g.ApprovalConsumed = true
	g.ApprovalID = s.ApprovalID
	g.ActionDigest = s.ActionDigest
	if _, err := ReduceBotWorkerControl(s, e, g); err != nil {
		t.Fatal(err)
	}
	g.ActionDigest = strings.Repeat("b", 64)
	if _, err := ReduceBotWorkerControl(s, e, g); err == nil {
		t.Fatal("wrong approval resumed")
	}
}
func TestBotWorkerControlRunWideDedup(t *testing.T) {
	_, e, g := controlFixture()
	l, err := ReduceBotWorkerControlLedger(BotWorkerControlLedger{}, e, g)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := l.CommandReceipt(e.Command.CommandID, e.Command.RequestDigest); err != nil || r == nil || *r != *e.Command {
		t.Fatal("run receipt missing")
	}
	other := e
	other.WorkerID = "independent-worker"
	other.DispatchID = "other-dispatch"
	if _, err := ReduceBotWorkerControlLedger(l, other, g); err == nil {
		t.Fatal("trusted call created two workers")
	}
	other.Command = &BotWorkerCommandReceipt{CommandID: "another-call", RequestDigest: e.Command.RequestDigest, ReceiptID: "another-receipt", Sequence: 1}
	expanded, err := ReduceBotWorkerControlLedger(l, other, g)
	if err != nil || len(expanded.Workers) != 2 || len(l.Workers) != 1 {
		t.Fatal("independent worker or purity", err)
	}
	duplicate := e
	duplicate.Sequence = 2
	if next, err := ReduceBotWorkerControlLedger(l, duplicate, g); err != nil || next.Workers[e.WorkerID].Sequence != 1 {
		t.Fatal("duplicate accepted twice", err)
	}
	duplicate.ResultRef = "conflicting"
	if _, err := ReduceBotWorkerControlLedger(l, duplicate, g); err == nil {
		t.Fatal("conflicting duplicate ignored")
	}
	changed := *e.Command
	changed.RequestDigest = strings.Repeat("b", 64)
	duplicate.Command = &changed
	if _, err := ReduceBotWorkerControlLedger(l, duplicate, g); err == nil {
		t.Fatal("changed arguments")
	}
}

func TestBotWorkerControlStrictCodec(t *testing.T) {
	_, e, _ := controlFixture()
	wrapper := &session.Event{Author: "bot_runtime"}
	wrapper.Actions.StateDelta = map[string]any{BotPrivateWorkerControlKey: e}
	if _, present, err := DecodeBotPrivateWorkerControl(wrapper); !present || err != nil {
		t.Fatal(err)
	}
	if _, present, err := DecodeBotPrivateWorkerTrace(wrapper); present || err != nil {
		t.Fatal("changed v1")
	}
	for _, name := range []string{"author", "partial", "unknown", "version", "oversized", "extra-key"} {
		t.Run(name, func(t *testing.T) {
			event := *wrapper
			event.Actions.StateDelta = map[string]any{BotPrivateWorkerControlKey: e}
			switch name {
			case "author":
				event.Author = "model"
			case "partial":
				event.Partial = true
			case "unknown":
				raw, _ := json.Marshal(e)
				var value map[string]any
				_ = json.Unmarshal(raw, &value)
				value["authority"] = "root"
				event.Actions.StateDelta[BotPrivateWorkerControlKey] = value
			case "version":
				bad := e
				bad.SchemaVersion = 2
				event.Actions.StateDelta[BotPrivateWorkerControlKey] = bad
			case "oversized":
				bad := e
				bad.InstructionRef = strings.Repeat("x", BotWorkerControlMaxEnvelopeBytes)
				event.Actions.StateDelta[BotPrivateWorkerControlKey] = bad
			case "extra-key":
				event.Actions.StateDelta["authority"] = "root"
			}
			if _, present, err := DecodeBotPrivateWorkerControl(&event); !present || err == nil {
				t.Fatal("accepted malformed")
			}
		})
	}
	if _, present, err := DecodeBotPrivateWorkerControl(nil); present || err != nil {
		t.Fatal("nil")
	}
}
