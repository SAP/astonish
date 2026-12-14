package launcher

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/SAP/astonish/pkg/a2a"
	"github.com/SAP/astonish/pkg/a2aclient"
	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/cache"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/adk/model"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
)

// Unlike the minimal factory fixture, this installs real optional Work, Skills,
// committed Knowledge, cached MCP and A2A processors before inspecting both the
// provider-facing list and deferred index. No processor is replaced by a spy.
func TestProductionExtendedDeclarationProcessors(t *testing.T) {
	for _, worker := range []bool{false, true} {
		t.Run(fmt.Sprintf("worker_%t", worker), func(t *testing.T) {
			f := newBotFactoryFixture(t)
			probe := &workCapabilityProbe{}
			f.ctx = bot.WithBotWorkServices(f.ctx, probe)
			f.services.PersonalBots = &discoveryListStore{BotStore: f.services.PersonalBots, botID: f.req.Bot.ID}
			load := f.cfg.LoadScope
			f.cfg.LoadScope = func(c context.Context, q bot.RunRequest) (*BotChatScope, error) {
				scope, err := load(c, q)
				if err == nil {
					scope.KnowledgeRecall = func(context.Context) (store.BotKnowledgeRecallProjection, error) {
						return store.BotKnowledgeRecallProjection{}, nil
					}
				}
				return scope, err
			}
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
				remote := a2aclient.ToADKTool(a2aclient.GenerateTools("cached", &a2a.AgentCard{Description: "cached"}, nil)[0])
				safe.Catalog.Groups = map[string]*agent.ToolGroup{
					"a2a":        {Name: "a2a", Tools: []tool.Tool{remote}},
					"mcp:cached": {Name: "mcp:cached", Toolsets: []tool.Toolset{agent.NewSanitizedToolset(agent.NewLazyMCPToolset("cached", []cache.ToolEntry{{Name: "cached_action"}}, config.MCPServerConfig{Command: "must-not-start"}, false), false)}},
				}
				return safe, nil
			}
			construct := f.construct
			if worker {
				construct = f.constructWorker
			}
			result, err := construct(t)
			if err != nil {
				t.Fatal(err)
			}
			defer result.Cleanup()
			b := botFactoryModelForTest(t, result.Agent.LLM).binding
			checks := 0
			b.verifyIsolation = func(context.Context) error { checks++; return nil }
			ctx := botFactoryHandoffContext{base: b.owner, session: b.req.Run.SessionID.String()}
			candidates := map[string]tool.Tool{}
			for _, group := range result.Agent.ToolIndex.ListAll() {
				for _, entry := range group {
					if target := result.Agent.ToolIndex.GetToolEntry(entry.ToolName); target != nil && target.Tool != nil {
						candidates[entry.ToolName] = target.Tool
					}
				}
			}
			for _, target := range result.Agent.Tools {
				candidates[target.Name()] = target
			}
			required := []string{botWorkReadTool, botWorkUpdateTool, botEvidenceReadTool, botCheckWorkTool, "bot_knowledge_search", "bot_knowledge_get"}
			if worker {
				required = append(required, "bot_skill_list", "bot_skill_read", "bot_skill_use", "bot_skill_save", "a2a_cached", "cached_action")
			}
			for _, name := range required {
				if candidates[name] == nil {
					t.Fatalf("missing production extension %s", name)
				}
			}
			for turn := 0; turn < 10; turn++ {
				for name, target := range candidates {
					before := checks
					request := &model.LLMRequest{}
					if err := target.(chatRuntimeRunnable).ProcessRequest(ctx, request); err != nil {
						t.Errorf("%s %T: %v", name, target, err)
						continue
					}
					if request.Tools[name] != target {
						t.Errorf("%s lost guarded executable", name)
					}
					if checks != before {
						inner := target
						if wrapped, ok := target.(*chatRuntimeTool); ok {
							inner = wrapped.chatRuntimeRunnable
						}
						t.Errorf("%s exact processor=%T repeated %d live checks", name, inner, checks-before)
					}
				}
			}
			t.Logf("extended production declarations=%d turns=10 live checks=%d", len(candidates), checks)
			denied := errors.New("revoked after packing")
			b.verifyIsolation = func(context.Context) error { return denied }
			for _, name := range required {
				if _, err := candidates[name].(chatRuntimeRunnable).Run(ctx, map[string]any{}); !errors.Is(err, denied) {
					t.Errorf("%s Run revocation=%v", name, err)
				}
			}
		})
	}
}

func TestPureKnowledgeDeclarationRejectsUnknownSource(t *testing.T) {
	local, err := functiontool.New(functiontool.Config{Name: "knowledge"}, func(tool.Context, struct{}) (map[string]any, error) { return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	unknown := &runtimeLifetimeTool{chatRuntimeRunnable: local.(chatRuntimeRunnable), check: func(context.Context) {}}
	for _, source := range []chatRuntimeRunnable{local.(chatRuntimeRunnable), unknown} {
		if got := pureToolDeclaration(&botKnowledgeRecallTool{botRunnableTool: source}); got != (source != unknown) {
			t.Errorf("knowledge source=%T pure=%t", source, got)
		}
	}
	if pureToolDeclaration((*botKnowledgeRecallTool)(nil)) {
		t.Fatal("nil knowledge wrapper trusted")
	}
}
