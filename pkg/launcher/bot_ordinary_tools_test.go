package launcher

import (
	"context"
	"testing"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
)

// Exercise the actual shared dispatch and bound wrappers, not the optional
// research helper. The backend is inert; no browser, network or MCP is started.
func TestBotOrdinaryToolsDoNotRequireConfiguredSearch(t *testing.T) {
	for _, mode := range []string{"autonomous-worker", "interactive-worker", "interactive"} {
		for _, name := range []string{"browser_resize", "browser_navigate", "browser_snapshot", "browser_screenshot", "http_request", "web_fetch", "mcp:public/fetch", "mcp:private/action"} {
			t.Run(mode+"/"+name, func(t *testing.T) {
				f := newBotFactoryFixture(t)
				policy, err := execution.NewRunPolicy(execution.RunPolicySpec{Identity: f.req.Policy.Identity(), Level: execution.AutonomySupervised, ToolExecutionMode: execution.ToolExecutionClassified, AllowedTools: []string{name}})
				if err != nil {
					t.Fatal(err)
				}
				f.req.Policy = policy
				if mode != "autonomous-worker" {
					setBotSharedInteractive(f)
					// A durable policy can coexist with interactive admission. Keep the
					// fake classified worker guard bound to this exact tool policy.
					f.req.Policy = policy
				}
				episode, err := NewBotResearchEpisode(f.req.Run.ID, f.req.Run.SessionID.String(), BotResearchOpenWeb, nil)
				if err != nil {
					t.Fatal(err)
				}
				owner := store.WithServices(f.ctx, f.services)
				owner = execution.WithBotRunIdentity(owner, policy.Identity())
				owner = execution.WithRunPolicy(owner, f.req.Policy)
				owner = agent.WithBotPolicyRuntime(owner, agent.BotPolicyRuntime{Guard: botFactoryTestGuard{}, Classifier: botFactoryTestClassifier{}})
				b := &botFactoryBinding{owner: owner, req: f.req, research: episode, workerOnly: mode != "interactive", conversationID: "private-worker", verifyIsolation: func(context.Context) error { return nil }}
				target, err := functiontool.New(functiontool.Config{Name: name, Description: "safe fake backend"}, func(tool.Context, map[string]any) (map[string]any, error) { return nil, nil })
				if err != nil {
					t.Fatal(err)
				}
				calls := 0
				backend := func(c tool.Context, _ any) (map[string]any, error) {
					calls++
					if c.SessionID() != f.req.Run.SessionID.String() || store.FromContext(c) != f.services {
						t.Fatal("backend lost bound session or owner services")
					}
					return map[string]any{"success": true}, nil
				}
				session := f.req.Run.SessionID.String()
				if b.workerOnly {
					session = b.conversationID
				}
				ctx := botFactoryHandoffContext{base: owner, session: session, functionCallID: "ordinary-tool"}
				args := map[string]any{"url": "https://example.com/direct"}
				switch name {
				case "browser_resize":
					args = map[string]any{"width": 1280, "height": 720}
				case "browser_snapshot", "browser_screenshot", "mcp:private/action":
					args = map[string]any{}
				}
				result, err := (botSharedDispatch{b}).Dispatch(ctx, target, args, backend)
				if err != nil || calls != 1 || result["success"] != true {
					t.Fatalf("ordinary dispatch needs no search: result=%v err=%v backend calls=%d", result, err, calls)
				}
				if episode.State() != BotResearchNeedsSearch || episode.searchCalls() != 0 {
					t.Fatal("ordinary dispatch changed configured search state/accounting")
				}
				// Removing research interception must not remove existing guards.
				b.owner = store.WithDisabledTools(owner, []string{name})
				if b.workerOnly {
					// Private-worker catalog disables are captured in the admitted policy.
					denied, err := execution.NewRunPolicy(execution.RunPolicySpec{Identity: policy.Identity(), Level: execution.AutonomySupervised, ToolExecutionMode: execution.ToolExecutionClassified, AllowedTools: []string{name}, DeniedTools: []string{name}})
					if err != nil {
						t.Fatal(err)
					}
					b.req.Policy = denied
					b.owner = execution.WithRunPolicy(b.owner, denied)
				}
				ctx.base = b.owner
				if _, err := (botSharedDispatch{b}).Dispatch(ctx, target, args, backend); err == nil || calls != 1 {
					t.Fatalf("disabled tool reached backend: err=%v calls=%d", err, calls)
				}
				b.owner = owner
				b.req.Policy = policy
				ctx.base = owner
				b.verifyIsolation = func(context.Context) error { return store.ErrBotForbidden }
				if _, err := (botSharedDispatch{b}).Dispatch(ctx, target, args, backend); err == nil || calls != 1 {
					t.Fatalf("failed live guard reached backend: err=%v calls=%d", err, calls)
				}
				b.verifyIsolation = func(context.Context) error { return nil }
				if b.workerOnly {
					ctx.session = "foreign-worker"
					if _, err := (botSharedDispatch{b}).Dispatch(ctx, target, args, backend); err == nil || calls != 1 {
						t.Fatalf("foreign session reached backend: err=%v calls=%d", err, calls)
					}
				}
			})
		}
	}
}

func TestBotResearchOnlyLogicalTarget(t *testing.T) {
	f := newBotFactoryFixture(t)
	episode, err := NewBotResearchEpisode(f.req.Run.ID, f.req.Run.SessionID.String(), BotResearchProvidedMaterial, nil)
	if err != nil {
		t.Fatal(err)
	}
	binding := &botFactoryBinding{research: episode, researchOnly: true, req: f.req}
	if err := binding.checkResearchDetail(f.ctx, f.req.Run.SessionID.String(), "web_fetch", map[string]any{"url": "https://example.com"}); err == nil {
		t.Fatal("provided-material research lane admitted external retrieval")
	}
}
