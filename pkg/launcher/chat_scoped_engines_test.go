package launcher

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/tools"
	"google.golang.org/adk/session"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
)

const scopedEngineFixture = `description: scoped engine fixture
nodes:
  - name: first
    type: tool
    tools_selection: [nested_fixture]
    args: {}
  - name: second
    type: tool
    tools_selection: [nested_fixture]
    args: {}
  - name: done
    type: output
    user_message: [engine finished]
flow:
  - from: START
    to: first
  - from: first
    to: second
  - from: second
    to: done
  - from: done
    to: END
`

type runtimeFlowContext struct{ runtimeTestToolContext }

func (runtimeFlowContext) SessionID() string { return "same-session" }

type runtimeFlowAccess struct {
	run func(context.Context) (*tools.FlowRunResult, error)
}

func (r *runtimeFlowAccess) RunFlow(context.Context, string, map[string]string, string, string) (*tools.FlowRunResult, error) {
	return nil, errors.New("filesystem flow execution forbidden")
}
func (r *runtimeFlowAccess) RunFlowFromYAML(ctx context.Context, _ string, _ string, _ map[string]string, _ string, _ string) (*tools.FlowRunResult, error) {
	return r.run(ctx)
}
func (*runtimeFlowAccess) GetPausedNode(string) string      { return "" }
func (*runtimeFlowAccess) GetPausedOptions(string) []string { return nil }
func (*runtimeFlowAccess) CleanupSession(string)            {}

type runtimeFlowStore struct{ store.FlowStore }

func (*runtimeFlowStore) GetFlow(_ context.Context, name string) (string, error) {
	if name == "flow" {
		return "name: flow\nnodes:\n  - name: step\n    type: tool\n    tools_selection: [nested_fixture]\nflow:\n  - from: START\n    to: step\n  - from: step\n    to: END\n", nil
	}
	return "", fmt.Errorf("unknown fixture %q", name)
}

type runtimeFlowBinding func(context.Context) (context.Context, error)

func (f runtimeFlowBinding) Bind(ctx context.Context) (context.Context, error) { return f(ctx) }

func runtimeFlowDeps(t *testing.T) ChatRuntimeDependencies {
	t.Helper()
	flow, err := tools.NewRunFlowTool()
	if err != nil {
		t.Fatal(err)
	}
	return ChatRuntimeDependencies{
		Config: &ChatFactoryConfig{AppConfig: &config.AppConfig{}}, LLM: provider.NewPlaceholderLLM(), Sessions: session.InMemoryService(),
		Catalog: &ChatCatalog{MainThreadTools: []tool.Tool{flow}, Groups: map[string]*agent.ToolGroup{"flows": {Name: "flows", Tools: []tool.Tool{flow}}}},
	}
}

func runtimeFlowInvoke(runtime *ChatFactoryResult, ctx context.Context, name string) (map[string]any, error) {
	args := map[string]any{"flow_name": "flow"}
	for _, candidate := range runtime.InternalTools {
		if candidate.Name() == name {
			return candidate.(chatRuntimeRunnable).Run(runtimeFlowContext{runtimeTestToolContext{lifetime: ctx}}, args)
		}
	}
	return nil, fmt.Errorf("missing tool %s", name)
}

type runtimeFlowPolicy struct{ denyNested bool }

func (p *runtimeFlowPolicy) Authorize(_ context.Context, name string, _ any) error {
	if p.denyNested && name == "nested_fixture" {
		return errRuntimeTestDenied
	}
	return nil
}

func TestChatRuntimeFlowMissingDependenciesShadowAmbient(t *testing.T) {
	calls := 0
	ambientFlow := &runtimeFlowAccess{run: func(context.Context) (*tools.FlowRunResult, error) {
		calls++
		return &tools.FlowRunResult{Status: "completed"}, nil
	}}
	bind := runtimeFlowBinding(func(ctx context.Context) (context.Context, error) {
		ctx = store.WithFlowStore(ctx, &runtimeFlowStore{})
		return tools.WithFlowRunnerContext(ctx, ambientFlow), nil
	})
	for _, hooks := range []ChatRuntimeHooks{{Context: bind}, {Authorization: &runtimeTestPolicy{}}, {Accounting: &runtimeTestPolicy{}}} {
		runtime, err := NewScopedChatRuntime(t.Context(), runtimeFlowDeps(t), hooks)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(runtime.Cleanup)
		ctx, err := bind.Bind(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		_, err = runtimeFlowInvoke(runtime, ctx, "run_flow")
		if err == nil || !strings.Contains(err.Error(), "scoped") || !strings.Contains(err.Error(), "unavailable") {
			t.Errorf("run_flow accepted ambient dependency: %v", err)
		}
	}
	if calls != 0 {
		t.Fatalf("ambient executors called %d times", calls)
	}
}

func TestChatRuntimeFlowUnscopedPreservesContext(t *testing.T) {
	calls := 0
	runtime, err := NewScopedChatRuntime(t.Context(), runtimeFlowDeps(t), ChatRuntimeHooks{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runtime.Cleanup)
	ctx := store.WithFlowStore(t.Context(), &runtimeFlowStore{})
	ctx = tools.WithFlowRunnerContext(ctx, &runtimeFlowAccess{run: func(context.Context) (*tools.FlowRunResult, error) {
		calls++
		return &tools.FlowRunResult{Status: "completed"}, nil
	}})
	if _, err := runtimeFlowInvoke(runtime, ctx, "run_flow"); err != nil {
		t.Fatalf("run_flow: %v", err)
	}
	if calls != 1 {
		t.Fatalf("unscoped context overwritten: %d", calls)
	}
}

func TestChatRuntimeScopedDryRunExecuteDenyAndCancel(t *testing.T) {
	for _, mode := range []string{"success", "denied", "cancelled", "paused"} {
		t.Run(mode, func(t *testing.T) {
			deps := runtimeFlowDeps(t)
			deps.UseScopedEngines, deps.SessionID = true, "same-session"
			calls := 0
			entered := make(chan struct{})
			fixture, err := functiontool.New(functiontool.Config{Name: "nested_fixture", Description: "dry-run fixture"}, func(ctx tool.Context, _ struct{}) (map[string]any, error) {
				if ctx.SessionID() != "same-session" || store.UserIDFromContext(ctx) != "fixture-owner" || ctx.UserID() != "fixture-owner" {
					t.Errorf("lost request identity: session=%s owner=%s ADK owner=%s", ctx.SessionID(), store.UserIDFromContext(ctx), ctx.UserID())
				}
				calls++
				if mode == "cancelled" {
					close(entered)
					<-ctx.Done()
					return nil, ctx.Err()
				}
				return map[string]any{"stdout": "dry-run bytes"}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			policy := &runtimeFlowPolicy{denyNested: mode == "denied"}
			runtime, err := NewScopedChatRuntime(t.Context(), deps, ChatRuntimeHooks{Authorization: policy, AdditionalTools: []tool.Tool{fixture}, Context: runtimeFlowBinding(func(ctx context.Context) (context.Context, error) {
				return store.WithUserID(ctx, "fixture-owner"), nil
			})})
			if err != nil {
				t.Fatal(err)
			}
			defer runtime.Cleanup()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if mode == "cancelled" {
				go func() {
					select {
					case <-entered:
						cancel()
					case <-ctx.Done():
					}
				}()
			}
			yaml := scopedEngineFixture
			if mode == "paused" {
				yaml = strings.Replace(yaml, "    type: tool\n    tools_selection: [nested_fixture]\n    args: {}", "    type: input\n    prompt: Choose\n    options: [yes, no]", 1)
			}
			// The distillation callback is invoked with plain HTTP-style context,
			// not a fabricated test tool.Context.
			result, err := runtime.ChatAgent.FlowRunner(ctx, yaml, nil)
			switch mode {
			case "success":
				if err != nil || result == nil || !result.Success || result.Output != "engine finished" || calls != 2 {
					t.Fatalf("result=%+v calls=%d err=%v", result, calls, err)
				}
			case "denied":
				if !errors.Is(err, errRuntimeTestDenied) || calls != 0 {
					t.Fatalf("denied calls=%d err=%v", calls, err)
				}
			case "cancelled":
				if !errors.Is(err, context.Canceled) || calls != 1 {
					t.Fatalf("cancelled calls=%d err=%v", calls, err)
				}
			case "paused":
				if err != nil || result == nil || result.Success || !strings.Contains(result.Error, "first") || calls != 0 {
					t.Fatalf("paused result=%+v calls=%d err=%v", result, calls, err)
				}
			}
			for _, candidate := range runtime.InternalTools {
				if candidate.Name() == "run_flow" {
					f := candidate.(*chatRuntimeTool).binding.flowRunner.(*scopedChatFlowRunner)
					f.engine.sessions.Range(func(_, _ any) bool { t.Error("dry-run leaked session"); return true })
				}
			}
		})
	}
}

func TestChatRuntimeScopedDryRunRequiresPinnedSession(t *testing.T) {
	deps := runtimeFlowDeps(t)
	deps.UseScopedEngines = true
	runtime, err := NewScopedChatRuntime(t.Context(), deps, ChatRuntimeHooks{})
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Cleanup()
	if _, err := runtime.ChatAgent.FlowRunner(t.Context(), scopedEngineFixture, nil); err == nil || !strings.Contains(err.Error(), "session identity") {
		t.Fatalf("missing identity accepted: %v", err)
	}
	deps.SessionID = "pinned-session"
	pinned, err := NewScopedChatRuntime(t.Context(), deps, ChatRuntimeHooks{})
	if err != nil {
		t.Fatal(err)
	}
	defer pinned.Cleanup()
	ctx := runtimeFlowContext{runtimeTestToolContext{lifetime: t.Context()}}
	if _, err := pinned.ChatAgent.FlowRunner(ctx, scopedEngineFixture, nil); err == nil || !strings.Contains(err.Error(), "session mismatch") {
		t.Fatalf("foreign identity accepted: %v", err)
	}
}

func TestChatRuntimeFinalViewRetainsScopedEngineCatalog(t *testing.T) {
	deps := runtimeFlowDeps(t)
	calls := 0
	fixture, err := functiontool.New(functiontool.Config{Name: "hidden_engine_fixture"}, func(tool.Context, struct{}) (map[string]any, error) { calls++; return map[string]any{"ok": true}, nil })
	if err != nil {
		t.Fatal(err)
	}
	deps.Catalog.Groups["hidden"] = &agent.ToolGroup{Name: "hidden", Tools: []tool.Tool{fixture}}
	deps.FlowRunnerAccess = &runtimeFlowAccess{run: func(ctx context.Context) (*tools.FlowRunResult, error) {
		g := agent.RequestMCPGroupsFromContext(ctx)["hidden"]
		if g == nil || len(g.Tools) != 1 {
			t.Fatal("engine lost full guarded catalog")
		}
		guarded, ok := g.Tools[0].(*chatRuntimeTool)
		if !ok {
			t.Fatal("engine lost guarded identity")
		}
		if _, err := guarded.Run(runtimeFlowContext{runtimeTestToolContext{lifetime: ctx}}, map[string]any{}); err != nil {
			return nil, err
		}
		return &tools.FlowRunResult{Status: "completed"}, nil
	}}
	revoked := false
	hooks := ChatRuntimeHooks{Context: runtimeFlowBinding(func(ctx context.Context) (context.Context, error) {
		if revoked {
			return nil, errRuntimeTestDenied
		}
		return store.WithFlowStore(ctx, &runtimeFlowStore{}), nil
	}), FinalizeToolView: func(_ context.Context, v ChatToolView) (ChatToolView, error) {
		var selected []tool.Tool
		for _, t := range v.Tools {
			if t.Name() == "run_flow" {
				selected = append(selected, t)
			}
		}
		return ChatToolView{Tools: selected, Direct: true}, nil
	}}
	runtime, err := NewScopedChatRuntime(t.Context(), deps, hooks)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Cleanup()
	if runtime.ChatAgent.ToolIndex.GetToolEntry("hidden_engine_fixture") != nil {
		t.Fatal("hidden execution leaked to model")
	}
	if _, err := runtimeFlowInvoke(runtime, t.Context(), "run_flow"); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("actual hidden guarded tool calls=%d", calls)
	}
	revoked = true
	if _, err := runtimeFlowInvoke(runtime, t.Context(), "run_flow"); err == nil || calls != 1 {
		t.Fatal("narrowed engine bypassed live revocation")
	}
}
