package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/SAP/astonish/pkg/store"

	"github.com/SAP/astonish/pkg/common"
	"github.com/SAP/astonish/pkg/execution"
)

// ToolInvocationReceipt attests that authorized dispatch joined and returned with
// a positive result or trusted pinned read-only provenance. Ordinary failed
// consequential invocations cannot mint it. It is never independent effect proof.
// Its fields are private: result JSON cannot mint an invocation receipt.
type ToolInvocationReceipt struct {
	binding  *ToolNonexecutionReceipt
	conflict bool
}

func (r ToolInvocationReceipt) ValidFor(identity execution.BotRunIdentity, callID, target, digest string) bool {
	return !r.conflict && r.binding.ValidFor(identity, callID, target, digest)
}

// ToolInvocationSucceeded recognizes a positive returned result, not semantic task success.
// Known negative envelopes and nonzero shell exits never become success evidence.
func ToolInvocationSucceeded(result map[string]any, err error) bool {
	if !common.ToolResultSucceeded(result, err) {
		return false
	}
	if value, exists := result["exit_code"]; exists && fmt.Sprint(value) != "0" {
		return false
	}
	if value, exists := result["isError"]; exists && value != false {
		return false
	}
	if child, ok := result["result"].(map[string]any); ok && !ToolInvocationSucceeded(child, nil) {
		return false
	}
	return true
}

// ToolInvocationProvenance is supplied by trusted runtime producers, never result JSON.
// PinnedRead means the concrete implementation or verified classifier established
// read-only semantics before settlement; a tool name or error string is not proof.
type ToolInvocationProvenance uint8

const (
	ToolInvocationUnknown ToolInvocationProvenance = iota
	ToolInvocationPinnedRead
	// ToolInvocationExitedProcess means the trusted sandbox shell transport
	// observed the one-shot process end (exit status or timeout kill). The
	// failure is concrete feedback the agent can diagnose and correct; it is
	// never success evidence and never certifies external effects.
	ToolInvocationExitedProcess
	// ToolInvocationComputeReplaced means the trusted sandbox transport lost
	// its compute during the call and replaced it over the same overlay and
	// files. The call did not finish and may have partly run inside the Bot's
	// own sandbox; it is recoverable feedback, never success evidence.
	ToolInvocationComputeReplaced
)

// RecordToolInvocationCompletion is called only after the authorized continuation
// joins and returns. A trusted policy is necessary but never dispatch authority.
func RecordToolInvocationCompletion(ctx context.Context, callID, target string, args any, result map[string]any, err error, provenance ...ToolInvocationProvenance) bool {
	ledger, _ := ctx.Value(toolOutcomesKey{}).(*ToolOutcomes)
	policy := execution.RunPolicyFromContext(ctx)
	identity, valid := execution.BotRunIdentityFromContext(ctx)
	if ledger == nil || !valid || policy == nil || policy.Identity() != identity || !policy.TrustsTool(target) || ctx.Err() != nil || errors.Is(err, common.ErrToolInvocationUnsettled) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, store.ErrBotConflict) || errors.Is(err, store.ErrBotForbidden) || errors.Is(err, store.ErrBotExpired) || errors.Is(err, ErrBudgetExceeded) {
		return false
	}
	var runFailure *RunError
	if errors.As(err, &runFailure) && (runFailure.TerminalForAttempt || runFailure.UncertainEffect) {
		return false
	}
	if _, budgetFailure := BudgetFailureMessage(err); budgetFailure || errors.Is(err, ErrProgressBoundaryUnsafe) {
		return false
	}
	var policyFailure interface{ ApprovalRequired() bool }
	if errors.As(err, &policyFailure) {
		return false
	}
	// A joined failed consequential invocation has not settled its effects.
	// Only pinned read-only provenance permits recovery without an independent outcome.
	pinnedRead := len(provenance) == 1 && (provenance[0] == ToolInvocationPinnedRead || provenance[0] == ToolInvocationExitedProcess || provenance[0] == ToolInvocationComputeReplaced)
	if !ToolInvocationSucceeded(result, err) && !pinnedRead {
		return false
	}
	binding := NewToolNonexecutionOutcome(ctx, callID, target, args, ToolFeedbackTerminal).Nonexecution
	if binding == nil {
		return false
	}
	// Validate JSON representability but do not promote returned bytes into effect evidence.
	if _, err := json.Marshal(result); err != nil {
		return false
	}
	ledger.mu.Lock()
	defer ledger.mu.Unlock()
	if ledger.invocations == nil {
		ledger.invocations = make(map[string]ToolInvocationReceipt)
	}
	if prior, exists := ledger.invocations[callID]; exists {
		prior.conflict = true
		ledger.invocations[callID] = prior
		return false
	}
	ledger.invocations[callID] = ToolInvocationReceipt{binding: binding}
	return true
}

func TakeToolInvocationCompletion(ctx context.Context, callID string) ToolInvocationReceipt {
	ledger, _ := ctx.Value(toolOutcomesKey{}).(*ToolOutcomes)
	if ledger == nil {
		return ToolInvocationReceipt{}
	}
	ledger.mu.Lock()
	defer ledger.mu.Unlock()
	receipt := ledger.invocations[callID]
	delete(ledger.invocations, callID)
	return receipt
}
