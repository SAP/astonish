package api

import (
	"context"
	"errors"
	"testing"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
)

type progressAwaitReceiptContext struct{ context.Context }

func (progressAwaitReceiptContext) FunctionCallID() string { return "await-observation" }

func TestEmployeeWorkerProgressAwaitReceipt(t *testing.T) {
	for _, foreign := range []bool{false, true} {
		t.Run(map[bool]string{false: "scoped", true: "foreign"}[foreign], func(t *testing.T) {
			ctx, req, _ := botChatTestRequest(t)
			ctx, _ = bot.WithToolOutcomes(ctx)
			done := make(chan struct{})
			close(done)
			s := &botEmployeeChatService{req: req, workers: map[string]*botEmployeeWorker{"w": {id: "w", control: &botEmployeeWorkerControl{done: done, changed: make(chan struct{})}}}, ledger: store.BotWorkerControlLedger{Workers: map[string]store.BotWorkerControlState{"w": {Sequence: 1, Lifecycle: store.BotWorkerCompleted, Settlement: store.BotWorkerEffectsKnown}}}}
			id := "w"
			if foreign {
				id = "foreign"
			}
			_, err := s.Await(progressAwaitReceiptContext{ctx}, bot.EmployeeWorkerAwaitRequest{WorkerID: id, Condition: bot.EmployeeWorkerWaitTerminal, WaitMillis: 1})
			outcome, ok := bot.TakeToolOutcome(ctx, "await-observation")
			if foreign {
				var argument *bot.ToolArgumentError
				if !errors.As(err, &argument) || ok {
					t.Fatalf("foreign observation attested: %v %+v", err, outcome)
				}
				return
			}
			// Direct service calls do not mint invocation receipts. The sealed tool
			// adapter owns that attestation (covered by SingleOutcomeReceipt).
			if err != nil || ok {
				t.Fatalf("service minted adapter-owned control observation: %v %+v", err, outcome)
			}
		})
	}
}

func TestEmployeeWorkerProgressAwaitBoundary(t *testing.T) {
	for _, awaited := range []bool{false, true} {
		ctx, req, _ := botChatTestRequest(t)
		req.Version.Budget.RuntimePolicy = execution.NewBotProgressRuntimePolicy()
		done := make(chan struct{})
		s := &botEmployeeChatService{req: req, progressAwaited: awaited, workers: map[string]*botEmployeeWorker{"w": {id: "w", control: &botEmployeeWorkerControl{done: done}}}, ledger: store.BotWorkerControlLedger{Workers: map[string]store.BotWorkerControlState{"w": {Lifecycle: store.BotWorkerRunning}}}}
		hook := s.parentBoundary()
		if err := hook.Boundary(ctx, nil); err != nil {
			t.Fatal(err)
		}
		if hook.ControlOnly != awaited {
			t.Fatalf("parked=%t awaited=%t", hook.ControlOnly, awaited)
		}
		close(done)
		if err := hook.Boundary(ctx, nil); err != nil || hook.ControlOnly {
			t.Fatalf("joined boundary: parked=%t %v", hook.ControlOnly, err)
		}
	}
}
