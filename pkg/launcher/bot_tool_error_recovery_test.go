package launcher

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"google.golang.org/adk/tool"
)

type recoveryDispatch struct {
	progressDispatchProbe
	unsafe bool
}

func (p *recoveryDispatch) Settle(ctx context.Context, id uuid.UUID, outcome store.BotProgressDispatchOutcome, usage store.BotUsage, evidence string) error {
	if outcome == store.BotProgressDispatchUncertain {
		p.unsafe = true
	}
	return p.progressDispatchProbe.Settle(ctx, id, outcome, usage, evidence)
}
func (p *recoveryDispatch) Boundary(context.Context) error {
	if p.unsafe {
		return bot.ErrProgressBoundaryUnsafe
	}
	return nil
}

func TestBotTrustedJoinedErrorScreenshotJourney(t *testing.T) {
	for _, unresolved := range []bool{false, true} {
		t.Run(map[bool]string{false: "completed-failure", true: "explicit-unresolved"}[unresolved], func(t *testing.T) {
			p := &recoveryDispatch{}
			b := progressBindingForTest(&p.progressDispatchProbe)
			b.owner = bot.WithProgressDispatch(b.owner, p)
			identity := execution.BotRunIdentity{BotID: uuid.New(), RunID: uuid.New(), Version: 1, ActorID: uuid.NewString(), OrgSlug: "org", TeamSlug: "team"}
			policy, err := execution.NewRunPolicy(execution.RunPolicySpec{Identity: identity, Level: execution.AutonomyScoped, ToolExecutionMode: execution.ToolExecutionTrusted, AllowedTools: []string{"browser_evaluate", "browser_screenshot"}})
			if err != nil {
				t.Fatal(err)
			}
			b.owner = execution.WithRunPolicy(execution.WithBotRunIdentity(b.owner, identity), policy)
			// This positive journey has independently pinned read semantics, unlike
			// arbitrary JavaScript in TestBotConsequentialJoinedFailureCannotRecover.
			b.owner = agent.WithBotPolicyRuntime(b.owner, agent.BotPolicyRuntime{Classifier: botFactoryTestClassifier{}})
			ctx := botBoundToolContext{Context: progressCallContext{base: b.owner}, owner: b.owner}
			failure := errors.New("TypeError: Cannot read properties of null (reading 'textContent')")
			result, err := b.progressTool(ctx, progressNamedTool{name: "browser_evaluate"}, map[string]any{"expression": "document.querySelector('#missing').textContent"}, func(c tool.Context, _ any) (map[string]any, error) {
				if unresolved {
					bot.RecordToolOutcome(c, c.FunctionCallID(), bot.ToolOutcome{Unverified: []string{"external effect unresolved"}})
				}
				return nil, failure
			})
			// Model feedback preserves the concrete failure, never a successful response.
			if !errors.Is(err, failure) || result != nil || bot.ToolInvocationSucceeded(result, err) {
				t.Fatal("failure feedback lost", result, err)
			}
			if err = b.progress.boundary(b.owner); unresolved {
				if !errors.Is(err, bot.ErrProgressBoundaryUnsafe) {
					t.Fatal("unresolved receipt allowed recovery", err)
				}
				return
			} else if err != nil {
				t.Fatal("model boundary stopped before correction", err)
			}
			if !strings.Contains(p.evidence, "returned a failure") || strings.Contains(p.evidence, "successfully") {
				t.Fatal("failed result attested success", p.evidence)
			}
			// Consume the first exact receipt, like the persisted response observer does.
			bot.TakeToolInvocationCompletion(ctx, ctx.FunctionCallID())
			_, err = b.progressTool(ctx, progressNamedTool{name: "browser_evaluate"}, map[string]any{"expression": "document.body.textContent"}, func(tool.Context, any) (map[string]any, error) { return map[string]any{"result": "corrected"}, nil })
			if err != nil {
				t.Fatal(err)
			}
			if err = b.progress.boundary(b.owner); err != nil {
				t.Fatal(err)
			}
			bot.TakeToolInvocationCompletion(ctx, ctx.FunctionCallID())
			path := filepath.Join(t.TempDir(), "screenshot.png")
			_, err = b.progressTool(ctx, progressNamedTool{name: "browser_screenshot"}, map[string]any{}, func(tool.Context, any) (map[string]any, error) {
				if err := os.WriteFile(path, []byte("controlled screenshot bytes"), 0600); err != nil {
					return nil, err
				}
				return map[string]any{"saved_path": path}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if err = b.progress.boundary(b.owner); err != nil {
				t.Fatal(err)
			}
			if bytes, err := os.ReadFile(path); err != nil || string(bytes) != "controlled screenshot bytes" {
				t.Fatal("screenshot not saved", err)
			}
			if p.settled != 3 {
				t.Fatalf("dispatches not settled: %d", p.settled)
			}
		})
	}
}
