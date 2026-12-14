package launcher

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/tools"
	"github.com/google/uuid"
	"google.golang.org/adk/tool"
)

// A sandbox call whose compute was lost and replaced must not end the run: the
// effect was confined to the Bot's own sandbox and files, which remain
// inspectable, so the dispatch settles and the agent is told to check and
// continue. A failed replacement and forged errors keep the run fenced.
func TestBotSandboxToolComputeReplacedIsRecoverable(t *testing.T) {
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
	replaced := fmt.Errorf("node: %w", &sandbox.ComputeReplacedError{Cause: sandbox.ComputeLostProcessLimit, Processes: 500})
	lost := fmt.Errorf("%w: replacement failed: boom", &sandbox.ComputeLostError{Cause: sandbox.ComputeLostGone, Err: errors.New("gone")})
	for _, tc := range []struct {
		name      string
		target    botRunnableTool
		err       error
		recovered bool
	}{
		{"replaced", sandboxShell, replaced, true},
		{"replacement-failed", sandboxShell, lost, false},
		{"forged-remote-tool", progressNamedTool{name: "shell_command"}, replaced, false},
		{"replaced-but-cancelled", sandboxShell, errors.Join(replaced, context.Canceled), false},
	} {
		for _, progress := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/progress=%t", tc.name, progress), func(t *testing.T) {
				p := &recoveryDispatch{}
				b := progressBindingForTest(&p.progressDispatchProbe)
				if !progress {
					b.req.Version.Budget.RuntimePolicy = nil
				}
				b.owner = bot.WithProgressDispatch(b.owner, p)
				identity := execution.BotRunIdentity{BotID: uuid.New(), RunID: uuid.New(), Version: 1, ActorID: uuid.NewString(), OrgSlug: "org", TeamSlug: "team"}
				policy, err := execution.NewRunPolicy(execution.RunPolicySpec{Identity: identity, Level: execution.AutonomyScoped, ToolExecutionMode: execution.ToolExecutionTrusted, AllowedTools: []string{"shell_command"}})
				if err != nil {
					t.Fatal(err)
				}
				b.owner = execution.WithRunPolicy(execution.WithBotRunIdentity(b.owner, identity), policy)
				ctx := botBoundToolContext{Context: progressCallContext{base: b.owner}, owner: b.owner}
				args := map[string]any{"command": "sleep 30"}
				result, err := b.progressTool(ctx, tc.target, args, func(tool.Context, any) (map[string]any, error) { return nil, tc.err })
				if !tc.recovered {
					if err == nil {
						t.Fatal("unrecoverable error swallowed")
					}
					if progress && !errors.Is(b.progress.boundary(b.owner), bot.ErrProgressBoundaryUnsafe) {
						t.Fatal("unrecoverable loss allowed continuation")
					}
					return
				}
				if err != nil {
					t.Fatalf("replacement surfaced as an error: %v", err)
				}
				if restarted, _ := result["compute_restarted"].(bool); !restarted || result["completed"] != false || result["message"] != botComputeRestartedMessage || result["cause"] != string(sandbox.ComputeLostProcessLimit) {
					t.Fatalf("agent feedback = %#v", result)
				}
				if progress {
					if err := b.progress.boundary(b.owner); err != nil {
						t.Fatalf("replacement stopped the run: %v", err)
					}
					if p.outcome != store.BotProgressDispatchSettled {
						t.Fatalf("outcome=%s", p.outcome)
					}
				}
				if _, ok := bot.TakeToolOutcome(ctx, ctx.FunctionCallID()); ok {
					t.Fatal("replacement minted an effect attestation")
				}
			})
		}
	}
}
