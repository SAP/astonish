package store

import (
	"context"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// BotCleanupKind separates cancelling physical run workers from retiring a home.
// Releasing a run teardown barrier never authorizes retention purge.
type BotCleanupKind string

const (
	BotCleanupRunTeardown BotCleanupKind = "run_teardown"
	BotCleanupHome        BotCleanupKind = "home"
	// BotCleanupScope is required on an internal service principal, not an owner JWT.
	BotCleanupScope = "bots:cleanup"
)

// BotCleanupRequest identifies precisely what the runtime verified. Fence is the
// current bot fence AFTER lifecycle cancellation; RunFence is the old worker's
// lease fence. Run teardown may have no Home because title clarification and
// other pre-provisioning turns still own a physical run session. When present,
// Home must match the entire opaque binding. Home cleanup always requires it.
// This is an internal capability contract, not a public HTTP request body.
type BotCleanupRequest struct {
	Kind             BotCleanupKind
	BotID            BotID
	ExpectedRevision int64
	Fence            int64
	Home             BotHomeBinding
	RunID            RunID
	RunFence         int64
}

// BotRunTeardownConfirmation binds physical proof to an interrupted session,
// independently of the mutable Bot root. It cannot release a root barrier.
type BotRunTeardownConfirmation struct {
	BotID     BotID
	RunID     RunID
	SessionID RunID
	RunFence  int64
}
type BotRunTeardownConfirmationStore interface {
	ConfirmBotRunTeardown(context.Context, BotRunTeardownConfirmation) error
}
type BotRunTeardownVerifier func(context.Context, BotRunTeardownConfirmation) error
type botRunTeardownVerifierKey struct{}

func WithBotRunTeardownVerifier(ctx context.Context, verify BotRunTeardownVerifier) context.Context {
	return context.WithValue(ctx, botRunTeardownVerifierKey{}, verify)
}
func BotRunTeardownVerifierFromContext(ctx context.Context) (BotRunTeardownVerifier, bool) {
	if ctx == nil {
		return nil, false
	}
	v, ok := ctx.Value(botRunTeardownVerifierKey{}).(BotRunTeardownVerifier)
	return v, ok && v != nil
}

// BotExecutorState is private durable attempt coordination, never a public DTO.
type BotExecutorState string

const (
	BotExecutorReserved  BotExecutorState = "reserved"
	BotExecutorSubmitted BotExecutorState = "submitted"
	BotExecutorBound     BotExecutorState = "bound"
	BotExecutorRevoking  BotExecutorState = "revoking"
	// Quiesced continues to require verified physical destruction.
	BotExecutorQuiesced BotExecutorState = "quiesced"
	// Released is a distinct warm-release contract, not accepted by v1 codecs.
	// Adding this constant does not enable release in existing stores/backends.
	BotExecutorReleased     BotExecutorState = "released"
	BotExecutorWithdrawn    BotExecutorState = "withdrawn"
	BotExecutorRestoredHeld BotExecutorState = "restored_held"
)

type BotExecutorHomeScope struct{ OrgID, TeamID, UserID, BotID string }
type BotExecutorReservation struct {
	BotID              BotID
	RunID              RunID
	Fence              int64
	WorkerID           string
	Home               BotHomeBinding
	Generation         uuid.UUID
	CanonicalSessionID string
	HomeScope          BotExecutorHomeScope
}
type BotExecutorIdentity struct {
	Reservation                                                     BotExecutorReservation
	Backend, DeploymentLocator, ResourceName, ResourceID, Namespace string
}
type BotExecutorControl struct {
	Reservation BotExecutorReservation
	Identity    *BotExecutorIdentity
	State       BotExecutorState
}

// The caller holds its backend lifecycle lock before entering the SQL fence.
// Submitted commits before backend work; ambiguous work cannot be resubmitted.
// The callback runs under the root SQL writer fence and must not reenter the
// store; it creates/starts the exact object and returns its immutable identity.
// Revocation requires prior lease exclusion (root fence > attempt fence). It
// commits before callers join preparation/exec or delete the immutable object.
// Confirmation requires a trusted cleanup service context and an exact-object
// verifier installed with WithBotExecutorQuiescenceVerifier. RestoredHeld source
// identities confer no deletion authority and cannot be revoked or confirmed.
type BotRunExecutorStore interface {
	ReserveBotRunExecutor(context.Context, BotLease, BotHomeBinding) (*BotExecutorReservation, error)
	WithBotRunExecutorCommit(context.Context, BotExecutorReservation, func() (*BotExecutorIdentity, error)) (*BotExecutorIdentity, error)
	GetBotRunExecutor(context.Context, BotID, RunID, int64) (*BotExecutorControl, error)
	BeginBotRunExecutorRevocation(context.Context, BotID, RunID, int64) (*BotExecutorControl, error)
	ConfirmBotRunExecutorQuiesced(context.Context, BotExecutorIdentity) error
}
type BotExecutorQuiescenceVerifier func(context.Context, BotExecutorIdentity) error
type botExecutorQuiescenceKey struct{}

func WithBotExecutorQuiescenceVerifier(ctx context.Context, verify BotExecutorQuiescenceVerifier) context.Context {
	return context.WithValue(ctx, botExecutorQuiescenceKey{}, verify)
}
func BotExecutorQuiescenceVerifierFromContext(ctx context.Context) (BotExecutorQuiescenceVerifier, bool) {
	if ctx == nil {
		return nil, false
	}
	v, ok := ctx.Value(botExecutorQuiescenceKey{}).(BotExecutorQuiescenceVerifier)
	return v, ok && v != nil
}

// BotExecutorOwnership is independent of the attempt reservation. It describes
// owner-scoped physical compute; it is not a deletion or admission capability.
// It deliberately contains no sandbox types to keep store dependencies acyclic.
type BotExecutorOwnership struct {
	BotID             BotID
	OrgID             string
	Scope             BotScope
	OwnerID           string
	Backend           string
	DeploymentLocator string
	ResourceName      string
	ResourceID        string // immutable container ID or pod UID, never only a name
	Namespace         string
	RecipeDigest      string
	Incarnation       uuid.UUID
}

func (o BotExecutorOwnership) Validate() error {
	if o.BotID == uuid.Nil || o.Incarnation == uuid.Nil || !ValidFileStorageIdentity(o.OrgID) || !ValidFileStorageIdentity(o.OwnerID) {
		return ErrBotInvalid
	}
	if o.Scope != BotScopePersonal && o.Scope != BotScopeTeam {
		return ErrBotInvalid
	}
	if o.Backend != "docker" && o.Backend != "k8s" {
		return ErrBotUnsupported
	}
	for _, s := range []string{o.DeploymentLocator, o.ResourceName, o.ResourceID} {
		if s == "" || len(s) > 1024 || strings.TrimSpace(s) != s || strings.ContainsAny(s, "\x00\r\n") {
			return ErrBotInvalid
		}
	}
	if o.Backend == "k8s" && !ValidFileStorageIdentity(o.Namespace) {
		return ErrBotInvalid
	}
	if o.Backend == "docker" && o.Namespace != "" {
		return ErrBotInvalid
	}
	d, err := hex.DecodeString(o.RecipeDigest)
	if err != nil || len(d) != 32 || hex.EncodeToString(d) != o.RecipeDigest {
		return ErrBotInvalid
	}
	return nil
}

// BotExecutorSubmissionIntent describes precreation, never deletion authority.
type BotExecutorSubmissionIntent struct {
	BotID             BotID
	OrgID             string
	Scope             BotScope
	OwnerID           string
	Backend           string
	DeploymentLocator string
	ResourceName      string
	Namespace         string
	RecipeDigest      string
	Incarnation       uuid.UUID
}

func (i BotExecutorSubmissionIntent) ownership(resourceID string) BotExecutorOwnership {
	return BotExecutorOwnership{BotID: i.BotID, OrgID: i.OrgID, Scope: i.Scope, OwnerID: i.OwnerID, Backend: i.Backend, DeploymentLocator: i.DeploymentLocator, ResourceName: i.ResourceName, ResourceID: resourceID, Namespace: i.Namespace, RecipeDigest: i.RecipeDigest, Incarnation: i.Incarnation}
}
func (i BotExecutorSubmissionIntent) Validate() error {
	// Placeholder is confined to validation, never persisted as ownership.
	return i.ownership("intent-validation-only").Validate()
}
func (i BotExecutorSubmissionIntent) Bind(identity BotExecutorIdentity) (BotExecutorOwnership, error) {
	o := i.ownership(identity.ResourceID)
	if o.Validate() != nil || identity.Backend != i.Backend || identity.DeploymentLocator != i.DeploymentLocator || identity.ResourceName != i.ResourceName || identity.Namespace != i.Namespace || identity.Reservation.BotID != i.BotID {
		return BotExecutorOwnership{}, ErrBotInvalid
	}
	return o, nil
}

// BotExecutorSubmissionAbsenceVerifier proves, under the backend lifecycle lock
// that serializes submission, that no object for this exact intent/reservation
// exists. It never deletes by name; it may only observe absence.
type BotExecutorSubmissionAbsenceVerifier func(context.Context, BotExecutorReservation, BotExecutorSubmissionIntent) error
type botExecutorSubmissionAbsenceKey struct{}

func WithBotExecutorSubmissionAbsenceVerifier(ctx context.Context, verify BotExecutorSubmissionAbsenceVerifier) context.Context {
	return context.WithValue(ctx, botExecutorSubmissionAbsenceKey{}, verify)
}
func BotExecutorSubmissionAbsenceVerifierFromContext(ctx context.Context) (BotExecutorSubmissionAbsenceVerifier, bool) {
	if ctx == nil {
		return nil, false
	}
	v, ok := ctx.Value(botExecutorSubmissionAbsenceKey{}).(BotExecutorSubmissionAbsenceVerifier)
	return v, ok && v != nil
}

// BotExecutorSubmissionAbsenceStore settles an excluded, identityless Revoking
// submission as Withdrawn only after the trusted verifier proves absence.
// Unproven uncertainty stays fenced; this never grants adoption or deletion.
type BotExecutorSubmissionAbsenceStore interface {
	ConfirmBotRunExecutorSubmissionAbsent(context.Context, BotExecutorReservation) error
}

// Admission carries persisted run authority; it cannot identify an object by name.
type BotExecutorAdmission struct {
	Reservation     BotExecutorReservation
	Epoch           uint64
	OperationID     uuid.UUID
	Intent          BotExecutorSubmissionIntent
	PreviousRelease *BotExecutorReleaseProof
}

// Optional bootstrap seam. Callback runs under the SQL fence; do not reenter store.
type BotExecutorAdmissionStore interface {
	WithBotRunExecutorAdmissionCommit(context.Context, BotExecutorReservation, BotExecutorSubmissionIntent, func(BotExecutorAdmission) (*BotExecutorIdentity, error)) (*BotExecutorIdentity, error)
	GetBotRunExecutorAdmission(context.Context, BotID, RunID, int64) (*BotExecutorAdmission, error)
}

// BotExecutorReleaseProof binds an exact physical owner to one excluded run.
// Data alone is not evidence. The verifier must independently prove admission is
// sealed, host operations joined, backend-enforced descendants terminated, all
// effects known and settled, and authority withdrawn. Unknown transport or
// containment requires exact destruction, never a synthesized release receipt.
type BotExecutorReleaseProof struct {
	Ownership  BotExecutorOwnership
	RunID      RunID
	RunFence   int64
	Epoch      uint64
	Generation uuid.UUID
}

func (p BotExecutorReleaseProof) Validate() error {
	if err := p.Ownership.Validate(); err != nil {
		return err
	}
	if p.RunID == uuid.Nil || p.RunFence < 1 || p.Epoch == 0 || p.Generation == uuid.Nil {
		return ErrBotInvalid
	}
	return nil
}

// Optional and intentionally not implemented by current v1 executor stores.
// Implementations require cleanup-service authorization, exact durable ownership
// and run-fence CAS checks before and after trusted verification. Released cannot
// settle a physical-destruction confirmation or authorize retained-file purge.
type BotRunExecutorReleaseStore interface {
	ConfirmBotRunExecutorReleased(context.Context, BotExecutorReleaseProof) error
}

type BotExecutorReleaseVerifier func(context.Context, BotExecutorReleaseProof) error
type botExecutorReleaseKey struct{}

// Only trusted runtime composition may install this callback, never HTTP/model
// input. It verifies completed work and must not initiate or replay operations.
func WithBotExecutorReleaseVerifier(ctx context.Context, verify BotExecutorReleaseVerifier) context.Context {
	return context.WithValue(ctx, botExecutorReleaseKey{}, verify)
}
func BotExecutorReleaseVerifierFromContext(ctx context.Context) (BotExecutorReleaseVerifier, bool) {
	if ctx == nil {
		return nil, false
	}
	v, ok := ctx.Value(botExecutorReleaseKey{}).(BotExecutorReleaseVerifier)
	return v, ok && v != nil
}

// VerifyBotExecutorRelease does not record release or grant admission. Absent
// verifier fails closed even for structurally valid, caller-supplied proof.
func VerifyBotExecutorRelease(ctx context.Context, proof BotExecutorReleaseProof) error {
	if err := proof.Validate(); err != nil {
		return err
	}
	verify, ok := BotExecutorReleaseVerifierFromContext(ctx)
	if !ok {
		return ErrBotForbidden
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := verify(ctx, proof); err != nil {
		return fmt.Errorf("verify bot executor release: %w", err)
	}
	return nil
}

// BotCleanupStore is optional; public BotStore implementations need not support
// runtime cleanup. ConfirmCleanup records an attestation; it performs no physical
// deletion and makes no independent claim that a sandbox or home was deleted.
type BotCleanupStore interface {
	ConfirmCleanup(context.Context, BotCleanupRequest) error
}

// BotCleanupVerifier must be installed only by trusted runtime composition, never
// from request data. Returning nil attests that ALL workers and descendants for
// the exact bot/fence are stopped; for home cleanup it additionally attests that
// the exact retained home has been retired. It must verify completed work, not
// initiate deletion: it runs outside the database transaction and a racing
// lifecycle change can invalidate its receipt. Implementations must fence their
// own physical operations independently. A missing callback fails closed.
type BotCleanupVerifier func(context.Context, BotCleanupRequest) error

type botCleanupVerifierKey struct{}

func WithBotCleanupVerifier(ctx context.Context, verify BotCleanupVerifier) context.Context {
	return context.WithValue(ctx, botCleanupVerifierKey{}, verify)
}

func BotCleanupVerifierFromContext(ctx context.Context) (BotCleanupVerifier, bool) {
	if ctx == nil {
		return nil, false
	}
	verify, ok := ctx.Value(botCleanupVerifierKey{}).(BotCleanupVerifier)
	return verify, ok && verify != nil
}
