package launcher

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/api"
	"google.golang.org/adk/model"
)

func TestBotRetainedWorkerDispatchContext(t *testing.T) {
	f := newBotFactoryFixture(t)
	resources, err := f.construct(t)
	if err != nil {
		t.Fatal(err)
	}
	defer resources.Cleanup()
	invocation := f.ctx
	parent := botFactoryModelForTest(t, resources.Agent.LLM).binding
	first, cancelFirst := context.WithCancel(invocation)
	first = agent.WithBotWorkerBoundary(first, &agent.BotWorkerBoundary{WorkerOnly: true, DispatchOwner: "first"})
	worker, err := resources.WorkerFactory(first, api.BotEmployeeWorkerRequest{Request: f.req, Sessions: f.sessions, ConversationID: "retained-worker"})
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Cleanup()
	binding := botFactoryModelForTest(t, worker.Agent.LLM).binding
	cancelFirst()
	if err := binding.owner.Err(); err != nil {
		t.Fatalf("first dispatch poisoned resource lifetime: %v", err)
	}
	boundaryCalls, drainCalls := 0, 0
	retained := agent.BotWorkerBoundaryFromContext(binding.owner)
	oldDrain := retained.Drain
	retained.Drain = func(c context.Context) error { drainCalls++; return oldDrain(c) }
	next, cancelNext := context.WithTimeout(invocation, time.Second)
	defer cancelNext()
	next = agent.WithBotWorkerBoundary(next, &agent.BotWorkerBoundary{WorkerOnly: true, DispatchOwner: "next", Boundary: func(context.Context, *model.LLMRequest) error { boundaryCalls++; return nil }})
	bound := binding.bind(next)
	if err := binding.check(bound); err != nil {
		t.Fatal(err)
	}
	if got, want := bound.Deadline(); !want || got.IsZero() {
		t.Fatal("live dispatch deadline lost")
	}
	hook := agent.BotWorkerBoundaryFromContext(bound)
	if hook.DispatchOwner != "next" {
		t.Fatal("retained first-turn callbacks reused")
	}
	if err := hook.Drain(bound); err != nil {
		t.Fatal(err)
	}
	if err := hook.Boundary(bound, nil); err != nil {
		t.Fatal(err)
	}
	if boundaryCalls != 1 || drainCalls != 1 || binding.progress == parent.progress {
		t.Fatal("live callbacks or worker-local progress lost")
	}
	cancelNext()
	if !errors.Is(binding.check(bound), context.Canceled) {
		t.Fatal("current dispatch cancellation ignored")
	}
	worker.Cleanup()
	if !errors.Is(binding.check(invocation), context.Canceled) {
		t.Fatal("resource cleanup cancellation ignored")
	}
}
