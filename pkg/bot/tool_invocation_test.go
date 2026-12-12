package bot

import (
	"context"
	"testing"

	"errors"
	"github.com/SAP/astonish/pkg/common"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

func TestToolInvocationReceiptBinding(t *testing.T) {
	identity := execution.BotRunIdentity{BotID: uuid.New(), RunID: uuid.New(), Version: 1, ActorID: uuid.NewString(), OrgSlug: "org", TeamSlug: "team"}
	policy, err := execution.NewRunPolicy(execution.RunPolicySpec{Identity: identity, Level: execution.AutonomyScoped, ToolExecutionMode: execution.ToolExecutionTrusted, AllowedTools: []string{"shell_command"}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := execution.WithRunPolicy(execution.WithBotRunIdentity(context.Background(), identity), policy)
	ctx, _ = WithToolOutcomes(ctx)
	args := map[string]any{"command": "printf test"}
	want := NewToolNonexecutionOutcome(ctx, "call", "shell_command", args, ToolFeedbackTerminal).Nonexecution
	if !RecordToolInvocationCompletion(ctx, "call", "shell_command", args, map[string]any{"exit_code": 0}, nil) {
		t.Fatal("missing completion")
	}
	receipt := TakeToolInvocationCompletion(ctx, "call")
	if !receipt.ValidFor(identity, "call", "shell_command", want.ArgumentDigest) || receipt.ValidFor(identity, "other", "shell_command", want.ArgumentDigest) || receipt.ValidFor(identity, "call", "other", want.ArgumentDigest) || receipt.ValidFor(identity, "call", "shell_command", "other") {
		t.Fatal("binding violated")
	}
	if TakeToolInvocationCompletion(ctx, "call").ValidFor(identity, "call", "shell_command", want.ArgumentDigest) {
		t.Fatal("receipt replay")
	}
	RecordToolInvocationCompletion(ctx, "call", "shell_command", args, map[string]any{}, nil)
	RecordToolInvocationCompletion(ctx, "call", "shell_command", args, map[string]any{}, nil)
	if TakeToolInvocationCompletion(ctx, "call").ValidFor(identity, "call", "shell_command", want.ArgumentDigest) {
		t.Fatal("duplicate invocation certified")
	}
}

func TestToolInvocationJoinedFailure(t *testing.T) {
	identity := execution.BotRunIdentity{BotID: uuid.New(), RunID: uuid.New(), Version: 1, ActorID: uuid.NewString(), OrgSlug: "org", TeamSlug: "team"}
	policy, err := execution.NewRunPolicy(execution.RunPolicySpec{Identity: identity, Level: execution.AutonomyScoped, ToolExecutionMode: execution.ToolExecutionTrusted, AllowedTools: []string{"browser_evaluate"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		result     map[string]any
		err        error
		completed  bool
		provenance ToolInvocationProvenance
	}{
		{"unjoined", nil, common.ErrToolInvocationUnsettled, false, ToolInvocationPinnedRead},
		{"javascript", nil, errors.New("TypeError: node is null"), false, ToolInvocationUnknown},
		{"negative-envelope", map[string]any{"error": "TypeError"}, nil, false, ToolInvocationUnknown},
		{"pinned-read-error", nil, errors.New("TypeError: node is null"), true, ToolInvocationPinnedRead},
		{"pinned-read-negative-envelope", map[string]any{"error": "TypeError"}, nil, true, ToolInvocationPinnedRead},
		{"forged-read-json", map[string]any{"error": "failed", "provenance": "pinned_read"}, nil, false, ToolInvocationUnknown},
		{"cancel", nil, context.Canceled, false, ToolInvocationPinnedRead},
		{"deadline", nil, context.DeadlineExceeded, false, ToolInvocationPinnedRead},
		{"lease", nil, store.ErrBotConflict, false, ToolInvocationPinnedRead},
		{"revoked", nil, store.ErrBotForbidden, false, ToolInvocationPinnedRead},
		{"budget", nil, ErrBudgetExceeded, false, ToolInvocationPinnedRead},
		{"unknown-cost", nil, ErrBudgetUnknownCost, false, ToolInvocationPinnedRead},
		{"unresolved-boundary", nil, ErrProgressBoundaryUnsafe, false, ToolInvocationPinnedRead},
		{"terminal-run", nil, &RunError{Class: ErrorPermanent, TerminalForAttempt: true}, false, ToolInvocationPinnedRead},
		{"uncertain-effect", nil, &RunError{Class: ErrorPermanent, UncertainEffect: true}, false, ToolInvocationPinnedRead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := execution.WithRunPolicy(execution.WithBotRunIdentity(context.Background(), identity), policy)
			ctx, _ = WithToolOutcomes(ctx)
			args := map[string]any{}
			if got := RecordToolInvocationCompletion(ctx, "call", "browser_evaluate", args, tc.result, tc.err, tc.provenance); got != tc.completed {
				t.Fatalf("completed=%t want=%t", got, tc.completed)
			}
			receipt := TakeToolInvocationCompletion(ctx, "call")
			binding := NewToolNonexecutionOutcome(ctx, "call", "browser_evaluate", args, ToolFeedbackTerminal).Nonexecution
			if receipt.ValidFor(identity, "call", "browser_evaluate", binding.ArgumentDigest) != tc.completed {
				t.Fatal("completion binding")
			}
			if ToolInvocationSucceeded(tc.result, tc.err) {
				t.Fatal("failed invocation became success")
			}
			if _, ok := TakeToolOutcome(ctx, "call"); ok {
				t.Fatal("completion minted effect attestation")
			}
		})
	}
}

func TestToolInvocationResultErrors(t *testing.T) {
	// A joined sandbox shell exit is recoverable feedback, never success.
	identity := execution.BotRunIdentity{BotID: uuid.New(), RunID: uuid.New(), Version: 1, ActorID: uuid.NewString(), OrgSlug: "org", TeamSlug: "team"}
	policy, err := execution.NewRunPolicy(execution.RunPolicySpec{Identity: identity, Level: execution.AutonomyScoped, ToolExecutionMode: execution.ToolExecutionTrusted, AllowedTools: []string{"shell_command"}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := execution.WithRunPolicy(execution.WithBotRunIdentity(context.Background(), identity), policy)
	ctx, _ = WithToolOutcomes(ctx)
	exited := map[string]any{"stdout": "", "exit_code": 1}
	if !RecordToolInvocationCompletion(ctx, "exit", "shell_command", map[string]any{}, exited, nil, ToolInvocationExitedProcess) || ToolInvocationSucceeded(exited, nil) {
		t.Fatal("joined shell exit not recoverable or became success")
	}
	if RecordToolInvocationCompletion(ctx, "cancel", "shell_command", map[string]any{}, exited, context.Canceled, ToolInvocationExitedProcess) {
		t.Fatal("cancelled shell recovered")
	}
	if _, ok := TakeToolOutcome(ctx, "exit"); ok {
		t.Fatal("exit minted effect attestation")
	}
	for _, result := range []map[string]any{nil, {"error": "failed"}, {"success": false}, {"exit_code": 1}, {"exit_code": nil}, {"isError": true}, {"result": map[string]any{"exit_code": 2}}, {"status": "failed"}} {
		if ToolInvocationSucceeded(result, nil) {
			t.Fatalf("negative result completed: %v", result)
		}
	}
}
