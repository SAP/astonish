package api

import (
	"context"
	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"google.golang.org/adk/tool"
	"google.golang.org/genai"
	"testing"
	"time"
)

type employeeAwaitJournalContext struct {
	employeeReturnJournalContext
}

func (c employeeAwaitJournalContext) Done() <-chan struct{}       { return c.base.Done() }
func (c employeeAwaitJournalContext) Deadline() (time.Time, bool) { return c.base.Deadline() }

func TestEmployeeWorkerAwaitSingleOutcomeReceipt(t *testing.T) {
	for _, uncertainWorker := range []bool{false, true} {
		t.Run(map[bool]string{false: "settled-read", true: "uncertain-worker"}[uncertainWorker], func(t *testing.T) {
			ctx, req, _ := botChatTestRequest(t)
			identity := req.Policy.Identity()
			identity.ActorID = req.Bot.OwnerID.String()
			ctx = execution.WithBotRunIdentity(ctx, identity)
			ctx = execution.WithRunPolicy(ctx, req.Policy)
			ctx, _ = bot.WithToolOutcomes(ctx)
			workerID := uuid.NewString()
			done := make(chan struct{})
			close(done)
			s := &botEmployeeChatService{req: req, owner: ctx, workers: map[string]*botEmployeeWorker{workerID: {id: workerID, control: &botEmployeeWorkerControl{changed: make(chan struct{}), done: done, result: &bot.EmployeeChatResult{WorkerID: workerID, Status: bot.EmployeeChatCompleted, PrivateText: "The browser returned Example Domain."}}}}}
			s.ledger.Workers = map[string]store.BotWorkerControlState{workerID: {BotID: req.Bot.ID, RunID: req.Run.ID, WorkerID: workerID, DispatchID: uuid.NewString(), Fence: req.Run.Lease.Fence, Sequence: 2, Lifecycle: store.BotWorkerCompleted, Settlement: store.BotWorkerEffectsKnown}}
			ctx = bot.WithEmployeeWorkerControlService(ctx, s)
			tc := employeeAwaitJournalContext{employeeReturnJournalContext{base: ctx, session: req.Run.SessionID.String()}}
			tools, err := agent.NewBotEmployeeWorkerControlTools(&req, func(c tool.Context) (tool.Context, error) { return c, nil })
			if err != nil {
				t.Fatal(err)
			}
			for _, sealed := range tools {
				if sealed.Name() != "employee_worker_await" {
					continue
				}
				args := map[string]any{"worker_id": workerID, "expected_sequence": float64(2), "condition": "terminal", "wait_millis": float64(5)}
				journal := &botAgentReadJournal{}
				call := &genai.FunctionCall{ID: tc.FunctionCallID(), Name: sealed.Name(), Args: args}
				journal.capture(ctx, call)
				out, err := sealed.(interface {
					Run(tool.Context, any) (map[string]any, error)
				}).Run(tc, args)
				if err != nil {
					t.Fatal(err)
				}
				cr := newChatRunner(tc.session, req.Bot.OwnerID.String(), studioChatAppName, false)
				defer cr.cancel()
				cr.ctx = context.WithValue(ctx, botAgentReadJournalKey{}, journal)
				cr.observeBotToolOutcome("tool", &genai.FunctionResponse{ID: call.ID, Name: call.Name, Response: out})
				if journal.effectState() != store.BotReportEffectsReadOnly || len(cr.completion.Report.Unverified) != 0 || len(cr.completion.Report.Changed) != 0 {
					t.Fatalf("Await service return conflicted or invented effects: %+v", cr.completion.Report)
				}
				if _, exists := bot.TakeToolOutcome(ctx, call.ID); exists {
					t.Fatal("extra receipt survived consumption")
				}
				worker := ChatCompletion{Report: store.BotReport{EffectState: store.BotReportEffectsReadOnly}}
				if uncertainWorker {
					worker.Report.EffectState = store.BotReportEffectsUncertain
					worker.Report.Unverified = []string{"actual private effect uncertain"}
				}
				mergeBotEmployeeCompletion(&cr.completion, worker)
				want := store.BotReportEffectsReadOnly
				if uncertainWorker {
					want = store.BotReportEffectsUncertain
				}
				if cr.completion.Report.EffectState != want {
					t.Fatalf("Await overrode actual worker effects: %+v", cr.completion.Report)
				}
			}
		})
	}
}
