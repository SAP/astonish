package bot

import (
	"fmt"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

func TestEmployeeMessageCallerAuthorityExpired(t *testing.T) {
	cause := fmt.Errorf("%w: %w", store.ErrBotForbidden, store.ErrBotCallerAuthorityExpired)
	report := store.BotReport{Work: &store.BotWorkProjection{Protocol: store.BotWorkProtocolAgentLedV1, Phase: store.BotWorkWorking}}
	m := EmployeeMessageFallback(store.RunFailed, report, cause)
	if m.Reason != store.BotEmployeeReasonAuthorityExpired {
		t.Fatalf("reason = %s", m.Reason)
	}
	if !strings.Contains(m.Text, "authorization for this assignment expired") || !strings.Contains(m.Text, "Continue to resume") || strings.Contains(m.Text, "No publishable final answer") {
		t.Fatalf("expiry text not explicit: %q", m.Text)
	}
	report.EmployeeMessage = &m
	if err := report.ValidateEmployeeMessageIntegrity(store.RunFailed); err != nil {
		t.Fatalf("expiry fallback not publishable: %v", err)
	}
	if plain := EmployeeMessageFallback(store.RunFailed, store.BotReport{}, store.ErrBotForbidden); plain.Reason != store.BotEmployeeReasonForbidden {
		t.Fatalf("plain denial misclassified: %s", plain.Reason)
	}
}

func TestBotEmployeeMessageOmitsInternalReport(t *testing.T) {
	for _, status := range []store.RunStatus{store.RunSucceeded, store.RunPartial, store.RunFailed} {
		t.Run(string(status), func(t *testing.T) {
			summary := "I pulled the US market headlines.\n\nHere are the key developments."
			if status != store.RunSucceeded {
				summary = "I couldn't retrieve today's headlines. Please try again later."
			}
			run := store.BotRun{ID: uuid.New(), Status: status, Report: store.BotReport{Summary: summary, Quality: &store.BotQualityReport{SchemaVersion: 1, Outcome: store.BotWorkBlocked, Criteria: []store.BotCriterionAssessment{{CriterionID: "c1", Explanation: "internal review", EvidenceRefs: []string{"candidate:secret"}}}}, Unchanged: []store.BotEvidence{{Summary: "HTTP 429", Source: "https://example.test"}}, Failure: &store.BotReportFailure{TechnicalDetails: "internal stack"}}}
			message := EmployeeMessageFallback(status, run.Report, nil)
			run.Report.EmployeeMessage = &message
			got := RenderReport(run)
			if strings.TrimSpace(got) != "Employee response unavailable." {
				t.Fatalf("expected neutral unavailable notice, got %s", got)
			}
			for _, unwanted := range []string{"Run report", "Quality assessment", "Unchanged", "candidate:secret", run.ID.String(), "internal stack"} {
				if strings.Contains(got, unwanted) {
					t.Fatalf("leaked %s", unwanted)
				}
			}
		})
	}
}
