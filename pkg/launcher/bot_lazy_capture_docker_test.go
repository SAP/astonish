package launcher

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/tools"
	"github.com/google/uuid"
)

func TestBotSharedSearchCaptureColdExecutorDocker(t *testing.T) {
	if os.Getenv("ASTONISH_TEST_TASK_WORKSPACE") != "1" {
		t.Skip("explicit physical Docker acceptance required")
	}
	f := newBotFactoryFixture(t)
	knowledgeSearchSettings(f)
	cfg, err := BotScopedChatConfig(f.ctx, knowledgeScope(f))
	if err != nil {
		t.Fatal(err)
	}
	backend := newTaskWorkspaceDockerBackend(t)
	p := f.req.Principal
	h, err := backend.EnsureBotHome(f.ctx, sandbox.BotHomeScope{OrgID: p.OrgSlug, TeamID: p.TeamSlug, UserID: p.Subject, BotID: f.req.Bot.ID.String()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := backend.DeleteBotHome(c, h); err != nil {
			t.Error(err)
		}
	})
	f.req.Bot.HomeSessionID = uuid.New()
	f.req.Bot.Home = store.BotHomeBinding{ID: uuid.New(), BotID: f.req.Bot.ID, Scope: f.req.Bot.Scope, Backend: string(h.Backend), StorageKey: h.Ref, Revision: 1}
	native, err := tools.NewPerplexityWebSearchTool(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Trusted setup provisions private storage without ever launching workload
	// compute. The capture operation itself must only attach existing storage.
	if _, err := backend.PutBotContent(f.ctx, h, store.BotContentArtifact, 7, strings.NewReader("fixture"), 1, func(commit func() error) error { return commit() }); err != nil {
		t.Fatal(err)
	}
	pool := sandbox.NewBackendPool(backend, sandbox.ResourceLimits{})
	id := f.req.Bot.HomeSessionID.String()
	reservation := store.BotExecutorReservation{BotID: f.req.Bot.ID, RunID: f.req.Run.ID, Fence: f.req.Run.Lease.Fence, WorkerID: f.req.Run.Lease.WorkerID, Generation: uuid.New(), CanonicalSessionID: id, Home: f.req.Bot.Home, HomeScope: store.BotExecutorHomeScope{OrgID: p.OrgSlug, TeamID: p.TeamSlug, UserID: p.Subject, BotID: f.req.Bot.ID.String()}}
	if err := pool.(sandbox.BotRunExecutorPool).BindBotRunExecutor(id, reservation, func(submit func() (*store.BotExecutorIdentity, error)) (*store.BotExecutorIdentity, error) {
		return submit()
	}); err != nil {
		t.Fatal(err)
	}
	pool.GetOrCreateWithChain(id, sandbox.BaseTemplateID, []string{sandbox.BaseTemplateID})
	t.Cleanup(func() {
		c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		pool.Remove(id)
		if err := backend.DestroySession(c, id); err != nil {
			t.Error(err)
		}
	})
	registry := &coldCaptureRegistry{}
	workspace := &BotTaskWorkspace{Backend: backend, Bots: f.services.PersonalBots, Tasks: registry, commitBarrier: func(_ context.Context, _ store.BotTaskMutation, commit func() error) error { return commit() }}
	binding := &botFactoryBinding{owner: store.WithServices(botFactoryOwnerContext(f.ctx, f.req), f.services), req: f.req, verifyIsolation: func(context.Context) error { return nil }, taskSearch: native.(botRunnableTool), taskSearchConfig: cfg}
	binding.tasks = &botTaskServices{binding: binding, workspace: workspace}
	ctx := proposalTestContext{botFactoryToolContext: botFactoryToolContext{base: binding.owner}, sid: f.req.Run.SessionID.String()}
	args := map[string]any{"query": "public product updates"}
	result := map[string]any{"query": args["query"], "provider": cfg.PerplexityWebSearch.Provider, "model": cfg.PerplexityWebSearch.Model, "answer": "Observed sourced answer", "citations": []string{"https://evidence.example/source"}}
	// No search provider is called: this starts at the genuine post-search capture seam.
	if err := binding.captureSharedTaskSearch(ctx, native.(botRunnableTool), args, result, nil); err != nil {
		t.Fatal(err)
	}
	assertAbsent := func() {
		t.Helper()
		state, err := backend.SessionState(f.ctx, id)
		if err != nil || state != sandbox.SessionStateGone {
			t.Fatalf("canonical workload absence not proven: %s %v", state, err)
		}
	}
	assertAbsent()
	receipt, err := backend.ResolveBotHomeWorkspaceReceipt(f.ctx, h, registry.receipt)
	if err != nil || receipt == nil || len(receipt.Entries) != 2 {
		t.Fatalf("retained capture receipt: %+v %v", receipt, err)
	}
	if data, err := backend.ReadBotHomeWorkspace(f.ctx, h, receipt.TaskPath+"/TASK.md", 8192); err != nil || len(data) == 0 {
		t.Fatalf("retained task bytes: %q %v", data, err)
	}
}

type coldCaptureRegistry struct {
	taskWorkspaceRegistry
	receipt string
}

func (r *coldCaptureRegistry) CommitTaskPublication(c context.Context, q store.BotTaskCommitRequest) (*store.BotTask, error) {
	r.receipt = q.WorkspaceReceiptRef
	return r.taskWorkspaceRegistry.CommitTaskPublication(c, q)
}
