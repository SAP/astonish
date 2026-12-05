package launcher

import (
	"context"
	"errors"
	"testing"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"google.golang.org/adk/tool"
)

func TestBotTrustedInvocationDispatch(t *testing.T) {
	for _, target := range []string{"skill_lookup", "browser_resize", "shell_command"} {
		for _, mode := range []string{"trusted", "classified", "error", "exit", "nested-error", "negative-receipt", "cancel"} {
			t.Run(target+"/"+mode, func(t *testing.T) {
				p := &progressDispatchProbe{}
				b := progressBindingForTest(p)
				identity := execution.BotRunIdentity{BotID: uuid.New(), RunID: uuid.New(), Version: 1, ActorID: uuid.NewString(), OrgSlug: "org", TeamSlug: "team"}
				executionMode := execution.ToolExecutionTrusted
				if mode == "classified" {
					executionMode = execution.ToolExecutionClassified
				}
				policy, err := execution.NewRunPolicy(execution.RunPolicySpec{Identity: identity, Level: execution.AutonomyScoped, ToolExecutionMode: executionMode, AllowedTools: []string{target}})
				if err != nil {
					t.Fatal(err)
				}
				b.owner = execution.WithRunPolicy(execution.WithBotRunIdentity(b.owner, identity), policy)
				ctx := botBoundToolContext{Context: progressCallContext{base: b.owner}, owner: b.owner}
				_, _ = b.progressTool(ctx, progressNamedTool{name: target}, map[string]any{}, func(c tool.Context, _ any) (map[string]any, error) {
					switch mode {
					case "error":
						return nil, errors.New("uncertain transport")
					case "exit":
						return map[string]any{"exit_code": 1}, nil
					case "nested-error":
						return map[string]any{"result": map[string]any{"error": "failed"}}, nil
					case "negative-receipt":
						bot.RecordToolOutcome(c, c.FunctionCallID(), bot.ToolOutcome{Unverified: []string{"uncertain external effect"}})
					case "cancel":
						return nil, context.Canceled
					}
					return map[string]any{"exit_code": 0, "success": true}, nil
				})
				if err := b.progress.boundary(b.owner); err != nil {
					t.Fatal(err)
				}
				want := store.BotProgressDispatchUncertain
				if mode == "trusted" || mode == "error" || mode == "exit" || mode == "nested-error" {
					want = store.BotProgressDispatchSettled
				}
				if p.outcome != want {
					t.Fatalf("outcome %s want %s evidence=%s", p.outcome, want, p.evidence)
				}
			})
		}
	}
}
