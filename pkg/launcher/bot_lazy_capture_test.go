package launcher

import (
	"context"
	"errors"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/tools"
	"github.com/google/uuid"
)

// This exercises the real post-search capture publisher, not an isolation probe.
func TestBotSharedSearchCapturePreparesColdWorkspaceMutation(t *testing.T) {
	f := newBotFactoryFixture(t)
	knowledgeSearchSettings(f)
	cfg, err := BotScopedChatConfig(f.ctx, knowledgeScope(f))
	if err != nil {
		t.Fatal(err)
	}
	f.req.Bot.Home = store.BotHomeBinding{ID: uuid.New(), BotID: f.req.Bot.ID, Scope: f.req.Bot.Scope, Backend: "docker", StorageKey: "registered", Revision: 1}
	native, err := tools.NewPerplexityWebSearchTool(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	backend := &coldCaptureWorkspace{taskWorkspaceFake: &taskWorkspaceFake{}}
	workspace := &BotTaskWorkspace{Backend: backend, Bots: f.services.PersonalBots, Tasks: taskWorkspaceRegistry{}, PrepareMutation: func(context.Context) error { backend.ready = true; return nil }, commitBarrier: func(_ context.Context, _ store.BotTaskMutation, commit func() error) error { return commit() }}
	binding := &botFactoryBinding{owner: store.WithServices(botFactoryOwnerContext(f.ctx, f.req), f.services), req: f.req, verifyIsolation: func(context.Context) error { return nil }, taskSearch: native.(botRunnableTool), taskSearchConfig: cfg}
	binding.tasks = &botTaskServices{binding: binding, workspace: workspace}
	ctx := proposalTestContext{botFactoryToolContext: botFactoryToolContext{base: binding.owner}, sid: f.req.Run.SessionID.String()}
	args := map[string]any{"query": "public product updates"}
	result := map[string]any{"query": args["query"], "provider": cfg.PerplexityWebSearch.Provider, "model": cfg.PerplexityWebSearch.Model, "answer": "Observed sourced answer", "citations": []string{"https://evidence.example/source"}}
	if err := binding.captureSharedTaskSearch(ctx, native.(botRunnableTool), args, result, nil); err != nil {
		t.Fatal(err)
	}
	if !backend.published {
		t.Fatal("successful configured search was not retained")
	}
}

type coldCaptureWorkspace struct {
	*taskWorkspaceFake
	ready bool
}

func (b *coldCaptureWorkspace) PublishBotHomeWorkspace(c context.Context, h *sandbox.BotHomeBinding, q sandbox.BotHomeWorkspacePublishRequest) (*sandbox.BotHomeWorkspaceReceipt, error) {
	if !b.ready {
		return nil, errors.New("sandbox/docker: Bot file session has no authorized launch recipe; create the session with its configured tool template first")
	}
	return b.taskWorkspaceFake.PublishBotHomeWorkspace(c, h, q)
}
