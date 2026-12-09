package api

import (
	"context"
	"errors"
	"iter"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"google.golang.org/adk/model"
	"google.golang.org/adk/session"
)

// Reject only the uncertain terminal append; later known appends would succeed.
// This deliberately models the persistence failure that must never authorize replay.
type workerStopFailureTranscript struct {
	employeeWorkerTranscript
	fencedErr      error
	panicEvent     store.BotWorkerControlEvent
	fencedAttempts atomic.Int64
}

func (s *workerStopFailureTranscript) AppendBotRunEvent(ctx context.Context, lease store.BotLease, id uuid.UUID, e *session.Event) error {
	control, present, err := store.DecodeBotPrivateWorkerControl(e)
	if err != nil {
		return err
	}
	if present {
		if control.Event == s.panicEvent {
			panic("SECRET_TRANSCRIPT_PAYLOAD")
		}
		if control.Event == store.BotWorkerDispatchFenced {
			s.fencedAttempts.Add(1)
			if s.fencedErr != nil {
				return s.fencedErr
			}
		}
	}
	return s.employeeWorkerTranscript.AppendBotRunEvent(ctx, lease, id, e)
}

func TestEmployeeWorkerStopJoinedNoEffects(t *testing.T) {
	ctx, req, _ := botChatTestRequest(t)
	done := make(chan struct{})
	close(done)
	w := &botEmployeeWorker{id: "no-effects", control: &botEmployeeWorkerControl{changed: make(chan struct{}), done: done}}
	s := &botEmployeeChatService{req: req, owner: ctx, resources: &BotChatResources{Transcript: &employeeWorkerTranscript{}}, workers: map[string]*botEmployeeWorker{w.id: w}, ledger: store.BotWorkerControlLedger{Workers: map[string]store.BotWorkerControlState{w.id: {BotID: req.Bot.ID, RunID: req.Run.ID, WorkerID: w.id, DispatchID: "dispatch", Fence: req.Run.Lease.Fence, Sequence: 1, Lifecycle: store.BotWorkerParked, Settlement: store.BotWorkerEffectsKnown}}}}
	receipt, err := s.Stop(bot.WithEmployeeWorkerInvocation(ctx, bot.EmployeeWorkerInvocation{FunctionCallID: "stop", OriginalRun: &req}), bot.EmployeeWorkerStopRequest{WorkerID: w.id, ExpectedSequence: 1})
	if err != nil || !receipt.Applied || receipt.Snapshot.Lifecycle != store.BotWorkerStopped || receipt.Snapshot.Settlement != store.BotWorkerEffectsKnown {
		t.Fatalf("known no-effect join blocked: %+v %v", receipt, err)
	}
}

func TestEmployeeWorkerStopFencingPersistenceFailure(t *testing.T) {
	ctx, req, _ := botChatTestRequest(t)
	ctx = execution.WithBotRunIdentity(ctx, req.Policy.Identity())
	ctx = execution.WithRunPolicy(ctx, req.Policy)
	ctx = agent.WithBotPolicyRuntime(ctx, agent.BotPolicyRuntime{Classifier: botChatTestClassifier{}, Guard: botChatTestGuard{}})
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	entered := make(chan struct{})
	var modelCalls atomic.Int64
	llm := &agentCheckModel{run: func(c context.Context, _ *model.LLMRequest) iter.Seq2[*model.LLMResponse, error] {
		modelCalls.Add(1)
		close(entered)
		<-c.Done()
		panic("SECRET_MODEL_PAYLOAD")
	}}
	persistenceErr := errors.New("fenced append unavailable")
	trace := &workerStopFailureTranscript{fencedErr: persistenceErr}
	s := &botEmployeeChatService{req: req, owner: ctx, resources: &BotChatResources{AppName: studioChatAppName, Transcript: trace, WorkerFactory: func(_ context.Context, r BotEmployeeWorkerRequest) (*BotChatResources, error) {
		return &BotChatResources{Agent: agent.NewChatAgent(llm, nil, nil, r.Sessions, &agent.SystemPromptBuilder{}, false, false), SessionService: r.Sessions, AppName: studioChatAppName, Cleanup: func() {}}, nil
	}}}
	defer s.close()
	invoke := func(call string) context.Context {
		return bot.WithEmployeeWorkerInvocation(ctx, bot.EmployeeWorkerInvocation{FunctionCallID: call, OriginalRun: &req})
	}
	started, err := s.Start(invoke("start"), bot.EmployeeWorkerStartRequest{Message: "work"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	observed, err := s.Observe(ctx, bot.EmployeeWorkerObserveRequest{WorkerID: started.Snapshot.WorkerID})
	if err != nil {
		t.Fatal(err)
	}
	request := bot.EmployeeWorkerStopRequest{WorkerID: observed.WorkerID, ExpectedSequence: observed.Sequence}
	stopped, err := s.Stop(invoke("stop"), request)
	if !errors.Is(err, persistenceErr) || stopped == nil || stopped.Applied {
		t.Fatalf("Stop certified failed persistence: %+v err=%v", stopped, err)
	}
	s.mu.Lock()
	w := s.workers[observed.WorkerID]
	pending, approval, done := w.pending, w.approvalID, w.control.done
	state := s.ledger.Workers[w.id]
	s.mu.Unlock()
	if pending == "" || approval != uuid.Nil || state.Settlement == store.BotWorkerEffectsKnown || state.Lifecycle == store.BotWorkerStopped || trace.fencedAttempts.Load() < 2 {
		t.Fatalf("uncertainty lost or fencing not retried: pending=%q approval=%v state=%+v attempts=%d", pending, approval, state, trace.fencedAttempts.Load())
	}
	select {
	case <-done:
	default:
		t.Fatal("Stop returned without joining original dispatch")
	}
	if _, err := s.Continue(invoke("continue"), bot.EmployeeWorkerContinueRequest{WorkerID: w.id, ExpectedSequence: state.Sequence, Message: "retry"}); !errors.Is(err, store.ErrBotConflict) {
		t.Fatalf("Continue admitted uncertain effects: %v", err)
	}
	legacy, err := s.Send(ctx, bot.EmployeeChatRequest{WorkerID: w.id, Message: "retry"})
	if err != nil || legacy == nil || legacy.Status != bot.EmployeeChatPartial || modelCalls.Load() != 1 {
		t.Fatalf("legacy Send replayed effects: %+v %v calls=%d", legacy, err, modelCalls.Load())
	}
	// Once storage recovers, the same Stop receipt can fence unknown effects, but
	// must retain the original persistence error and may never attest known stop.
	trace.fencedErr = nil
	again, err := s.Stop(invoke("stop"), request)
	if !errors.Is(err, persistenceErr) || again == nil || again.Applied || again.Snapshot.Lifecycle != store.BotWorkerFenced || again.Snapshot.Settlement != store.BotWorkerEffectsUnknown || w.pending != pending {
		t.Fatalf("recovered persistence strengthened settlement: %+v %v pending=%q", again, err, w.pending)
	}
	third, err := s.Stop(invoke("stop"), request)
	if !errors.Is(err, persistenceErr) || third.Applied || third.Snapshot != again.Snapshot {
		t.Fatalf("fenced Stop replay lost persistence failure: %+v %v", third, err)
	}
	if _, err := s.Continue(invoke("continue-recovered"), bot.EmployeeWorkerContinueRequest{WorkerID: w.id, ExpectedSequence: again.Snapshot.Sequence, Message: "retry"}); !errors.Is(err, store.ErrBotConflict) {
		t.Fatalf("Continue admitted fenced effects: %v", err)
	}
	legacy, err = s.Send(ctx, bot.EmployeeChatRequest{WorkerID: w.id, Message: "retry"})
	if err != nil || legacy.Status != bot.EmployeeChatPartial || modelCalls.Load() != 1 {
		t.Fatalf("legacy Send replayed fenced effects: %+v %v calls=%d", legacy, err, modelCalls.Load())
	}
}

// A dispatch-start append panic leaves the last durable queued state intact:
// the model was never invoked, and no failed/completed transition is invented.
func TestEmployeeWorkerTranscriptPanicContainedSubprocess(t *testing.T) {
	mode := os.Getenv("ASTONISH_WORKER_TRANSCRIPT_PANIC_CHILD")
	if mode == "" {
		for _, mode := range []string{"dispatch_started", "recovery"} {
			t.Run(mode, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestEmployeeWorkerTranscriptPanicContainedSubprocess$", "-test.v", "-test.timeout=6s")
				cmd.Env = append(os.Environ(), "ASTONISH_WORKER_TRANSCRIPT_PANIC_CHILD="+mode)
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("callback panic escaped or deadlocked: %v\n%s", err, out)
				}
			})
		}
		return
	}
	ctx, req, _ := botChatTestRequest(t)
	ctx = execution.WithBotRunIdentity(ctx, req.Policy.Identity())
	ctx = execution.WithRunPolicy(ctx, req.Policy)
	ctx = agent.WithBotPolicyRuntime(ctx, agent.BotPolicyRuntime{Classifier: botChatTestClassifier{}, Guard: botChatTestGuard{}})
	trace := &workerStopFailureTranscript{panicEvent: store.BotWorkerDispatchStarted}
	if mode == "recovery" {
		trace.panicEvent = store.BotWorkerDispatchFenced
	}
	var calls atomic.Int64
	s := &botEmployeeChatService{req: req, owner: ctx, resources: &BotChatResources{AppName: studioChatAppName, Transcript: trace, WorkerFactory: func(_ context.Context, r BotEmployeeWorkerRequest) (*BotChatResources, error) {
		llm := &agentCheckModel{run: func(context.Context, *model.LLMRequest) iter.Seq2[*model.LLMResponse, error] {
			calls.Add(1)
			panic("SECRET_MODEL_PAYLOAD")
		}}
		return &BotChatResources{Agent: agent.NewChatAgent(llm, nil, nil, r.Sessions, &agent.SystemPromptBuilder{}, false, false), SessionService: r.Sessions, AppName: studioChatAppName, Cleanup: func() {}}, nil
	}}}
	started, err := s.Start(bot.WithEmployeeWorkerInvocation(ctx, bot.EmployeeWorkerInvocation{FunctionCallID: "start", OriginalRun: &req}), bot.EmployeeWorkerStartRequest{Message: "work"})
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	w := s.workers[started.Snapshot.WorkerID]
	done := w.control.done
	s.mu.Unlock()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("callback panic did not close done")
	}
	s.mu.Lock()
	state, failure, pending := s.ledger.Workers[w.id], w.control.err, w.pending
	s.mu.Unlock()
	if failure == nil || strings.Contains(failure.Error(), "SECRET") || state.Lifecycle == store.BotWorkerCompleted || state.Lifecycle == store.BotWorkerStopped {
		t.Fatalf("unsafe callback recovery: %+v %v", state, failure)
	}
	if mode == "dispatch_started" && (calls.Load() != 0 || state.Lifecycle != store.BotWorkerQueued || state.Settlement != store.BotWorkerEffectsKnown) {
		t.Fatalf("execution occurred despite dispatch-start panic: %+v calls=%d", state, calls.Load())
	}
	if mode == "recovery" && (pending == "" || state.Settlement == store.BotWorkerEffectsKnown) {
		t.Fatalf("recovery callback panic lost uncertainty: %+v pending=%q", state, pending)
	}
	laneCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err := s.acquireLane(laneCtx); err != nil {
		t.Fatalf("callback panic leaked lane: %v", err)
	}
	s.releaseLane()
	s.close()
}
