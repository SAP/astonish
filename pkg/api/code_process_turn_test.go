package api

import (
	"context"
	"encoding/json"
	"errors"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
	"iter"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/agentteam"
	"github.com/SAP/astonish/pkg/process"
)

func TestCodeTurnContextRequiresRequest(t *testing.T) {
	if res := runCodeTurn(codeTurnContext{}, codeTurnSpec{SessionID: "s"}); !errors.Is(res.Err, errCodeTurnNoContext) {
		t.Fatalf("zero context = %v", res.Err)
	}
}

func TestCodeTurnRequestFlagsPerKind(t *testing.T) {
	for kind, want := range map[codeTurnKind][2]bool{
		codeTurnNormal:  {false, false},
		codeTurnPlan:    {true, false},
		codeTurnExecute: {false, true},
	} {
		req := codeTurnRequest(codeTurnSpec{SessionID: "s", Message: "m", Kind: kind, SystemContext: "ctx"})
		if req.GraphPlanMode != want[0] || req.ApprovedPlanExecution != want[1] {
			t.Fatalf("%s: %+v", kind, req)
		}
		if req.AppName != CodeCloudAppName || !req.AutoApprove || req.SystemContext != "ctx" || req.PlanMode {
			t.Fatalf("%s: %+v", kind, req)
		}
		if err := validateGraphPlanChatRequest(req, req.AppName); err != nil {
			t.Fatalf("%s: request rejected by chat validation: %v", kind, err)
		}
	}
}

// runCodeTurnThroughEnv runs runCodeTurn inside a real authenticated
// request of the HTTP acceptance env and returns its result.
func runCodeTurnThroughEnv(t *testing.T, env *memoryHTTPAcceptance, spec codeTurnSpec) codeTurnResult {
	t.Helper()
	type out struct {
		Err     string
		Final   string
		In, Out int64
	}
	path := "/test/code-turn/" + spec.SessionID
	env.Router.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
		res := runCodeTurn(newCodeTurnContext(r), spec)
		o := out{Final: res.FinalText, In: res.Usage.InputTokens, Out: res.Usage.OutputTokens}
		if res.Err != nil {
			o.Err = res.Err.Error()
		}
		_ = json.NewEncoder(w).Encode(o)
	}).Methods(http.MethodPost)
	resp := env.Request(t, http.MethodPost, path, nil, memoryIdentityAdmin)
	defer resp.Body.Close()
	var o out
	if err := json.NewDecoder(resp.Body).Decode(&o); err != nil {
		t.Fatal(err)
	}
	res := codeTurnResult{FinalText: o.Final, Usage: process.Usage{InputTokens: o.In, OutputTokens: o.Out}}
	if o.Err != "" {
		res.Err = errors.New(o.Err)
	}
	return res
}

func TestRunCodeTurnUsesHandlerAndObservesCompletion(t *testing.T) {
	env := setupMemoryHTTPAcceptance(t, NewMockLLM(TextTurn("hello"), TextTurnWithUsage("stage done", 11, 7, 18)), nil)
	old := codeTurnAppName
	codeTurnAppName = studioChatAppName // no sandbox in this env
	t.Cleanup(func() { codeTurnAppName = old })

	events := env.Turn(t, "", "hello", false)
	id := toString(assertHasEvent(t, events, "session").Data["sessionId"])

	// Observe the runner the handler registers for the internal turn.
	var seen *ChatRunner
	activeDuring := false
	prev := codeTurnObserverHook
	codeTurnObserverHook = func(cr *ChatRunner) {
		seen = cr
		activeDuring = codeRunnerActive(id)
	}
	t.Cleanup(func() { codeTurnObserverHook = prev })

	res := runCodeTurnThroughEnv(t, env, codeTurnSpec{SessionID: id, Message: "**Orchestrator → Developer: Implement**\nGo", Kind: codeTurnNormal})
	if res.Err != nil {
		t.Fatalf("turn err: %v", res.Err)
	}
	if res.FinalText != "stage done" || res.Usage.InputTokens != 11 || res.Usage.OutputTokens != 7 {
		t.Fatalf("result = %+v", res)
	}
	if seen == nil || !activeDuring {
		t.Fatalf("runner not registered during the turn (seen=%v active=%v)", seen != nil, activeDuring)
	}
	if codeRunnerActive(id) {
		t.Fatal("runner still active after the turn returned")
	}
	// The stage message is an ordinary persisted user message.
	detail := env.Detail(t, id)
	found := false
	for _, m := range detail.Messages {
		if m.Type == "user" && strings.HasPrefix(m.Content, "**Orchestrator") {
			found = true
		}
	}
	if !found {
		t.Fatalf("stage header not in history: %+v", detail.Messages)
	}
}

func TestRunCodeTurnBusySession(t *testing.T) {
	env := setupMemoryHTTPAcceptance(t, NewMockLLM(TextTurn("hello")), nil)
	old := codeTurnAppName
	codeTurnAppName = studioChatAppName
	t.Cleanup(func() { codeTurnAppName = old })
	events := env.Turn(t, "", "hello", false)
	id := toString(assertHasEvent(t, events, "session").Data["sessionId"])

	runner := newChatRunner(id, env.UserID, studioChatAppName, false)
	getChatRunnerRegistry().Register(id, runner)
	defer getChatRunnerRegistry().Unregister(id)
	defer runner.Stop()
	res := runCodeTurnThroughEnv(t, env, codeTurnSpec{SessionID: id, Message: "x"})
	if res.Err == nil || res.Err.Error() != errCodeTurnBusy.Error() {
		t.Fatalf("busy = %v", res.Err)
	}
}

// TestRunCodeTurnStopsRunnerRegisteredAfterStop: a role turn whose attempt
// was stopped (or whose admission fails) before its runner registered is
// stopped at registration: pause/delete cannot miss it.
func TestRunCodeTurnStopsRunnerRegisteredAfterStop(t *testing.T) {
	for _, tc := range []struct {
		name string
		spec func() codeTurnSpec
	}{
		{"attempt-context-cancelled", func() codeTurnSpec {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return codeTurnSpec{Stop: ctx}
		}},
		{"admission-refused", func() codeTurnSpec { return codeTurnSpec{Admit: func() bool { return false }} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := setupMemoryHTTPAcceptance(t, NewMockLLM(TextTurn("hello"), TextTurn("should not matter")), nil)
			old := codeTurnAppName
			codeTurnAppName = studioChatAppName
			t.Cleanup(func() { codeTurnAppName = old })
			events := env.Turn(t, "", "hello", false)
			id := toString(assertHasEvent(t, events, "session").Data["sessionId"])
			var seen *ChatRunner
			prev := codeTurnObserverHook
			codeTurnObserverHook = func(cr *ChatRunner) { seen = cr }
			t.Cleanup(func() { codeTurnObserverHook = prev })
			spec := tc.spec()
			spec.SessionID, spec.Message = id, "work"
			runCodeTurnThroughEnv(t, env, spec)
			if seen == nil {
				t.Fatal("no runner registered")
			}
			if c := seen.Completion(); c.Err == nil && seen.ctx.Err() == nil {
				t.Fatalf("the runner was not stopped: %+v", c)
			}
		})
	}
}

// TestRunCodeTurnRefusedRunnerDoesNoWork: a runner refused at registration
// (admission could not verify its attempt) never calls the model.
func TestRunCodeTurnRefusedRunnerDoesNoWork(t *testing.T) {
	llm := NewMockLLM(TextTurn("hello"), TextTurn("must not run"))
	env := setupMemoryHTTPAcceptance(t, llm, nil)
	old := codeTurnAppName
	codeTurnAppName = studioChatAppName
	t.Cleanup(func() { codeTurnAppName = old })
	events := env.Turn(t, "", "hello", false)
	id := toString(assertHasEvent(t, events, "session").Data["sessionId"])
	before := len(llm.Calls)
	runCodeTurnThroughEnv(t, env, codeTurnSpec{SessionID: id, Message: "work", Admit: func() bool { return false }})
	if got := len(llm.Calls) - before; got != 0 {
		t.Fatalf("a refused turn called the model %d time(s)", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	runCodeTurnThroughEnv(t, env, codeTurnSpec{SessionID: id, Message: "work", Stop: ctx})
	if got := len(llm.Calls) - before; got != 0 {
		t.Fatalf("an already-stopped turn called the model %d time(s)", got)
	}
}

// TestCodeTeamOrchestratorTurnBoundToPassContext: through the production
// adapter, an Orchestrator turn (no role) is bound to the context the
// engine runs it with: once that context ends (the lease lost or about to
// expire), its runner is stopped and calls no model.
func TestCodeTeamOrchestratorTurnBoundToPassContext(t *testing.T) {
	var got codeTurnSpec
	env := &codeProcessEnv{turn: func(spec codeTurnSpec) codeTurnResult { got = spec; return codeTurnResult{} }}
	ctx, cancel := context.WithCancel(context.Background())
	codeTeam{e: env}.RunTurn(ctx, agentteam.TurnSpec{SessionID: "main", MainSessionID: "main", Message: "reports"})
	if got.Stop == nil {
		t.Fatal("the Orchestrator turn is not bound to the pass context")
	}
	cancel()
	if got.Stop.Err() == nil {
		t.Fatal("the bound context does not follow the pass")
	}

	// End to end: an Orchestrator turn whose pass context already ended
	// never calls the model.
	llm := NewMockLLM(TextTurn("hello"), TextTurn("must not run"))
	acc := setupMemoryHTTPAcceptance(t, llm, nil)
	old := codeTurnAppName
	codeTurnAppName = studioChatAppName
	t.Cleanup(func() { codeTurnAppName = old })
	events := acc.Turn(t, "", "hello", false)
	id := toString(assertHasEvent(t, events, "session").Data["sessionId"])
	before := len(llm.Calls)
	runCodeTurnThroughEnv(t, acc, codeTurnSpec{SessionID: id, Message: "reports", Stop: got.Stop})
	if n := len(llm.Calls) - before; n != 0 {
		t.Fatalf("an Orchestrator turn past its lease called the model %d time(s)", n)
	}
}

// TestCodeTeamActiveLeadRunnerStopsOnPassCancel: the takeover case. A Lead
// (Orchestrator) turn whose runner is already active is stopped when the
// pass context ends (the lease lost or about to expire), and runCodeTurn
// returns.
func TestCodeTeamActiveLeadRunnerStopsOnPassCancel(t *testing.T) {
	// The first model call answers (the session is created); later calls
	// block until their context ends, like a model that is still working.
	answerFirst := &firstThenBlockLLM{}
	acc := setupMemoryHTTPAcceptance(t, &MockLLM{turnIndex: -1, funcLLM: answerFirst}, nil)
	old := codeTurnAppName
	codeTurnAppName = studioChatAppName
	t.Cleanup(func() { codeTurnAppName = old })
	events := acc.Turn(t, "", "hello", false)
	id := toString(assertHasEvent(t, events, "session").Data["sessionId"])
	pass, cancel := context.WithCancel(context.Background())
	registered := make(chan *ChatRunner, 1)
	prev := codeTurnObserverHook
	codeTurnObserverHook = func(cr *ChatRunner) { registered <- cr }
	t.Cleanup(func() { codeTurnObserverHook = prev })
	done := make(chan codeTurnResult, 1)
	go func() {
		done <- runCodeTurnThroughEnv(t, acc, codeTurnSpec{SessionID: id, Message: "reports", Stop: pass})
	}()
	var runner *ChatRunner
	select {
	case runner = <-registered:
	case <-time.After(10 * time.Second):
		t.Fatal("the Lead turn never started")
	}
	time.Sleep(100 * time.Millisecond) // the runner is working (blocked in the model)
	if runner.IsDone() {
		t.Fatal("the runner finished before the pass was cancelled")
	}
	cancel() // the lease is lost
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the active Lead runner kept running after the pass was cancelled")
	}
	if !runner.IsDone() {
		t.Fatal("runner still active")
	}
}

// firstThenBlockLLM answers its first call with text and blocks every later
// call until the call's context is cancelled.
type firstThenBlockLLM struct{ calls atomic.Int32 }

func (l *firstThenBlockLLM) GenerateContent(ctx context.Context, _ *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		if l.calls.Add(1) == 1 {
			yield(&model.LLMResponse{Content: &genai.Content{Role: "model", Parts: []*genai.Part{{Text: "hello"}}}, TurnComplete: true}, nil)
			return
		}
		<-ctx.Done()
		yield(nil, ctx.Err())
	}
}
