package daemon

// These are preserved behavior contracts, not a catalogue-only parity claim.
// HTTP fixtures use scoped temporary SQLite, the real worker and scripted models;
// the recovery/budget cases are explicitly narrower lifecycle unit evidence.
// Run the independently discoverable tests directly, without an aggregate that
// executes the same contracts twice during an ordinary package run:
//
// go test ./pkg/daemon -count=1 -run '^TestBot(TitleConfiguredSearchHTTP|AuthorizedScheduleHTTPAcceptance|EmployeeOperationsHTTPAcceptance|WorkerPauseRecoveryAfterDatabaseReopen|WorkerResumedBudgetExhausted)$'
//
// Scheduled skill execution is canonically TestBotAgentScheduleHTTPAcceptance.
