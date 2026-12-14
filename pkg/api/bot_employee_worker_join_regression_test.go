package api

import (
	"context"
	"errors"
	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/execution"
	"google.golang.org/adk/model"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
	"iter"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

func TestEmployeeWorkerStartRequiresFactory(t *testing.T) {
	ctx, req, _ := botChatTestRequest(t)
	trace := &employeeWorkerTranscript{}
	s := &botEmployeeChatService{req: req, owner: ctx, resources: &BotChatResources{Transcript: trace}}
	_, err := s.Start(bot.WithEmployeeWorkerInvocation(ctx, bot.EmployeeWorkerInvocation{FunctionCallID: "missing", OriginalRun: &req}), bot.EmployeeWorkerStartRequest{Message: "work"})
	if !errors.Is(err, store.ErrBotUnsupported) {
		t.Fatalf("missing factory accepted: %v", err)
	}
	if len(trace.events) != 0 || len(s.workers) != 0 {
		t.Fatal("unavailable factory persisted/allocated worker")
	}
}

func TestEmployeeWorkerPanicContainedSubprocess(t *testing.T) {
	if os.Getenv("ASTONISH_WORKER_PANIC_CHILD") == "" {
		for _, mode := range []string{"factory", "model"} {
			cmd := exec.Command(os.Args[0], "-test.run=^TestEmployeeWorkerPanicContainedSubprocess$", "-test.v")
			cmd.Env = append(os.Environ(), "ASTONISH_WORKER_PANIC_CHILD="+mode)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%s worker panic escaped process: %v\n%s", mode, err, out)
			}
		}
		return
	}
	ctx, req, _ := botChatTestRequest(t)
	ctx = execution.WithBotRunIdentity(ctx, req.Policy.Identity())
	ctx = execution.WithRunPolicy(ctx, req.Policy)
	ctx = agent.WithBotPolicyRuntime(ctx, agent.BotPolicyRuntime{Classifier: botChatTestClassifier{}, Guard: botChatTestGuard{}})
	trace := &employeeWorkerTranscript{}
	s := &botEmployeeChatService{req: req, owner: ctx, resources: &BotChatResources{AppName: studioChatAppName, Transcript: trace, WorkerFactory: func(_ context.Context, r BotEmployeeWorkerRequest) (*BotChatResources, error) {
		if os.Getenv("ASTONISH_WORKER_PANIC_CHILD") == "factory" {
			panic("SECRET_PRIVATE_PAYLOAD")
		}
		llm := &agentCheckModel{run: func(context.Context, *model.LLMRequest) iter.Seq2[*model.LLMResponse, error] {
			panic("SECRET_PRIVATE_PAYLOAD")
		}}
		return &BotChatResources{Agent: agent.NewChatAgent(llm, nil, nil, r.Sessions, &agent.SystemPromptBuilder{}, false, false), SessionService: r.Sessions, AppName: studioChatAppName, Cleanup: func() {}}, nil
	}}}
	receipt, err := s.Start(bot.WithEmployeeWorkerInvocation(ctx, bot.EmployeeWorkerInvocation{FunctionCallID: "panic", OriginalRun: &req}), bot.EmployeeWorkerStartRequest{Message: "work"})
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	w := s.workers[receipt.Snapshot.WorkerID]
	done := w.control.done
	s.mu.Unlock()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("panic did not join")
	}
	s.mu.Lock()
	state := s.ledger.Workers[w.id]
	failure := w.control.err
	s.mu.Unlock()
	wantLifecycle, wantSettlement := store.BotWorkerFailed, store.BotWorkerEffectsKnown
	if os.Getenv("ASTONISH_WORKER_PANIC_CHILD") == "model" {
		wantLifecycle, wantSettlement = store.BotWorkerFenced, store.BotWorkerEffectsUnknown
	}
	if state.Lifecycle != wantLifecycle || state.Settlement != wantSettlement || failure == nil || strings.Contains(failure.Error(), "SECRET") {
		t.Fatalf("unsafe failure: %+v %v", state, failure)
	}
	laneCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err := s.acquireLane(laneCtx); err != nil {
		t.Fatalf("lane leaked: %v", err)
	}
	s.releaseLane()
	s.close()
}

func TestEmployeeWorkerContinuePreservesLiveJoin(t *testing.T) {
	ctx, req, _ := botChatTestRequest(t)
	done := make(chan struct{})
	canceled := false
	w := &botEmployeeWorker{id: "live", control: &botEmployeeWorkerControl{changed: make(chan struct{}), done: done, cancel: func() { canceled = true }}}
	s := &botEmployeeChatService{req: req, owner: ctx, resources: &BotChatResources{Transcript: &employeeWorkerTranscript{}}, workers: map[string]*botEmployeeWorker{w.id: w}, ledger: store.BotWorkerControlLedger{Workers: map[string]store.BotWorkerControlState{w.id: {BotID: req.Bot.ID, RunID: req.Run.ID, WorkerID: w.id, DispatchID: "dispatch", Fence: req.Run.Lease.Fence, Sequence: 1, Lifecycle: store.BotWorkerParked, Settlement: store.BotWorkerEffectsKnown}}}}
	_, err := s.Continue(bot.WithEmployeeWorkerInvocation(ctx, bot.EmployeeWorkerInvocation{FunctionCallID: "continue", OriginalRun: &req}), bot.EmployeeWorkerContinueRequest{WorkerID: w.id, ExpectedSequence: 1, Message: "correction"})
	if !errors.Is(err, store.ErrBotConflict) {
		t.Fatalf("live Continue accepted: %v", err)
	}
	if w.control.done != done {
		t.Fatal("original join handle replaced")
	}
	w.control.cancel()
	if !canceled {
		t.Fatal("original cancellation lost")
	}
	close(done)
}

func TestEmployeeWorkerContinueAfterSteerRetainsActualDispatch(t *testing.T) {
	ctx, req, _ := botChatTestRequest(t)
	ctx = execution.WithBotRunIdentity(ctx, req.Policy.Identity())
	ctx = execution.WithRunPolicy(ctx, req.Policy)
	ctx = agent.WithBotPolicyRuntime(ctx, agent.BotPolicyRuntime{Classifier: botChatTestClassifier{}, Guard: botChatTestGuard{}})
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	entered, release, parked := make(chan struct{}), make(chan struct{}), make(chan struct{})
	read, err := functiontool.New(functiontool.Config{Name: "read_file", Description: "read"}, func(c tool.Context, _ map[string]any) (map[string]any, error) {
		close(entered)
		select {
		case <-release:
			return map[string]any{"content": "evidence"}, nil
		case <-c.Done():
			return nil, c.Err()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int64
	llm := &agentCheckModel{run: func(c context.Context, q *model.LLMRequest) iter.Seq2[*model.LLMResponse, error] {
		if calls.Add(1) == 1 {
			return NewMockLLM(ToolCallTurn("read_file", map[string]any{"path": "source"})).GenerateContent(c, q, false)
		}
		return func(yield func(*model.LLMResponse, error) bool) { close(parked); <-c.Done(); yield(nil, c.Err()) }
	}}
	resources := &BotChatResources{AppName: studioChatAppName, Transcript: &employeeWorkerTranscript{}}
	resources.WorkerFactory = func(c context.Context, r BotEmployeeWorkerRequest) (*BotChatResources, error) {
		return &BotChatResources{Agent: agent.NewChatAgent(llm, []tool.Tool{read}, nil, r.Sessions, &agent.SystemPromptBuilder{}, false, false), SessionService: r.Sessions, AppName: studioChatAppName, Cleanup: func() {}}, nil
	}
	s := &botEmployeeChatService{req: req, owner: ctx, resources: resources}
	defer s.close()
	invoke := func(id string) context.Context {
		return bot.WithEmployeeWorkerInvocation(ctx, bot.EmployeeWorkerInvocation{FunctionCallID: id, OriginalRun: &req})
	}
	started, err := s.Start(invoke("start"), bot.EmployeeWorkerStartRequest{Message: "inspect"})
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
	_, err = s.Steer(invoke("steer"), bot.EmployeeWorkerSteerRequest{WorkerID: observed.WorkerID, ExpectedSequence: observed.Sequence, Message: "correct"})
	if err != nil {
		t.Fatal(err)
	}
	close(release)
	select {
	case <-parked:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	s.mu.Lock()
	w := s.workers[observed.WorkerID]
	done := w.control.done
	state := s.ledger.Workers[w.id]
	s.mu.Unlock()
	if state.Lifecycle != store.BotWorkerParked {
		t.Fatalf("not parked: %+v", state)
	}
	if _, err := s.Continue(invoke("continue"), bot.EmployeeWorkerContinueRequest{WorkerID: w.id, ExpectedSequence: state.Sequence, Message: "replace"}); !errors.Is(err, store.ErrBotConflict) {
		t.Fatalf("live continuation: %v", err)
	}
	s.mu.Lock()
	same := w.control.done == done
	s.mu.Unlock()
	if !same {
		t.Fatal("join replaced")
	}
	stopped, err := s.Stop(invoke("stop"), bot.EmployeeWorkerStopRequest{WorkerID: w.id, ExpectedSequence: state.Sequence})
	if err != nil || stopped.Snapshot.Lifecycle != store.BotWorkerFenced || stopped.Snapshot.Settlement != store.BotWorkerEffectsUnknown {
		t.Fatalf("original stop did not join: %+v %v", stopped, err)
	}
	select {
	case <-done:
	default:
		t.Fatal("original dispatch still live")
	}
}

func TestEmployeeWorkerStopJoinedApprovalParity(t *testing.T) {
	for _, live := range []bool{true, false} {
		t.Run(map[bool]string{true: "live", false: "restored"}[live], func(t *testing.T) {
			ctx, req, _ := botChatTestRequest(t)
			approval := uuid.New()
			digest := strings.Repeat("a", 64)
			w := &botEmployeeWorker{id: "waiting", pending: "dispatch", approvalID: approval, actionDigest: digest, control: &botEmployeeWorkerControl{changed: make(chan struct{})}}
			if live {
				w.control.done = make(chan struct{})
				close(w.control.done)
			}
			trace := &employeeWorkerTranscript{}
			s := &botEmployeeChatService{req: req, owner: ctx, resources: &BotChatResources{Transcript: trace}, workers: map[string]*botEmployeeWorker{w.id: w}, ledger: store.BotWorkerControlLedger{Workers: map[string]store.BotWorkerControlState{w.id: {BotID: req.Bot.ID, RunID: req.Run.ID, WorkerID: w.id, DispatchID: "dispatch", Fence: req.Run.Lease.Fence, Sequence: 1, Lifecycle: store.BotWorkerWaitingApproval, Settlement: store.BotWorkerEffectsKnown, ApprovalID: approval, ActionDigest: digest}}}}
			invoke := bot.WithEmployeeWorkerInvocation(ctx, bot.EmployeeWorkerInvocation{FunctionCallID: "stop", OriginalRun: &req})
			request := bot.EmployeeWorkerStopRequest{WorkerID: w.id, ExpectedSequence: 1}
			receipt, err := s.Stop(invoke, request)
			if err != nil || !receipt.Applied || receipt.Snapshot.Lifecycle != store.BotWorkerStopped {
				t.Fatalf("stop failed: %+v %v", receipt, err)
			}
			state := s.ledger.Workers[w.id]
			if state.ApprovalID != uuid.Nil || state.ActionDigest != "" || w.approvalID != uuid.Nil || w.pending != "" {
				t.Fatal("stopped approval retained binding")
			}
			n := len(trace.events)
			again, err := s.Stop(invoke, request)
			if err != nil || !again.Applied || len(trace.events) != n {
				t.Fatalf("stop replay not idempotent: %+v %v", again, err)
			}
		})
	}
}
