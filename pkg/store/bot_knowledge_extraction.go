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
	ID                  uuid.UUID                       `json:"id"`
	Input               BotKnowledgeExtractionInput     `json:"input"`
	PreparedInput       *BotKnowledgeExtractionInput    `json:"prepared_input,omitempty"`
	PreparedInputDigest string                          `json:"prepared_input_digest,omitempty"`
	State               BotKnowledgeExtractionState     `json:"state"`
	Revision            int64                           `json:"revision"`
	AttemptID           uuid.UUID                       `json:"attempt_id"`
	Decision            *BotKnowledgeExtractionDecision `json:"decision,omitempty"`
	DecisionDigest      string                          `json:"decision_digest,omitempty"`
	HoldReason          string                          `json:"hold_reason,omitempty"`
}

func (r BotKnowledgeExtraction) Clone() BotKnowledgeExtraction {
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
	BotKnowledgeRecallMaxFiles         = 64
	BotKnowledgeRecallMaxSnapshotBytes = 1024 * 1024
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
	total := 0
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
		total += len(f.Path) + len(f.Digest) + len(f.Content)
		if total > BotKnowledgeRecallMaxSnapshotBytes {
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
