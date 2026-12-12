package api

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/store"
)

func TestBotChatFailurePreservesWrappedUncertainOutcome(t *testing.T) {
	for _, diagnostic := range []error{store.ErrBotConflict, context.Canceled, context.DeadlineExceeded} {
		t.Run(diagnostic.Error(), func(t *testing.T) {
			original := &bot.RunError{Class: bot.ErrorPermanent, Message: "Outcome requires reconciliation; never replay.", TerminalForAttempt: true, UncertainEffect: true, Cause: diagnostic}
			wrapped := fmt.Errorf("prepared recovery: %w", original)
			result, err := botChatFailure(bot.ErrorBlocked, wrapped)
			if result.Status != store.RunPartial || result.Report.EffectState != store.BotReportEffectsUncertain {
				t.Fatalf("uncertain outcome lost: status=%s effect=%s", result.Status, result.Report.EffectState)
			}
			failure := result.Failure
			if failure == nil || err != failure || failure == original || !failure.UncertainEffect || !failure.TerminalForAttempt || failure.Class != original.Class {
				t.Fatalf("typed failure lost: result=%+v err=%v", failure, err)
			}
			if failure.Message != "I couldn't confirm the outcome of the requested work." {
				t.Fatalf("unsafe public failure message: %q", failure.Message)
			}
			var preserved *bot.RunError
			if failure.Cause != wrapped || !errors.As(failure.Cause, &preserved) || preserved != original || !errors.Is(err, wrapped) || !errors.Is(err, original) || !errors.Is(err, diagnostic) {
				t.Fatal("diagnostic wrapper or original typed cause lost")
			}
			if original.Cause != diagnostic || original.Message != "Outcome requires reconciliation; never replay." || original.Class != bot.ErrorPermanent || !original.TerminalForAttempt || !original.UncertainEffect {
				t.Fatal("original error mutated")
			}
			wantSummary := "The execution stopped before a publishable result was available."
			wantDetails := "An operational failure stopped the requested work."
			if errors.Is(diagnostic, store.ErrBotConflict) {
				wantSummary = "I couldn't continue because the execution lease or work revision changed."
				wantDetails = "The execution lease or work revision changed; the stale attempt cannot continue."
			}
			if result.Report.Summary != wantSummary || result.Report.Failure == nil || result.Report.Failure.TechnicalDetails != wantDetails {
				t.Fatalf("safe report evidence lost: %+v", result.Report)
			}
			if len(result.Report.Unverified) != 1 || result.Report.Unverified[0] != "The action outcome is uncertain; reconcile it before any retry. Never replay the saved action." {
				t.Fatalf("durable uncertainty diagnostic lost: %v", result.Report.Unverified)
			}
			if got := bot.RenderReport(store.BotRun{Status: result.Status, Report: result.Report}); got != "Employee response unavailable.\n" {
				t.Fatalf("private uncertainty became Employee speech: %q", got)
			}
			if result.Report.EmployeeMessage == nil || result.Report.EmployeeMessage.SourceDigest != bot.EmployeeMessageSourceDigest(result.Status, result.Report) {
				t.Fatal("employee message not bound to final uncertain facts")
			}
		})
	}
}
