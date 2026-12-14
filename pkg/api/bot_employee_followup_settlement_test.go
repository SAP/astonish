package api

import (
	"encoding/json"
	"testing"

	"context"
	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"google.golang.org/adk/tool"
	"strings"
)

func TestEmployeeInspectedFollowupWithoutReplacement(t *testing.T) {
	for _, controlled := range []bool{false, true} {
		name := "legacy"
		if controlled {
			name = "control"
		}
		t.Run(name, func(t *testing.T) {
			ctx, req, _ := botChatTestRequest(t)
			ctx = execution.WithBotRunIdentity(ctx, req.Policy.Identity())
			ctx = execution.WithRunPolicy(ctx, req.Policy)
			ctx = agent.WithBotPolicyRuntime(ctx, agent.BotPolicyRuntime{Classifier: botChatTestClassifier{}, Guard: botChatTestGuard{}})
			a := store.BotArtifact{ID: uuid.New(), SHA256: strings.Repeat("a", 64), MediaType: "text/plain"}
			llm := NewMockLLM(TextTurn("Retained result"), TextTurn("No modification was needed"))
			constructions := 0
			resources := &BotChatResources{AppName: studioChatAppName, Transcript: &employeeWorkerTranscript{}, PublishedFiles: func() []store.BotArtifact { return []store.BotArtifact{a} }}
			resources.WorkerFactory = func(c context.Context, r BotEmployeeWorkerRequest) (*BotChatResources, error) {
				constructions++
				return &BotChatResources{Agent: agent.NewChatAgent(llm, []tool.Tool{}, nil, r.Sessions, &agent.SystemPromptBuilder{}, false, false), SessionService: r.Sessions, AppName: studioChatAppName, Cleanup: func() {}, BindArtifactCorrection: func(c context.Context, _ store.BotArtifact) (context.Context, error) { return c, nil }}, nil
			}
			s := &botEmployeeChatService{req: req, owner: ctx, resources: resources, workers: map[string]*botEmployeeWorker{}}
			defer s.close()
			invoke := func(id string) context.Context {
				return bot.WithEmployeeWorkerInvocation(ctx, bot.EmployeeWorkerInvocation{FunctionCallID: id, OriginalRun: &req})
			}
			var id string
			var sequence int64
			if controlled {
				r, e := s.Start(invoke("start"), bot.EmployeeWorkerStartRequest{Message: "Create result"})
				if e != nil {
					t.Fatal(e)
				}
				id = r.Snapshot.WorkerID
				snap, e := s.Await(ctx, bot.EmployeeWorkerAwaitRequest{WorkerID: id, ExpectedSequence: r.Snapshot.Sequence, Condition: bot.EmployeeWorkerWaitTerminal, WaitMillis: 1000})
				if e != nil {
					t.Fatal(e)
				}
				sequence = snap.Sequence
			} else {
				r, e := s.Send(ctx, bot.EmployeeChatRequest{Message: "Create result"})
				if e != nil {
					t.Fatal(e)
				}
				id = r.WorkerID
			}
			raw, _ := json.Marshal(a)
			s.mu.Lock()
			s.completion.reportBodies["employee-inspection:"+a.ID.String()] = string(raw)
			s.mu.Unlock()
			if controlled {
				r, e := s.Continue(invoke("followup"), bot.EmployeeWorkerContinueRequest{WorkerID: id, ExpectedSequence: sequence, Message: "Check whether modification is possible"})
				if e != nil {
					t.Fatal(e)
				}
				_, e = s.Await(ctx, bot.EmployeeWorkerAwaitRequest{WorkerID: id, ExpectedSequence: r.Snapshot.Sequence, Condition: bot.EmployeeWorkerWaitTerminal, WaitMillis: 1000})
				if e != nil {
					t.Fatal(e)
				}
			} else {
				if _, e := s.Send(ctx, bot.EmployeeChatRequest{WorkerID: id, Message: "Check whether modification is possible"}); e != nil {
					t.Fatal(e)
				}
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			if e := s.finalizationErrorLocked(); e != nil {
				t.Fatalf("settled no-change followup blocked finalization: %v", e)
			}
			if s.completion.reportBodies["employee-inspection:"+a.ID.String()] != string(raw) {
				t.Fatal("immutable inspection was erased by a conversational followup")
			}
			for k := range s.completion.reportBodies {
				if strings.HasPrefix(k, "employee-correction:") {
					t.Fatal("followup manufactured a replacement obligation")
				}
			}
			if constructions != 1 {
				t.Fatalf("worker rebuilt: %d", constructions)
			}
		})
	}
}
