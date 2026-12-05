package agent

import (
	"context"
	"errors"
	"github.com/SAP/astonish/pkg/bot"
	"google.golang.org/adk/model"
	"google.golang.org/adk/tool"
	"testing"
)

func TestBotWorkerBoundarySealedControlPermit(t *testing.T) {
	permits := 0
	ctx := WithBotWorkerBoundary(context.Background(), &BotWorkerBoundary{PermitTool: func(context.Context) error {
		permits++
		return errors.New("worker owns effect lane")
	}})
	// A seal, never a public name, distinguishes orchestration from effects.
	sealed := &botEmployeeChatTool{workerControl: true}
	if err := permitBotWorkerTool(ctx, sealed); err != nil || permits != 0 {
		t.Fatalf("sealed control blocked behind worker: %v permits=%d", err, permits)
	}
	if err := permitBotWorkerTool(ctx, &botEmployeeChatTool{}); err != nil || permits != 0 {
		t.Fatalf("sealed synchronous control blocked: %v", err)
	}
	var forged tool.Tool = &boundaryNamedTool{name: "employee_worker_stop"}
	if err := permitBotWorkerTool(ctx, forged); err == nil || permits != 1 {
		t.Fatal("untrusted name bypassed lane")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if !errors.Is(permitBotWorkerTool(cancelled, sealed), context.Canceled) || permits != 1 {
		t.Fatal("seal bypassed cancellation")
	}
}

type boundaryNamedTool struct {
	tool.Tool
	name string
}

func (t *boundaryNamedTool) Name() string { return t.name }

func TestBotWorkerBoundary(t *testing.T) {

	order := ""
	hook := &BotWorkerBoundary{Drain: func(context.Context) error { order += "drain/"; return nil }, Boundary: func(_ context.Context, r *model.LLMRequest) error {
		order += "boundary"
		if r == nil {
			t.Fatal("missing next request")
		}
		return nil
	}, PermitTool: func(context.Context) error { return errors.New("fenced") }}
	ctx := WithBotWorkerBoundary(context.Background(), hook)
	copied := WithBotWorkerBoundaryFromContext(context.Background(), ctx)
	if BotWorkerBoundaryFromContext(copied) != hook {
		t.Fatal("hook not retained")
	}
	if err := runBotWorkerBoundary(copied, &model.LLMRequest{}); err != nil || order != "drain/boundary" {
		t.Fatalf("%v %s", err, order)
	}
	if err := permitBotWorkerTool(copied, nil); err == nil {
		t.Fatal("tool fence bypassed")
	}
	hook.Drain = func(context.Context) error { return errors.New("active") }
	order = ""
	if err := runBotWorkerBoundary(copied, &model.LLMRequest{}); err == nil || order != "" {
		t.Fatal("steered before settlement")
	}
	cancelled, cancel := context.WithCancel(copied)
	cancel()
	if !errors.Is(runBotWorkerBoundary(cancelled, nil), context.Canceled) {
		t.Fatal("cancel ignored")
	}
	if BotWorkerBoundaryFromContext(context.Background()) != nil {
		t.Fatal("ordinary Chat marked worker")
	}
}

func TestBotWorkerBoundaryInterventionOnlySealedControls(t *testing.T) {
	tools, err := NewBotEmployeeWorkerControlTools(&bot.RunRequest{}, func(c tool.Context) (tool.Context, error) { return c, nil })
	if err != nil {
		t.Fatal(err)
	}
	permits := 0
	ctx := WithBotWorkerBoundary(context.Background(), &BotWorkerBoundary{ControlOnly: true, PermitTool: func(context.Context) error { permits++; return bot.ErrProgressBoundaryUnsafe }})
	for _, called := range tools {
		err := permitBotWorkerTool(ctx, called)
		blocked := called.Name() == "employee_worker_start" || called.Name() == "employee_worker_continue"
		if errors.Is(err, bot.ErrProgressBoundaryUnsafe) != blocked {
			t.Fatalf("%s: %v", called.Name(), err)
		}
	}
	if err := permitBotWorkerTool(ctx, &botEmployeeChatTool{}); !errors.Is(err, bot.ErrProgressBoundaryUnsafe) {
		t.Fatal("synchronous dispatch allowed while parked")
	}
	if err := permitBotWorkerTool(ctx, &boundaryNamedTool{name: "employee_worker_stop"}); !errors.Is(err, bot.ErrProgressBoundaryUnsafe) || permits != 1 {
		t.Fatal("forged control bypassed lane")
	}
}
