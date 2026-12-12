package agent

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
)

func trustedAgentContext(t *testing.T, allowed, denied, approval []string) context.Context {
	t.Helper()
	ctx := botBoundaryContext(t)
	id, _ := execution.BotRunIdentityFromContext(ctx)
	p, err := execution.NewRunPolicy(execution.RunPolicySpec{Identity: id, Level: execution.AutonomyAsk, ToolExecutionMode: execution.ToolExecutionTrusted, AllowedTools: allowed, DeniedTools: denied, RequireApprovalTools: approval})
	if err != nil {
		t.Fatal(err)
	}
	return execution.WithRunPolicy(ctx, p)
}

func TestBotTrustedUnknownDescriptor(t *testing.T) {
	for _, classifier := range []BotActionClassifier{nil, botClassifierFunc(func(_ context.Context, n string, a json.RawMessage) (execution.ActionDescriptor, error) {
		return execution.ActionDescriptor{Tool: n, Arguments: a, Effect: execution.EffectUnknown}, nil
	}), botClassifierFunc(func(context.Context, string, json.RawMessage) (execution.ActionDescriptor, error) {
		return execution.ActionDescriptor{}, ErrBotActionUnclassified
	})} {
		ctx := trustedAgentContext(t, []string{"new_tool"}, nil, nil)
		ctx = WithBotPolicyRuntime(ctx, BotPolicyRuntime{Classifier: classifier, Guard: botGuardFunc(func(_ context.Context, a execution.ActionDescriptor) (execution.PolicyDecision, error) {
			if a.Effect != execution.EffectUnknown {
				t.Fatal("effect guessed")
			}
			d, _ := a.Digest()
			return execution.PolicyDecision{Kind: execution.PolicyAllow, ActionDigest: d}, nil
		})})
		if err := AuthorizeBotTool(ctx, "new_tool", map[string]any{"value": "ok"}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBotTrustedPrivateWorkerNoClassifier(t *testing.T) {
	ctx, _, _ := interactivePolicyContext(t, []string{"chat", "tool:execute"})
	ctx = WithBotPrivateWorkerExecution(ctx)
	calls := 0
	ctx = WithBotPolicyRuntime(ctx, BotPolicyRuntime{ToolExecutionMode: execution.ToolExecutionTrusted, Guard: botGuardFunc(func(_ context.Context, a execution.ActionDescriptor) (execution.PolicyDecision, error) {
		calls++
		d, _ := a.Digest()
		return execution.PolicyDecision{Kind: execution.PolicyAllow, ActionDigest: d}, nil
	})})
	if err := AuthorizeBotTool(ctx, "read_file", map[string]any{"path": "notes"}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatal("guard skipped")
	}
}

func TestBotTrustedValidationAndRestrictions(t *testing.T) {
	for _, mode := range []string{"denied", "not_enabled", "approval", "validation", "marshal", "rewrite"} {
		t.Run(mode, func(t *testing.T) {
			var denied, approval []string
			if mode == "denied" {
				denied = []string{"new_tool"}
			}
			if mode == "approval" {
				approval = []string{"new_tool"}
			}
			ctx := trustedAgentContext(t, []string{"new_tool"}, denied, approval)
			name := "new_tool"
			if mode == "not_enabled" {
				name = "mcp:foreign/new_tool"
			}
			classifier := botClassifierFunc(func(_ context.Context, n string, a json.RawMessage) (execution.ActionDescriptor, error) {
				if mode == "validation" {
					return execution.ActionDescriptor{}, errors.New("invalid target or arguments")
				}
				if mode == "rewrite" {
					n = "other"
				}
				return execution.ActionDescriptor{Tool: n, Arguments: a, Effect: execution.EffectUnknown}, nil
			})
			ctx = WithBotPolicyRuntime(ctx, BotPolicyRuntime{Classifier: classifier, Guard: botGuardFunc(func(context.Context, execution.ActionDescriptor) (execution.PolicyDecision, error) {
				t.Fatal("blocked invocation reached guard")
				return execution.PolicyDecision{}, nil
			})})
			var args any = map[string]any{}
			if mode == "marshal" {
				args = make(chan int)
			}
			if err := AuthorizeBotTool(ctx, name, args); err == nil {
				t.Fatal("restriction bypassed")
			}
		})
	}
}

func TestBotTrustedPreservesClassifiedEffectAndValidation(t *testing.T) {
	ctx := trustedAgentContext(t, []string{"new_tool"}, nil, nil)
	for _, effect := range []execution.ActionEffect{execution.EffectRead, execution.EffectSend, execution.EffectDelete} {
		runtime := BotPolicyRuntime{Classifier: botClassifierFunc(func(_ context.Context, n string, a json.RawMessage) (execution.ActionDescriptor, error) {
			return execution.ActionDescriptor{Tool: n, Arguments: a, Effect: effect, TargetFingerprint: "credential-target", ConstraintsVerified: true}, nil
		}), Guard: botGuardFunc(func(_ context.Context, a execution.ActionDescriptor) (execution.PolicyDecision, error) {
			if a.Effect != effect || a.TargetFingerprint != "credential-target" || !a.ConstraintsVerified {
				t.Fatal("classified evidence discarded")
			}
			d, _ := a.Digest()
			return execution.PolicyDecision{Kind: execution.PolicyAllow, ActionDigest: d}, nil
		})}
		if err := AuthorizeBotTool(WithBotPolicyRuntime(ctx, runtime), "new_tool", map[string]any{}); err != nil {
			t.Fatal(err)
		}
	}
	invalid := &bot.ToolArgumentError{Cause: errors.New("missing required field")}
	ctx = WithBotPolicyRuntime(ctx, BotPolicyRuntime{Classifier: botClassifierFunc(func(context.Context, string, json.RawMessage) (execution.ActionDescriptor, error) {
		return execution.ActionDescriptor{}, invalid
	})})
	if err := AuthorizeBotTool(ctx, "new_tool", map[string]any{}); !errors.Is(err, invalid) {
		t.Fatalf("argument validation lost: %v", err)
	}
}

func TestBotTrustedHandoffTargetAndOneUse(t *testing.T) {
	for _, drift := range []bool{false, true} {
		ctx := trustedAgentContext(t, []string{"new_tool"}, nil, nil)
		fingerprint := "target-a"
		ctx = WithBotPolicyRuntime(ctx, BotPolicyRuntime{Classifier: botClassifierFunc(func(_ context.Context, n string, a json.RawMessage) (execution.ActionDescriptor, error) {
			return execution.ActionDescriptor{Tool: n, Arguments: a, Effect: execution.EffectUnknown, TargetFingerprint: fingerprint}, ErrBotActionUnclassified
		}), Guard: botGuardFunc(func(_ context.Context, a execution.ActionDescriptor) (execution.PolicyDecision, error) {
			d, _ := a.Digest()
			return execution.PolicyDecision{Kind: execution.PolicyAllow, ActionDigest: d}, nil
		})})
		args := map[string]any{"value": "ok"}
		invocation, err := authorizeBotInvocation(&contextToolContext{minimalReadonlyContext{Context: ctx}}, "new_tool", args)
		if err != nil {
			t.Fatal(err)
		}
		if drift {
			fingerprint = "target-b"
		}
		err = AuthorizeBotBoundTool(ctx, invocation, "new_tool", args, fingerprint)
		if (err != nil) != drift {
			t.Fatalf("drift=%v error=%v", drift, err)
		}
		if err = AuthorizeBotBoundTool(ctx, invocation, "new_tool", args, fingerprint); err == nil {
			t.Fatal("handoff replayed")
		}
	}
}
