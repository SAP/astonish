package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime"
	"path"
	"strings"
	"time"

	"github.com/google/uuid"
)

const BotArtifactRegistryVersion = 1
const BotArtifactReadyKey = "bot_artifact_ready_v1"
const BotArtifactRegistryKey = "artifact_registry_v1"

type BotArtifactReviewState string

const (
	BotArtifactReviewPending    BotArtifactReviewState = "pending"
	BotArtifactReviewAssessed   BotArtifactReviewState = "assessed"
	BotArtifactReviewFailed     BotArtifactReviewState = "failed"
	BotArtifactReviewUnverified BotArtifactReviewState = "unverified"
)

// Availability is independent of review, work completion and effect certification.
type BotArtifactRecord struct {
	SchemaVersion int `json:"schema_version"`
	BotArtifact
	BotID          BotID                  `json:"bot_id"`
	RunID          uuid.UUID              `json:"run_id"`
	HomeSessionID  uuid.UUID              `json:"home_session_id"`
	Producer       string                 `json:"producer"`
	CallID         string                 `json:"call_id"`
	OutputIndex    int                    `json:"output_index"`
	ReadyAt        time.Time              `json:"ready_at"`
	Sequence       int64                  `json:"sequence"`
	SupersedesID   *uuid.UUID             `json:"supersedes_id,omitempty"`
	ReviewState    BotArtifactReviewState `json:"review_state"`
	ReviewRevision int64                  `json:"review_revision"`
	ReviewSummary  string                 `json:"review_summary,omitempty"`
	ReviewedAt     *time.Time             `json:"reviewed_at,omitempty"`
}

type BotArtifactCommit struct {
	Lease        BotLease
	Artifact     BotArtifact
	Producer     string
	CallID       string
	OutputIndex  int
	SupersedesID *uuid.UUID
}

type BotArtifactReviewUpdate struct {
	BotID            BotID
	ArtifactID       uuid.UUID
	Lease            BotLease
	ExpectedRevision int64
	State            BotArtifactReviewState
	Summary          string
}

type BotArtifactPage struct {
	Artifacts []BotArtifactRecord `json:"artifacts"`
	Next      string              `json:"next,omitempty"`
}

// BotArtifactReady is a public availability projection, never an execution grant.
type BotArtifactReady struct {
	SchemaVersion int                    `json:"schema_version"`
	BotID         BotID                  `json:"bot_id"`
	RunID         uuid.UUID              `json:"run_id"`
	HomeID        uuid.UUID              `json:"home_id"`
	HomeSessionID uuid.UUID              `json:"home_session_id"`
	ArtifactID    uuid.UUID              `json:"artifact_id"`
	EventID       string                 `json:"event_id"`
	Sequence      int64                  `json:"sequence"`
	ReadyAt       time.Time              `json:"ready_at"`
	Artifact      BotArtifact            `json:"artifact"`
	ReviewState   BotArtifactReviewState `json:"review_state"`
}

// Optional: deliberately does not enlarge BotStore or grant child Tasks writes.
type BotArtifactStore interface {
	CommitArtifact(context.Context, BotArtifactCommit) (*BotArtifactRecord, error)
	GetArtifact(context.Context, BotID, uuid.UUID) (*BotArtifactRecord, error)
	ListArtifacts(context.Context, BotID, BotPage) (*BotArtifactPage, error)
	UpdateArtifactReview(context.Context, BotArtifactReviewUpdate) (*BotArtifactRecord, error)
}

type botArtifactReadyNotifierKey struct{}

// BotArtifactReadyNotifier observes only committed availability, never a staged file.
type BotArtifactReadyNotifier func(context.Context, BotArtifactReady)

func WithBotArtifactReadyNotifier(ctx context.Context, notify BotArtifactReadyNotifier) context.Context {
	return context.WithValue(ctx, botArtifactReadyNotifierKey{}, notify)
}
func BotArtifactReadyNotifierFromContext(ctx context.Context) BotArtifactReadyNotifier {
	notify, _ := ctx.Value(botArtifactReadyNotifierKey{}).(BotArtifactReadyNotifier)
	return notify
}

func BotArtifactDedupKey(run uuid.UUID, producer, call string, output int) string {
	raw, _ := json.Marshal([]any{run.String(), producer, call, output})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
func BotArtifactReadyEventID(id uuid.UUID) string { return "bot-artifact-ready:" + id.String() }
func (r BotArtifactRecord) Ready() BotArtifactReady {
	return BotArtifactReady{SchemaVersion: BotArtifactRegistryVersion, BotID: r.BotID, RunID: r.RunID, HomeID: r.HomeID, HomeSessionID: r.HomeSessionID, ArtifactID: r.ID, EventID: BotArtifactReadyEventID(r.ID), Sequence: r.Sequence, ReadyAt: r.ReadyAt, Artifact: r.BotArtifact, ReviewState: r.ReviewState}
}
func validArtifactName(s string, max int) bool {
	return strings.TrimSpace(s) == s && s != "" && len(s) <= max && !strings.ContainsAny(s, "\x00\r\n")
}
func (q BotArtifactCommit) Validate() error {
	a := q.Artifact
	if q.Lease.BotID == uuid.Nil || q.Lease.RunID == uuid.Nil || q.Lease.Fence < 1 || q.Lease.WorkerID == "" || a.ID == uuid.Nil || a.HomeID == uuid.Nil || a.ContentRef == nil || a.ContentRef.Validate() != nil || a.ContentRef.Kind != BotContentArtifact || a.ContentRef.Scope.BotID != q.Lease.BotID || !strings.HasPrefix(a.ContentRef.Key, "content-v1/") || a.SHA256 != a.ContentRef.SHA256 || a.SizeBytes != a.ContentRef.SizeBytes || !validArtifactName(a.Title, 256) || !validArtifactName(q.Producer, 128) || !validArtifactName(q.CallID, 256) || q.OutputIndex < 0 || q.OutputIndex > 1023 || len(a.RelativePath) > 1024 || a.RelativePath == "" || path.IsAbs(a.RelativePath) || path.Clean(a.RelativePath) != a.RelativePath || a.RelativePath == ".." || strings.HasPrefix(a.RelativePath, "../") || strings.ContainsAny(a.RelativePath, "\\\x00\r\n") {
		return ErrBotInvalid
	}
	media, params, err := mime.ParseMediaType(a.MediaType)
	if err != nil || media != a.MediaType || len(params) != 0 || len(a.MediaType) > 128 {
		return ErrBotInvalid
	}
	if q.SupersedesID != nil && (*q.SupersedesID == uuid.Nil || *q.SupersedesID == a.ID) {
		return ErrBotInvalid
	}
	return nil
}
func (r BotArtifactRecord) Validate() error {
	q := BotArtifactCommit{Lease: BotLease{BotID: r.BotID, RunID: r.RunID, Fence: 1, WorkerID: "data-validation"}, Artifact: r.BotArtifact, Producer: r.Producer, CallID: r.CallID, OutputIndex: r.OutputIndex, SupersedesID: r.SupersedesID}
	if r.SchemaVersion != BotArtifactRegistryVersion || q.Validate() != nil || r.HomeSessionID == uuid.Nil || r.ReadyAt.IsZero() || r.Sequence < 1 || r.ReviewRevision < 1 || len(r.ReviewSummary) > 4096 {
		return ErrBotInvalid
	}
	switch r.ReviewState {
	case BotArtifactReviewPending, BotArtifactReviewAssessed, BotArtifactReviewFailed, BotArtifactReviewUnverified:
	default:
		return ErrBotInvalid
	}
	return nil
}
func (r BotArtifactReady) Validate() error {
	if r.SchemaVersion != BotArtifactRegistryVersion || r.BotID == uuid.Nil || r.RunID == uuid.Nil || r.HomeID == uuid.Nil || r.HomeSessionID == uuid.Nil || r.ArtifactID != r.Artifact.ID || r.Artifact.HomeID != r.HomeID || r.EventID != BotArtifactReadyEventID(r.ArtifactID) || r.Sequence < 1 || r.ReadyAt.IsZero() {
		return fmt.Errorf("artifact ready: %w", ErrBotInvalid)
	}
	return (BotArtifactRecord{SchemaVersion: r.SchemaVersion, BotArtifact: r.Artifact, BotID: r.BotID, RunID: r.RunID, HomeSessionID: r.HomeSessionID, Producer: "ready", CallID: r.EventID, ReadyAt: r.ReadyAt, Sequence: r.Sequence, ReviewState: r.ReviewState, ReviewRevision: 1}).Validate()
}
