package launcher

import (
	"context"
	"errors"
	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/toolconfirmation"
	"testing"
)

type employeeRecoveryProgressService struct {
	bot.EmployeeWorkerControlService
	calls   int
	failure error
}

func (s *employeeRecoveryProgressService) Await(context.Context, bot.EmployeeWorkerAwaitRequest) (*bot.EmployeeWorkerSnapshot, error) {
	s.calls++
	if s.failure != nil {
		return nil, s.failure
	}
	return &bot.EmployeeWorkerSnapshot{WorkerID: "worker", DispatchID: "dispatch", Sequence: 1, Lifecycle: store.BotWorkerRunning, Settlement: store.BotWorkerEffectsUnsettled}, nil
}

type employeeRecoveryProgressContext struct{ progressCallContext }

func (employeeRecoveryProgressContext) ToolConfirmation() *toolconfirmation.ToolConfirmation {
	return nil
}
func (employeeRecoveryProgressContext) SessionID() string { return "session" }

func TestEmployeeControlArgumentRecoveryProgressSettlement(t *testing.T) {
	p := &progressDispatchProbe{}
	b := progressBindingForTest(p)
	f := newBotFactoryFixture(t)
	b.owner = execution.WithBotRunIdentity(b.owner, f.req.Policy.Identity())
	b.owner = execution.WithRunPolicy(b.owner, f.req.Policy)
	s := &employeeRecoveryProgressService{}
	b.owner = bot.WithEmployeeWorkerControlService(b.owner, s)
	ts, err := agent.NewBotEmployeeWorkerControlTools(&f.req, func(c tool.Context) (tool.Context, error) { return c, nil })
	if err != nil {
		t.Fatal(err)
	}
	var target botRunnableTool
	for _, candidate := range ts {
		if candidate.Name() == "employee_worker_await" {
			target = candidate.(botRunnableTool)
		}
	}
	ctx := botBoundToolContext{Context: employeeRecoveryProgressContext{progressCallContext{base: b.owner}}, owner: b.owner}
	args := map[string]any{"worker_id": "worker", "expected_sequence": 0, "condition": "terminal", "wait_millis": 120000}
	_, err = b.progressTool(ctx, target, args, target.Run)
	var argumentErr *bot.ToolArgumentError
	if !errors.As(err, &argumentErr) || s.calls != 0 {
		t.Fatalf("not predispatch: %v calls=%d", err, s.calls)
	}
	if p.began != 1 || p.settled != 0 {
		t.Fatalf("bad durable begin: %+v", p)
	}
	if err = b.progress.boundary(b.owner); err != nil {
		t.Fatal(err)
	}
	if p.outcome != store.BotProgressDispatchNotExecuted || p.settled != 1 {
		t.Fatalf("corrective rejection became unknown: %+v", p)
	}
	// The caller consumes the prior receipt before the next distinct invocation.
	bot.TakeToolOutcome(ctx, ctx.FunctionCallID())
	args["wait_millis"] = 1
	_, err = b.progressTool(ctx, target, args, target.Run)
	if err != nil || s.calls != 1 {
		t.Fatalf("corrected live await blocked: %v calls=%d", err, s.calls)
	}
	if err = b.progress.boundary(b.owner); err != nil {
		t.Fatal(err)
	}
	if p.outcome != store.BotProgressDispatchSettled || p.settled != 2 {
		t.Fatalf("corrected await not settled: %+v", p)
	}
	bot.TakeToolOutcome(ctx, ctx.FunctionCallID())
	s.failure = store.ErrBotInvalid // Same underlying error, but after service dispatch.
	_, err = b.progressTool(ctx, target, args, target.Run)
	if !errors.Is(err, store.ErrBotInvalid) || errors.As(err, &argumentErr) {
		t.Fatalf("service failure normalized: %v", err)
	}
	if receipt, ok := bot.TakeToolOutcome(ctx, ctx.FunctionCallID()); ok && receipt.Nonexecution != nil {
		t.Fatal("service failure minted nonexecution")
	}
	if err = b.progress.boundary(b.owner); err != nil {
		t.Fatal(err)
	}
	if p.outcome != store.BotProgressDispatchUncertain {
		t.Fatalf("unknown service action became safe correction: %+v", p)
	}
}
