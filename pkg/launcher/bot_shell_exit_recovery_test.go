package launcher

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/tools"
	"github.com/google/uuid"
	"google.golang.org/adk/tool"
)

// A one-shot sandbox shell that exits non-zero is concrete feedback: the run
// must continue so the agent can diagnose, fix and run again. Background,
// interactive, cancelled and transport-failed invocations stay fenced.
func TestBotShellExitedProcessRecovers(t *testing.T) {
	native, err := tools.GetIsolatedInternalTools()
	if err != nil {
		t.Fatal(err)
	}
	var shell tool.Tool
	for _, candidate := range native {
		if candidate.Name() == "shell_command" {
			shell = candidate
		}
	}
	if shell == nil {
		t.Fatal("shell_command missing")
	}
	sandboxShell := &botSandboxTool{Tool: shell, sessionID: "s"}
	for _, tc := range []struct {
		name      string
		target    botRunnableTool
		args      map[string]any
		result    map[string]any
		err       error
		recovered bool
	}{
		{"nonzero-exit", sandboxShell, map[string]any{"command": "false"}, map[string]any{"stdout": "", "exit_code": float64(1)}, nil, true},
		{"zero-exit", sandboxShell, map[string]any{"command": "true"}, map[string]any{"stdout": "", "exit_code": float64(0)}, nil, true},
		{"timed-out", sandboxShell, map[string]any{"command": "sleep 999"}, map[string]any{"stdout": "", "timed_out": true, "session_id": "p"}, nil, true},
		// Background and interactive sessions return positive envelopes and were
		// already settled; their live process is managed by process_* tools.
		// They never receive exited-process provenance.
		{"background", sandboxShell, map[string]any{"command": "srv", "background": true}, map[string]any{"stdout": "", "session_id": "p"}, nil, true},
		{"waiting-for-input", sandboxShell, map[string]any{"command": "read x"}, map[string]any{"stdout": "x?", "waiting_for_input": true, "session_id": "p"}, nil, true},
		{"transport-error", sandboxShell, map[string]any{"command": "false"}, nil, errors.New("node unreachable"), false},
		{"cancelled", sandboxShell, map[string]any{"command": "false"}, map[string]any{"stdout": ""}, context.Canceled, false},
		{"forged-remote-shell", progressNamedTool{name: "shell_command"}, map[string]any{"command": "false"}, map[string]any{"stdout": "", "exit_code": float64(1)}, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &recoveryDispatch{}
			b := progressBindingForTest(&p.progressDispatchProbe)
			b.owner = bot.WithProgressDispatch(b.owner, p)
			identity := execution.BotRunIdentity{BotID: uuid.New(), RunID: uuid.New(), Version: 1, ActorID: uuid.NewString(), OrgSlug: "org", TeamSlug: "team"}
			policy, err := execution.NewRunPolicy(execution.RunPolicySpec{Identity: identity, Level: execution.AutonomyScoped, ToolExecutionMode: execution.ToolExecutionTrusted, AllowedTools: []string{"shell_command"}})
			if err != nil {
				t.Fatal(err)
			}
			b.owner = execution.WithRunPolicy(execution.WithBotRunIdentity(b.owner, identity), policy)
			ctx := botBoundToolContext{Context: progressCallContext{base: b.owner}, owner: b.owner}
			result, err := b.progressTool(ctx, tc.target, tc.args, func(tool.Context, any) (map[string]any, error) { return tc.result, tc.err })
			if !errors.Is(err, tc.err) {
				t.Fatalf("feedback changed: %v", err)
			}
			if tc.result != nil && result == nil {
				t.Fatal("shell output lost")
			}
			err = b.progress.boundary(b.owner)
			if tc.recovered && err != nil {
				t.Fatalf("joined shell stopped the run: %v", err)
			}
			if !tc.recovered && !errors.Is(err, bot.ErrProgressBoundaryUnsafe) {
				t.Fatalf("unjoined shell allowed continuation: %v", err)
			}
			if tc.recovered && p.outcome != store.BotProgressDispatchSettled {
				t.Fatalf("outcome=%s", p.outcome)
			}
			if exited := botShellProcessExited(tc.target, tc.args, tc.result, tc.err); exited != (tc.name == "nonzero-exit" || tc.name == "zero-exit" || tc.name == "timed-out") {
				t.Fatalf("exited-process provenance=%t", exited)
			}
			if _, ok := bot.TakeToolOutcome(ctx, ctx.FunctionCallID()); ok {
				t.Fatal("exit status minted an effect attestation")
			}
		})
	}
}

// An invalid publish_file call is rejected before any effect. The agent gets a
// corrective error and the run continues; it must not stop as uncertain.
func TestBotPublishFileInvalidArgumentsRecover(t *testing.T) {
	a := &botFileAdapter{}
	target := progressNamedTool{name: "publish_file"}
	for name, args := range map[string]BotPublishFileArgs{
		"absolute-path": {Path: "/root/outputs/example.png", Title: "t", Purpose: "p", MemorySummary: "m"},
		"missing-title": {Path: "outputs/example.png", Purpose: "p", MemorySummary: "m"},
	} {
		t.Run(name, func(t *testing.T) {
			p := &recoveryDispatch{}
			b := progressBindingForTest(&p.progressDispatchProbe)
			b.owner = bot.WithProgressDispatch(b.owner, p)
			identity := execution.BotRunIdentity{BotID: uuid.New(), RunID: uuid.New(), Version: 1, ActorID: uuid.NewString(), OrgSlug: "org", TeamSlug: "team"}
			policy, err := execution.NewRunPolicy(execution.RunPolicySpec{Identity: identity, Level: execution.AutonomyScoped, ToolExecutionMode: execution.ToolExecutionTrusted, AllowedTools: []string{"publish_file"}})
			if err != nil {
				t.Fatal(err)
			}
			b.owner = execution.WithRunPolicy(execution.WithBotRunIdentity(b.owner, identity), policy)
			ctx := botBoundToolContext{Context: progressCallContext{base: b.owner}, owner: b.owner}
			_, err = b.progressTool(ctx, target, args, func(c tool.Context, _ any) (map[string]any, error) {
				_, err := a.publish(c, args)
				return nil, err
			})
			if err == nil || !strings.Contains(err.Error(), "correct the call") {
				t.Fatalf("missing corrective feedback: %v", err)
			}
			if err := b.progress.boundary(b.owner); err != nil {
				t.Fatalf("pre-effect rejection stopped the run: %v", err)
			}
			if p.outcome != store.BotProgressDispatchNotExecuted {
				t.Fatalf("outcome=%s", p.outcome)
			}
		})
	}
}
