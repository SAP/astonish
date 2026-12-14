package launcher

import (
	"errors"
	"fmt"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/google/uuid"
	"google.golang.org/adk/tool"
	"testing"
)

func TestBotConsequentialJoinedFailureCannotRecover(t *testing.T) {
	for _, progress := range []bool{false, true} {
		for _, name := range []string{"browser_evaluate", "shell_command", "remote_submit"} {
			t.Run(fmt.Sprintf("%s/progress=%t", name, progress), func(t *testing.T) {
				p := &recoveryDispatch{}
				b := progressBindingForTest(&p.progressDispatchProbe)
				if !progress {
					b.req.Version.Budget.RuntimePolicy = nil
				}
				b.owner = bot.WithProgressDispatch(b.owner, p)
				identity := execution.BotRunIdentity{BotID: uuid.New(), RunID: uuid.New(), Version: 1, ActorID: uuid.NewString(), OrgSlug: "org", TeamSlug: "team"}
				policy, err := execution.NewRunPolicy(execution.RunPolicySpec{Identity: identity, Level: execution.AutonomyScoped, ToolExecutionMode: execution.ToolExecutionTrusted, AllowedTools: []string{name}})
				if err != nil {
					t.Fatal(err)
				}
				b.owner = execution.WithRunPolicy(execution.WithBotRunIdentity(b.owner, identity), policy)
				ctx := botBoundToolContext{Context: progressCallContext{base: b.owner}, owner: b.owner}
				effected := false
				_, err = b.progressTool(ctx, progressNamedTool{name: name}, map[string]any{}, func(tool.Context, any) (map[string]any, error) {
					effected = true
					return nil, errors.New("joined execution failed")
				})
				if !effected || err == nil {
					t.Fatal("missing joined failure")
				}
				binding := bot.NewToolNonexecutionOutcome(ctx, ctx.FunctionCallID(), name, map[string]any{}, bot.ToolFeedbackTerminal).Nonexecution
				if bot.TakeToolInvocationCompletion(ctx, ctx.FunctionCallID()).ValidFor(identity, ctx.FunctionCallID(), name, binding.ArgumentDigest) {
					t.Fatal("consequential failure minted recoverable receipt")
				}
				if progress {
					if err = b.progress.boundary(b.owner); !errors.Is(err, bot.ErrProgressBoundaryUnsafe) {
						t.Fatalf("consequential failure allowed retry: %v", err)
					}
				}
			})
		}
	}
}
