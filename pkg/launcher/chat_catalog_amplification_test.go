package launcher

import (
	"context"
	"errors"
	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/cache"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/store"
	adkagent "google.golang.org/adk/agent"
	"google.golang.org/adk/model"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
	"testing"
)

// Exercise production construction, including all deferred catalog entries, not
// hundreds of copies of an artificially unwrapped native function.
type claimedMetadataToolset struct {
	tool.Toolset
	calls *int
}

func (*claimedMetadataToolset) BotMetadataOnly() bool { return true }
func (s *claimedMetadataToolset) Tools(ctx adkagent.ReadonlyContext) ([]tool.Tool, error) {
	*s.calls++
	return s.Toolset.Tools(ctx)
}

func TestUnknownMetadataToolsetStillGuarded(t *testing.T) {
	denied := errors.New("revoked")
	calls, checks := 0, 0
	lazy := agent.NewLazyMCPToolset("cached", []cache.ToolEntry{{Name: "cached"}}, config.MCPServerConfig{}, false)
	binding := &chatRuntimeBinding{hooks: ChatRuntimeHooks{Context: runtimeBindingFunc(func(context.Context) (context.Context, error) { checks++; return nil, denied })}}
	set := &chatRuntimeToolset{Toolset: &claimedMetadataToolset{Toolset: lazy, calls: &calls}, binding: binding}
	if _, err := set.Tools(botFactoryToolContext{base: t.Context()}); !errors.Is(err, denied) {
		t.Fatalf("guard=%v", err)
	}
	if calls != 0 || checks != 1 {
		t.Fatalf("enumerations=%d checks=%d", calls, checks)
	}
}

func TestEmployeeCatalogDeclarationGuardAmplification(t *testing.T) {
	f := newBotFactoryFixture(t)
	got, err := f.construct(t)
	if err != nil {
		t.Fatal(err)
	}
	defer got.Cleanup()
	b := botFactoryModelForTest(t, got.Agent.LLM).binding
	checks := 0
	b.verifyIsolation = func(context.Context) error { checks++; return nil }
	ctx := botFactoryHandoffContext{base: b.owner, session: f.req.Run.SessionID.String()}
	for _, target := range got.Agent.Tools {
		before := checks
		if err := target.(chatRuntimeRunnable).ProcessRequest(ctx, &model.LLMRequest{}); err != nil {
			t.Fatalf("%s %T: %v", target.Name(), target, err)
		}
		if checks != before {
			t.Logf("guarded Employee processor %s %T", target.Name(), target)
		}
	}
	if checks != 0 {
		t.Fatalf("Employee declaration guard checks=%d", checks)
	}
	t.Logf("Employee declarations=%d guard checks=%d", len(got.Agent.Tools), checks)
}

func TestPureLauncherWrappersRejectUnknownSources(t *testing.T) {
	local, err := functiontool.New(functiontool.Config{Name: "pure"}, func(tool.Context, struct{}) (map[string]any, error) { return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	unknown := &runtimeLifetimeTool{chatRuntimeRunnable: local.(chatRuntimeRunnable), check: func(context.Context) {}}
	for _, source := range []chatRuntimeRunnable{local.(chatRuntimeRunnable), unknown} {
		want := source != unknown
		for _, target := range []tool.Tool{&botPinnedSessionTool{botRunnableTool: source}, &botUnsupportedBrowserTool{botRunnableTool: source}, &botConfinedFileTool{Tool: source}, &botEmailTool{botRunnableTool: source}, &scopedChatEmailTool{botRunnableTool: source}, &botWorkflowTool{botRunnableTool: source}, &scopedChatFlowTool{chatRuntimeRunnable: source}} {
			if got := pureToolDeclaration(target); got != want {
				t.Fatalf("%T source=%T pure=%t", target, source, got)
			}
		}
	}
	cycle := &botPinnedSessionTool{}
	cycle.botRunnableTool = cycle
	if pureToolDeclaration(cycle) {
		t.Fatal("cyclic wrapper trusted")
	}
}

func TestProductionMetadataToolsetGuardAmplification(t *testing.T) {
	f := newBotFactoryFixture(t)
	checks := 0
	b := &botFactoryBinding{owner: store.WithServices(f.ctx, f.services), req: f.req, verifyIsolation: func(context.Context) error { checks++; return nil }}
	binding := &chatRuntimeBinding{hooks: ChatRuntimeHooks{Context: botSharedBinding{b}}}
	lazy := agent.NewSanitizedToolset(agent.NewLazyMCPToolset("cached", []cache.ToolEntry{{Name: "cached_action"}}, config.MCPServerConfig{Command: "must-not-start"}, false), false)
	set := &chatRuntimeToolset{Toolset: &chatCatalogFilteredToolset{Toolset: lazy, group: "mcp:cached"}, binding: binding}
	ctx := botFactoryHandoffContext{base: f.ctx, session: f.req.Run.SessionID.String()}
	for i := 0; i < 10; i++ {
		targets, err := set.Tools(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(targets) != 1 {
			t.Fatal("cached declaration lost")
		}
		if err := targets[0].(chatRuntimeRunnable).ProcessRequest(ctx, &model.LLMRequest{}); err != nil {
			t.Fatal(err)
		}
	}
	if checks != 0 {
		t.Fatalf("cached enumeration/packing repeated %d live checks", checks)
	}
}

func TestProductionCatalogDeclarationGuardAmplification(t *testing.T) {
	f := newBotFactoryFixture(t)
	prepare := f.cfg.Prepare
	f.cfg.Prepare = func(c context.Context, q bot.RunRequest, s *BotChatScope) (*BotChatSafeResources, error) {
		safe, err := prepare(c, q, s)
		if err != nil {
			return nil, err
		}
		browser, cleanup, err := BotBrowserTools(&productionCapabilityBackend{}, q.Run.SessionID.String())
		if err != nil {
			return nil, err
		}
		t.Cleanup(cleanup)
		safe.Catalog.Backend = &productionCapabilityBackend{}
		safe.Catalog.BrowserTools = browser
		safe.Catalog.Groups = map[string]*agent.ToolGroup{"mcp:cached": {Name: "mcp:cached", Toolsets: []tool.Toolset{agent.NewSanitizedToolset(agent.NewLazyMCPToolset("cached", []cache.ToolEntry{{Name: "cached_action"}}, config.MCPServerConfig{Command: "must-not-start"}, false), false)}}}
		return safe, nil
	}
	got, err := f.constructWorker(t)
	if err != nil {
		t.Fatal(err)
	}
	defer got.Cleanup()
	b := botFactoryModelForTest(t, got.Agent.LLM).binding
	checks := 0
	b.verifyIsolation = func(context.Context) error { checks++; return nil }
	ctx := botFactoryHandoffContext{base: b.owner, session: b.conversationID}
	candidates := map[string]tool.Tool{}
	for _, group := range got.Agent.ToolIndex.ListAll() {
		for _, entry := range group {
			if target := got.Agent.ToolIndex.GetToolEntry(entry.ToolName); target != nil && target.Tool != nil {
				candidates[entry.ToolName] = target.Tool
			}
		}
	}
	for _, target := range got.Agent.Tools {
		candidates[target.Name()] = target
	}
	for name, target := range candidates {
		before := checks
		if err := target.(chatRuntimeRunnable).ProcessRequest(ctx, &model.LLMRequest{}); err != nil {
			t.Errorf("%s %T: %v", name, target, err)
			continue
		}
		if checks != before {
			t.Errorf("%s %T inner=%T repeated %d live checks", name, target, target.(*chatRuntimeTool).chatRuntimeRunnable, checks-before)
		}
	}
	t.Logf("production declarations=%d guard checks=%d", len(candidates), checks)
	if len(candidates) < 100 {
		t.Fatalf("incomplete production catalog: %d", len(candidates))
	}
}
