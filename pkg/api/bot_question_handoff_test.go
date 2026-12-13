package api

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/execution"
)

// Live reproduction (run c56550c7): the Employee's bot_self_update write was
// rejected with a recoverable tool error, the Employee kept working and asked
// the owner to approve the narration, but the run failed and revoked the
// question. Recoverable feedback must not cancel the question handoff.
func TestBotQuestionHandoffSurvivesRecoverableToolFeedback(t *testing.T) {
	recoverable := fmt.Errorf("chat runner: %w", errors.Join(&botToolFeedbackError{cause: errors.New("tool execution failed: bot revision or lease conflict"), recoverable: true}))
	for name, tc := range map[string]struct {
		c    ChatCompletion
		want bool
	}{
		"clean question":                      {ChatCompletion{Blocked: true}, true},
		"question after recoverable feedback": {ChatCompletion{Blocked: true, Err: recoverable}, true},
		"not blocked":                         {ChatCompletion{Err: recoverable}, false},
		"native tool error":                   {ChatCompletion{Blocked: true, Err: &botToolFeedbackError{cause: errors.New("native")}}, false},
		"cancellation":                        {ChatCompletion{Blocked: true, Err: errors.Join(recoverable, context.Canceled)}, false},
		"policy error":                        {ChatCompletion{Blocked: true, Err: &agent.BotPolicyError{Decision: execution.PolicyDecision{Kind: execution.PolicyDeny}}}, false},
	} {
		if got := botQuestionHandoff(tc.c); got != tc.want {
			t.Errorf("%s: got %t want %t", name, got, tc.want)
		}
	}
}
