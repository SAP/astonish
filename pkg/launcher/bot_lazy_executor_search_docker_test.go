package launcher

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"google.golang.org/adk/model"
)

// Exercise the real configured-search provider-factory guard against retained
// Docker storage before any node tool can provision the lazy executor.
func TestBotSharedConfiguredSearchColdExecutorDocker(t *testing.T) {
	if os.Getenv("ASTONISH_TEST_TASK_WORKSPACE") != "1" {
		t.Skip("explicit physical Docker acceptance required")
	}
	f := newBotFactoryFixture(t)
	setBotSharedInteractive(f)
	knowledgeSearchSettings(f)
	seed := newTaskWorkspaceDockerBackend(t)
	p := f.req.Principal
	h, err := seed.EnsureBotHome(f.ctx, sandbox.BotHomeScope{OrgID: p.OrgSlug, TeamID: p.TeamSlug, UserID: p.Subject, BotID: f.req.Bot.ID.String()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := seed.DeleteBotHome(c, h); err != nil {
			t.Error(err)
		}
	})
	seedID := uuid.NewString()
	prepareTaskWorkspaceDockerSession(t, f.ctx, seed, h, seedID)
	file := sandbox.BotHomeWorkspaceFile{Path: "TASK.md", Data: []byte("# Retained task\n")}
	receipt, err := seed.PublishBotHomeWorkspace(f.ctx, h, sandbox.BotHomeWorkspacePublishRequest{PublicationID: uuid.NewString(), TaskPath: "tasks/" + uuid.NewString(), Files: []sandbox.BotHomeWorkspaceFile{file}})
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.StopSession(f.ctx, seedID); err != nil {
		t.Fatal(err)
	}
	cold := newTaskWorkspaceDockerBackend(t)
	coldID := uuid.NewString()
	if err := cold.BindBotHomeSession(h, coldID); err != nil {
		t.Fatal(err)
	}
	checks, factoryCalls := 0, 0
	armed := false
	search := &knowledgeModel{text: "Retained search result. https://example.com/news"}
	prepare := f.cfg.Prepare
	f.cfg.Prepare = func(c context.Context, r bot.RunRequest, s *BotChatScope) (*BotChatSafeResources, error) {
		safe, err := prepare(c, r, s)
		if err != nil {
			return nil, err
		}
		safe.PolicyRuntime.Guard = workCapabilityFixtureGuard{}
		safe.ChatConfig.General.WebSearchTool = "perplexity:perplexity_web_search"
		safe.ChatConfig.PerplexityWebSearch.Provider = "search"
		safe.ChatConfig.PerplexityWebSearch.Model = "sonar"
		safe.ChatConfig.Providers = map[string]config.ProviderConfig{"search": {"api_key": "team-secret"}}
		safe.VerifyIsolation = func(c context.Context) error {
			if !armed {
				return nil
			}
			checks++
			got, err := cold.ResolveBotHomeWorkspaceReceipt(c, h, receipt.ReceiptRef)
			if err != nil {
				return err
			}
			if got.Digest != receipt.Digest {
				return store.ErrBotConflict
			}
			return nil
		}
		safe.ProviderFactory = func(c context.Context, name, modelName string, _ *config.AppConfig) (model.LLM, error) {
			factoryCalls++
			if name != "search" || modelName != "sonar" {
				t.Fatal("configured route changed")
			}
			return search, nil
		}
		return safe, nil
	}
	got, err := f.constructWorker(t)
	if err != nil {
		t.Fatal(err)
	}
	defer got.Cleanup()
	entry := got.Agent.ToolIndex.GetToolEntry("perplexity_web_search")
	if entry == nil {
		t.Fatal("configured search missing")
	}
	ctx := runtimeCapabilityToolContext{sharedBotToolContext{proposalTestContext{botFactoryToolContext: botFactoryToolContext{base: agent.WithBotPrivateWorkerExecution(f.ctx)}, sid: uuid.NewSHA1(f.req.Run.ID, []byte("private-fixture-worker")).String()}}}
	armed = true
	result, err := entry.Tool.(botRunnableTool).Run(ctx, map[string]any{"query": "AI news", "max_results": 5})
	if err != nil || factoryCalls != 1 || search.calls != 1 || checks == 0 || !strings.Contains(fmt.Sprint(result), "Retained search result") {
		t.Fatalf("first configured search: result=%v err=%v factories=%d checks=%d", result, err, factoryCalls, checks)
	}
	if state, err := cold.SessionState(f.ctx, coldID); state != sandbox.SessionStateGone || (err != nil && !strings.Contains(err.Error(), "is not registered")) {
		t.Fatalf("search launched executor: %s %v", state, err)
	}
	if data, err := cold.ReadBotHomeWorkspace(f.ctx, h, receipt.TaskPath+"/TASK.md", 1024); err != nil || string(data) != string(file.Data) {
		t.Fatalf("cold workspace read: %q %v", data, err)
	}
	if _, err := cold.SnapshotBotHomeWorkspace(f.ctx, h, receipt.TaskPath, 1024); err != nil {
		t.Fatal(err)
	}
	if _, _, err := cold.ListBotHomeWorkspace(f.ctx, h, receipt.TaskPath, "", 10); err != nil {
		t.Fatal(err)
	}
	if err := cold.WriteBotHomeWorkspace(f.ctx, h, sandbox.BotHomeWorkspaceFile{Path: receipt.TaskPath + "/state/cold", Data: []byte("cold")}); err != nil {
		t.Fatalf("cold retained workspace write failed: %v", err)
	}
	if data, err := cold.ReadBotHomeWorkspace(f.ctx, h, receipt.TaskPath+"/state/cold", 1024); err != nil || string(data) != "cold" {
		t.Fatalf("cold retained workspace readback: %q %v", data, err)
	}
	if state, err := cold.SessionState(f.ctx, coldID); state != sandbox.SessionStateGone || (err != nil && !strings.Contains(err.Error(), "is not registered")) {
		t.Fatalf("cold retained workspace write launched executor: %s %v", state, err)
	}
	denied := sandbox.WithBotHomeWorkspaceCommitGuard(f.ctx, func(context.Context) error { return store.ErrBotConflict })
	if err := cold.WriteBotHomeWorkspace(denied, h, sandbox.BotHomeWorkspaceFile{Path: receipt.TaskPath + "/state/cold", Data: []byte("denied")}); err == nil {
		t.Fatalf("cold mutation escaped commit guard: %v", err)
	}
	if data, err := cold.ReadBotHomeWorkspace(f.ctx, h, receipt.TaskPath+"/state/cold", 1024); err != nil || string(data) != "cold" {
		t.Fatalf("denied cold mutation altered state: %q %v", data, err)
	}
	f.req.Run.Lease.Fence++
	if _, err := entry.Tool.(botRunnableTool).Run(ctx, map[string]any{"query": "AI news", "max_results": 5}); err == nil || factoryCalls != 1 {
		t.Fatal("stale fence reached provider")
	}
}
