package api

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
)

func TestEmployeeWorkerControlCapability(t *testing.T) {
	if _, ok := any(&botEmployeeChatService{}).(bot.EmployeeWorkerControlService); !ok {
		t.Fatal("production Employee service has no active worker control capability")
	}
}

// Live regression (run c1e5c8e0): the Employee awaited/observed an
// employee_chat worker id; the authority-shaped error was unrecoverable and
// failed the assignment. An unknown or uncontrolled handle is a correctable call.
func TestEmployeeWorkerObserveUncontrolledHandleIsCorrectable(t *testing.T) {
	ctx, req, _ := botChatTestRequest(t)
	s := &botEmployeeChatService{req: req, owner: ctx, workers: map[string]*botEmployeeWorker{"chat-worker": {id: "chat-worker"}}}
	for _, id := range []string{"chat-worker", "missing"} {
		_, err := s.Observe(ctx, bot.EmployeeWorkerObserveRequest{WorkerID: id})
		var argument *bot.ToolArgumentError
		if !errors.As(err, &argument) || errors.Is(err, store.ErrBotForbidden) {
			t.Fatalf("%s: want correctable argument error, got %v", id, err)
		}
	}
}

func TestEmployeeWorkerControlWatchdog(t *testing.T) {
	ctx, req, _ := botChatTestRequest(t)
	now := time.Now()
	s := &botEmployeeChatService{req: req, owner: ctx, resources: &BotChatResources{Transcript: &employeeWorkerTranscript{}}, workers: map[string]*botEmployeeWorker{}, clock: &botEmployeeWorkerClock{Now: func() time.Time { return now }, After: func(time.Duration) <-chan time.Time { ch := make(chan time.Time, 1); ch <- now; return ch }}}
	w := &botEmployeeWorker{id: "watchdog", control: &botEmployeeWorkerControl{changed: make(chan struct{}), lastProductive: now.Add(-2 * time.Minute)}}
	s.workers[w.id] = w
	s.ledger.Workers = map[string]store.BotWorkerControlState{w.id: {BotID: req.Bot.ID, RunID: req.Run.ID, WorkerID: w.id, DispatchID: "dispatch", Fence: req.Run.Lease.Fence, Sequence: 1, Lifecycle: store.BotWorkerRunning, Settlement: store.BotWorkerEffectsUnsettled}}
	w.control.lastActivity = now // Heartbeats must not reset productive time.
	before := s.ledger.Workers[w.id].Sequence
	out, err := s.Await(ctx, bot.EmployeeWorkerAwaitRequest{WorkerID: w.id, ExpectedSequence: before, Condition: bot.EmployeeWorkerWaitTerminal, WaitMillis: 5})
	if err != nil || !w.control.intervention || out.Sequence != before+1 {
		t.Fatalf("missing activity-only stall intervention: %+v %v", out, err)
	}
	_, err = s.Await(ctx, bot.EmployeeWorkerAwaitRequest{WorkerID: w.id, ExpectedSequence: out.Sequence, Condition: bot.EmployeeWorkerWaitTerminal, WaitMillis: 1})
	if err != nil || s.ledger.Workers[w.id].Sequence != before+1 {
		t.Fatalf("unchanged fingerprint was not coalesced: %v", err)
	}
}

func TestEmployeeWorkerControlProductiveFingerprint(t *testing.T) {
	ctx, req, _ := botChatTestRequest(t)
	now := time.Now()
	ref := store.BotContentRef{Format: store.BotContentFormatVersion, Scope: store.BotContentScope{BotID: req.Bot.ID, OwnerID: req.Bot.OwnerID.String()}, Kind: store.BotContentArtifact, Key: "result.txt", SHA256: strings.Repeat("a", 64), SizeBytes: 1, Revision: 1}
	var files []store.BotArtifact
	s := &botEmployeeChatService{req: req, owner: ctx, resources: &BotChatResources{Transcript: &employeeWorkerTranscript{}, PublishedFiles: func() []store.BotArtifact { return files }}, workers: map[string]*botEmployeeWorker{}, clock: &botEmployeeWorkerClock{Now: func() time.Time { return now }}}
	w := &botEmployeeWorker{id: "productive", control: &botEmployeeWorkerControl{changed: make(chan struct{}), lastProductive: now.Add(-time.Minute)}}
	s.workers[w.id] = w
	s.ledger.Workers = map[string]store.BotWorkerControlState{w.id: {BotID: req.Bot.ID, RunID: req.Run.ID, WorkerID: w.id, DispatchID: "dispatch", Fence: req.Run.Lease.Fence, Sequence: 1, Lifecycle: store.BotWorkerRunning, Settlement: store.BotWorkerEffectsUnsettled}}
	if err := s.productiveWorkerBoundary(ctx, w); err != nil {
		t.Fatal(err)
	}
	if s.ledger.Workers[w.id].Sequence != 1 {
		t.Fatal("empty boundary counted as productive")
	}
	files = []store.BotArtifact{{ContentRef: &ref}}
	if err := ref.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := s.productiveWorkerBoundary(ctx, w); err != nil {
		t.Fatal(err)
	}
	first := s.ledger.Workers[w.id]
	if first.Sequence != 2 || first.ProgressFingerprint == "" {
		t.Fatalf("missing digest-bound progress: %+v", first)
	}
	now = now.Add(time.Minute)
	if err := s.productiveWorkerBoundary(ctx, w); err != nil {
		t.Fatal(err)
	}
	if s.ledger.Workers[w.id].Sequence != first.Sequence || w.control.lastProductive.Equal(now) {
		t.Fatal("unchanged artifact reset productive clock")
	}
	ref.Revision++
	ref.SHA256 = strings.Repeat("b", 64)
	if err := s.productiveWorkerBoundary(ctx, w); err != nil {
		t.Fatal(err)
	}
	if s.ledger.Workers[w.id].ProgressFingerprint == first.ProgressFingerprint {
		t.Fatal("new immutable revision did not change fingerprint")
	}
}

func TestEmployeeWorkerControlFinalizationJoinedAndReceipts(t *testing.T) {
	for _, tc := range []struct {
		name         string
		live         bool
		unapplied    bool
		wantConflict bool
		lifecycle    store.BotWorkerLifecycle
	}{
		{"joined", false, false, false, store.BotWorkerCompleted},
		{"terminal-before-join", true, false, true, store.BotWorkerCompleted},
		{"restored-unapplied-steering", false, true, true, store.BotWorkerCompleted},
		{"queued", false, false, true, store.BotWorkerQueued},
		{"running", false, false, true, store.BotWorkerRunning},
		{"parked", false, false, true, store.BotWorkerParked},
		{"stop-requested", false, false, true, store.BotWorkerStopRequested},
	} {
		t.Run(tc.name, func(t *testing.T) {
			done := make(chan struct{})
			if !tc.live {
				close(done)
			}
			state := store.BotWorkerControlState{Lifecycle: tc.lifecycle, Settlement: store.BotWorkerEffectsKnown}
			if tc.unapplied {
				state.CommandKinds = map[string]store.BotWorkerControlEvent{"steer": store.BotWorkerSteerAccepted}
			}
			s := &botEmployeeChatService{workers: map[string]*botEmployeeWorker{"w": {id: "w", control: &botEmployeeWorkerControl{done: done}}}, ledger: store.BotWorkerControlLedger{Workers: map[string]store.BotWorkerControlState{"w": state}}}
			if err := s.finalizationErrorLocked(); errors.Is(err, store.ErrBotConflict) != tc.wantConflict {
				t.Fatalf("finalization conflict=%v: %v", tc.wantConflict, err)
			}
		})
	}
}

func TestEmployeeWorkerControlAfterFinalRejectsDispatch(t *testing.T) {
	ctx, req, _ := botChatTestRequest(t)
	s := &botEmployeeChatService{req: req, closed: true}
	ctx = bot.WithEmployeeWorkerInvocation(ctx, bot.EmployeeWorkerInvocation{FunctionCallID: "after-final", OriginalRun: &req})
	for name, dispatch := range map[string]func() error{
		"start": func() error { _, e := s.Start(ctx, bot.EmployeeWorkerStartRequest{Message: "work"}); return e },
		"continue": func() error {
			_, e := s.Continue(ctx, bot.EmployeeWorkerContinueRequest{WorkerID: "w", Message: "continue"})
			return e
		},
		"steer": func() error {
			_, e := s.Steer(ctx, bot.EmployeeWorkerSteerRequest{WorkerID: "w", Message: "correct"})
			return e
		},
		"send": func() error { _, e := s.Send(ctx, bot.EmployeeChatRequest{Message: "work"}); return e },
	} {
		t.Run(name, func(t *testing.T) {
			if e := dispatch(); !errors.Is(e, store.ErrBotConflict) {
				t.Fatalf("closed assignment dispatch: %v", e)
			}
		})
	}
}

func TestEmployeeWorkerControlTerminalAwaitJoins(t *testing.T) {
	ctx, req, _ := botChatTestRequest(t)
	done := make(chan struct{})
	w := &botEmployeeWorker{id: "joined", control: &botEmployeeWorkerControl{changed: make(chan struct{}), done: done}}
	s := &botEmployeeChatService{req: req, workers: map[string]*botEmployeeWorker{w.id: w}, ledger: store.BotWorkerControlLedger{Workers: map[string]store.BotWorkerControlState{w.id: {Sequence: 2, Lifecycle: store.BotWorkerCompleted, Settlement: store.BotWorkerEffectsKnown}}}}
	go func() { time.Sleep(5 * time.Millisecond); close(done) }()
	out, err := s.Await(ctx, bot.EmployeeWorkerAwaitRequest{WorkerID: w.id, ExpectedSequence: 1, Condition: bot.EmployeeWorkerWaitTerminal, WaitMillis: 1000})
	if err != nil || out.Lifecycle != store.BotWorkerCompleted {
		t.Fatalf("terminal wait: %+v %v", out, err)
	}
	select {
	case <-done:
	default:
		t.Fatal("terminal wait returned before join")
	}
	if err := s.finalizationErrorLocked(); err != nil {
		t.Fatal(err)
	}
}

func TestEmployeeWorkerControlCancellationAuthority(t *testing.T) {
	ctx, req, _ := botChatTestRequest(t)
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	s := &botEmployeeChatService{req: req}
	ctx = bot.WithEmployeeWorkerInvocation(ctx, bot.EmployeeWorkerInvocation{FunctionCallID: "cancelled", OriginalRun: &req})
	if _, err := s.Start(ctx, bot.EmployeeWorkerStartRequest{Message: "work"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled start: %v", err)
	}
	if _, err := s.Observe(ctx, bot.EmployeeWorkerObserveRequest{WorkerID: "w"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled observation: %v", err)
	}
	if len(s.workers) != 0 || len(s.ledger.Workers) != 0 {
		t.Fatal("cancelled caller acquired worker authority")
	}
}

func TestEmployeeWorkerControlDurableLoop(t *testing.T) {
	ctx, req, _ := botChatTestRequest(t)
	ctx = execution.WithBotRunIdentity(ctx, req.Policy.Identity())
	ctx = execution.WithRunPolicy(ctx, req.Policy)
	ctx = agent.WithBotPolicyRuntime(ctx, agent.BotPolicyRuntime{Classifier: botChatTestClassifier{}, Guard: botChatTestGuard{}})
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	var constructions atomic.Int64
	read, err := functiontool.New(functiontool.Config{Name: "read_file", Description: "Read controlled source"}, func(c tool.Context, _ map[string]any) (map[string]any, error) {
		close(entered)
		select {
		case <-release:
		case <-c.Done():
			return nil, c.Err()
		}
		return map[string]any{"content": "PRIVATE_BOUND_EVIDENCE"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	llm := NewMockLLM(ToolCallTurn("read_file", map[string]any{"path": "source"}), TextTurn("PRIVATE_WORKER"), TextTurn("PRIVATE_CORRECTION"))
	trace := &employeeWorkerTranscript{}
	resources := &BotChatResources{AppName: studioChatAppName, Transcript: trace}
	resources.WorkerFactory = func(c context.Context, r BotEmployeeWorkerRequest) (*BotChatResources, error) {
		constructions.Add(1)
		if hook := agent.BotWorkerBoundaryFromContext(c); hook == nil || !hook.WorkerOnly {
			return nil, errors.New("private invocation lost WorkerOnly before factory construction")
		}
		return &BotChatResources{Agent: agent.NewChatAgent(llm, []tool.Tool{read}, nil, r.Sessions, &agent.SystemPromptBuilder{}, false, false), SessionService: r.Sessions, AppName: studioChatAppName, Cleanup: func() {}}, nil
	}
	s := &botEmployeeChatService{req: req, owner: ctx, resources: resources, workers: map[string]*botEmployeeWorker{}}
	defer s.close()
	invoke := func(id string) context.Context {
		return bot.WithEmployeeWorkerInvocation(ctx, bot.EmployeeWorkerInvocation{FunctionCallID: id, OriginalRun: &req})
	}
	first, err := s.Start(invoke("start"), bot.EmployeeWorkerStartRequest{Message: "Inspect source"})
	if err != nil {
		t.Fatal(err)
	}
	if first.Snapshot.Lifecycle != store.BotWorkerQueued || first.Snapshot.Result != nil {
		t.Fatalf("handle not committed before execution: %+v", first)
	}
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if r, e := s.Send(ctx, bot.EmployeeChatRequest{WorkerID: first.Snapshot.WorkerID, Message: "do not overlap"}); e != nil || r.Status != bot.EmployeeChatPartial {
		t.Fatalf("legacy Send overlapped controlled dispatch: %+v %v", r, e)
	}
	duplicate, err := s.Start(invoke("start"), bot.EmployeeWorkerStartRequest{Message: "Inspect source"})
	if err != nil || duplicate.Command != first.Command {
		t.Fatalf("duplicate %+v %v", duplicate, err)
	}
	if _, err = s.Start(invoke("start"), bot.EmployeeWorkerStartRequest{Message: "different"}); !errors.Is(err, store.ErrBotConflict) {
		t.Fatalf("changed reuse %v", err)
	}
	snapshot, err := s.Observe(ctx, bot.EmployeeWorkerObserveRequest{WorkerID: first.Snapshot.WorkerID})
	if err != nil {
		t.Fatal(err)
	}
	llm.mu.Lock()
	calls := len(llm.Calls)
	llm.mu.Unlock()
	for range 4 {
		if _, err = s.Observe(ctx, bot.EmployeeWorkerObserveRequest{WorkerID: snapshot.WorkerID}); err != nil {
			t.Fatal(err)
		}
	}
	wait, err := s.Await(ctx, bot.EmployeeWorkerAwaitRequest{WorkerID: snapshot.WorkerID, ExpectedSequence: snapshot.Sequence, Condition: bot.EmployeeWorkerWaitTerminal, WaitMillis: 2})
	if err != nil || wait.Sequence != snapshot.Sequence {
		t.Fatalf("wait %+v %v", wait, err)
	}
	llm.mu.Lock()
	after := len(llm.Calls)
	llm.mu.Unlock()
	if after != calls {
		t.Fatal("observation dispatched model")
	}
	steering := bot.EmployeeWorkerSteerRequest{WorkerID: snapshot.WorkerID, ExpectedSequence: snapshot.Sequence, Message: "TARGETED_CORRECTION"}
	receipt, err := s.Steer(invoke("steer"), steering)
	if err != nil || receipt.Applied {
		t.Fatalf("steer %+v %v", receipt, err)
	}
	if _, err = s.Steer(invoke("stale"), steering); !errors.Is(err, store.ErrBotConflict) {
		t.Fatalf("stale CAS %v", err)
	}
	close(release)
	final, err := s.Await(ctx, bot.EmployeeWorkerAwaitRequest{WorkerID: snapshot.WorkerID, ExpectedSequence: receipt.Snapshot.Sequence, Condition: bot.EmployeeWorkerWaitTerminal, WaitMillis: 1000})
	if err != nil || final.Lifecycle != store.BotWorkerCompleted || final.Result == nil {
		t.Fatalf("settlement %+v %v", final, err)
	}
	applied, err := s.Steer(invoke("steer"), steering)
	if err != nil || !applied.Applied {
		t.Fatalf("not applied exactly once %+v %v", applied, err)
	}
	llm.mu.Lock()
	raw, _ := json.Marshal(llm.Calls[1])
	llm.mu.Unlock()
	if strings.Count(string(raw), "TARGETED_CORRECTION") != 1 {
		t.Fatalf("steering request %s", raw)
	}
	continued, err := s.Continue(invoke("continue"), bot.EmployeeWorkerContinueRequest{WorkerID: snapshot.WorkerID, ExpectedSequence: final.Sequence, Message: "Improve retained result"})
	if err != nil {
		t.Fatal(err)
	}
	final, err = s.Await(ctx, bot.EmployeeWorkerAwaitRequest{WorkerID: snapshot.WorkerID, ExpectedSequence: continued.Snapshot.Sequence, Condition: bot.EmployeeWorkerWaitTerminal, WaitMillis: 1000})
	if err != nil || final.Result == nil || final.Result.PrivateText != "PRIVATE_CORRECTION" || constructions.Load() != 1 {
		t.Fatalf("retained continuation %+v %v constructions=%d", final, err, constructions.Load())
	}
	llm.mu.Lock()
	raw, _ = json.Marshal(llm.Calls[2])
	llm.mu.Unlock()
	if !strings.Contains(string(raw), "PRIVATE_BOUND_EVIDENCE") || !strings.Contains(string(raw), "PRIVATE_WORKER") {
		t.Fatalf("lost history %s", raw)
	}
	restored := &botEmployeeChatService{req: req, owner: ctx, resources: resources, workers: map[string]*botEmployeeWorker{}}
	if err = restored.restore(botConversationAppendEvents{appended: trace.events}); err != nil {
		t.Fatal(err)
	}
	replay, err := restored.Start(invoke("start"), bot.EmployeeWorkerStartRequest{Message: "Inspect source"})
	if err != nil || replay.Command != first.Command {
		t.Fatalf("restored receipt %+v %v", replay, err)
	}
}
