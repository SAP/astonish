package store

import "testing"

func TestEmployeeLegacyNonAgentFallbackIntegrity(t *testing.T) {
	report := BotReport{Failure: &BotReportFailure{Kind: BotReportFailureOperational}}
	legacy := newBotEmployeeFallback(RunFailed, report, BotEmployeeReasonUnknown, botEmployeeFallbackLegacyObservationCount)
	report.EmployeeMessage = &legacy
	if err := report.ValidateEmployeeMessageIntegrity(RunFailed); err != nil {
		t.Fatalf("historical immutable failure publication rejected: %v", err)
	}
	current := NewBotEmployeeFallback(RunFailed, report, BotEmployeeReasonUnknown)
	if current.Text == legacy.Text {
		t.Fatal("new failures must not mint historical generic wording")
	}
}
