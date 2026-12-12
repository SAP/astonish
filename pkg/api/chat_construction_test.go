package api

import (
	"context"
	"errors"
	"github.com/SAP/astonish/pkg/agent"
	"testing"
)

func TestStudioChatLifecycleBoundToRunnerAndIdempotent(t *testing.T) {
	runner := newChatRunner("session", "owner", "astonish", false)
	runtime := &StudioChatRuntime{ChatAgent: &agent.ChatAgent{}}
	calls := 0
	want := errors.New("join failed")
	BindStudioChatLifecycle(runner.ctx, runtime, func(ctx context.Context, completed bool) error {
		calls++
		if !completed {
			t.Error("lost completion")
		}
		return want
	})
	if runner.lifecycle == nil {
		t.Fatal("production runner binding missing")
	}
	if err := runtime.Finish(t.Context(), true); !errors.Is(err, want) {
		t.Fatal(err)
	}
	if err := runner.lifecycle.Finish(t.Context(), false); !errors.Is(err, want) || calls != 1 {
		t.Fatalf("calls=%d error=%v", calls, err)
	}
}
