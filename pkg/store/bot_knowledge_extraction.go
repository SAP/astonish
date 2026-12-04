package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

// ErrBotKnowledgeStaleCAS is positive evidence of an expected-head mismatch,
// not authority loss, contention or an uncertain transport failure.
var ErrBotKnowledgeStaleCAS = errors.New("bot knowledge stale CAS")

const BotKnowledgeHoldStaleCAS = "stale_cas"

const BotKnowledgeExtractionSchemaVersion = 1
const BotKnowledgeExtractionMaxInputBytes = 256 * 1024
const BotKnowledgeExtractionMaxOutputBytes = 64 * 1024

type BotKnowledgeExtractionState string

const (
	BotKnowledgeExtractionPending    BotKnowledgeExtractionState = "pending"
	BotKnowledgeExtractionExtracting BotKnowledgeExtractionState = "extracting"
	BotKnowledgeExtractionPrepared   BotKnowledgeExtractionState = "prepared"
	BotKnowledgeExtractionFilesReady BotKnowledgeExtractionState = "files_ready"
	BotKnowledgeExtractionCommitted  BotKnowledgeExtractionState = "committed"
	BotKnowledgeExtractionNoChange   BotKnowledgeExtractionState = "no_change"
	BotKnowledgeExtractionHeld       BotKnowledgeExtractionState = "held"
	BotKnowledgeExtractionAborted    BotKnowledgeExtractionState = "aborted"
)

// Source is immutable issuer-written provenance. The scoped repository verifies
// the committed run/outcome and sequence; a caller-supplied identity is not authority.
// Unique identity is the ENTIRE tuple, not a transient lease or prompt digest.
type BotKnowledgeExtractionSource struct {
	BotID         BotID  `json:"bot_id"`
	RunID         RunID  `json:"run_id"`
	OutcomeDigest string `json:"outcome_digest"`
	Sequence      int64  `json:"sequence"`
	Version       int64  `json:"version"`
}

func (s BotKnowledgeExtractionSource) Validate() error {
	if s.BotID == uuid.Nil || s.RunID == uuid.Nil || s.Sequence < 1 || s.Version < 1 || !knowledgeDigest(s.OutcomeDigest) {
		return ErrBotInvalid
	}
	return nil
}

type BotKnowledgeToolEvidence struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
	Result    string `json:"result"`
	Failure   string `json:"failure,omitempty"`
}
type BotKnowledgeFileSummary struct {
	Path    string `json:"path"`
	Digest  string `json:"digest"`
	Summary string `json:"summary"`
}
type BotKnowledgeOutcome struct {
	Status  string                     `json:"status"`
	Answer  string                     `json:"answer"`
	Failure string                     `json:"failure,omitempty"`
	Review  string                     `json:"review,omitempty"`
	Tools   []BotKnowledgeToolEvidence `json:"tools"`
}

// Complete means all mandatory current evidence is present. With nil Selection,
// it additionally means no history was omitted (the legacy contract).
// Upstream must redact credentials before creating this durable source snapshot.
// Selection-bearing records require a selection-aware binary: rollback to older
// binaries is unsupported until those journals are drained; never rewrite records.
type BotKnowledgeExtractionInput struct {
	SchemaVersion int                          `json:"schema_version"`
	Source        BotKnowledgeExtractionSource `json:"source"`
	Complete      bool                         `json:"complete"`
	OwnerMessage  string                       `json:"owner_message"`
	Conversation  string                       `json:"conversation"`
	Outcome       BotKnowledgeOutcome          `json:"outcome"`
	PriorFiles    []BotKnowledgeFileSummary    `json:"prior_files"`
	Selection     *BotKnowledgeInputSelection  `json:"selection,omitempty"`
}

type BotKnowledgeSelectionPolicy string

const BotKnowledgeSelectionCurrentRunRecentHomeV1 BotKnowledgeSelectionPolicy = "current_run_recent_home_v1"

// Cursor bounds describe persisted rows, not positions in an in-memory slice.
// After is exclusive, Through inclusive; First/Last are the selected boundaries.
type BotKnowledgeTranscriptSelection struct {
	SessionID     string `json:"session_id"`
	After         int64  `json:"after"`
	Through       int64  `json:"through"`
	First         int64  `json:"first"`
	Last          int64  `json:"last"`
	Count         int    `json:"count"`
	Complete      bool   `json:"complete"`
	OmittedBefore bool   `json:"omitted_before"`
}

type BotKnowledgePriorFileSelection struct {
	Complete         bool     `json:"complete"`
	FullContentPaths []string `json:"full_content_paths"`
	ExcerptPaths     []string `json:"excerpt_paths"`
}

type BotKnowledgeInputSelection struct {
	Policy     BotKnowledgeSelectionPolicy     `json:"policy"`
	Version    int                             `json:"version"`
	CurrentRun BotKnowledgeTranscriptSelection `json:"current_run"`
	RecentHome BotKnowledgeTranscriptSelection `json:"recent_home"`
	PriorFiles BotKnowledgePriorFileSelection  `json:"prior_files"`
}

func (s BotKnowledgeTranscriptSelection) Validate() error {
	if strings.TrimSpace(s.SessionID) == "" || s.After < 0 || s.Through < s.After || s.Count < 0 {
		return ErrBotInvalid
	}
	if s.Count == 0 {
		if s.First != 0 || s.Last != 0 {
			return ErrBotInvalid
		}
	} else if s.First <= s.After || s.Last < s.First || s.Last > s.Through || int64(s.Count) > s.Last-s.First+1 {
		return ErrBotInvalid
	}
	return nil
}

func (s BotKnowledgeInputSelection) Validate(prior []BotKnowledgeFileSummary) error {
	if s.Policy != BotKnowledgeSelectionCurrentRunRecentHomeV1 || s.Version != 1 || s.CurrentRun.Validate() != nil || s.RecentHome.Validate() != nil || !s.CurrentRun.Complete || s.CurrentRun.OmittedBefore || s.CurrentRun.After != 0 && s.CurrentRun.SessionID != s.RecentHome.SessionID || !s.RecentHome.Complete || !s.PriorFiles.Complete {
		return ErrBotInvalid
	}
	if s.CurrentRun.SessionID == s.RecentHome.SessionID && s.CurrentRun.After != s.RecentHome.Through {
		return ErrBotInvalid
	}
	index := make(map[string]bool, len(prior))
	rawBytes := 0
	for _, f := range prior {
		index[f.Path] = true
		rawBytes += len(f.Summary)
	}
	if len(prior) > 64 || rawBytes > 64*1024 {
		return ErrBotInvalid
	}
	seen := map[string]bool{}
	for _, paths := range [][]string{s.PriorFiles.FullContentPaths, s.PriorFiles.ExcerptPaths} {
		for _, p := range paths {
			if !index[p] || seen[p] {
				return ErrBotInvalid
			}
			seen[p] = true
		}
	}
	if len(seen) != len(index) {
		return ErrBotInvalid
	}
	return nil
}

func (s BotKnowledgeInputSelection) Clone() BotKnowledgeInputSelection {
	if s.PriorFiles.FullContentPaths != nil {
		s.PriorFiles.FullContentPaths = append([]string{}, s.PriorFiles.FullContentPaths...)
	}
	if s.PriorFiles.ExcerptPaths != nil {
		s.PriorFiles.ExcerptPaths = append([]string{}, s.PriorFiles.ExcerptPaths...)
	}
	return s
}

func BotKnowledgeDigest(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
func knowledgeDigest(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == sha256.Size && s == strings.ToLower(s)
}
func (i BotKnowledgeExtractionInput) Validate() error {
	b, err := json.Marshal(i)
	if err != nil || len(b) > BotKnowledgeExtractionMaxInputBytes || i.SchemaVersion != BotKnowledgeExtractionSchemaVersion || !i.Complete || i.Source.Validate() != nil || strings.TrimSpace(i.OwnerMessage) == "" || strings.TrimSpace(i.Outcome.Status) == "" || BotKnowledgeDigest(i.Outcome) != i.Source.OutcomeDigest {
		return ErrBotInvalid
	}
	seen := map[string]bool{}
	for _, tool := range i.Outcome.Tools {
		if tool.ID == "" || tool.Name == "" || seen[tool.ID] {
			return ErrBotInvalid
		}
		seen[tool.ID] = true
	}
	seen = map[string]bool{}
	for _, file := range i.PriorFiles {
		if !knowledgeSummaryPath(file.Path) || !knowledgeDigest(file.Digest) || seen[file.Path] {
			return ErrBotInvalid
		}
		seen[file.Path] = true
	}
	if i.Selection != nil && i.Selection.Validate(i.PriorFiles) != nil {
		return ErrBotInvalid
	}
	return nil
}
func (i BotKnowledgeExtractionInput) Clone() BotKnowledgeExtractionInput {
	if i.Selection != nil {
		s := i.Selection.Clone()
		i.Selection = &s
	}
	if i.Outcome.Tools != nil {
		i.Outcome.Tools = append([]BotKnowledgeToolEvidence{}, i.Outcome.Tools...)
	}
	if i.PriorFiles != nil {
		i.PriorFiles = append([]BotKnowledgeFileSummary{}, i.PriorFiles...)
	}
	return i
}

type BotKnowledgeProposalKind string

const (
	BotKnowledgeProposalKnowledge  BotKnowledgeProposalKind = "knowledge"
	BotKnowledgeProposalPreference BotKnowledgeProposalKind = "preference"
	BotKnowledgeProposalProcedure  BotKnowledgeProposalKind = "procedure"
	BotKnowledgeProposalFailure    BotKnowledgeProposalKind = "failure"
)

type BotKnowledgeExtractionDecisionKind string

const (
	BotKnowledgeDecisionChanges  BotKnowledgeExtractionDecisionKind = "changes"
	BotKnowledgeDecisionNoChange BotKnowledgeExtractionDecisionKind = "no_change"
)

// Proposals are inert Markdown, never executable assets, grants, Goals, or Tasks.
// ExpectedDigest is the prior file CAS token; empty means the file must not exist.
// EvidenceIDs refer to actual source tool calls, not invented certification.
type BotKnowledgeProposal struct {
	Kind           BotKnowledgeProposalKind `json:"kind"`
	Path           string                   `json:"path"`
	ExpectedDigest string                   `json:"expected_digest"`
	Content        string                   `json:"content"`
	EvidenceIDs    []string                 `json:"evidence_ids"`
}
type BotKnowledgeExtractionDecision struct {
	SchemaVersion int                                `json:"schema_version"`
	Kind          BotKnowledgeExtractionDecisionKind `json:"kind"`
	Reason        string                             `json:"reason"`
	Proposals     []BotKnowledgeProposal             `json:"proposals"`
}

func knowledgeSummaryPath(p string) bool {
	if len(p) == 0 || len(p) > 240 || strings.ContainsAny(p, "\\\x00\r\n") || strings.HasPrefix(p, "/") || path.Clean(p) != p {
		return false
	}
	for _, segment := range strings.Split(p, "/") {
		if segment == ".." || segment == "." {
			return false
		}
	}
	return true
}
func knowledgePath(p string) bool {
	return knowledgeSummaryPath(p) && strings.HasSuffix(p, ".md") && (strings.HasPrefix(p, "knowledge/") || strings.HasPrefix(p, "preferences/") || strings.HasPrefix(p, "procedures/") || strings.HasPrefix(p, "failures/"))
}
func (d BotKnowledgeExtractionDecision) Validate() error {
	b, err := json.Marshal(d)
	if err != nil || len(b) > BotKnowledgeExtractionMaxOutputBytes || d.SchemaVersion != BotKnowledgeExtractionSchemaVersion || strings.TrimSpace(d.Reason) == "" || len(d.Proposals) > 32 {
		return ErrBotInvalid
	}
	switch d.Kind {
	case BotKnowledgeDecisionNoChange:
		if len(d.Proposals) != 0 {
			return ErrBotInvalid
		}
	case BotKnowledgeDecisionChanges:
		if len(d.Proposals) == 0 {
			return ErrBotInvalid
		}
	default:
		return ErrBotInvalid
	}
	seen := map[string]bool{}
	for _, p := range d.Proposals {
		var prefix string
		switch p.Kind {
		case BotKnowledgeProposalKnowledge:
			prefix = "knowledge/"
		case BotKnowledgeProposalPreference:
			prefix = "preferences/"
		case BotKnowledgeProposalProcedure:
			prefix = "procedures/"
		case BotKnowledgeProposalFailure:
			prefix = "failures/"
		default:
			return ErrBotInvalid
		}
		if !knowledgePath(p.Path) || !strings.HasPrefix(p.Path, prefix) || seen[p.Path] || strings.TrimSpace(p.Content) == "" || p.ExpectedDigest != "" && !knowledgeDigest(p.ExpectedDigest) {
			return ErrBotInvalid
		}
		seen[p.Path] = true
		ids := map[string]bool{}
		for _, id := range p.EvidenceIDs {
			if id == "" || ids[id] {
				return ErrBotInvalid
			}
			ids[id] = true
		}
	}
	return nil
}
func (d BotKnowledgeExtractionDecision) Clone() BotKnowledgeExtractionDecision {
	// Nil and empty slices have different JSON digests; preserve both shapes.
	if d.Proposals != nil {
		proposals := make([]BotKnowledgeProposal, len(d.Proposals))
		copy(proposals, d.Proposals)
		d.Proposals = proposals
	}
	for n := range d.Proposals {
		if d.Proposals[n].EvidenceIDs != nil {
			ids := make([]string, len(d.Proposals[n].EvidenceIDs))
			copy(ids, d.Proposals[n].EvidenceIDs)
			d.Proposals[n].EvidenceIDs = ids
		}
	}
	return d
}

// Retention contracts are independent of model-authored input/decision digests.
const BotKnowledgeRetentionVersion = 1
const BotKnowledgeRetentionMaxEntries = 64
const BotKnowledgeRetentionMaxBytes = 1024 * 1024
const BotKnowledgeRetentionMaxCounter int64 = 1<<31 - 1

type BotKnowledgeCapacityReason string

const (
	BotKnowledgeCapacityQuota          BotKnowledgeCapacityReason = "quota_exceeded"
	BotKnowledgeCapacityNoSafeRotation BotKnowledgeCapacityReason = "no_safe_rotation"
)

// Capacity errors classify deterministic refusal, not transport/CAS failures.
type BotKnowledgeCapacityError struct{ Reason BotKnowledgeCapacityReason }

func (e *BotKnowledgeCapacityError) Error() string {
	return "bot knowledge capacity: " + string(e.Reason)
}
func (e *BotKnowledgeCapacityError) Is(target error) bool {
	t, ok := target.(*BotKnowledgeCapacityError)
	return ok && t != nil && e != nil && e.Reason == t.Reason
}

var ErrBotKnowledgeQuota = &BotKnowledgeCapacityError{Reason: BotKnowledgeCapacityQuota}
var ErrBotKnowledgeNoSafeRotation = &BotKnowledgeCapacityError{Reason: BotKnowledgeCapacityNoSafeRotation}

type BotKnowledgeRetentionPolicyName string

const BotKnowledgeRetentionConservativeV1 BotKnowledgeRetentionPolicyName = "conservative_v1"

type BotKnowledgeRetentionPolicy struct {
	Version    int                             `json:"version"`
	Name       BotKnowledgeRetentionPolicyName `json:"name"`
	MaxEntries int                             `json:"max_entries"`
	MaxBytes   int64                           `json:"max_bytes"`
}

func DefaultBotKnowledgeRetentionPolicy() BotKnowledgeRetentionPolicy {
	return BotKnowledgeRetentionPolicy{Version: 1, Name: BotKnowledgeRetentionConservativeV1, MaxEntries: BotKnowledgeRetentionMaxEntries, MaxBytes: BotKnowledgeRetentionMaxBytes}
}
func (p BotKnowledgeRetentionPolicy) Validate() error {
	if p.Version != BotKnowledgeRetentionVersion || p.Name != BotKnowledgeRetentionConservativeV1 || p.MaxEntries < 1 || p.MaxEntries > BotKnowledgeRetentionMaxEntries || p.MaxBytes < 1 || p.MaxBytes > BotKnowledgeRetentionMaxBytes {
		return ErrBotInvalid
	}
	return nil
}

type BotKnowledgeEntryIdentity struct {
	Path         string    `json:"path"`
	Digest       string    `json:"digest"`
	ExtractionID uuid.UUID `json:"extraction_id"`
	Revision     int64     `json:"revision"`
}

func (i BotKnowledgeEntryIdentity) Validate() error {
	if !knowledgePath(i.Path) || !knowledgeDigest(i.Digest) || i.ExtractionID == uuid.Nil || i.Revision < 1 {
		return ErrBotInvalid
	}
	// Retention identities match the physical public learned-file namespace.
	// Keep historical proposal/input path and digest semantics unchanged.
	for _, segment := range strings.Split(i.Path, "/") {
		if strings.HasPrefix(segment, ".") {
			return ErrBotInvalid
		}
	}
	return nil
}

type BotKnowledgeProtectionReason string

const (
	BotKnowledgeProtectionPreference BotKnowledgeProtectionReason = "owner_preference"
	BotKnowledgeProtectionProcedure  BotKnowledgeProtectionReason = "procedure"
	BotKnowledgeProtectionFailure    BotKnowledgeProtectionReason = "failure_safety"
	BotKnowledgeProtectionPinned     BotKnowledgeProtectionReason = "owner_pin"
	BotKnowledgeProtectionReferenced BotKnowledgeProtectionReason = "decision_reference"
	BotKnowledgeProtectionAmbiguous  BotKnowledgeProtectionReason = "ambiguous_conflict"
)

func DefaultBotKnowledgeProtection(p string) []BotKnowledgeProtectionReason {
	switch {
	case strings.HasPrefix(p, "preferences/"):
		return []BotKnowledgeProtectionReason{BotKnowledgeProtectionPreference}
	case strings.HasPrefix(p, "procedures/"):
		return []BotKnowledgeProtectionReason{BotKnowledgeProtectionProcedure}
	case strings.HasPrefix(p, "failures/"):
		return []BotKnowledgeProtectionReason{BotKnowledgeProtectionFailure}
	case knowledgePath(p):
		return nil
	default:
		return []BotKnowledgeProtectionReason{BotKnowledgeProtectionAmbiguous}
	}
}

type BotKnowledgeRotationReason string

const (
	BotKnowledgeRotationDuplicate  BotKnowledgeRotationReason = "exact_duplicate"
	BotKnowledgeRotationSuperseded BotKnowledgeRotationReason = "explicit_supersession"
	BotKnowledgeRotationLowerValue BotKnowledgeRotationReason = "lower_use_older_general"
)

type BotKnowledgePlannedRetirement struct {
	Identity BotKnowledgeEntryIdentity  `json:"identity"`
	Reason   BotKnowledgeRotationReason `json:"reason"`
}

// Plans are immutable recovery evidence, independent of source/decision hashes.
// Missing historical fields remain readable but never authorize publication.
type BotKnowledgePublicationPlan struct {
	PolicyRevision int64                           `json:"policy_revision,omitempty"`
	PreTree        []BotKnowledgeEntryIdentity     `json:"pre_tree,omitempty"`
	Version        int                             `json:"version"`
	Policy         BotKnowledgeRetentionPolicy     `json:"policy"`
	DecisionDigest string                          `json:"decision_digest"`
	Retirements    []BotKnowledgePlannedRetirement `json:"retirements"`
}

func (p BotKnowledgePublicationPlan) Validate() error {
	if p.Version != BotKnowledgeRetentionVersion || p.Policy.Validate() != nil || !knowledgeDigest(p.DecisionDigest) || len(p.Retirements) > BotKnowledgeRetentionMaxEntries {
		return ErrBotInvalid
	}
	seen := map[string]bool{}
	for _, r := range p.Retirements {
		if r.Identity.Validate() != nil || seen[r.Identity.Path] {
			return ErrBotInvalid
		}
		seen[r.Identity.Path] = true
		switch r.Reason {
		case BotKnowledgeRotationDuplicate, BotKnowledgeRotationSuperseded, BotKnowledgeRotationLowerValue:
		default:
			return ErrBotInvalid
		}
	}
	if p.PolicyRevision != 0 || p.PreTree != nil {
		if p.ValidateForPublication() != nil {
			return ErrBotInvalid
		}
	}
	return nil
}
func (p BotKnowledgePublicationPlan) ValidateForPublication() error {
	if p.Version != BotKnowledgeRetentionVersion || p.Policy.Validate() != nil || !knowledgeDigest(p.DecisionDigest) || p.PolicyRevision < 1 || len(p.PreTree) > BotKnowledgeRetentionMaxEntries {
		return ErrBotInvalid
	}
	active := make(map[string]BotKnowledgeEntryIdentity, len(p.PreTree))
	last := ""
	for _, identity := range p.PreTree {
		if identity.Validate() != nil || identity.Path <= last {
			return ErrBotInvalid
		}
		active[identity.Path], last = identity, identity.Path
	}
	seen := map[string]bool{}
	for _, retirement := range p.Retirements {
		if active[retirement.Identity.Path] != retirement.Identity || seen[retirement.Identity.Path] {
			return ErrBotInvalid
		}
		seen[retirement.Identity.Path] = true
		switch retirement.Reason {
		case BotKnowledgeRotationDuplicate, BotKnowledgeRotationSuperseded, BotKnowledgeRotationLowerValue:
		default:
			return ErrBotInvalid
		}
	}
	return nil
}

// ValidateRotationPublication is deliberately stricter than the historical codec.
func (r BotKnowledgeExtraction) ValidateRotationPublication() error {
	if r.PublicationPlan == nil || r.ValidatePublicationPlan() != nil || r.PublicationPlan.ValidateForPublication() != nil {
		return ErrBotUnsupported
	}
	return nil
}

func (p BotKnowledgePublicationPlan) Clone() BotKnowledgePublicationPlan {
	if p.PreTree != nil {
		p.PreTree = append([]BotKnowledgeEntryIdentity{}, p.PreTree...)
	}
	if p.Retirements != nil {
		p.Retirements = append([]BotKnowledgePlannedRetirement{}, p.Retirements...)
	}
	return p
}
func (r BotKnowledgeExtraction) ValidatePublicationPlan() error {
	if r.PublicationPlan == nil {
		if r.PublicationPlanDigest != "" {
			return ErrBotInvalid
		}
		return nil
	}
	p := r.PublicationPlan
	if p.Validate() != nil || r.Decision == nil || r.Decision.Validate() != nil || r.Decision.Kind != BotKnowledgeDecisionChanges || r.DecisionDigest != BotKnowledgeDigest(*r.Decision) || p.DecisionDigest != r.DecisionDigest || r.PublicationPlanDigest != BotKnowledgeDigest(*p) {
		return ErrBotInvalid
	}
	for _, proposal := range r.Decision.Proposals {
		for _, retirement := range p.Retirements {
			if retirement.Identity.Path == proposal.Path {
				return ErrBotInvalid
			}
		}
	}
	return nil
}

type BotKnowledgeRetentionAction string

const (
	BotKnowledgeRetentionPin            BotKnowledgeRetentionAction = "pin"
	BotKnowledgeRetentionUnpin          BotKnowledgeRetentionAction = "unpin"
	BotKnowledgeRetentionMarkObsolete   BotKnowledgeRetentionAction = "mark_obsolete"
	BotKnowledgeRetentionReviewConflict BotKnowledgeRetentionAction = "review_conflict"
)

type BotKnowledgeRetentionUpdate struct {
	Identity               BotKnowledgeEntryIdentity   `json:"identity"`
	ExpectedPolicyRevision int64                       `json:"expected_policy_revision"`
	Action                 BotKnowledgeRetentionAction `json:"action"`
	Reason                 string                      `json:"reason"`
	Confirmed              bool                        `json:"confirmed"`
}

func (q BotKnowledgeRetentionUpdate) Validate() error {
	if q.Identity.Validate() != nil || q.ExpectedPolicyRevision < 1 || !q.Confirmed || strings.TrimSpace(q.Reason) == "" || len(q.Reason) > 1024 || !utf8.ValidString(q.Reason) {
		return ErrBotInvalid
	}
	switch q.Action {
	case BotKnowledgeRetentionPin, BotKnowledgeRetentionUnpin, BotKnowledgeRetentionReviewConflict:
		return nil
	case BotKnowledgeRetentionMarkObsolete:
		if strings.HasPrefix(q.Identity.Path, "procedures/") {
			return nil
		}
		return ErrBotInvalid
	default:
		return ErrBotInvalid
	}
}

type BotKnowledgeRetentionQuery struct {
	Limit         int       `json:"limit"`
	AfterSequence int64     `json:"after_sequence"`
	AfterID       uuid.UUID `json:"after_id"`
}

func (q BotKnowledgeRetentionQuery) Validate() error {
	if q.Limit < 1 || q.Limit > 100 || q.AfterSequence < 0 || (q.AfterID == uuid.Nil) != (q.AfterSequence == 0) {
		return ErrBotInvalid
	}
	return nil
}

type BotKnowledgeRetirement struct {
	BotKnowledgePlannedRetirement
	JournalID      uuid.UUID `json:"journal_id"`
	SourceSequence int64     `json:"source_sequence"`
	PolicyRevision int64     `json:"policy_revision"`
}
type BotKnowledgeOwnerActionAudit struct {
	JournalID uuid.UUID                 `json:"journal_id"`
	Identity  BotKnowledgeEntryIdentity `json:"identity"`
	Review    BotKnowledgeOwnerReview   `json:"review"`
}

// Owner policy actions use a separate typed, committed no-change receipt. Its
// action digest is independent of the original model source/decision digests.
const BotKnowledgeOwnerPolicyActionStatus = "owner_policy_action"

func (j BotKnowledgeExtraction) OwnerPolicyActionAudit() (*BotKnowledgeOwnerActionAudit, error) {
	if j.Input.Outcome.Status != BotKnowledgeOwnerPolicyActionStatus {
		return nil, nil
	}
	var audit BotKnowledgeOwnerActionAudit
	if json.Unmarshal([]byte(j.Input.Outcome.Answer), &audit) != nil || audit.Identity.Validate() != nil || audit.Review.ActorID == "" || audit.Review.PolicyRevision < 2 || audit.Review.Reason != j.Input.OwnerMessage || j.State != BotKnowledgeExtractionCommitted || j.Input.Validate() != nil || j.Decision == nil || j.Decision.Kind != BotKnowledgeDecisionNoChange || j.Decision.Validate() != nil || BotKnowledgeDigest(*j.Decision) != j.DecisionDigest || j.PublicationPlan != nil {
		return nil, ErrBotInvalid
	}
	q := BotKnowledgeRetentionUpdate{Identity: audit.Identity, ExpectedPolicyRevision: audit.Review.PolicyRevision - 1, Action: audit.Review.Action, Reason: audit.Review.Reason, Confirmed: true}
	if q.Validate() != nil {
		return nil, ErrBotInvalid
	}
	audit.JournalID = uuid.Nil
	raw, _ := json.Marshal(audit)
	if uuid.NewSHA1(j.Input.Source.BotID, raw) != j.ID {
		return nil, ErrBotInvalid
	}
	audit.JournalID = j.ID
	return &audit, nil
}

type BotKnowledgeRetentionPage struct {
	OwnerActions []BotKnowledgeOwnerActionAudit `json:"owner_actions,omitempty"`
	Metadata     BotKnowledgeRetentionMetadata  `json:"metadata"`
	Retired      []BotKnowledgeRetirement       `json:"retired"`
	NeedsReview  bool                           `json:"needs_review"`
	Next         *BotKnowledgeRetentionQuery    `json:"next,omitempty"`
}

// Optional retained-Home publisher. Implementations must use the scoped committed
// publication barrier, never direct file writes or compute provisioning.
type BotKnowledgeCommittedPublisher interface {
	PublishCommitted(context.Context, BotKnowledgeExtractionLease, BotKnowledgeExtraction) error
}

type BotKnowledgeRetirementRestore struct {
	JournalID              uuid.UUID                  `json:"journal_id"`
	Identity               BotKnowledgeEntryIdentity  `json:"identity"`
	ExpectedHead           *BotKnowledgeEntryIdentity `json:"expected_head"`
	ExpectedPolicyRevision int64                      `json:"expected_policy_revision"`
	Reason                 string                     `json:"reason"`
	Confirmed              bool                       `json:"confirmed"`
}

func (q BotKnowledgeRetirementRestore) Validate() error {
	if q.JournalID == uuid.Nil || q.Identity.Validate() != nil || q.ExpectedPolicyRevision < 1 || !q.Confirmed || strings.TrimSpace(q.Reason) == "" || len(q.Reason) > 1024 || !utf8.ValidString(q.Reason) {
		return ErrBotInvalid
	}
	if q.ExpectedHead != nil && (q.ExpectedHead.Validate() != nil || q.ExpectedHead.Path != q.Identity.Path) {
		return ErrBotInvalid
	}
	return nil
}

type BotKnowledgeRestoreResult struct {
	ExtractionID uuid.UUID                   `json:"extraction_id"`
	State        BotKnowledgeExtractionState `json:"state"`
	NeedsReview  bool                        `json:"needs_review"`
}
type BotKnowledgeRetirementRestoreStore interface {
	RestoreBotKnowledgeRetirement(context.Context, BotID, BotKnowledgeRetirementRestore, BotKnowledgeCommittedPublisher) (*BotKnowledgeRestoreResult, error)
}

// Optional owner review, distinct from trusted metadata bookkeeping and BotStore.
type BotKnowledgeRetentionReviewStore interface {
	ListBotKnowledgeRetention(context.Context, BotID, BotKnowledgeRetentionQuery) (*BotKnowledgeRetentionPage, error)
	UpdateBotKnowledgeRetention(context.Context, BotID, BotKnowledgeRetentionUpdate) error
}

type BotKnowledgeOwnerReview struct {
	ActorID        string                      `json:"actor_id"`
	Reason         string                      `json:"reason"`
	Action         BotKnowledgeRetentionAction `json:"action"`
	PolicyRevision int64                       `json:"policy_revision"`
}
type BotKnowledgeReviewedPolicy struct {
	Review              BotKnowledgeOwnerReview `json:"review"`
	ObsoleteDerivedNote bool                    `json:"obsolete_derived_note,omitempty"`
	ConflictReviewed    bool                    `json:"conflict_reviewed,omitempty"`
}

type BotKnowledgeRetentionEntry struct {
	ReviewedPolicy   *BotKnowledgeReviewedPolicy    `json:"reviewed_policy,omitempty"`
	OwnerReview      *BotKnowledgeOwnerReview       `json:"owner_review,omitempty"`
	Identity         BotKnowledgeEntryIdentity      `json:"identity"`
	Protection       []BotKnowledgeProtectionReason `json:"protection,omitempty"`
	SuccessfulUses   int64                          `json:"successful_uses"`
	LastUsedSequence int64                          `json:"last_used_sequence"`
}

// Only current active entries are retained here. Historical audit belongs to journals.
type BotKnowledgeRetentionMetadata struct {
	Version  int                          `json:"version"`
	Revision int64                        `json:"revision"`
	Policy   BotKnowledgeRetentionPolicy  `json:"policy"`
	Entries  []BotKnowledgeRetentionEntry `json:"entries"`
}

func (m BotKnowledgeRetentionMetadata) Validate() error {
	if m.Version != BotKnowledgeRetentionVersion || m.Revision < 1 || m.Policy.Validate() != nil || len(m.Entries) > BotKnowledgeRetentionMaxEntries {
		return ErrBotInvalid
	}
	seen := map[string]bool{}
	for _, e := range m.Entries {
		if p := e.ReviewedPolicy; p != nil {
			r := p.Review
			if _, err := uuid.Parse(r.ActorID); err != nil || r.PolicyRevision < 1 || r.PolicyRevision > m.Revision || (BotKnowledgeRetentionUpdate{Identity: e.Identity, ExpectedPolicyRevision: r.PolicyRevision, Action: r.Action, Reason: r.Reason, Confirmed: true}).Validate() != nil {
				return ErrBotInvalid
			}
			if p.ObsoleteDerivedNote == p.ConflictReviewed || p.ObsoleteDerivedNote && (r.Action != BotKnowledgeRetentionMarkObsolete || !strings.HasPrefix(e.Identity.Path, "procedures/")) || p.ConflictReviewed && r.Action != BotKnowledgeRetentionReviewConflict {
				return ErrBotInvalid
			}
		}
		if e.OwnerReview != nil {
			r := e.OwnerReview
			if _, err := uuid.Parse(r.ActorID); err != nil || r.PolicyRevision < 1 || r.PolicyRevision > m.Revision || (BotKnowledgeRetentionUpdate{Identity: e.Identity, ExpectedPolicyRevision: r.PolicyRevision, Action: r.Action, Reason: r.Reason, Confirmed: true}).Validate() != nil {
				return ErrBotInvalid
			}
		}
		if e.Identity.Validate() != nil || seen[e.Identity.Path] || e.SuccessfulUses < 0 || e.SuccessfulUses > BotKnowledgeRetentionMaxCounter || e.LastUsedSequence < 0 || e.LastUsedSequence > BotKnowledgeRetentionMaxCounter || len(e.Protection) > 6 {
			return ErrBotInvalid
		}
		seen[e.Identity.Path] = true
		reasons := map[BotKnowledgeProtectionReason]bool{}
		for _, reason := range e.Protection {
			if reasons[reason] {
				return ErrBotInvalid
			}
			reasons[reason] = true
			switch reason {
			case BotKnowledgeProtectionPreference, BotKnowledgeProtectionProcedure, BotKnowledgeProtectionFailure, BotKnowledgeProtectionPinned, BotKnowledgeProtectionReferenced, BotKnowledgeProtectionAmbiguous:
			default:
				return ErrBotInvalid
			}
		}
		for _, reason := range DefaultBotKnowledgeProtection(e.Identity.Path) {
			if !reasons[reason] {
				return ErrBotInvalid
			}
		}
	}
	return nil
}
func (m BotKnowledgeRetentionMetadata) Clone() BotKnowledgeRetentionMetadata {
	if m.Entries != nil {
		m.Entries = append([]BotKnowledgeRetentionEntry{}, m.Entries...)
	}
	for i := range m.Entries {
		if m.Entries[i].ReviewedPolicy != nil {
			p := *m.Entries[i].ReviewedPolicy
			m.Entries[i].ReviewedPolicy = &p
		}
		if m.Entries[i].OwnerReview != nil {
			r := *m.Entries[i].OwnerReview
			m.Entries[i].OwnerReview = &r
		}
		if m.Entries[i].Protection != nil {
			m.Entries[i].Protection = append([]BotKnowledgeProtectionReason{}, m.Entries[i].Protection...)
		}
	}
	return m
}

// BotKnowledgeRotationEntry is exact, already-authorized readback, not a summary.
// Bytes and Digest describe raw UTF-8 content (never JSON or publication receipts).
// SourceSequence is committed provenance, not a filesystem timestamp.
type BotKnowledgeRotationEntry struct {
	Identity       BotKnowledgeEntryIdentity
	Content        string
	Bytes          int64
	SourceSequence int64
}

type BotKnowledgeReviewedChangeKind string
type BotKnowledgeReviewedRelationship string

const (
	BotKnowledgeReviewedSupersession BotKnowledgeReviewedChangeKind   = "supersession"
	BotKnowledgeReviewedObsolete     BotKnowledgeReviewedChangeKind   = "obsolete_derived_note"
	BotKnowledgeReviewedSameTopic    BotKnowledgeReviewedRelationship = "same_topic"
	BotKnowledgeReviewedSamePath     BotKnowledgeReviewedRelationship = "same_path"
)

// Reviewed changes are a planner-only owner-authorized override of category
// protection. Persisted metadata must still pass its conservative Validate.
// The caller must verify the review authority; prose is never a review signal.
type BotKnowledgeReviewedChange struct {
	Kind          BotKnowledgeReviewedChangeKind
	Identity      BotKnowledgeEntryIdentity
	Replacement   BotKnowledgeEntryIdentity
	Relationship  BotKnowledgeReviewedRelationship
	Topic         string
	OwnerReviewed bool
	DerivedNote   bool
}

type BotKnowledgeRotationInput struct {
	Source        BotKnowledgeExtractionSource
	Active        []BotKnowledgeRotationEntry
	Metadata      BotKnowledgeRetentionMetadata
	Decision      BotKnowledgeExtractionDecision
	Incoming      []BotKnowledgeRotationEntry
	References    []BotKnowledgeEntryIdentity
	Reviewed      []BotKnowledgeReviewedChange
	LiveLease     bool
	ResumableWork bool
}

// Result owns all slices; modifying it cannot modify caller input. Projected is
// the exact sorted resulting identity set, not permission to publish or delete.
type BotKnowledgeRotationResult struct {
	Plan           BotKnowledgePublicationPlan
	Projected      []BotKnowledgeEntryIdentity
	ProjectedBytes int64
	NeedsReview    []BotKnowledgeEntryIdentity
}

const BotKnowledgeCapacityOversizedIncoming BotKnowledgeCapacityReason = "oversized_incoming"

var ErrBotKnowledgeOversizedIncoming = &BotKnowledgeCapacityError{Reason: BotKnowledgeCapacityOversizedIncoming}

// A live/resumable run protects the ENTIRE tree, including apparently unused
// files. This refusal is retryable; it must not be settled as terminal capacity.
type BotKnowledgeRotationDeferredError struct{}

func (*BotKnowledgeRotationDeferredError) Error() string {
	return "bot knowledge rotation deferred: active work"
}
func (*BotKnowledgeRotationDeferredError) Retryable() bool { return true }
func (*BotKnowledgeRotationDeferredError) Is(target error) bool {
	_, ok := target.(*BotKnowledgeRotationDeferredError)
	return ok
}

var ErrBotKnowledgeRotationDeferred = &BotKnowledgeRotationDeferredError{}

// PlanBotKnowledgeRotation is pure. It validates exact readback/CAS identities,
// then chooses only safe retirements until the raw learned tree fits. No source,
// skills, revisions, receipts, I/O, or caller-owned data are changed here.
func PlanBotKnowledgeRotation(in BotKnowledgeRotationInput) (BotKnowledgeRotationResult, error) {
	zero := BotKnowledgeRotationResult{}
	if in.Source.Validate() != nil || in.Metadata.Validate() != nil || in.Decision.Validate() != nil || in.Decision.Kind != BotKnowledgeDecisionChanges ||
		len(in.Active) > BotKnowledgeRetentionMaxEntries || len(in.Active) != len(in.Metadata.Entries) ||
		len(in.Incoming) != len(in.Decision.Proposals) || len(in.References) > 2*BotKnowledgeRetentionMaxEntries || len(in.Reviewed) > BotKnowledgeRetentionMaxEntries {
		return zero, ErrBotInvalid
	}
	validEntry := func(e BotKnowledgeRotationEntry) bool {
		if e.Identity.Validate() != nil || !utf8.ValidString(e.Identity.Path) || !utf8.ValidString(e.Content) || e.Bytes != int64(len(e.Content)) || e.Bytes < 1 || e.Bytes > BotKnowledgeRetentionMaxBytes || e.SourceSequence < 1 || e.SourceSequence > in.Source.Sequence {
			return false
		}
		sum := sha256.Sum256([]byte(e.Content))
		return e.Identity.Digest == hex.EncodeToString(sum[:])
	}
	active := make(map[string]BotKnowledgeRotationEntry, len(in.Active))
	projected := make(map[string]BotKnowledgeRotationEntry, len(in.Active)+len(in.Incoming))
	var activeBytes, incomingBytes int64
	for _, e := range in.Active {
		if !validEntry(e) {
			return zero, ErrBotInvalid
		}
		if _, exists := active[e.Identity.Path]; exists {
			return zero, ErrBotInvalid
		}
		active[e.Identity.Path], projected[e.Identity.Path] = e, e
		activeBytes += e.Bytes
	}
	if activeBytes > BotKnowledgeRetentionMaxBytes {
		return zero, ErrBotInvalid
	}
	metadata := make(map[string]BotKnowledgeRetentionEntry, len(in.Metadata.Entries))
	for _, m := range in.Metadata.Entries {
		e, exists := active[m.Identity.Path]
		if !exists || e.Identity != m.Identity || m.LastUsedSequence > in.Source.Sequence || (m.SuccessfulUses == 0 && m.LastUsedSequence != 0) || (m.SuccessfulUses > 0 && m.LastUsedSequence < e.SourceSequence) {
			return zero, ErrBotInvalid
		}
		metadata[m.Identity.Path] = m
	}
	incoming := make(map[string]BotKnowledgeRotationEntry, len(in.Incoming))
	for _, e := range in.Incoming {
		if !validEntry(e) || e.SourceSequence != in.Source.Sequence || (len(in.Incoming) > 0 && e.Identity.ExtractionID != in.Incoming[0].Identity.ExtractionID) {
			return zero, ErrBotInvalid
		}
		if _, exists := incoming[e.Identity.Path]; exists {
			return zero, ErrBotInvalid
		}
		incoming[e.Identity.Path], projected[e.Identity.Path] = e, e
		incomingBytes += e.Bytes
	}
	for _, p := range in.Decision.Proposals {
		e, exists := incoming[p.Path]
		if !exists || e.Content != p.Content {
			return zero, ErrBotInvalid
		}
		old, exists := active[p.Path]
		if (!exists && p.ExpectedDigest != "") || (exists && p.ExpectedDigest != old.Identity.Digest) {
			return zero, ErrBotKnowledgeStaleCAS
		}
		if exists && (e.Identity.Revision != old.Identity.Revision+1 || old.Identity.Revision == int64(^uint64(0)>>1)) || !exists && e.Identity.Revision != 1 {
			return zero, ErrBotInvalid
		}
	}
	protected := make(map[string]bool)
	for p := range incoming {
		protected[p] = true
	}
	seenRefs := make(map[string]bool)
	for _, ref := range in.References {
		a, aok := active[ref.Path]
		i, iok := incoming[ref.Path]
		if ref.Validate() != nil || seenRefs[ref.Path] || !(aok && a.Identity == ref || iok && i.Identity == ref) {
			return zero, ErrBotInvalid
		}
		seenRefs[ref.Path], protected[ref.Path] = true, true
	}
	reviewed := make(map[string]BotKnowledgeReviewedChangeKind)
	for _, m := range in.Metadata.Entries {
		if m.ReviewedPolicy != nil && m.ReviewedPolicy.ObsoleteDerivedNote {
			reviewed[m.Identity.Path] = BotKnowledgeReviewedObsolete
		}
	}
	for _, review := range in.Reviewed {
		e, exists := active[review.Identity.Path]
		if !exists || e.Identity != review.Identity || !review.OwnerReviewed || reviewed[review.Identity.Path] != "" {
			return zero, ErrBotInvalid
		}
		switch review.Kind {
		case BotKnowledgeReviewedSupersession:
			replacement, exists := projected[review.Replacement.Path]
			if !exists || replacement.Identity != review.Replacement || review.Replacement == review.Identity || review.DerivedNote {
				return zero, ErrBotInvalid
			}
			switch review.Relationship {
			case BotKnowledgeReviewedSameTopic:
				if len(review.Topic) > 240 || !utf8.ValidString(review.Topic) || strings.TrimSpace(review.Topic) == "" {
					return zero, ErrBotInvalid
				}
			case BotKnowledgeReviewedSamePath:
				if review.Identity.Path != review.Replacement.Path || review.Topic != "" {
					return zero, ErrBotInvalid
				}
			default:
				return zero, ErrBotInvalid
			}
			// An explicit same-topic review cannot connect different categories.
			if strings.SplitN(review.Identity.Path, "/", 2)[0] != strings.SplitN(review.Replacement.Path, "/", 2)[0] || strings.HasPrefix(review.Identity.Path, "procedures/") || strings.HasPrefix(review.Identity.Path, "failures/") {
				return zero, ErrBotInvalid
			}
			protected[review.Replacement.Path] = true
		case BotKnowledgeReviewedObsolete:
			if !review.DerivedNote || !(strings.HasPrefix(review.Identity.Path, "procedures/") || strings.HasPrefix(review.Identity.Path, "failures/")) || review.Replacement != (BotKnowledgeEntryIdentity{}) || review.Relationship != "" || review.Topic != "" {
				return zero, ErrBotInvalid
			}
		default:
			return zero, ErrBotInvalid
		}
		reviewed[review.Identity.Path] = review.Kind
	}
	policy := in.Metadata.Policy
	if len(in.Incoming) > policy.MaxEntries || incomingBytes > policy.MaxBytes {
		return zero, ErrBotKnowledgeOversizedIncoming
	}
	result := BotKnowledgeRotationResult{Plan: BotKnowledgePublicationPlan{Version: BotKnowledgeRetentionVersion, Policy: policy, PolicyRevision: in.Metadata.Revision, PreTree: []BotKnowledgeEntryIdentity{}, DecisionDigest: BotKnowledgeDigest(in.Decision), Retirements: []BotKnowledgePlannedRetirement{}}, Projected: []BotKnowledgeEntryIdentity{}, NeedsReview: []BotKnowledgeEntryIdentity{}}
	for _, entry := range in.Active {
		result.Plan.PreTree = append(result.Plan.PreTree, entry.Identity)
	}
	sort.Slice(result.Plan.PreTree, func(i, j int) bool { return result.Plan.PreTree[i].Path < result.Plan.PreTree[j].Path })
	var bytes int64
	digestCopies := make(map[string]int)
	duplicateGroup := make(map[string]bool)
	for _, e := range projected {
		bytes += e.Bytes
		digestCopies[e.Identity.Digest]++
		duplicateGroup[e.Identity.Digest] = digestCopies[e.Identity.Digest] > 1
	}
	type candidate struct {
		entry  BotKnowledgeRotationEntry
		meta   BotKnowledgeRetentionEntry
		reason BotKnowledgeRotationReason
		rank   int
	}
	var candidates []candidate
	for _, e := range in.Active {
		m := metadata[e.Identity.Path]
		blocked := protected[e.Identity.Path]
		for _, reason := range m.Protection {
			switch reason {
			case BotKnowledgeProtectionPreference:
				blocked = blocked || reviewed[e.Identity.Path] != BotKnowledgeReviewedSupersession
			case BotKnowledgeProtectionProcedure:
				blocked = blocked || reviewed[e.Identity.Path] != BotKnowledgeReviewedObsolete
			case BotKnowledgeProtectionFailure:
				blocked = blocked || reviewed[e.Identity.Path] != BotKnowledgeReviewedObsolete || m.ReviewedPolicy != nil
			default:
				blocked = true // pins, references and ambiguous conflicts never yield
			}
			if reason == BotKnowledgeProtectionAmbiguous {
				result.NeedsReview = append(result.NeedsReview, e.Identity)
			}
		}
		if blocked {
			continue
		}
		c := candidate{entry: e, meta: m, reason: BotKnowledgeRotationLowerValue, rank: 2}
		if reviewed[e.Identity.Path] != "" {
			c.reason, c.rank = BotKnowledgeRotationSuperseded, 0
		} else if digestCopies[e.Identity.Digest] > 1 {
			c.reason, c.rank = BotKnowledgeRotationDuplicate, 1
		}
		candidates = append(candidates, c)
	}
	sort.Slice(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.rank != b.rank {
			return a.rank < b.rank
		}
		if a.meta.SuccessfulUses != b.meta.SuccessfulUses {
			return a.meta.SuccessfulUses < b.meta.SuccessfulUses
		}
		if a.meta.LastUsedSequence != b.meta.LastUsedSequence {
			return a.meta.LastUsedSequence < b.meta.LastUsedSequence
		}
		if a.entry.SourceSequence != b.entry.SourceSequence {
			return a.entry.SourceSequence < b.entry.SourceSequence
		}
		if a.entry.Identity.Path != b.entry.Identity.Path {
			return a.entry.Identity.Path < b.entry.Identity.Path
		}
		return a.entry.Identity.Digest < b.entry.Identity.Digest
	})
	fits := func() bool { return len(projected) <= policy.MaxEntries && bytes <= policy.MaxBytes }
	if !fits() && (in.LiveLease || in.ResumableWork) {
		return zero, ErrBotKnowledgeRotationDeferred
	}
	for _, c := range candidates {
		if fits() {
			break
		}
		// A duplicate group never loses its last survivor, even when prior
		// selections (including explicit supersessions) changed copy counts.
		if duplicateGroup[c.entry.Identity.Digest] && digestCopies[c.entry.Identity.Digest] < 2 {
			continue
		}
		delete(projected, c.entry.Identity.Path)
		bytes -= c.entry.Bytes
		digestCopies[c.entry.Identity.Digest]--
		result.Plan.Retirements = append(result.Plan.Retirements, BotKnowledgePlannedRetirement{Identity: c.entry.Identity, Reason: c.reason})
	}
	if !fits() {
		return zero, ErrBotKnowledgeNoSafeRotation
	}
	for _, e := range projected {
		result.Projected = append(result.Projected, e.Identity)
	}
	sort.Slice(result.Projected, func(i, j int) bool { return result.Projected[i].Path < result.Projected[j].Path })
	sort.Slice(result.NeedsReview, func(i, j int) bool { return result.NeedsReview[i].Path < result.NeedsReview[j].Path })
	result.ProjectedBytes = bytes
	return result, nil
}

// Optional narrow owner-authorized capability; BotStore remains unchanged.
type BotKnowledgeRetentionStore interface {
	ReadBotKnowledgeRetention(context.Context, BotID) (*BotKnowledgeRetentionMetadata, error)
	SetBotKnowledgeRetention(context.Context, BotID, int64, BotKnowledgeRetentionMetadata) error
}

// This is a NEW extraction lease, never the now-terminal source run lease.
// Each mutation rechecks owner scope, revocation, cancellation and current fence.
type BotKnowledgeExtractionLease struct {
	BotID        BotID     `json:"bot_id"`
	ExtractionID uuid.UUID `json:"extraction_id"`
	WorkerID     string    `json:"worker_id"`
	Fence        int64     `json:"fence"`
	ExpiresAt    time.Time `json:"expires_at"`
}

func (l BotKnowledgeExtractionLease) Validate(now time.Time) error {
	if l.BotID == uuid.Nil || l.ExtractionID == uuid.Nil || strings.TrimSpace(l.WorkerID) == "" || l.Fence < 1 || !now.Before(l.ExpiresAt) {
		return ErrBotInvalid
	}
	return nil
}

type BotKnowledgeExtraction struct {
	ID                    uuid.UUID                       `json:"id"`
	Input                 BotKnowledgeExtractionInput     `json:"input"`
	PreparedInput         *BotKnowledgeExtractionInput    `json:"prepared_input,omitempty"`
	PreparedInputDigest   string                          `json:"prepared_input_digest,omitempty"`
	State                 BotKnowledgeExtractionState     `json:"state"`
	Revision              int64                           `json:"revision"`
	AttemptID             uuid.UUID                       `json:"attempt_id"`
	Decision              *BotKnowledgeExtractionDecision `json:"decision,omitempty"`
	DecisionDigest        string                          `json:"decision_digest,omitempty"`
	PublicationPlan       *BotKnowledgePublicationPlan    `json:"publication_plan,omitempty"`
	PublicationPlanDigest string                          `json:"publication_plan_digest,omitempty"`
	HoldReason            string                          `json:"hold_reason,omitempty"`
}

func (r BotKnowledgeExtraction) Clone() BotKnowledgeExtraction {
	if r.PublicationPlan != nil {
		p := r.PublicationPlan.Clone()
		r.PublicationPlan = &p
	}
	r.Input = r.Input.Clone()
	if r.PreparedInput != nil {
		i := r.PreparedInput.Clone()
		r.PreparedInput = &i
	}
	if r.Decision != nil {
		d := r.Decision.Clone()
		r.Decision = &d
	}
	return r
}

// Held can ONLY retry deterministic prepared persistence with a persisted decision;
// an uncertain paid attempt without a decision can only be explicitly aborted.
func ValidateBotKnowledgeExtractionTransition(from, to BotKnowledgeExtractionState, hasDecision bool) error {
	valid := false
	switch from {
	case BotKnowledgeExtractionPending:
		valid = to == BotKnowledgeExtractionExtracting || to == BotKnowledgeExtractionHeld || to == BotKnowledgeExtractionAborted
	case BotKnowledgeExtractionExtracting:
		valid = to == BotKnowledgeExtractionPrepared || to == BotKnowledgeExtractionNoChange || to == BotKnowledgeExtractionHeld
	case BotKnowledgeExtractionPrepared:
		valid = to == BotKnowledgeExtractionFilesReady || to == BotKnowledgeExtractionHeld || to == BotKnowledgeExtractionAborted
	case BotKnowledgeExtractionFilesReady:
		valid = to == BotKnowledgeExtractionCommitted || to == BotKnowledgeExtractionHeld || to == BotKnowledgeExtractionAborted
	case BotKnowledgeExtractionHeld:
		valid = to == BotKnowledgeExtractionAborted || hasDecision && to == BotKnowledgeExtractionPrepared
	}
	if !valid {
		return ErrBotConflict
	}
	return nil
}

// Readback proves actual resulting bytes of EVERY proposal at the exact fenced
// publication. Digest equality alone is not permission to publish.
type BotKnowledgeFileReadback struct {
	Path   string `json:"path"`
	Digest string `json:"digest"`
}
type BotKnowledgeExtractionTransition struct {
	Lease            BotKnowledgeExtractionLease
	ExpectedRevision int64
	From             BotKnowledgeExtractionState
	To               BotKnowledgeExtractionState
	Decision         *BotKnowledgeExtractionDecision
	DecisionDigest   string
	Readback         []BotKnowledgeFileReadback
	Reason           string
}

// Validate checks mutation shape/integrity, not repository scope or current
// database authority. Implementations additionally compare the live lease/fence,
// recheck revocation/cancellation, and CAS every expected file digest.
func (q BotKnowledgeExtractionTransition) Validate(current BotKnowledgeExtraction, now time.Time) error {
	// This legacy transition cannot atomically apply retirements. Even an empty
	// attached plan requires a rotation-aware publication protocol.
	if current.PublicationPlan != nil || current.PublicationPlanDigest != "" {
		return ErrBotUnsupported
	}
	if q.Lease.Validate(now) != nil || q.Lease.ExtractionID != current.ID || q.Lease.BotID != current.Input.Source.BotID || q.ExpectedRevision != current.Revision || q.From != current.State {
		return ErrBotConflict
	}
	if current.State == BotKnowledgeExtractionHeld && current.HoldReason == BotKnowledgeHoldStaleCAS && q.To != BotKnowledgeExtractionAborted {
		return ErrBotConflict
	}
	if err := ValidateBotKnowledgeExtractionTransition(q.From, q.To, current.Decision != nil); err != nil {
		return err
	}
	if q.To == BotKnowledgeExtractionHeld && strings.TrimSpace(q.Reason) == "" {
		return ErrBotInvalid
	}
	decision := current.Decision
	digest := current.DecisionDigest
	if q.Decision != nil {
		if q.From != BotKnowledgeExtractionExtracting || (q.To != BotKnowledgeExtractionPrepared && q.To != BotKnowledgeExtractionNoChange) {
			return ErrBotConflict
		}
		if q.Decision.Validate() != nil || q.DecisionDigest != BotKnowledgeDigest(*q.Decision) {
			return ErrBotInvalid
		}
		if decision != nil && digest != q.DecisionDigest {
			return ErrBotConflict
		}
		decision = q.Decision
		digest = q.DecisionDigest
	}
	switch q.To {
	case BotKnowledgeExtractionPrepared, BotKnowledgeExtractionFilesReady, BotKnowledgeExtractionCommitted:
		if decision == nil || decision.Kind != BotKnowledgeDecisionChanges || digest != BotKnowledgeDigest(*decision) {
			return ErrBotInvalid
		}
	case BotKnowledgeExtractionNoChange:
		if decision == nil || decision.Kind != BotKnowledgeDecisionNoChange || digest != BotKnowledgeDigest(*decision) {
			return ErrBotInvalid
		}
	}
	if q.To == BotKnowledgeExtractionFilesReady || q.To == BotKnowledgeExtractionCommitted {
		if len(q.Readback) != len(decision.Proposals) {
			return ErrBotInvalid
		}
		readback := map[string]string{}
		for _, f := range q.Readback {
			if _, exists := readback[f.Path]; exists {
				return ErrBotInvalid
			}
			readback[f.Path] = f.Digest
		}
		for _, p := range decision.Proposals {
			sum := sha256.Sum256([]byte(p.Content))
			if readback[p.Path] != hex.EncodeToString(sum[:]) {
				return ErrBotConflict
			}
		}
	}
	return nil
}

// BotKnowledgeExtractionPendingQuery selects actionable durable journals. Page is
// ordered by immutable source sequence then journal ID; Now is captured once per scan.
type BotKnowledgeExtractionPendingQuery struct {
	AfterSequence int64
	Now           time.Time
	WorkerID      string
	Page          BotPage
}

// BotKnowledgePendingCursor is a versioned causal cursor independent of row retention.
func BotKnowledgePendingCursor(r BotKnowledgeExtraction) string {
	return fmt.Sprintf("knowledge-v1:%d:%s", r.Input.Source.Sequence, r.ID)
}

// BotKnowledgeExtractionPendingStore is optional for backward-compatible adapters.
// Implementations filter state, lease, cursor and limit before decoding input.
type BotKnowledgeExtractionPendingStore interface {
	ListPendingBotKnowledgeExtractions(context.Context, BotID, BotKnowledgeExtractionPendingQuery) ([]BotKnowledgeExtraction, error)
}

// Optional extension: do not add this to generic BotStore or grant child Tasks.
// Enqueue verifies immutable committed source and deduplicates the full tuple,
// returning clone-isolated records. Claim obtains fresh extraction authority.
// Begin atomically persists AttemptID + Extracting BEFORE allowing any paid call;
// started=false on duplicate, including uncertain Extracting/Held. A lost Begin
// acknowledgement must NOT allow a call. There is exactly one attempt per source.
// Transition is revision+lease/fence CAS; Prepared decision is immutable. Recovery
// reclaims fresh authority and retries only stored decisions. FilesReady requires
// all expected file digest CAS checks AND exact readback of staged durable bytes;
// Committed atomically publishes the scoped head/receipt after rechecking authority.
// Recall is a bounded, read-only view of SQL-committed advisory evidence. Snapshot
// callbacks are trusted composition wiring, never model supplied, and must not
// open another store transaction: they run inside the publication root lock.
const (
	BotKnowledgeRecallMaxFiles = 64
	// SnapshotBytes bounds content only, matching the learned-tree capacity.
	BotKnowledgeRecallMaxSnapshotBytes = 1024 * 1024
	// EnvelopeBytes additionally permits bounded path (240) and SHA-256 (64) bytes.
	BotKnowledgeRecallMaxEnvelopeBytes = BotKnowledgeRecallMaxSnapshotBytes + BotKnowledgeRecallMaxFiles*(240+64)
	BotKnowledgeRecallMaxIndexBytes    = 8 * 1024
	BotKnowledgeRecallMaxHotBytes      = 32 * 1024
	BotKnowledgeRecallMaxGetBytes      = 16 * 1024
)

var ErrBotKnowledgeRecallInconsistent = errors.New("bot knowledge recall inconsistent")
var ErrBotKnowledgeRecallTooLarge = errors.New("bot knowledge recall too large")

type BotKnowledgeRecallSnapshot func(context.Context) ([]BotKnowledgeFileSummary, error)

type BotKnowledgeRecallStore interface {
	ReadCommittedBotKnowledge(context.Context, BotID, BotKnowledgeRecallSnapshot) (BotKnowledgeRecallProjection, error)
}

type BotKnowledgeRecallFile struct {
	Path         string                       `json:"path"`
	Digest       string                       `json:"digest"`
	ExtractionID uuid.UUID                    `json:"extraction_id"`
	Revision     int64                        `json:"revision"` // SQL file-head revision, not journal revision.
	Source       BotKnowledgeExtractionSource `json:"source"`
	Content      string                       `json:"content"`
}

type BotKnowledgeRecallProjection struct {
	Files        []BotKnowledgeRecallFile `json:"files"`
	Index        string                   `json:"index"`
	HotContext   string                   `json:"hot_context"`
	IndexOmitted int                      `json:"index_omitted"`
	HotOmitted   int                      `json:"hot_omitted"`
}

// NewBotKnowledgeRecallProjection bounds presentation without truncating any
// selected object. Files must already have been verified against committed SQL.
func NewBotKnowledgeRecallProjection(files []BotKnowledgeRecallFile) (BotKnowledgeRecallProjection, error) {
	out := BotKnowledgeRecallProjection{}
	if len(files) > BotKnowledgeRecallMaxFiles {
		return out, ErrBotKnowledgeRecallTooLarge
	}
	files = append([]BotKnowledgeRecallFile{}, files...)
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	total, contentBytes := 0, 0
	for i, f := range files {
		if !knowledgePath(f.Path) || f.ExtractionID == uuid.Nil || f.Revision < 1 || f.Source.Validate() != nil || !utf8.ValidString(f.Content) || strings.TrimSpace(f.Content) == "" || (i > 0 && files[i-1].Path == f.Path) {
			return out, ErrBotKnowledgeRecallInconsistent
		}
		for _, segment := range strings.Split(f.Path, "/") {
			if strings.HasPrefix(segment, ".") {
				return out, ErrBotKnowledgeRecallInconsistent
			}
		}
		h := sha256.Sum256([]byte(f.Content))
		if f.Digest != hex.EncodeToString(h[:]) {
			return out, ErrBotKnowledgeRecallInconsistent
		}
		contentBytes += len(f.Content)
		total += len(f.Path) + len(f.Digest) + len(f.Content)
		if contentBytes > BotKnowledgeRecallMaxSnapshotBytes || total > BotKnowledgeRecallMaxEnvelopeBytes {
			return out, ErrBotKnowledgeRecallTooLarge
		}
		line := f.Path + " sha256=" + f.Digest + "\n"
		if len(out.Index)+len(line) <= BotKnowledgeRecallMaxIndexBytes {
			out.Index += line
		} else {
			out.IndexOmitted++
		}
		if strings.HasPrefix(f.Path, "preferences/") || strings.HasPrefix(f.Path, "knowledge/") {
			entry := "\n[Advisory evidence: " + f.Path + "]\n" + f.Content + "\n"
			if len(out.HotContext)+len(entry) <= BotKnowledgeRecallMaxHotBytes {
				out.HotContext += entry
			} else {
				out.HotOmitted++
			}
		}
	}
	out.Files = files
	return out, nil
}

// Get requires an exact pinned head digest. Oversized objects are rejected, not
// returned as apparently complete partial text. No filesystem paths are resolved.
func (p BotKnowledgeRecallProjection) Get(path, digest string) (BotKnowledgeRecallFile, error) {
	for _, f := range p.Files {
		if f.Path == path && f.Digest == digest {
			if len(f.Content) > BotKnowledgeRecallMaxGetBytes {
				return BotKnowledgeRecallFile{}, ErrBotKnowledgeRecallTooLarge
			}
			return f, nil
		}
	}
	return BotKnowledgeRecallFile{}, ErrBotNotFound
}

// BotKnowledgeRecallCursor binds a continuation to one authorized committed presentation.
// RuneOffset counts Unicode code points, never bytes within a UTF-8 sequence.
type BotKnowledgeRecallCursor struct {
	Version            int    `json:"version"`
	Path               string `json:"path"`
	Digest             string `json:"digest"`
	ExtractionID       string `json:"extraction_id"`
	Revision           int64  `json:"revision"`
	SourceDigest       string `json:"source_digest"`
	PresentationDigest string `json:"presentation_digest"`
	RuneOffset         int    `json:"rune_offset"`
}
type BotKnowledgeRecallPage struct {
	BotKnowledgeRecallFile
	PresentationDigest string                    `json:"presentation_digest"`
	Complete           bool                      `json:"complete"`
	Next               *BotKnowledgeRecallCursor `json:"next,omitempty"`
}

var ErrBotKnowledgeRecallCursor = errors.New("bot knowledge recall invalid or changed cursor")

// GetPage transforms the ENTIRE verified object before selecting a page. The
// transform must redact and escape before paging, so secrets cannot straddle pages.
// Size is measured on the final tool envelope, including JSON escaping and cursor.
func (p BotKnowledgeRecallProjection) GetPage(path, digest string, cursor *BotKnowledgeRecallCursor, present func(string) string) (BotKnowledgeRecallPage, error) {
	for _, f := range p.Files {
		if f.Path != path || f.Digest != digest {
			continue
		}
		text := f.Content
		if present != nil {
			text = present(text)
		}
		sum := sha256.Sum256([]byte(text))
		pd := hex.EncodeToString(sum[:])
		source := BotKnowledgeDigest(f.Source)
		start := 0
		runes := []rune(text)
		if cursor != nil {
			if cursor.Version != 1 || cursor.Path != path || cursor.Digest != digest || cursor.ExtractionID != f.ExtractionID.String() || cursor.Revision != f.Revision || cursor.SourceDigest != source || cursor.PresentationDigest != pd || cursor.RuneOffset < 0 || cursor.RuneOffset >= len(runes) {
				return BotKnowledgeRecallPage{}, ErrBotKnowledgeRecallCursor
			}
			start = cursor.RuneOffset
		}
		candidate := func(end int) BotKnowledgeRecallPage {
			page := BotKnowledgeRecallPage{BotKnowledgeRecallFile: f, PresentationDigest: pd, Complete: end == len(runes)}
			page.Content = string(runes[start:end])
			if !page.Complete {
				page.Next = &BotKnowledgeRecallCursor{Version: 1, Path: path, Digest: digest, ExtractionID: f.ExtractionID.String(), Revision: f.Revision, SourceDigest: source, PresentationDigest: pd, RuneOffset: end}
			}
			return page
		}
		fits := func(page BotKnowledgeRecallPage) bool {
			raw, err := json.Marshal(map[string]any{"status": "ok", "advisory": true, "result": page})
			return err == nil && len(raw) <= BotKnowledgeRecallMaxGetBytes
		}
		if page := candidate(len(runes)); fits(page) {
			return page, nil
		}
		low, high := start, len(runes)-1
		for low < high {
			mid := (low + high + 1) / 2
			if fits(candidate(mid)) {
				low = mid
			} else {
				high = mid - 1
			}
		}
		if low == start {
			return BotKnowledgeRecallPage{}, ErrBotKnowledgeRecallTooLarge
		}
		return candidate(low), nil
	}
	if cursor != nil {
		return BotKnowledgeRecallPage{}, ErrBotKnowledgeRecallCursor
	}
	return BotKnowledgeRecallPage{}, ErrBotNotFound
}

// ValidatePreparedInput permits only refreshed prior-file context. Issuer evidence
// and transcript provenance remain byte-for-byte bound to the original input.
func (r BotKnowledgeExtraction) ValidatePreparedInput() error {
	if r.PreparedInput == nil {
		if r.PreparedInputDigest != "" {
			return ErrBotInvalid
		}
		return nil
	}
	p := r.PreparedInput.Clone()
	if p.Validate() != nil || BotKnowledgeDigest(p) != r.PreparedInputDigest {
		return ErrBotInvalid
	}
	o := r.Input.Clone()
	p.PriorFiles, o.PriorFiles = nil, nil
	if (p.Selection == nil) != (o.Selection == nil) {
		return ErrBotInvalid
	}
	if p.Selection != nil {
		p.Selection.PriorFiles = BotKnowledgePriorFileSelection{}
		o.Selection.PriorFiles = BotKnowledgePriorFileSelection{}
	}
	if BotKnowledgeDigest(p) != BotKnowledgeDigest(o) {
		return ErrBotInvalid
	}
	return nil
}

// BotKnowledgeExtractionPreparationStore is optional; preparation is a one-time
// lease/revision-fenced snapshot before a paid attempt can be reserved.
type BotKnowledgeExtractionPreparationStore interface {
	PrepareBotKnowledgeExtraction(context.Context, BotKnowledgeExtractionLease, int64, BotKnowledgeExtractionInput) (*BotKnowledgeExtraction, error)
}

// Source run success is NOT extraction completion. Expired Extracting is Held,
// never Pending. No-change is a durable, explicit terminal decision.
type BotKnowledgeExtractionStore interface {
	EnqueueBotKnowledgeExtraction(context.Context, BotKnowledgeExtractionInput) (*BotKnowledgeExtraction, error)
	ReadBotKnowledgeExtraction(context.Context, BotKnowledgeExtractionSource) (*BotKnowledgeExtraction, error)
	ClaimBotKnowledgeExtraction(context.Context, BotKnowledgeExtractionSource, string, time.Duration) (BotKnowledgeExtractionLease, error)
	BeginBotKnowledgeExtraction(context.Context, BotKnowledgeExtractionLease, int64) (record *BotKnowledgeExtraction, started bool, err error)
	TransitionBotKnowledgeExtraction(context.Context, BotKnowledgeExtractionTransition) (*BotKnowledgeExtraction, error)
}
