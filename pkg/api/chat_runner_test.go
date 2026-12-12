package api

import (
	"context"
	"github.com/SAP/astonish/pkg/agent"
	"google.golang.org/adk/session"
	"testing"
)

func TestChatRunnerCancellationPublishesStatusBeforeLifecycle(t *testing.T) {
	cr := newChatRunner("session", "owner", "astonish", false)
	runtime := &StudioChatRuntime{ChatAgent: &agent.ChatAgent{}}
	called := false
	BindStudioChatLifecycle(cr.ctx, runtime, func(ctx context.Context, completed bool) error {
		called = true
		if completed {
			t.Error("cancellation released warm")
		}
		if ctx.Err() != nil {
			t.Error("cleanup inherited cancellation")
		}
		if !cr.IsDone() {
			t.Error("release before status")
		}
		events := cr.GetHistory()
		if len(events) == 0 || events[len(events)-1].Type != "done" {
			t.Error("release before final publication")
		}
		return nil
	})
	cr.Stop()
	cr.Run(runtime.ChatAgent, session.InMemoryService(), nil, nil, nil, "", false, "", nil, false)
	if !called {
		t.Fatal("runner did not finish lifecycle")
	}
}
