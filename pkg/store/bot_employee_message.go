package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"github.com/google/uuid"
)

// BotEmployeeSpeechProvenance is a source-bound server-only value. Its unexported
// snapshot cannot be minted by public JSON, report hashes or copied wording.
// This is an in-process trust boundary, not protection from malicious Go code.
type BotEmployeeSpeechProvenance struct{ binding string }

func BotEmployeeTextDigest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}
func employeeSpeechBinding(run BotRun) string {
	m := run.Report.EmployeeMessage
	if m == nil {
		return ""
	}
	binding, _ := json.Marshal(struct {
		BotID        BotID
		RunID        RunID
		Version      int64
		SessionID    uuid.UUID
		UserEventID  string
		Sequence     int64
		SourceDigest string
		Message      BotEmployeeMessage
	}{run.BotID, run.ID, run.Version, run.SessionID, run.UserEventID, run.StateSequence, run.Report.EmployeeMessageSourceDigest(run.Status), *m})
	return BotEmployeeTextDigest(string(binding))
}

// NewBotEmployeeSpeechProvenance is called by trusted repository code after
// private producer validation, not with decoded model/public work. Historical
// model messages require the original review attestation at creation time.
func NewBotEmployeeSpeechProvenance(run BotRun, work *BotWorkState) (*BotEmployeeSpeechProvenance, error) {
	if run.ID == uuid.Nil || run.BotID == uuid.Nil || run.Version < 1 || run.SessionID == uuid.Nil || run.Report.ValidateEmployeeMessage(run.Status, work) != nil {
		return nil, ErrBotInvalid
	}
	if work != nil && (work.Contract.BotID != run.BotID || work.Contract.RunID != run.ID) {
		return nil, ErrBotInvalid
	}
	switch run.Report.EmployeeMessage.Origin {
	case BotEmployeeMessageBlocker, BotEmployeeMessageAgent, BotEmployeeMessageAssessed, BotEmployeeMessageModel:
		return &BotEmployeeSpeechProvenance{binding: employeeSpeechBinding(run)}, nil
	default:
		return nil, ErrBotInvalid
	}
}
func (p BotEmployeeSpeechProvenance) MarshalPrivateJSON() ([]byte, error) {
	return json.Marshal(struct {
		Binding string `json:"binding"`
	}{p.binding})
}
func (p *BotEmployeeSpeechProvenance) UnmarshalPrivateJSON(data []byte, run BotRun) error {
	var value struct {
		Binding string `json:"binding"`
	}
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	if value.Binding == "" || value.Binding != employeeSpeechBinding(run) || run.Report.ValidateEmployeeMessageIntegrity(run.Status) != nil {
		return ErrBotInvalid
	}
	switch run.Report.EmployeeMessage.Origin {
	case BotEmployeeMessageBlocker, BotEmployeeMessageAgent, BotEmployeeMessageAssessed, BotEmployeeMessageModel:
	default:
		return ErrBotInvalid
	}
	p.binding = value.Binding
	return nil
}

// EmployeeSpeech selects authorship, not success. Presentation is a repository
// private completed record; legacy envelopes additionally require source-bound
// producer provenance. Worker/operation/fallback/unknown are never speech.
func EmployeeSpeech(run BotRun, provenance *BotEmployeeSpeechProvenance, presentation *BotEmployeePresentation) (string, bool) {
	if presentation != nil {
		if presentation.ValidateBinding(run) != nil || presentation.State != BotEmployeePresentationCompleted || strings.TrimSpace(presentation.FinalText) == "" {
			return "", false
		}
		return presentation.FinalText, true
	}
	if provenance == nil || provenance.binding == "" || provenance.binding != employeeSpeechBinding(run) || run.Report.ValidateEmployeeMessageIntegrity(run.Status) != nil {
		return "", false
	}
	switch run.Report.EmployeeMessage.Origin {
	case BotEmployeeMessageBlocker, BotEmployeeMessageAgent, BotEmployeeMessageAssessed, BotEmployeeMessageModel:
		return run.Report.EmployeeMessage.Text, true
	default:
		return "", false
	}
}

// NeutralTerminalMessage is the server-built canonical fallback wording for a
// failed or partial run without an eligible Employee answer. It is product
// status (exact integrity-checked text, never model prose), shown so a run
// never ends without telling the owner what happened and what to do next.
func NeutralTerminalMessage(run BotRun) string {
	m := run.Report.EmployeeMessage
	if (run.Status != RunFailed && run.Status != RunPartial && run.Status != RunInterrupted) || m == nil || (m.Origin != BotEmployeeMessageFallback && m.Origin != BotEmployeeMessageBlocker) || run.Report.ValidateEmployeeMessageIntegrity(run.Status) != nil {
		return ""
	}
	return m.Text
}

// botEmployeeReviewAttestation binds a value snapshot, not mutable caller memory.
// It is deliberately nonserialized and uses no global authority or secret.
type botEmployeeReviewAttestation struct {
	message BotEmployeeMessage
}

// SealBotEmployeeModelReview is for the trusted employee composer only, after
// both owner-budgeted model calls and the boundary checks have succeeded. This
// is an in-process trust boundary, not protection against malicious Go code.
func SealBotEmployeeModelReview(m BotEmployeeMessage) BotEmployeeMessage {
	m.reviewAttestation = nil
	if m.Origin == BotEmployeeMessageModel {
		m.reviewAttestation = &botEmployeeReviewAttestation{message: m}
	}
	return m
}

// HasTrustedReviewAttestation is required at commit, including idempotent retry.
// Publication of already persisted data instead checks immutable integrity.
func (m BotEmployeeMessage) HasTrustedReviewAttestation() bool {
	attestation := m.reviewAttestation
	m.reviewAttestation = nil
	return attestation != nil && attestation.message == m
}

// BotWorkHasPendingControlCandidate identifies runtime receipt candidates. Never
// use this conservative classification to suppress mixed content or errors.
func BotWorkHasPendingControlCandidate(work *BotWorkState) bool {
	if work == nil || work.Candidate == nil {
		return false
	}
	for key := range work.Candidate.Bodies {
		if strings.HasPrefix(key, "pending-control:") {
			return true
		}
	}
	return false
}

// NewBotEmployeeAgentMessage binds communication to the exact captured final
// result. It establishes identity, not factual correctness or effect authority.
// Optional work/check metadata and legacy model review are not prerequisites.
// Pending controls do not invalidate independent answer content. The API must
// append their canonical queued acknowledgment before capturing the candidate;
// only the store's validated receipt may suppress a pure acknowledgment.
func NewBotEmployeeAgentMessage(status RunStatus, report BotReport, work *BotWorkState) (BotEmployeeMessage, error) {
	if work == nil || work.Protocol != BotWorkProtocolAgentLedV1 || work.Candidate == nil {
		return BotEmployeeMessage{}, ErrBotInvalid
	}
	m := BotEmployeeMessage{Origin: BotEmployeeMessageAgent, Text: work.Candidate.Text, CandidateDigest: work.Candidate.Digest, SourceDigest: report.EmployeeMessageSourceDigest(status)}
	report.EmployeeMessage = &m
	if err := report.ValidateEmployeeMessage(status, work); err != nil {
		return BotEmployeeMessage{}, err
	}
	return m, nil
}

// ValidateEmployeeMessageIntegrity checks immutable publication data without
// consulting mutable current work (an older sequence may precede resumption).
// Operation authority is checked separately against its durable receipt.
func (r BotReport) ValidateEmployeeMessageIntegrity(status RunStatus) error {
	m := r.EmployeeMessage
	if m == nil || strings.TrimSpace(m.Text) == "" || m.SourceDigest != r.EmployeeMessageSourceDigest(status) {
		return ErrBotInvalid
	}
	if m.Origin != BotEmployeeMessageOperation && (m.OperationID != uuid.Nil || m.OperationRevision != 0) {
		return ErrBotInvalid
	}
	if m.Origin != BotEmployeeMessageModel && (m.TextDigest != "" || m.ReviewedTextDigest != "" || m.ReviewedSourceDigest != "") {
		return ErrBotInvalid
	}
	switch m.Origin {
	case BotEmployeeMessageAgent:
		partialGraceful := status == RunPartial && r.Work != nil && r.Work.Phase == BotWorkFinished && r.Work.Disposition == AgentWorkPartial
		if r.EffectState == BotReportEffectsUncertain || r.ReviewLimitation != nil || (len(r.Unverified) != 0 && !partialGraceful) || r.Work.Validate() != nil || r.Quality != nil || m.CandidateDigest != r.Work.CandidateDigest || m.CandidateDigest == "" || m.Text != r.Summary || m.FailureKind != "" || m.Reason != "" || !r.Work.allowsResult(status) {
			return ErrBotInvalid
		}
	case BotEmployeeMessageAssessed:
		if m.CandidateDigest == "" || m.Text != r.Summary || m.FailureKind != "" || m.Reason != "" || (status != RunSucceeded && status != RunPartial) {
			return ErrBotInvalid
		}
	case BotEmployeeMessageBlocker:
		if !status.Terminal() || status == RunSucceeded || r.Failure == nil || !BotOperationalBlockerReason(r.Failure.Reason) {
			return ErrBotInvalid
		}
		expected := NewBotEmployeeFallback(status, r, r.Failure.Reason)
		expected.Origin = BotEmployeeMessageBlocker
		if *m != expected {
			return ErrBotInvalid
		}
	case BotEmployeeMessageFallback:
		expected := NewBotEmployeeFallback(status, r, m.Reason)
		if *m != expected && *m != newBotEmployeeFallback(status, r, m.Reason, botEmployeeFallbackLegacyObservationCount) && *m != newBotEmployeeFallback(status, r, m.Reason, botEmployeeFallbackLegacyObservations) {
			// Historical publications retain their exact canonical wording. This
			// is a full-envelope comparison, not permission to accept arbitrary
			// text or to omit any source facts from the digest above.
			return ErrBotInvalid
		}
	case BotEmployeeMessageModel:
		sum := sha256.Sum256([]byte(m.Text))
		digest := hex.EncodeToString(sum[:])
		original := r
		original.Acknowledgment = nil // server-owned publication marker
		// Older and current composers review before CommitRun attaches the
		// server-owned skill receipt. Accept that exact pre-receipt snapshot,
		// never omit Skill from the durable SourceDigest checked above.
		if m.ReviewedSourceDigest != original.EmployeeMessageSourceDigest(status) && original.Skill != nil {
			original.Skill = nil
		}
		facts := NewBotEmployeeFallback(status, r, m.Reason)
		if (status != RunFailed && status != RunPartial) || m.CandidateDigest != "" || m.TextDigest != digest || m.ReviewedTextDigest != digest || m.ReviewedSourceDigest != original.EmployeeMessageSourceDigest(status) || m.Reason != facts.Reason || m.FailureKind != facts.FailureKind || len(m.Text) > 1600 || strings.Contains(strings.ToLower(m.Text), "://") || strings.Contains(strings.ToLower(m.Text), "www.") || strings.ContainsAny(m.Text, "\x00\x1b") {
			return ErrBotInvalid
		}
	case BotEmployeeMessageOperation:
		if m.OperationID == uuid.Nil || m.OperationRevision < 1 || m.CandidateDigest != "" || m.FailureKind != "" || m.Reason != "" || m.Text != r.Summary {
			return ErrBotInvalid
		}
	default:
		return ErrBotInvalid
	}
	return nil
}

// BotReportEffectState is runtime-owned, not inferred from review findings or
// remote tool JSON. Empty/unknown retains conservative no-replay handling.
type BotReportEffectState string

const (
	BotReportEffectsUnknown   BotReportEffectState = ""
	BotReportEffectsReadOnly  BotReportEffectState = "read_only"
	BotReportEffectsConfirmed BotReportEffectState = "confirmed"
	BotReportEffectsUncertain BotReportEffectState = "uncertain"
)

// BotEmployeeReviewLimitation binds a trusted, owner-facing limitation to the
// withheld work snapshot. It grants neither candidate acceptance nor replay.
type BotEmployeeReviewLimitation struct {
	BotID           BotID  `json:"bot_id"`
	RunID           RunID  `json:"run_id"`
	WorkRevision    int64  `json:"work_revision"`
	CandidateDigest string `json:"candidate_digest"`
	Text            string `json:"text"`
}

// SetBotEmployeeReviewLimitation is called only by trusted review code after
// storing a blocked state. Never pass provider diagnostics or a rejected draft.
func SetBotEmployeeReviewLimitation(r *BotReport, w *BotWorkState, text string) error {
	if r == nil || w == nil || w.Validate() != nil || w.Protocol != BotWorkProtocolAgentLedV1 || w.EmployeeReviewPolicy != BotEmployeeReviewEvidenceBoundV1 || w.Phase != BotWorkBlocked || w.Candidate == nil || text == w.Candidate.Text || !reflect.DeepEqual(r.Work, BuildBotWorkProjection(w)) {
		return ErrBotInvalid
	}
	found := false
	for _, gap := range w.Unresolved {
		if gap == text {
			found = true
		}
	}
	if !found || strings.TrimSpace(text) == "" || len(text) > 1600 || strings.Contains(strings.ToLower(text), "://") || strings.Contains(strings.ToLower(text), "www.") || strings.ContainsAny(text, "\x00\x1b") {
		return ErrBotInvalid
	}
	r.ReviewLimitation = &BotEmployeeReviewLimitation{BotID: w.Contract.BotID, RunID: w.Contract.RunID, WorkRevision: w.Revision, CandidateDigest: w.Candidate.Digest, Text: text}
	return nil
}

func (r BotReport) employeeReviewLimitationText(status RunStatus) string {
	l, p := r.ReviewLimitation, r.Work
	if status != RunPartial || l == nil || p.Validate() != nil || p.Phase != BotWorkBlocked || l.BotID != p.BotID || l.RunID != p.RunID || l.WorkRevision != p.WorkRevision || l.CandidateDigest == "" || l.CandidateDigest != p.CandidateDigest || strings.TrimSpace(l.Text) == "" || len(l.Text) > 1600 || strings.Contains(strings.ToLower(l.Text), "://") || strings.Contains(strings.ToLower(l.Text), "www.") || strings.ContainsAny(l.Text, "\x00\x1b") {
		return ""
	}
	return l.Text
}

// BotEmployeeOutcomeReason distinguishes content inadequacy from uncertainty in
// captured external effects. A missing receipt is conservative, not proof of a send.
func BotEmployeeOutcomeReason(status RunStatus, r BotReport) BotEmployeeFailureReason {
	if r.EffectState == BotReportEffectsUncertain || (len(r.Unverified) != 0 || r.ReviewLimitation != nil) && r.EffectState != BotReportEffectsReadOnly && r.EffectState != BotReportEffectsConfirmed {
		return BotEmployeeReasonAgentUnverifiedEffects
	}
	if r.employeeReviewLimitationText(status) != "" {
		return BotEmployeeReasonResearchInadequate
	}
	return BotEmployeeReasonAgentNoResult
}

// BotEmployeeFailureReason is a server-selected reason, never provider prose.
type BotEmployeeFailureReason string

const (
	BotEmployeeReasonMediaEstimator         BotEmployeeFailureReason = "media_estimator_unavailable"
	BotEmployeeReasonCachedEstimator        BotEmployeeFailureReason = "cached_estimator_unavailable"
	BotEmployeeReasonToolUnavailable        BotEmployeeFailureReason = "tool_unavailable"
	BotEmployeeReasonProviderOutputLimit    BotEmployeeFailureReason = "provider_output_limit_unsupported"
	BotEmployeeReasonTimeout                BotEmployeeFailureReason = "model_timeout"
	BotEmployeeReasonAttachment             BotEmployeeFailureReason = "attachment_unsupported"
	BotEmployeeReasonResearchInadequate     BotEmployeeFailureReason = "research_inadequate"
	BotEmployeeReasonAgentUnverifiedEffects BotEmployeeFailureReason = "agent_effects_unverified"
	BotEmployeeReasonAgentNoResult          BotEmployeeFailureReason = "agent_result_unavailable"
	BotEmployeeReasonEmailTransport         BotEmployeeFailureReason = "required_email_transport_unavailable"
	BotEmployeeReasonMixedControl           BotEmployeeFailureReason = "independent_work_unverified"
	BotEmployeeReasonUnknown                BotEmployeeFailureReason = "operational_reason_unavailable"
	BotEmployeeReasonUnverified             BotEmployeeFailureReason = "result_not_verified"
	BotEmployeeReasonSetup                  BotEmployeeFailureReason = "setup_incomplete"
	BotEmployeeReasonBudget                 BotEmployeeFailureReason = "budget_prevented_work"
	BotEmployeeReasonCost                   BotEmployeeFailureReason = "model_cost_unknown"
	BotEmployeeReasonInput                  BotEmployeeFailureReason = "input_does_not_fit"
	BotEmployeeReasonOverrun                BotEmployeeFailureReason = "usage_exceeded_budget"
	BotEmployeeReasonFormat                 BotEmployeeFailureReason = "model_response_rejected"
	BotEmployeeReasonMultipleCalls          BotEmployeeFailureReason = "multiple_tool_calls_rejected"
	BotEmployeeReasonTooLarge               BotEmployeeFailureReason = "response_size_limit"
	BotEmployeeReasonInterrupted            BotEmployeeFailureReason = "interrupted"
	BotEmployeeReasonForbidden              BotEmployeeFailureReason = "authorization_denied"
	BotEmployeeReasonUnsupported            BotEmployeeFailureReason = "capability_unsupported"
	BotEmployeeReasonExpired                BotEmployeeFailureReason = "approval_or_retention_expired"
	// Caller authority (the interactive caller window), not a retention or
	// approval expiry. Distinct so the owner sees a resumable explanation.
	BotEmployeeReasonAuthorityExpired BotEmployeeFailureReason = "caller_authority_expired"
	BotEmployeeReasonNotFound         BotEmployeeFailureReason = "resource_not_found"
	BotEmployeeReasonInvalid          BotEmployeeFailureReason = "request_invalid"
	BotEmployeeReasonConflict         BotEmployeeFailureReason = "revision_or_lease_conflict"
	BotEmployeeReasonOwnerCancelled   BotEmployeeFailureReason = "owner_cancelled"
	BotEmployeeReasonSuperseded       BotEmployeeFailureReason = "schedule_superseded"
)

func BotOperationalBlockerReason(reason BotEmployeeFailureReason) bool {
	switch reason {
	case BotEmployeeReasonMediaEstimator, BotEmployeeReasonCachedEstimator, BotEmployeeReasonToolUnavailable, BotEmployeeReasonProviderOutputLimit, BotEmployeeReasonTimeout, BotEmployeeReasonAttachment:
		return true
	default:
		return false
	}
}

func EmployeeReasonDetails(reason BotEmployeeFailureReason) (string, string) {
	switch reason {
	case BotEmployeeReasonMediaEstimator:
		return "The next model decision is blocked because a media token estimator is unavailable for the selected model.", "Enable a supported media estimator or select a compatible model, then continue from the saved work; the assignment remains incomplete."
	case BotEmployeeReasonCachedEstimator:
		return "The next model decision is blocked because cached input cannot be accounted for safely.", "Configure a cached-input estimator or use uncached input; the assignment remains incomplete."
	case BotEmployeeReasonToolUnavailable:
		return "A required tool is unavailable in this run's authorized tool set.", "Enable the required tool in the Bot configuration or choose an available tool; the remaining step has not completed."
	case BotEmployeeReasonProviderOutputLimit:
		return "The selected provider cannot enforce the output limit required for the next model request.", "Select a provider with output-limit support or review the allowance; the next request was not sent."
	case BotEmployeeReasonTimeout:
		return "The model or execution step timed out before its outcome could be confirmed.", "Review saved outputs and any external destination before resuming to avoid duplicate actions; no retry has been started."
	case BotEmployeeReasonAttachment:
		return "I couldn't start because an attached file can't be read as UTF-8 text (for example a PDF, binary or empty file).", "Attach the content as a text or Markdown file, or paste it into the message, then send it again; no work was started."
	case BotEmployeeReasonResearchInadequate:
		return "I don't have enough verified source coverage to provide the requested answer.", "The assignment remains incomplete."
	case BotEmployeeReasonAgentUnverifiedEffects:
		return "Some tool outcomes are not confirmed. This reply does not confirm that any requested external action, including delivery, completed.", "Check the destination or recorded outcome before retrying to avoid duplicate actions; no retry has been started."
	case BotEmployeeReasonAgentNoResult:
		return "No publishable final answer is available from this run.", "You can revise the request or start a new run; no retry has been started."
	case BotEmployeeReasonEmailTransport:
		return "The email delivery required by this request is blocked because the native owner email transport is unavailable.", "An administrator must enable/configure the email channel; Bot tools cannot do this."
	case BotEmployeeReasonMixedControl:
		return "I don't have a verified independent result to share from this turn.", "The control change is reported separately; this message does not confirm its application."
	case BotEmployeeReasonUnverified:
		return "The requested result has not been verified.", "Review the incomplete result before deciding how to continue."
	case BotEmployeeReasonSetup:
		return "Setup did not complete, so this run could not start.", "Resolve the setup problem before starting another run."
	case BotEmployeeReasonBudget:
		return "The available budget did not allow further work.", "Review the task and budget before starting another run."
	case BotEmployeeReasonCost:
		return "The model cost is unknown, so the cost-limited run could not continue safely.", "Configure model pricing or review the cost limit before starting another run."
	case BotEmployeeReasonInput:
		return "The next model request would not fit the remaining token budget.", "Shorten the task or review the token budget before starting another run."
	case BotEmployeeReasonOverrun:
		return "Reported model usage exceeded the token budget.", "Review the usage and token budget before starting another run."
	case BotEmployeeReasonFormat:
		return "The model response could not be processed.", "Review the response failure and any earlier work before starting another run."
	case BotEmployeeReasonMultipleCalls:
		return "The model returned multiple tool requests, but this run supports one tool request at a time. None of the requests from that response were executed.", "Review any earlier work before starting another run with serial tool requests."
	case BotEmployeeReasonTooLarge:
		return "The model response exceeded the supported size limit. None of the requests from that response were executed.", "Review any earlier work and reduce the response size before starting another run."
	case BotEmployeeReasonInterrupted:
		return "The run stopped before completion could be confirmed.", "Review any recorded work before deciding whether to resume or start another run."
	case BotEmployeeReasonForbidden:
		return "Authorization did not allow the operation.", "Review the required authorization before trying again."
	case BotEmployeeReasonUnsupported:
		return "The requested capability is not supported.", "Choose a supported capability or revise the request."
	case BotEmployeeReasonExpired:
		return "An approval or retention period expired.", "Review the expired approval or retained resource before trying again."
	case BotEmployeeReasonAuthorityExpired:
		return "Your authorization for this assignment expired before I could report back.", "The work done so far is saved; answer the pending question or use Continue to resume."
	case BotEmployeeReasonNotFound:
		return "A required resource could not be found.", "Check that the required resource is available before trying again."
	case BotEmployeeReasonInvalid:
		return "The request did not pass validation.", "Review and correct the request before trying again."
	case BotEmployeeReasonConflict:
		return "The operation encountered a revision or execution-lease conflict.", "Check the current run state before trying again."
	case BotEmployeeReasonOwnerCancelled:
		return "You cancelled the pending work.", "Review the request before starting another run."
	case BotEmployeeReasonSuperseded:
		return "This queued occurrence was cancelled because its schedule was replaced.", "Review the current schedule if you still need this work."
	default:
		return "An operational failure stopped the work; a safe, specific cause is not available.", "Review the run diagnostics before deciding how to continue."
	}
}

// NewBotEmployeeFallback regenerates exact public text from closed typed facts
// or a scoped trusted review limitation (never diagnostics or the rejected draft).
// An empty reason derives the safe reason from report/status alone.
func NewBotEmployeeFallback(status RunStatus, report BotReport, reason BotEmployeeFailureReason) BotEmployeeMessage {
	return newBotEmployeeFallback(status, report, reason, botEmployeeFallbackCurrent)
}

type botEmployeeFallbackWording uint8

const (
	botEmployeeFallbackCurrent botEmployeeFallbackWording = iota
	// Used only to validate exact historical publications, never to mint new ones.
	botEmployeeFallbackLegacyObservationCount
	botEmployeeFallbackLegacyObservations
)

func newBotEmployeeFallback(status RunStatus, report BotReport, reason BotEmployeeFailureReason, wording botEmployeeFallbackWording) BotEmployeeMessage {
	kind := BotReportFailureOperational
	if reason == "" {
		reason = BotEmployeeReasonUnknown
		if status == RunPartial {
			reason = BotEmployeeReasonUnverified
		}
		if report.Failure != nil {
			reason = report.Failure.Reason
			if reason == "" {
				reason = BotEmployeeReasonUnknown
			}
			switch report.Failure.Kind {
			case BotReportFailureSetup:
				reason = BotEmployeeReasonSetup
			case BotReportFailureBudget:
				reason = BotEmployeeReasonBudget
			case BotReportFailureExecutionFormat:
				reason = BotEmployeeReasonFormat
			case BotReportFailureInterrupted:
				reason = BotEmployeeReasonInterrupted
			}
		}
		if status == RunCancelled || status == RunInterrupted {
			reason = BotEmployeeReasonInterrupted
		}
		if report.Failure != nil && BotOperationalBlockerReason(report.Failure.Reason) {
			reason = report.Failure.Reason
		}
	}
	switch reason {
	case BotEmployeeReasonSetup:
		kind = BotReportFailureSetup
	case BotEmployeeReasonBudget, BotEmployeeReasonCost, BotEmployeeReasonInput, BotEmployeeReasonOverrun:
		kind = BotReportFailureBudget
	case BotEmployeeReasonFormat, BotEmployeeReasonMultipleCalls, BotEmployeeReasonTooLarge:
		kind = BotReportFailureExecutionFormat
	case BotEmployeeReasonInterrupted, BotEmployeeReasonOwnerCancelled, BotEmployeeReasonSuperseded:
		kind = BotReportFailureInterrupted
	case BotEmployeeReasonMediaEstimator, BotEmployeeReasonCachedEstimator, BotEmployeeReasonToolUnavailable, BotEmployeeReasonProviderOutputLimit, BotEmployeeReasonTimeout, BotEmployeeReasonAttachment:
	case BotEmployeeReasonResearchInadequate, BotEmployeeReasonAgentUnverifiedEffects, BotEmployeeReasonAgentNoResult, BotEmployeeReasonEmailTransport, BotEmployeeReasonMixedControl, BotEmployeeReasonUnknown, BotEmployeeReasonUnverified, BotEmployeeReasonForbidden, BotEmployeeReasonUnsupported, BotEmployeeReasonExpired, BotEmployeeReasonAuthorityExpired, BotEmployeeReasonNotFound, BotEmployeeReasonInvalid, BotEmployeeReasonConflict:
	default:
		reason = BotEmployeeReasonUnknown
	}
	explanation, action := EmployeeReasonDetails(reason)
	text := "I stopped here: " + explanation + " " + action
	if wording != botEmployeeFallbackCurrent {
		text = "I couldn't confirm completion of the requested work. " + explanation + " " + action
	}
	if reason == BotEmployeeReasonSetup {
		text = "I couldn't start the requested work because internal preparation failed. No result was produced. Please try again; if this continues, ask an administrator to check the run diagnostics."
	}
	if reason == BotEmployeeReasonUnknown && report.Failure == nil {
		switch status {
		case RunQueued:
			text, kind = "I've queued this request; I haven't completed it yet.", ""
		case RunRunning:
			text, kind = "I'm working on this request; I don't have a completed result yet.", ""
		case RunWaitingApproval:
			text, kind = "I need your answer or authorization before I can continue.", ""
		case RunSucceeded:
			text, kind = "I've finished this run, but I don't have an assessed result to share.", ""
		case RunSkipped:
			text, kind = "I skipped this run; I don't have a new result to share.", ""
		}
	}
	if report.Work != nil && report.Work.Protocol == BotWorkProtocolAgentLedV1 || reason == BotEmployeeReasonAgentNoResult {
		if reason == BotEmployeeReasonUnknown || reason == BotEmployeeReasonUnverified {
			reason = BotEmployeeReasonAgentNoResult
		}
		text, kind = agentEmployeeFallbackText(status, report, reason, kind, wording)
	}
	if reason == BotEmployeeReasonResearchInadequate {
		if BotEmployeeOutcomeReason(status, report) == reason {
			text = report.employeeReviewLimitationText(status)
		} else {
			reason = BotEmployeeOutcomeReason(status, report)
			text, kind = agentEmployeeFallbackText(status, report, reason, kind, wording)
		}
	}
	return BotEmployeeMessage{Origin: BotEmployeeMessageFallback, Text: text, SourceDigest: report.EmployeeMessageSourceDigest(status), FailureKind: kind, Reason: reason}
}

// agentEmployeeFallbackText interpolates only closed stage names and typed
// artifact IDs, never diagnostics, observation prose, paths or provider URLs.
// Selected report evidence is not a tool-call ledger or proof of completed effects.
func agentEmployeeFallbackText(status RunStatus, report BotReport, reason BotEmployeeFailureReason, kind BotReportFailureKind, wording botEmployeeFallbackWording) (string, BotReportFailureKind) {
	switch status {
	case RunQueued:
		return "I've queued this request; I haven't completed it yet.", ""
	case RunRunning:
		return "I'm working on this request; no final answer is available yet.", ""
	case RunWaitingApproval:
		return "I need your answer or authorization before I can continue. The pending action has not been confirmed as completed.", ""
	case RunSkipped:
		return "I skipped this run; I don't have a new result to share.", ""
	}
	if kind == "" {
		kind = BotReportFailureOperational
	}
	stage := "before a final answer was available"
	if report.Work != nil {
		switch report.Work.Phase {
		case BotWorkWorking:
			stage = "during execution"
		case BotWorkBlocked:
			stage = "at a blocked step"
		case BotWorkInterrupted:
			stage = "when execution was interrupted"
		case BotWorkFinished:
			stage = "while preparing the final answer for publication"
		}
	}
	explanation, action := EmployeeReasonDetails(reason)
	if reason == BotEmployeeReasonUnknown || reason == BotEmployeeReasonUnverified {
		explanation, action = EmployeeReasonDetails(BotEmployeeReasonAgentNoResult)
	}
	if reason == BotEmployeeReasonFormat {
		action = "Try a smaller request; if this persists, ask an administrator to check the model connection."
	}
	text := explanation + " The assignment stopped " + stage + "."
	if wording != botEmployeeFallbackCurrent {
		text = "I couldn't complete this request " + stage + ". " + explanation
	}
	if wording == botEmployeeFallbackCurrent && report.EffectState == BotReportEffectsUncertain && reason != BotEmployeeReasonAgentUnverifiedEffects {
		text += " Some tool outcomes remain unconfirmed; check the destination before retrying to avoid duplicate actions."
	}
	observations := 0
	for _, evidence := range append(append([]BotEvidence(nil), report.Changed...), report.Unchanged...) {
		if evidence.Kind == BotEvidenceObservation && evidence.ValidateCompletion() == nil {
			observations++
		}
	}
	if observations > 0 {
		if wording == botEmployeeFallbackLegacyObservationCount {
			text += fmt.Sprintf(" The run recorded %d tool observation(s); this does not confirm that all requested actions completed.", observations)
		} else {
			text += " The run recorded some observations; this does not confirm that all requested actions completed."
		}
	}
	for _, artifact := range report.Artifacts {
		if artifact.ID != uuid.Nil && artifact.HomeID != uuid.Nil && skillDigestValid(artifact.SHA256) {
			text += " Recorded output reference: " + artifact.ID.String() + "."
		}
	}
	return text + " " + action, kind
}

// FinalizeEmployeeMessage is called only after validation of private work and
// supplied communication. It copies rather than mutating a caller's envelope.
func (r *BotReport) FinalizeEmployeeMessage(status RunStatus, work *BotWorkState) {
	if (work != nil && work.Protocol == BotWorkProtocolAgentLedV1 || r.Work != nil && r.Work.Protocol == BotWorkProtocolAgentLedV1) && (r.EmployeeMessage == nil || r.EmployeeMessage.Origin != BotEmployeeMessageOperation) {
		m := r.EmployeeMessage
		if m == nil {
			if agent, err := NewBotEmployeeAgentMessage(status, *r, work); err == nil {
				r.EmployeeMessage = &agent
				return
			}
		} else if m.Origin == BotEmployeeMessageAgent {
			copy := *m
			original := *r
			// These receipts are attached only by the trusted committer, after
			// validation. Never silently rebind changed result/work/evidence.
			original.Skill, original.Acknowledgment = nil, nil
			if m.SourceDigest == r.EmployeeMessageSourceDigest(status) || m.SourceDigest == original.EmployeeMessageSourceDigest(status) {
				copy.SourceDigest = r.EmployeeMessageSourceDigest(status)
				candidate := *r
				candidate.EmployeeMessage = &copy
				if candidate.ValidateEmployeeMessage(status, work) == nil {
					r.EmployeeMessage = &copy
					return
				}
			}
		}
		reason := BotEmployeeFailureReason("")
		if m != nil && m.Origin == BotEmployeeMessageFallback {
			reason = m.Reason
		}
		if reason == "" || reason == BotEmployeeReasonAgentNoResult || reason == BotEmployeeReasonUnknown || reason == BotEmployeeReasonUnverified || reason == BotEmployeeReasonResearchInadequate {
			if len(r.Unverified) != 0 || r.ReviewLimitation != nil || r.EffectState == BotReportEffectsUncertain {
				reason = BotEmployeeOutcomeReason(status, *r)
			}
		}
		fallback := NewBotEmployeeFallback(status, *r, reason)
		r.EmployeeMessage = &fallback
		return
	}
	// Suppression authority remains the independently validated marker. When a
	// pending candidate is mixed or erroneous, keep a visible safe explanation
	// instead of promoting the raw UUID-bearing runtime acknowledgment.
	if r.Acknowledgment == nil && BotWorkHasPendingControlCandidate(work) && (r.EmployeeMessage == nil || r.EmployeeMessage.Origin == BotEmployeeMessageAssessed) {
		reason := BotEmployeeFailureReason("")
		if r.Failure == nil {
			reason = BotEmployeeReasonMixedControl
		}
		m := NewBotEmployeeFallback(status, *r, reason)
		r.EmployeeMessage = &m
		return
	}
	if r.EmployeeMessage != nil {
		copy := *r.EmployeeMessage
		copy.SourceDigest = r.EmployeeMessageSourceDigest(status)
		r.EmployeeMessage = &copy
		// A receipt may be additive; changed semantic facts (including quality
		// revision changes) are not a review of the finalized report. Publish a
		// safe explanation rather than persisting an unpublishable envelope.
		if r.ValidateEmployeeMessageIntegrity(status) != nil {
			fallback := NewBotEmployeeFallback(status, *r, "")
			r.EmployeeMessage = &fallback
		}
		return
	}
	m := NewBotEmployeeFallback(status, *r, "")
	if work != nil && work.Validate() == nil && work.Candidate != nil && work.Candidate.Text == r.Summary && ((status == RunSucceeded && work.Phase == BotWorkAccepted) || (status == RunPartial && work.VerifiedBlockedResponse() != nil)) {
		m = BotEmployeeMessage{Origin: BotEmployeeMessageAssessed, Text: work.Candidate.Text, SourceDigest: r.EmployeeMessageSourceDigest(status), CandidateDigest: work.Candidate.Digest}
	}
	r.EmployeeMessage = &m
}
