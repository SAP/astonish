package api

import (
	"context"
	"errors"
	"testing"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
)

func TestEmployeeDiscardableWorkerMerge(t *testing.T) {
	for _, mode := range []string{"feedback", "no-final", "unknown-write", "missing-response", "unverified", "pending", "unsafe", "native", "blocked"} {
		t.Run(mode, func(t *testing.T) {
			failed := ChatCompletion{Usage: store.BotUsage{ToolCalls: 1}, toolResponses: 1, Report: store.BotReport{EffectState: store.BotReportEffectsReadOnly}, Err: &botToolFeedbackError{cause: errors.New("source unavailable"), recoverable: true}}
			switch mode {
			case "no-final":
				failed.Err = nil
			case "unknown-write":
				failed.Report.EffectState = store.BotReportEffectsUnknown
			case "missing-response":
				failed.toolResponses = 0
			case "unverified":
				failed.Report.Unverified = []string{"effect unverified"}
			case "pending":
				failed.pendingControls = []botWorkPendingControl{{}}
			case "unsafe":
				failed.Err = errors.Join(failed.Err, bot.ErrProgressBoundaryUnsafe)
			case "native":
				failed.Err = errors.Join(failed.Err, errors.New("persistence failed"))
			case "blocked":
				failed.Blocked = true
			}
			if botEmployeeWorkerEstablishedFinal(failed) {
				t.Fatal("failed worker became successful evidence")
			}
			aggregate := ChatCompletion{}
			mergeBotEmployeeCompletion(&aggregate, failed)
			successful := ChatCompletion{Final: true, FinalEventID: "second-final", FinalText: "Available source evidence", Usage: store.BotUsage{ToolCalls: 1}, toolResponses: 1, Report: store.BotReport{EffectState: store.BotReportEffectsReadOnly}}
			mergeBotEmployeeCompletion(&aggregate, successful)
			employee := ChatCompletion{Final: true, FinalEventID: "employee-final", FinalText: "Employee's answer from the available source", Report: store.BotReport{EffectState: store.BotReportEffectsReadOnly}}
			mergeBotEmployeeCompletion(&employee, aggregate)
			wantSafe := mode == "feedback" || mode == "no-final"
			if got := store.BotReportIsReadOnlyResult(employee.Report); got != wantSafe {
				t.Fatalf("safe=%v want=%v report=%+v", got, wantSafe, employee.Report)
			}
			if employee.FinalText != "Employee's answer from the available source" || employee.Usage.ToolCalls != 2 {
				t.Fatalf("Employee evidence replaced: %+v", employee)
			}
			if mode == "unverified" && len(employee.Report.Unverified) != 1 {
				t.Fatal("true unverified flag stripped")
			}
		})
	}
}

func TestEmployeeFailedReadWorkerThenSuccessfulWorker(t *testing.T) {
	for _, mode := range []string{"feedback", "no-data", "unknown-write"} {
		t.Run(mode, func(t *testing.T) {
			ctx, req, ss := botChatTestRequest(t)
			ctx = execution.WithBotRunIdentity(ctx, req.Policy.Identity())
			ctx = execution.WithRunPolicy(ctx, req.Policy)
			ctx, _ = bot.WithToolOutcomes(ctx)
			ctx = agent.WithBotPolicyRuntime(ctx, agent.BotPolicyRuntime{Classifier: botReportTestClassifier{effect: execution.EffectRead, verified: true}, Guard: botChatTestGuard{}})
			constructions := 0
			resources := &BotChatResources{AppName: studioChatAppName, Transcript: &employeeWorkerTranscript{}}
			resources.WorkerFactory = func(c context.Context, w BotEmployeeWorkerRequest) (*BotChatResources, error) {
				constructions++
				first := constructions == 1
				read, err := functiontool.New(functiontool.Config{Name: "read_file", Description: "Controlled source"}, func(tc tool.Context, args map[string]any) (map[string]any, error) {
					if first {
						if mode == "unknown-write" {
							bot.RecordToolOutcome(tc, tc.FunctionCallID(), bot.ToolOutcome{ReceiptConflict: true, Unverified: []string{"started write uncertain"}})
						}
						if mode == "no-data" {
							return map[string]any{"content": nil}, nil
						}
						return map[string]any{"error": "source unavailable"}, nil
					}
					return map[string]any{"content": "Available source evidence"}, nil
				})
				if err != nil {
					t.Fatal(err)
				}
				turns := []*MockTurn{ToolCallTurn("read_file", map[string]any{"path": "source"}), TextTurn("Available source evidence")}
				if first {
					turns[1] = &MockTurn{TurnComplete: true}
				}
				chat := agent.NewChatAgent(NewMockLLM(turns...), []tool.Tool{read}, nil, w.Sessions, &agent.SystemPromptBuilder{}, false, false)
				chat.ToolIndex = agent.NewLexicalToolIndex()
				if err := chat.ToolIndex.PrimeTools(c, []tool.Tool{read}, nil); err != nil {
					t.Fatal(err)
				}
				return &BotChatResources{Agent: chat, AppName: studioChatAppName, Cleanup: func() {}}, nil
			}
			s := &botEmployeeChatService{req: req, resources: resources, workers: map[string]*botEmployeeWorker{}}
			defer s.close()
			failed, err := s.Send(ctx, bot.EmployeeChatRequest{Message: "Try source one"})
			if err != nil {
				t.Fatal(err)
			}
			if failed.Status != bot.EmployeeChatFailed || failed.PrivateText != "" || len(failed.Artifacts) != 0 {
				t.Fatalf("nil source body became success: %+v", failed)
			}
			if mode == "unknown-write" {
				if s.workers[failed.WorkerID].pending == "" || s.completion.Report.EffectState != store.BotReportEffectsUncertain {
					t.Fatalf("unknown effects unfenced: %+v", s.completion)
				}
				return
			}
			if s.workers[failed.WorkerID].pending != "" {
				t.Fatal("settled read failure retained pending dispatch")
			}
			successful, err := s.Send(ctx, bot.EmployeeChatRequest{Message: "Try available source two"})
			if err != nil || successful.Status != bot.EmployeeChatCompleted || successful.WorkerID == failed.WorkerID {
				t.Fatalf("second worker failed: %+v %v", successful, err)
			}
			employee := ChatCompletion{Final: true, FinalEventID: "employee-final", FinalText: "Employee answer from second source", Report: store.BotReport{EffectState: store.BotReportEffectsReadOnly}}
			mergeBotEmployeeCompletion(&employee, s.completion)
			if !store.BotReportIsReadOnlyResult(employee.Report) || employee.FinalText != "Employee answer from second source" {
				t.Fatalf("failed worker poisoned Employee: %+v", employee)
			}
			// Exercise the actual Employee finalization boundary, not just the merge.
			llm := NewMockLLM(TextTurn("Employee answer from second source"))
			parent := &BotChatResources{Agent: agent.NewChatAgent(llm, nil, nil, ss, &agent.SystemPromptBuilder{}, false, false), SessionService: ss, AppName: studioChatAppName}
			var sequence int64
			var completed ChatCompletion
			result, err := runBotChatAttempt(bot.WithEmployeeChatService(ctx, s), req, parent, func(context.Context, bot.RuntimeEvent) error { return nil }, nil, nil, nil, false, &sequence, &completed)
			if err != nil || result.Status != store.RunSucceeded || !store.BotReportIsReadOnlyResult(result.Report) {
				t.Fatalf("Employee finalization rejected second source: %+v %v", result, err)
			}
		})
	}
}
