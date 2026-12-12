package launcher

import (
	"context"
	"errors"
	"testing"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"google.golang.org/adk/model"
	"google.golang.org/adk/session"
)

// Exercise the actual shared WorkerFactory, not a separately constructed private
// binding: construction must retain the API's invocation-owned cooperative hooks.
func TestEmployeeWorkerFactoryRetainsStartupBoundary(t *testing.T) {
	f := newBotFactoryFixture(t)
	parentCalls := 0
	f.ctx = agent.WithBotWorkerBoundary(f.ctx, &agent.BotWorkerBoundary{Boundary: func(context.Context, *model.LLMRequest) error { parentCalls++; return nil }})
	got, err := f.construct(t)
	if err != nil {
		t.Fatal(err)
	}
	defer got.Cleanup()
	ss := session.InMemoryService()
	id := uuid.NewString()
	if _, err = ss.Create(f.ctx, &session.CreateRequest{AppName: "astonish", UserID: f.req.Bot.OwnerID.String(), SessionID: id}); err != nil {
		t.Fatal(err)
	}
	boundaryCalls, permitCalls, activityCalls := 0, 0, 0
	revoked := false
	original := &agent.BotWorkerBoundary{
		Boundary: func(context.Context, *model.LLMRequest) error {
			boundaryCalls++
			if revoked {
				return store.ErrBotForbidden
			}
			return nil
		},
		PermitTool: func(context.Context) error { permitCalls++; return nil },
		Activity:   func(context.Context, store.BotProgressDispatchKind, bool) { activityCalls++ },
	}
	workerCtx := agent.WithBotPrivateWorkerExecution(agent.WithBotWorkerBoundary(f.ctx, original))
	worker, err := got.WorkerFactory(workerCtx, api.BotEmployeeWorkerRequest{Request: f.req, ConversationID: id, Sessions: ss})
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Cleanup()
	binding := botFactoryModelForTest(t, worker.Agent.LLM).binding
	hook := agent.BotWorkerBoundaryFromContext(binding.bind(workerCtx))
	if hook == nil || !hook.WorkerOnly || hook.Drain == nil {
		t.Fatal("actual WorkerFactory lost settlement-only cooperative boundary")
	}
	if hook == original || original.WorkerOnly {
		t.Fatal("worker mutated incoming cooperative hooks")
	}
	if err = hook.Boundary(binding.owner, nil); err != nil {
		t.Fatal(err)
	}
	if err = hook.PermitTool(binding.owner); err != nil {
		t.Fatal(err)
	}
	hook.Activity(binding.owner, store.BotProgressDispatchModel, true)
	if boundaryCalls != 1 || permitCalls != 1 || activityCalls != 1 || parentCalls != 0 {
		t.Fatalf("worker hooks=%d/%d/%d parent=%d", boundaryCalls, permitCalls, activityCalls, parentCalls)
	}
	if binding.progress == botFactoryModelForTest(t, got.Agent.LLM).binding.progress {
		t.Fatal("worker must retain its own joined dispatch queue")
	}
	settled := 0
	binding.progress.pending = append(binding.progress.pending, func(context.Context) error { settled++; return nil })
	if err = hook.Drain(binding.owner); err != nil || settled != 1 {
		t.Fatalf("drain settled=%d err=%v", settled, err)
	}
	if worker.DrainProgress == nil {
		t.Fatal("actual WorkerFactory lost terminal settlement handoff")
	}
	binding.progress.pending = append(binding.progress.pending, func(context.Context) error { settled++; return nil })
	if err = worker.DrainProgress(workerCtx); err != nil || settled != 2 {
		t.Fatalf("terminal handoff settled=%d err=%v", settled, err)
	}
	revoked = true
	if err = hook.Boundary(binding.owner, nil); !errors.Is(err, store.ErrBotForbidden) {
		t.Fatalf("revocation lost: %v", err)
	}
	binding.progress.active = 1
	if err = hook.Drain(binding.owner); !errors.Is(err, bot.ErrProgressBoundaryUnsafe) {
		t.Fatalf("active dispatch fence lost: %v", err)
	}
	binding.progress.active = 0
}
