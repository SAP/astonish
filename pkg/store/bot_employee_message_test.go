package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestEmployeeSpeechProvenance(t *testing.T) {
	w := NewBotAgentWorkState(attachmentWorkContract())
	w.Phase, w.AgentWork.Disposition = BotWorkFinished, AgentWorkAnswered
	w.Candidate = &BotWorkCandidate{Revision: 1, EventID: "final", Text: "I could not confirm this."}
	w.Candidate.Digest = w.Candidate.ContentDigest()
	run := BotRun{ID: w.Contract.RunID, BotID: w.Contract.BotID, Version: 1, SessionID: uuid.New(), UserEventID: "user", Status: RunSucceeded, StateSequence: 7, Report: BotReport{Summary: w.Candidate.Text, Work: BuildBotWorkProjection(w)}}
	m, err := NewBotEmployeeAgentMessage(run.Status, run.Report, w)
	if err != nil {
		t.Fatal(err)
	}
	run.Report.EmployeeMessage = &m
	source, err := NewBotEmployeeSpeechProvenance(run, w)
	if err != nil {
		t.Fatal(err)
	}
	if text, ok := EmployeeSpeech(run, source, nil); !ok || text != m.Text {
		t.Fatal("validated historical agent rejected")
	}
	if _, ok := EmployeeSpeech(run, nil, nil); ok {
		t.Fatal("public integrity minted speech")
	}
	// Exercise the public JSON boundary: private provenance intentionally has no public fields.
	//nolint:staticcheck // SA9005: Public JSON must expose no fields from private provenance.
	raw, err := json.Marshal(source)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "{}" {
		t.Fatal("public JSON exposed private provenance")
	}
	var public BotEmployeeSpeechProvenance
	//nolint:staticcheck // SA9005: Public JSON must not restore private provenance or mint speech.
	if err := json.Unmarshal(raw, &public); err != nil {
		t.Fatal(err)
	}
	if _, ok := EmployeeSpeech(run, &public, nil); ok {
		t.Fatal("public JSON minted provenance")
	}
	private, _ := source.MarshalPrivateJSON()
	var restored BotEmployeeSpeechProvenance
	if err := restored.UnmarshalPrivateJSON(private, run); err != nil {
		t.Fatal(err)
	}
	if _, ok := EmployeeSpeech(run, &restored, nil); !ok {
		t.Fatal("private provenance roundtrip lost")
	}
	legacyModel := run
	legacyModel.Status = RunFailed
	legacyModel.Report = BotReport{Summary: "private failure"}
	modelMessage := NewBotEmployeeFallback(legacyModel.Status, legacyModel.Report, BotEmployeeReasonForbidden)
	modelMessage.Origin, modelMessage.Text = BotEmployeeMessageModel, m.Text
	modelMessage.TextDigest = BotEmployeeTextDigest(modelMessage.Text)
	modelMessage.ReviewedTextDigest, modelMessage.ReviewedSourceDigest = modelMessage.TextDigest, modelMessage.SourceDigest
	legacyModel.Report.EmployeeMessage = &modelMessage
	if _, err := NewBotEmployeeSpeechProvenance(legacyModel, nil); err == nil {
		t.Fatal("model public hashes minted provenance")
	}
	modelMessage = SealBotEmployeeModelReview(modelMessage)
	modelSource, err := NewBotEmployeeSpeechProvenance(legacyModel, nil)
	if err != nil {
		t.Fatal(err)
	}
	if text, ok := EmployeeSpeech(legacyModel, modelSource, nil); !ok || text != m.Text {
		t.Fatal("trusted model speech rejected")
	}
	changed := run
	changed.ID = uuid.New()
	if _, ok := EmployeeSpeech(changed, source, nil); ok {
		t.Fatal("source run substitution accepted")
	}
	changed = run
	changed.Report.Summary += "tampered"
	if _, ok := EmployeeSpeech(changed, source, nil); ok {
		t.Fatal("source integrity ignored")
	}
	for _, origin := range []BotEmployeeMessageOrigin{BotEmployeeMessageFallback, BotEmployeeMessageOperation, "worker", "unknown"} {
		copy := run
		message := m
		message.Origin = origin
		copy.Report.EmployeeMessage = &message
		if _, ok := EmployeeSpeech(copy, source, nil); ok {
			t.Fatalf("%s promoted identical prose", origin)
		}
	}
	p := &BotEmployeePresentation{SchemaVersion: BotEmployeePresentationVersion, State: BotEmployeePresentationCompleted, BotID: run.BotID, RunID: run.ID, BotVersion: run.Version, OwnerID: uuid.New(), OrgSlug: "org", TeamSlug: "team", HomeSessionID: uuid.New(), SourceSessionID: run.SessionID, UserEventID: run.UserEventID, ReportSequence: run.StateSequence, ReportDigest: run.Report.EmployeeMessageSourceDigest(run.Status), EffectiveLimits: BudgetSpec{MaxRuntimeSeconds: 60}, Deadline: time.Now().Add(time.Minute), AuthorityExpiresAt: time.Now().Add(time.Minute), Provider: "test", Model: "test", ClaimToken: "claim", DispatchToken: "dispatch", FinalText: m.Text, FinalTextDigest: BotEmployeeTextDigest(m.Text)}
	if text, ok := EmployeeSpeech(run, nil, p); !ok || text != m.Text {
		t.Fatal("completed Employee rejected")
	}
	p.FinalText += "tampered"
	if _, ok := EmployeeSpeech(run, nil, p); ok {
		t.Fatal("tampered Employee final text accepted")
	}
}

// A failed run without an eligible Employee answer still carries the exact
// canonical explanation in its terminal state, so it never ends silently. That
// fallback never becomes Employee speech, and altered text is never shown.
func TestNeutralTerminalMessageNeverSilent(t *testing.T) {
	run := BotRun{ID: uuid.New(), BotID: uuid.New(), Version: 1, SessionID: uuid.New(), UserEventID: "user", Status: RunFailed, StateSequence: 32, TerminalReason: BotTerminalNoAnswer, Report: BotReport{Summary: "I couldn't continue.", Failure: &BotReportFailure{Kind: BotReportFailureOperational}}}
	m := NewBotEmployeeFallback(run.Status, run.Report, BotEmployeeReasonAgentUnverifiedEffects)
	run.Report.EmployeeMessage = &m
	if text := NeutralTerminalMessage(run); text != m.Text || text == "" {
		t.Fatal("failed run without Employee speech stayed silent")
	}
	if state := BuildBotRunState(Bot{ID: run.BotID}, run); state.TerminalMessage != m.Text || state.NeutralTerminalLabel() == "" {
		t.Fatalf("terminal state lacks explanation: %+v", state)
	}
	if _, ok := EmployeeSpeech(run, nil, nil); ok {
		t.Fatal("fallback became Employee speech")
	}
	tampered := run
	altered := m
	altered.Text += " tampered"
	tampered.Report.EmployeeMessage = &altered
	if NeutralTerminalMessage(tampered) != "" {
		t.Fatal("altered fallback shown")
	}
	succeeded := run
	succeeded.Status = RunSucceeded
	if NeutralTerminalMessage(succeeded) != "" {
		t.Fatal("explanation shown for a non-failed run")
	}
	answered := run
	answered.TerminalReason = ""
	if BuildBotRunState(Bot{}, answered).TerminalMessage != "" {
		t.Fatal("explanation duplicated beside an Employee answer")
	}
}

func TestBotAgentWorkEmployeeBinding(t *testing.T) {
	for _, disposition := range []AgentWorkDisposition{AgentWorkAnswered, AgentWorkComplete, AgentWorkPartial, AgentWorkBlocked} {
		w := NewBotAgentWorkState(attachmentWorkContract())
		w.Phase = BotWorkFinished
		w.AgentWork.Disposition = disposition
		status := RunSucceeded
		if disposition == AgentWorkPartial || disposition == AgentWorkBlocked {
			status = RunPartial
		}
		if disposition == AgentWorkBlocked {
			w.Phase = BotWorkBlocked
			w.Unresolved = []string{"Source unavailable"}
		}
		w.Candidate = &BotWorkCandidate{Revision: 1, EventID: "final", Text: "Here is the result and its limitations."}
		w.Candidate.Digest = w.Candidate.ContentDigest()
		r := BotReport{Summary: w.Candidate.Text, Work: BuildBotWorkProjection(w)}
		r.EmployeeMessage = &BotEmployeeMessage{Origin: BotEmployeeMessageAgent, Text: r.Summary, CandidateDigest: w.Candidate.Digest, SourceDigest: r.EmployeeMessageSourceDigest(status)}
		if err := r.ValidateEmployeeMessage(status, w); err != nil {
			t.Fatalf("%s: %v", disposition, err)
		}
		if r.ValidateEmployeeMessage(status, nil) == nil {
			t.Fatal("public report substituted for private work")
		}
		raw, _ := json.Marshal(r)
		var restored BotReport
		if json.Unmarshal(raw, &restored) != nil || restored.ValidateEmployeeMessageIntegrity(status) != nil {
			t.Fatal("publication roundtrip lost integrity")
		}
		restored.Work.CandidateDigest = "other"
		restored.EmployeeMessage.SourceDigest = restored.EmployeeMessageSourceDigest(status)
		if restored.ValidateEmployeeMessage(status, w) == nil {
			t.Fatal("changed result accepted")
		}
		if r.EmployeeMessage.HasTrustedReviewAttestation() {
			t.Fatal("agent result invented a review")
		}
		r.FinalizeEmployeeMessage(status, w)
		if r.EmployeeMessage.Origin != BotEmployeeMessageAgent || r.ValidateEmployeeMessageIntegrity(status) != nil {
			t.Fatal("agent origin lost on finalization")
		}
		r.EmployeeMessage.Origin = BotEmployeeMessageAssessed
		if r.ValidateEmployeeMessage(status, w) == nil {
			t.Fatal("agent work presented as legacy assessed")
		}
	}
}

func TestEmployeeMessageValidation(t *testing.T) {
	for _, reason := range []BotEmployeeFailureReason{"", BotEmployeeReasonCost, BotEmployeeReasonInput, BotEmployeeReasonOverrun, BotEmployeeReasonMultipleCalls, BotEmployeeReasonTooLarge, BotEmployeeReasonForbidden, BotEmployeeReasonOwnerCancelled, BotEmployeeReasonSuperseded} {
		report := BotReport{Summary: "private diagnostic https://secret.invalid"}
		message := NewBotEmployeeFallback(RunFailed, report, reason)
		report.EmployeeMessage = &message
		if err := report.ValidateEmployeeMessage(RunFailed, nil); err != nil {
			t.Fatalf("%s: %v", reason, err)
		}
		message.Text = "I successfully sent the payment."
		if !errors.Is(report.ValidateEmployeeMessage(RunFailed, nil), ErrBotInvalid) {
			t.Fatal("forged fallback accepted")
		}
	}
	report := BotReport{Summary: "private"}
	message := NewBotEmployeeFallback(RunFailed, report, "")
	report.EmployeeMessage = &message
	report.Summary = "changed"
	if !errors.Is(report.ValidateEmployeeMessage(RunFailed, nil), ErrBotInvalid) {
		t.Fatal("stale source accepted")
	}
	report.Summary = "private"
	message.Origin = BotEmployeeMessageAssessed
	message.Text = report.Summary
	message.CandidateDigest = "invented"
	if !errors.Is(report.ValidateEmployeeMessage(RunSucceeded, nil), ErrBotInvalid) {
		t.Fatal("forged assessment accepted")
	}
}

func TestEmployeeMessageModelReviewBinding(t *testing.T) {
	report := BotReport{Summary: "private"}
	m := NewBotEmployeeFallback(RunFailed, report, BotEmployeeReasonForbidden)
	m.Origin, m.Text = BotEmployeeMessageModel, "I couldn't complete the work because authorization was denied. Please review access."
	sum := sha256.Sum256([]byte(m.Text))
	m.TextDigest = hex.EncodeToString(sum[:])
	m.ReviewedTextDigest, m.ReviewedSourceDigest = m.TextDigest, m.SourceDigest
	report.EmployeeMessage = &m
	if !errors.Is(report.ValidateEmployeeMessage(RunFailed, nil), ErrBotInvalid) {
		t.Fatal("matching public hashes minted review provenance")
	}
	m = SealBotEmployeeModelReview(m)
	if err := report.ValidateEmployeeMessage(RunFailed, nil); err != nil {
		t.Fatal(err)
	}
	// Keeping the private pointer while recomputing all public hashes must not
	// allow a caller to substitute different reviewed prose.
	tampered := m
	tampered.Text = "I sent the payment."
	tamperedSum := sha256.Sum256([]byte(tampered.Text))
	tampered.TextDigest = hex.EncodeToString(tamperedSum[:])
	tampered.ReviewedTextDigest = tampered.TextDigest
	tamperedReport := report
	tamperedReport.EmployeeMessage = &tampered
	if tamperedReport.ValidateEmployeeMessageIntegrity(RunFailed) != nil || !errors.Is(tamperedReport.ValidateEmployeeMessage(RunFailed, nil), ErrBotInvalid) {
		t.Fatal("copied private pointer attested substituted text")
	}
	copy := report
	copy.FinalizeEmployeeMessage(RunFailed, nil)
	if err := copy.ValidateEmployeeMessage(RunFailed, nil); err != nil {
		t.Fatal("normalization dropped private attestation", err)
	}
	raw, _ := json.Marshal(report)
	var restored BotReport
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	if restored.ValidateEmployeeMessageIntegrity(RunFailed) != nil || !errors.Is(restored.ValidateEmployeeMessage(RunFailed, nil), ErrBotInvalid) {
		t.Fatal("public roundtrip gained commit provenance or lost publication integrity")
	}
	report.Acknowledgment = &BotReportAcknowledgment{Kind: BotReportAcknowledgmentSchedulePending}
	original := m
	report.FinalizeEmployeeMessage(RunFailed, nil)
	if m != original {
		t.Fatal("finalizer mutated caller's envelope")
	}
	if err := report.ValidateEmployeeMessageIntegrity(RunFailed); err != nil {
		t.Fatal(err)
	}
	report.EmployeeMessage.Text += " I sent the payment."
	if !errors.Is(report.ValidateEmployeeMessageIntegrity(RunFailed), ErrBotInvalid) {
		t.Fatal("changed reviewed text accepted")
	}
}
