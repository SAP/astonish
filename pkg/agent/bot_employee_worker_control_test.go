package agent

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"google.golang.org/adk/tool"
	"testing"
)

type workerControlProbe struct {
	calls      int
	invocation bot.EmployeeWorkerInvocation
	snapshot   bot.EmployeeWorkerSnapshot
}

func (p *workerControlProbe) receipt(c context.Context) (*bot.EmployeeWorkerControlReceipt, error) {
	p.calls++
	v, ok := bot.EmployeeWorkerInvocationFromContext(c)
	if !ok {
		return nil, store.ErrBotForbidden
	}
	p.invocation = v
	return &bot.EmployeeWorkerControlReceipt{Command: store.BotWorkerCommandReceipt{CommandID: v.FunctionCallID, ReceiptID: "receipt", RequestDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Sequence: 1}, Snapshot: p.snapshot}, nil
}
func (p *workerControlProbe) Start(c context.Context, r bot.EmployeeWorkerStartRequest) (*bot.EmployeeWorkerControlReceipt, error) {
	return p.receipt(c)
}
func (p *workerControlProbe) Steer(c context.Context, r bot.EmployeeWorkerSteerRequest) (*bot.EmployeeWorkerControlReceipt, error) {
	return p.receipt(c)
}
func (p *workerControlProbe) Stop(c context.Context, r bot.EmployeeWorkerStopRequest) (*bot.EmployeeWorkerControlReceipt, error) {
	return p.receipt(c)
}
func (p *workerControlProbe) Continue(c context.Context, r bot.EmployeeWorkerContinueRequest) (*bot.EmployeeWorkerControlReceipt, error) {
	return p.receipt(c)
}
func (p *workerControlProbe) Observe(c context.Context, r bot.EmployeeWorkerObserveRequest) (*bot.EmployeeWorkerSnapshot, error) {
	if _, e := p.receipt(c); e != nil {
		return nil, e
	}
	return &p.snapshot, nil
}
func (p *workerControlProbe) Await(c context.Context, r bot.EmployeeWorkerAwaitRequest) (*bot.EmployeeWorkerSnapshot, error) {
	if _, e := p.receipt(c); e != nil {
		return nil, e
	}
	return &p.snapshot, nil
}
func TestBotEmployeeWorkerControlSealedDispatch(t *testing.T) {
	req := &bot.RunRequest{}
	p := &workerControlProbe{snapshot: bot.EmployeeWorkerSnapshot{WorkerID: uuid.NewString(), DispatchID: uuid.NewString(), Sequence: 1, Lifecycle: store.BotWorkerQueued, Settlement: store.BotWorkerEffectsKnown}}
	base := botPolicyContext(t, botBoundaryContext(t), nil, nil)
	id, _ := execution.BotRunIdentityFromContext(base)
	id.ActorID = uuid.NewString()
	base = execution.WithBotRunIdentity(base, id)
	base, _ = bot.WithToolOutcomes(base)
	base = bot.WithEmployeeWorkerControlService(base, p)
	base = WithBotWorkerBoundary(base, &BotWorkerBoundary{PermitTool: func(context.Context) error {
		t.Fatal("sealed native control waited on worker effect lane")
		return store.ErrBotConflict
	}})
	ctx := employeeChatReceiptContext{Context: &contextToolContext{minimalReadonlyContext{Context: base}}, id: "trusted-call"}
	denied := false
	ts, err := NewBotEmployeeWorkerControlTools(req, func(c tool.Context) (tool.Context, error) {
		if denied {
			return nil, store.ErrBotForbidden
		}
		return c, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ts) != 6 {
		t.Fatalf("tools=%d", len(ts))
	}
	for _, sealed := range ts {
		args := map[string]any{"message": "correct narrowly", "worker_id": p.snapshot.WorkerID, "expected_sequence": float64(0), "condition": "progress", "wait_millis": float64(5)}
		// No trusted invocation metadata can be supplied in model JSON.
		switch sealed.Name() {
		case "employee_worker_start":
			args = map[string]any{"message": "work"}
		case "employee_worker_observe", "employee_worker_stop":
			args = map[string]any{"worker_id": p.snapshot.WorkerID, "expected_sequence": float64(0)}
		case "employee_worker_steer", "employee_worker_continue":
			args = map[string]any{"worker_id": p.snapshot.WorkerID, "expected_sequence": float64(0), "message": "correct"}
		case "employee_worker_await":
			delete(args, "message")
		}
		before := p.calls
		out, err := botNativeCallbacks(nil, nil)[0](ctx, sealed, args)
		if err != nil || p.calls != before+1 {
			t.Fatalf("%s out=%#v err=%v calls=%d", sealed.Name(), out, err, p.calls)
		}
		if p.invocation.FunctionCallID != ctx.FunctionCallID() || p.invocation.OriginalRun != req {
			t.Fatal("lost original authority/call ID")
		}
		receipt, ok := bot.TakeToolOutcome(ctx, ctx.FunctionCallID())
		if !ok || !receipt.Verified || len(receipt.Changed) != 0 || len(receipt.Artifacts) != 0 {
			t.Fatalf("invalid service-only receipt %s %#v %#v", sealed.Name(), out, receipt)
		}
		denied = true
		if _, err = botNativeCallbacks(nil, nil)[0](ctx, sealed, args); !errors.Is(err, store.ErrBotForbidden) || p.calls != before+1 {
			t.Fatal("owner guard bypassed")
		}
		denied = false
		cancelled, cancel := context.WithCancel(base)
		cancel()
		cancelledCall := ctx
		cancelledCall.Context = &contextToolContext{minimalReadonlyContext{Context: cancelled}}
		if _, err = botNativeCallbacks(nil, nil)[0](cancelledCall, sealed, args); !errors.Is(err, context.Canceled) || p.calls != before+1 {
			t.Fatal("cancelled sealed native control dispatched")
		}
	}
	if employeeWorkerControlServiceReturned(map[string]any{"result": map[string]any{"worker_id": p.snapshot.WorkerID, "lifecycle": "completed"}}, nil) {
		t.Fatal("untyped worker prose attested")
	}
}

func TestEmployeeWorkerCompletedSnapshotProjection(t *testing.T) {
	snapshot := bot.EmployeeWorkerSnapshot{WorkerID: uuid.NewString(), DispatchID: uuid.NewString(), Sequence: 2, Lifecycle: store.BotWorkerCompleted, Settlement: store.BotWorkerEffectsKnown, Result: &bot.EmployeeChatResult{Status: bot.EmployeeChatCompleted, PrivateText: "untrusted success claim"}}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	var projected map[string]any
	if err := json.Unmarshal(raw, &projected); err != nil {
		t.Fatal(err)
	}
	if !employeeWorkerControlServiceReturned(projected, nil) {
		t.Fatal("completed snapshot mistaken for functiontool wrapper")
	}
	projected["unknown_success"] = true
	if employeeWorkerControlServiceReturned(projected, nil) {
		t.Fatal("unknown field accepted")
	}
	delete(projected, "unknown_success")
	delete(projected, "dispatch_id")
	if employeeWorkerControlServiceReturned(projected, nil) {
		t.Fatal("missing dispatch identity accepted")
	}
	if employeeWorkerControlServiceReturned(map[string]any{"result": map[string]any{"success": true}}, nil) {
		t.Fatal("untyped result wrapper accepted")
	}
}
