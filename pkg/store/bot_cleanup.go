package store

import (
	"context"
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
	BotExecutorReserved     BotExecutorState = "reserved"
	BotExecutorSubmitted    BotExecutorState = "submitted"
	BotExecutorBound        BotExecutorState = "bound"
	BotExecutorRevoking     BotExecutorState = "revoking"
	BotExecutorQuiesced     BotExecutorState = "quiesced"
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
