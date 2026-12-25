package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/tools"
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

func TestChatRuntimeScopedDryRunExecuteDenyAndCancel(t *testing.T) {
	for _, mode := range []string{"success", "denied", "cancelled", "paused"} {
		t.Run(mode, func(t *testing.T) {
			deps := runtimeFlowDrillDeps(t)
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
			policy := &runtimeFlowDrillPolicy{denyNested: mode == "denied"}
			runtime, err := NewScopedChatRuntime(t.Context(), deps, ChatRuntimeHooks{Authorization: policy, AdditionalTools: []tool.Tool{fixture}, Context: runtimeFlowDrillBinding(func(ctx context.Context) (context.Context, error) {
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
	deps := runtimeFlowDrillDeps(t)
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
	ctx := runtimeFlowDrillContext{runtimeTestToolContext{lifetime: t.Context()}}
	if _, err := pinned.ChatAgent.FlowRunner(ctx, scopedEngineFixture, nil); err == nil || !strings.Contains(err.Error(), "session mismatch") {
		t.Fatalf("foreign identity accepted: %v", err)
	}
}

type scopedEngineReportStore struct {
	store.DrillReportStore
	reports []*store.DrillReport
	err     error
}

func (s *scopedEngineReportStore) SaveReport(ctx context.Context, report *store.DrillReport) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.reports = append(s.reports, report)
	return s.err
}

func TestChatRuntimeScopedDrillReportPersistence(t *testing.T) {
	for _, fail := range []bool{false, true} {
		deps := runtimeFlowDrillDeps(t)
		deps.UseScopedEngines = true
		deps.Redactor = credentials.NewRedactor()
		deps.Redactor.AddSecret("fixture", "sensitive-fixture-value")
		reports := &scopedEngineReportStore{}
		if fail {
			reports.err = errors.New("report store unavailable")
		}
		fixture, err := functiontool.New(functiontool.Config{Name: "nested_fixture", Description: "report fixture"}, func(tool.Context, struct{}) (map[string]any, error) {
			return map[string]any{"stdout": "sensitive-fixture-value"}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		runtime, err := NewScopedChatRuntime(t.Context(), deps, ChatRuntimeHooks{AdditionalTools: []tool.Tool{fixture}, Context: runtimeFlowDrillBinding(func(ctx context.Context) (context.Context, error) {
			ctx = store.WithServices(ctx, &store.Services{DrillReports: reports})
			return store.WithTeamFlowStore(store.WithUserID(ctx, "fixture-owner"), &runtimeFlowDrillStore{}), nil
		})})
		if err != nil {
			t.Fatal(err)
		}
		defer runtime.Cleanup()
		_, err = runtimeFlowDrillInvoke(runtime, t.Context(), "run_drill")
		if fail && !errors.Is(err, reports.err) || !fail && err != nil {
			t.Fatalf("persistence failure=%t err=%v", fail, err)
		}
		if len(reports.reports) != 1 {
			t.Fatalf("saved %d reports", len(reports.reports))
		}
		report := reports.reports[0]
		if report.Suite != "suite" || report.Status != "passed" || report.CreatedBy != "fixture-owner" || !json.Valid(report.ReportData) || strings.Contains(string(report.ReportData), "sensitive-fixture-value") {
			t.Fatalf("invalid or unredacted report: %+v", report)
		}
	}
}

func TestChatRuntimeFinalViewRetainsScopedEngineCatalog(t *testing.T) {
	deps := runtimeFlowDrillDeps(t)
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
		if _, err := guarded.Run(runtimeFlowDrillContext{runtimeTestToolContext{lifetime: ctx}}, map[string]any{}); err != nil {
			return nil, err
		}
		return &tools.FlowRunResult{Status: "completed"}, nil
	}}
	revoked := false
	hooks := ChatRuntimeHooks{Context: runtimeFlowDrillBinding(func(ctx context.Context) (context.Context, error) {
		if revoked {
			return nil, errRuntimeTestDenied
		}
		return store.WithFlowStore(ctx, &runtimeFlowDrillStore{}), nil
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
	if _, err := runtimeFlowDrillInvoke(runtime, t.Context(), "run_flow"); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("actual hidden guarded tool calls=%d", calls)
	}
	revoked = true
	if _, err := runtimeFlowDrillInvoke(runtime, t.Context(), "run_flow"); err == nil || calls != 1 {
		t.Fatal("narrowed engine bypassed live revocation")
	}
}
