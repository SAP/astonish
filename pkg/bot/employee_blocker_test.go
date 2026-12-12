package bot

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/store"
)

type testOperationalBlocker struct{ reason string }

func (e testOperationalBlocker) Error() string                    { return "SECRET raw provider payload" }
func (e testOperationalBlocker) OperationalBlockerReason() string { return e.reason }

func TestOperationalBlockerConcreteSafeOutcome(t *testing.T) {
	for _, tc := range []struct{ reason, text string }{
		{string(store.BotEmployeeReasonMediaEstimator), "media token estimator"},
		{string(store.BotEmployeeReasonCachedEstimator), "cached input"},
		{string(store.BotEmployeeReasonToolUnavailable), "required tool"},
		{string(store.BotEmployeeReasonProviderOutputLimit), "output limit"},
		{string(store.BotEmployeeReasonTimeout), "timed out"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			cause := fmt.Errorf("SECRET wrapper: %w", testOperationalBlocker{tc.reason})
			report := store.BotReport{Summary: "private rejected result"}
			model := &employeeNarrator{t: t}
			message := ComposeEmployeeMessage(context.Background(), store.RunFailed, report, cause, EmployeeMessageOptions{LLM: model, Boundary: func(context.Context) error { t.Fatal("operational failure must not narrate"); return nil }})
			if model.calls != 0 {
				t.Fatal("operational failure allocated model capacity")
			}
			if !strings.Contains(message.Text, tc.text) || strings.Contains(message.Text, "SECRET") || strings.Contains(message.Text, "couldn't complete") {
				t.Fatalf("lost safe concrete cause: %+v", message)
			}
		})
	}
	for _, status := range []store.RunStatus{store.RunFailed, store.RunInterrupted, store.RunCancelled} {
		model := &employeeNarrator{t: t}
		ComposeEmployeeMessage(context.Background(), status, store.BotReport{}, nil, EmployeeMessageOptions{LLM: model, Boundary: func(context.Context) error { t.Fatal("terminal failure must not narrate"); return nil }})
		if model.calls != 0 {
			t.Fatal("terminal failure without an error allocated model capacity")
		}
	}
	message := EmployeeMessageFallback(store.RunFailed, store.BotReport{}, errors.Join(errors.New("SECRET"), context.DeadlineExceeded))
	if !strings.Contains(message.Text, "timed out") || strings.Contains(message.Text, "SECRET") {
		t.Fatalf("timeout lost: %+v", message)
	}
}
