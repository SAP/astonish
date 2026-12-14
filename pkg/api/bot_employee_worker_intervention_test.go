package api

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

func TestEmployeeWorkerBoundedAwaitInterventionBoundary(t *testing.T) {
	ctx, req, _ := botChatTestRequest(t)
	req.Version.Budget.RuntimePolicy = execution.NewBotProgressRuntimePolicy()
	done := make(chan struct{})
	s := &botEmployeeChatService{req: req, resources: &BotChatResources{Transcript: &employeeWorkerTranscript{}}, workers: map[string]*botEmployeeWorker{"w": {id: "w", control: &botEmployeeWorkerControl{done: done, changed: make(chan struct{}), lastProductive: time.Now(), cancel: func() { close(done) }}}}, ledger: store.BotWorkerControlLedger{Workers: map[string]store.BotWorkerControlState{"w": {BotID: req.Bot.ID, RunID: req.Run.ID, WorkerID: "w", DispatchID: "dispatch", Fence: req.Run.Lease.Fence, Sequence: 1, Lifecycle: store.BotWorkerRunning, Settlement: store.BotWorkerEffectsUnsettled}}}}
	snapshot, err := s.Await(ctx, bot.EmployeeWorkerAwaitRequest{WorkerID: "w", Condition: bot.EmployeeWorkerWaitBoundary, WaitMillis: 1})
	if err != nil || snapshot.Lifecycle != store.BotWorkerRunning {
		t.Fatalf("bounded await: %+v %v", snapshot, err)
	}
	boundaryCtx, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
	defer cancel()
	if err := s.parentBoundary().Boundary(boundaryCtx, nil); err != nil {
		t.Fatalf("bounded await cannot return to intervention model while worker blocked: %v", err)
	}
	select {
	case <-done:
		t.Fatal("worker unexpectedly joined")
	default:
	}
	invoke := func(id string) context.Context {
		return bot.WithEmployeeWorkerInvocation(ctx, bot.EmployeeWorkerInvocation{FunctionCallID: id, OriginalRun: &req})
	}
	steered, err := s.Steer(invoke("intervention-steer"), bot.EmployeeWorkerSteerRequest{WorkerID: "w", ExpectedSequence: snapshot.Sequence, Message: "Correct the blocked work"})
	if err != nil {
		t.Fatalf("intervention steer blocked: %v", err)
	}
	if _, err := s.Stop(invoke("intervention-stop"), bot.EmployeeWorkerStopRequest{WorkerID: "w", ExpectedSequence: steered.Snapshot.Sequence}); err != nil {
		t.Fatalf("intervention stop blocked: %v", err)
	}
}

func TestEmployeeWorkerTerminalAwaitJoinsBeforeBookkeeping(t *testing.T) {
	ctx, req, _ := botChatTestRequest(t)
	req.Version.Budget.RuntimePolicy = execution.NewBotProgressRuntimePolicy()
	done := make(chan struct{})
	s := &botEmployeeChatService{req: req, workers: map[string]*botEmployeeWorker{"w": {id: "w", control: &botEmployeeWorkerControl{done: done, changed: make(chan struct{}), lastProductive: time.Now()}}}, ledger: store.BotWorkerControlLedger{Workers: map[string]store.BotWorkerControlState{"w": {Sequence: 1, Lifecycle: store.BotWorkerRunning, Settlement: store.BotWorkerEffectsUnsettled}}}}
	if _, err := s.Await(ctx, bot.EmployeeWorkerAwaitRequest{WorkerID: "w", Condition: bot.EmployeeWorkerWaitTerminal, WaitMillis: 1}); err != nil {
		t.Fatal(err)
	}
	hook := s.parentBoundary()
	if hook.Drain == nil {
		t.Fatal("terminal await has no pre-bookkeeping join")
	}
	call, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
	defer cancel()
	if err := hook.Drain(call); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("bookkeeping crossed active terminal worker: %v", err)
	}
	close(done)
	if err := hook.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if err := hook.Boundary(ctx, nil); err != nil || hook.ControlOnly {
		t.Fatalf("joined terminal boundary: control=%t %v", hook.ControlOnly, err)
	}
}

func TestEmployeeWorkerWatchdogAwaitRemainsResponsive(t *testing.T) {
	ctx, req, _ := botChatTestRequest(t)
	req.Version.Budget.RuntimePolicy = execution.NewBotProgressRuntimePolicy()
	done := make(chan struct{})
	defer close(done)
	s := &botEmployeeChatService{req: req, workers: map[string]*botEmployeeWorker{"w": {id: "w", control: &botEmployeeWorkerControl{done: done, changed: make(chan struct{}), intervention: true, lastProductive: time.Now()}}}, ledger: store.BotWorkerControlLedger{Workers: map[string]store.BotWorkerControlState{"w": {Sequence: 2, Lifecycle: store.BotWorkerRunning, Settlement: store.BotWorkerEffectsUnsettled}}}}
	if _, err := s.Await(ctx, bot.EmployeeWorkerAwaitRequest{WorkerID: "w", ExpectedSequence: 1, Condition: bot.EmployeeWorkerWaitTerminal, WaitMillis: 1}); err != nil {
		t.Fatal(err)
	}
	hook := s.parentBoundary()
	call, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
	defer cancel()
	if err := hook.Drain(call); err != nil {
		t.Fatalf("watchdog intervention joined blocked work: %v", err)
	}
	if err := hook.Boundary(call, nil); err != nil || !hook.ControlOnly {
		t.Fatalf("watchdog intervention boundary: control=%t %v", hook.ControlOnly, err)
	}
}

func TestEmployeeWorkerInterventionPendingFence(t *testing.T) {
	for _, tc := range []struct {
		name      string
		unsafe    bool
		owner     string
		wantError bool
	}{
		{"owned-live", false, "w", false},
		{"unrelated-pending", false, "foreign", true},
		{"unowned-pending", false, "", true},
		{"uncertain-effects", true, "w", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, req, _ := botChatTestRequest(t)
			req.Version.Budget.RuntimePolicy = execution.NewBotProgressRuntimePolicy()
			id := uuid.New()
			p := &botProgressRuntime{req: req, pending: map[uuid.UUID]bool{id: true}, pendingOwners: map[uuid.UUID]string{id: tc.owner}, unsafe: tc.unsafe}
			ctx = bot.WithProgressDispatch(ctx, p)
			done := make(chan struct{})
			s := &botEmployeeChatService{req: req, progressAwaited: true, workers: map[string]*botEmployeeWorker{"w": {id: "w", control: &botEmployeeWorkerControl{done: done}}}, ledger: store.BotWorkerControlLedger{Workers: map[string]store.BotWorkerControlState{"w": {Lifecycle: store.BotWorkerRunning}}}}
			hook := s.parentBoundary()
			err := hook.Boundary(ctx, nil)
			if errors.Is(err, bot.ErrProgressBoundaryUnsafe) != tc.wantError {
				t.Fatalf("park: %v", err)
			}
			if len(p.pending) != 1 || p.unsafe != tc.unsafe {
				t.Fatal("park changed pending settlement")
			}
			if err := p.Boundary(ctx); !errors.Is(err, bot.ErrProgressBoundaryUnsafe) {
				t.Fatalf("semantic boundary weakened: %v", err)
			}
			close(done)
		})
	}
}

func TestEmployeeWorkerInterventionEffectLaneRemainsBlocked(t *testing.T) {
	ctx, req, _ := botChatTestRequest(t)
	s := &botEmployeeChatService{req: req}
	if err := s.acquireLane(ctx); err != nil {
		t.Fatal(err)
	}
	defer s.releaseLane()
	call, cancel := context.WithTimeout(ctx, 5*time.Millisecond)
	defer cancel()
	if err := s.parentPermit(call); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("parent effect crossed worker lane: %v", err)
	}
}
