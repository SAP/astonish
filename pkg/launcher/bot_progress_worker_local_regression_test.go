package launcher

import (
	"context"
	"errors"
	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/bot"
	adkagent "google.golang.org/adk/agent"
	"google.golang.org/adk/model"
	"google.golang.org/adk/runner"
	"google.golang.org/adk/session"
	"google.golang.org/genai"
	"testing"
)

func TestBotProgressCopiedWorkerParentBeforeModelAfterBoundedAwait(t *testing.T) {
	parentBoundary := 0
	hook := &agent.BotWorkerBoundary{Boundary: func(context.Context, *model.LLMRequest) error { parentBoundary++; return nil }}
	parent := &botFactoryBinding{owner: agent.WithBotWorkerBoundary(context.Background(), hook)}
	parent.installProgressBridge()
	worker := *parent // exact factory copy/install composition
	worker.workerOnly = true
	worker.owner = agent.WithBotWorkerBoundary(parent.owner, &agent.BotWorkerBoundary{WorkerOnly: true})
	worker.installProgressBridge()
	worker.progress.active = 1 // dispatch still live when bounded Await returns
	settled := 0
	worker.progress.pending = append(worker.progress.pending, func(context.Context) error { settled++; return nil })
	// Actual ChatAgent before-model callback drains before the intervention boundary.
	ss := session.InMemoryService()
	created, err := ss.Create(parent.owner, &session.CreateRequest{AppName: "progress-test", UserID: "user"})
	if err != nil {
		t.Fatal(err)
	}
	chat := agent.NewChatAgent(&knowledgeModel{text: "intervention"}, nil, nil, ss, &agent.SystemPromptBuilder{}, false, false)
	adk, err := adkagent.New(adkagent.Config{Name: "progress_chat", Description: "progress", Run: chat.Run})
	if err != nil {
		t.Fatal(err)
	}
	r, err := runner.New(runner.Config{AppName: "progress-test", Agent: adk, SessionService: ss})
	if err != nil {
		t.Fatal(err)
	}
	for _, err := range r.Run(parent.owner, "user", created.Session.ID(), genai.NewContentFromText("After bounded Await, decide next intervention", genai.RoleUser), adkagent.RunConfig{}) {
		if err != nil {
			t.Fatalf("bounded await blocked parent intervention: %v", err)
		}
	}
	if parentBoundary != 1 || settled != 0 || worker.progress.active != 1 || len(worker.progress.pending) != 1 {
		t.Fatal("parent falsely settled worker or skipped boundary")
	}
	wh := agent.BotWorkerBoundaryFromContext(worker.owner)
	if !errors.Is(wh.Drain(worker.owner), bot.ErrProgressBoundaryUnsafe) {
		t.Fatal("active worker not fenced")
	}
	worker.progress.active = 0
	if err := wh.Drain(worker.owner); err != nil || settled != 1 {
		t.Fatal("joined worker receipt lost", err)
	}
}
