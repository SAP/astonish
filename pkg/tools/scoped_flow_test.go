package tools

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/adk/tool"
)

type scopedTestRunnable interface {
	Run(tool.Context, any) (map[string]any, error)
}

func flowPrincipal(t *testing.T, local bool) context.Context {
	t.Helper()
	p := execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: "owner", OrgSlug: "org", TeamSlug: "team", Authenticated: true}
	if local {
		p.Kind, p.Authentication, p.Surface = execution.PrincipalKindLocal, execution.AuthMethodLocalOS, execution.SurfaceCode
	}
	ctx, err := execution.WithPrincipal(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	return ctx
}

func TestRunFlowScopedHandler(t *testing.T) {
	old := flowRunnerAccessVar
	defer func() { flowRunnerAccessVar = old }()
	global := &mockFlowRunnerAccess{result: &FlowRunResult{Status: "completed", Output: "ambient"}}
	flowRunnerAccessVar = global
	fs := newMemFlowStore()
	if err := fs.SaveFlow(context.Background(), "fixture", "name: fixture\nnodes:\n  - name: step\n    type: tool\n    tools_selection: [read_file]\nflow:\n  - from: START\n    to: step\n  - from: step\n    to: END\n"); err != nil {
		t.Fatal(err)
	}
	base := store.WithFlowStore(context.Background(), fs)
	ordinary, err := NewRunFlowTool()
	if err != nil {
		t.Fatal(err)
	}
	scoped := &mockFlowRunnerAccess{result: &FlowRunResult{Status: "completed", Output: "scoped"}}
	ctx := &mockToolCtx{Context: WithFlowRunnerContext(base, scoped)}
	got, err := ordinary.(scopedTestRunnable).Run(ctx, map[string]any{"flow_name": "fixture"})
	if err != nil || got["output"] != "scoped" || global.lastKey != "" || len(scoped.cleaned) != 1 {
		t.Fatalf("got=%v err=%v scoped=%+v global=%+v", got, err, scoped, global)
	}
	// Resume keeps option validation, parameter mapping and cleanup on the
	// supplied runner rather than the daemon-global state machine.
	scoped.pausedNode = "choice"
	scoped.pausedOptions = []string{"Yes", "No"}
	got, err = ordinary.(scopedTestRunnable).Run(ctx, map[string]any{"flow_name": "fixture", "parameters": map[string]string{"choice": "yes"}})
	if err != nil || got["status"] != "completed" || scoped.lastInput != "Yes" || global.lastKey != "" {
		t.Fatalf("scoped resume: %v %v %+v", got, err, scoped)
	}
	scoped.pausedNode = ""
	denied := errors.New("flow child budget exhausted")
	scoped.err = denied
	_, err = ordinary.(scopedTestRunnable).Run(ctx, map[string]any{"flow_name": "fixture"})
	if !errors.Is(err, denied) {
		t.Fatalf("lost scoped terminal error: %v", err)
	}
	ctx.Context = WithFlowRunnerContext(base, nil)
	got, err = ordinary.(scopedTestRunnable).Run(ctx, map[string]any{"flow_name": "fixture"})
	if err == nil || global.lastKey != "" {
		t.Fatalf("nil scope fell back: %v %v %+v", got, err, global)
	}
	// A supplied runner with no scoped store must not resolve a host flow path.
	ctx.Context = WithFlowRunnerContext(context.Background(), scoped)
	_, err = ordinary.(scopedTestRunnable).Run(ctx, map[string]any{"flow_name": "fixture"})
	if err == nil {
		t.Fatal("missing scoped store accepted")
	}
}

func TestScopedFlowAuthorityMissingBindings(t *testing.T) {
	old := flowRunnerAccessVar
	defer func() { flowRunnerAccessVar = old }()
	global := &mockFlowRunnerAccess{result: &FlowRunResult{Status: "completed", Output: "ambient"}}
	flowRunnerAccessVar = global
	fs := newMemFlowStore()
	if err := fs.SaveFlow(context.Background(), "fixture", "name: fixture\nnodes:\n  - name: step\n    type: tool\n    tools_selection: [read_file]\nflow:\n  - from: START\n    to: step\n  - from: step\n    to: END\n"); err != nil {
		t.Fatal(err)
	}
	ctx := &mockToolCtx{Context: store.WithFlowStore(flowPrincipal(t, false), fs)}
	got, err := runFlow(ctx, RunFlowArgs{FlowName: "fixture"})
	if err == nil || !strings.Contains(err.Error(), "scoped flow execution") || global.lastKey != "" {
		t.Errorf("missing flow binding used ambient authority: %+v err=%v runner=%+v", got, err, global)
	}
}

func TestScopedFlowAuthorityLocalCompatibility(t *testing.T) {
	old := flowRunnerAccessVar
	defer func() { flowRunnerAccessVar = old }()
	global := &mockFlowRunnerAccess{}
	flowRunnerAccessVar = global
	for _, ctx := range []context.Context{context.Background(), flowPrincipal(t, true)} {
		runner, scoped := flowRunnerFromContext(ctx)
		if runner != global || scoped {
			t.Fatal("local/global compatibility changed")
		}
	}
}
