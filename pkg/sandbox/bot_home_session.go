package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

// BotHomeSessionPreparer resumes only an already registered normal session.
// Callers must authorize the scoped Bot and call before opening a SQL transaction.
type BotHomeSessionPreparer interface {
	PrepareBotHomeSession(context.Context, *BotHomeBinding, string) error
}

// BotHomeSessionBinder is a trusted composition seam. Binding is metadata-only;
// file access must not acquire compute. It is not execution authority.
type BotHomeSessionBinder interface {
	BindBotHomeSession(*BotHomeBinding, string) error
}

// BotExecutorCommit enters the durable SQL submission fence. Backends acquire
// their canonical lifecycle lock BEFORE invoking it. Errors are ambiguous and
// must never trigger a generic create/recovery fallback.
type BotExecutorCommit = func(func() (*store.BotExecutorIdentity, error)) (*store.BotExecutorIdentity, error)

type BotRunExecutorBackend interface {
	PrepareBotRunExecutor(context.Context, store.BotExecutorReservation, BotExecutorCommit) (*store.BotExecutorIdentity, error)
	RevokeBotRunExecutor(context.Context, store.BotExecutorIdentity) error
	VerifyBotRunExecutor(context.Context, store.BotExecutorIdentity) error
}

// Readiness must check the immutable resource, never recreate it by session name.
type BotRunExecutorReadinessBackend interface {
	WaitBotRunExecutorReady(context.Context, store.BotExecutorIdentity) error
}

type BotRunExecutorPool interface {
	BindBotRunExecutor(string, store.BotExecutorReservation, BotExecutorCommit) error
	ReleaseBotRunExecutor(store.BotExecutorIdentity) error
}

// BotRunExecutorDiscarder disposes exact local metadata only after durable SQL
// withdrawal. It never grants physical destruction authority.
type BotRunExecutorDiscarder interface {
	DiscardBotRunExecutor(store.BotExecutorReservation) error
}

type botExecutorSpecKey struct{}

// WithBotExecutorSessionSpec carries an authorized initial launch recipe only.
// It cannot grant admission: Prepare still has to enter the SQL commit callback.
func WithBotExecutorSessionSpec(ctx context.Context, spec SessionSpec) context.Context {
	return context.WithValue(ctx, botExecutorSpecKey{}, spec)
}
func BotExecutorSessionSpec(ctx context.Context) (SessionSpec, bool) {
	s, ok := ctx.Value(botExecutorSpecKey{}).(SessionSpec)
	return s, ok
}

func BotExecutorHome(r store.BotExecutorReservation) (*BotHomeBinding, error) {
	h := &BotHomeBinding{Backend: BackendKind(r.Home.Backend), Ref: r.Home.StorageKey, Scope: BotHomeScope{OrgID: r.HomeScope.OrgID, TeamID: r.HomeScope.TeamID, UserID: r.HomeScope.UserID, BotID: r.HomeScope.BotID}}
	if r.Generation == uuid.Nil || r.BotID == uuid.Nil || r.RunID == uuid.Nil || r.Fence < 1 || r.WorkerID == "" || r.CanonicalSessionID == "" || r.HomeScope.BotID != r.BotID.String() {
		return nil, fmt.Errorf("sandbox: incomplete executor reservation")
	}
	if err := h.Validate(); err != nil {
		return nil, err
	}
	return h, nil
}

// These labels are stamped from server-owned SQL records, after caller labels.
func BotExecutorLabels(r store.BotExecutorReservation) map[string]string {
	raw, _ := json.Marshal(r)
	return map[string]string{
		"astonish.io/bot-executor-generation":  r.Generation.String(),
		"astonish.io/bot-executor-fence":       strconv.FormatInt(r.Fence, 10),
		"astonish.io/bot-executor-reservation": fmt.Sprintf("%x", sha256.Sum256(raw)),
	}
}

// BotExecutorLabelsKubernetes carries the same SQL-derived identity within the
// Kubernetes 63-character label-value limit. The reservation digest keeps 248
// bits (62 hex characters); it is a correlation label, not an authority check.
func BotExecutorLabelsKubernetes(r store.BotExecutorReservation) map[string]string {
	labels := BotExecutorLabels(r)
	labels["astonish.io/bot-executor-reservation"] = labels["astonish.io/bot-executor-reservation"][:62]
	return labels
}

// ComputeRunBackend is optional: legacy Backend implementations stay unchanged.
// Every destructive operation must compare physical incarnation AND current epoch.
type ComputeRunBackend interface {
	AcquireComputeRun(context.Context, string, SessionSpec, ComputeRunToken, *ComputeRunToken) error
	TerminateComputeRun(context.Context, string, ComputeRunToken) error
	DestroyComputeRun(context.Context, string, ComputeRunToken) error
	StopComputeRun(context.Context, string, ComputeRunToken) error
}

// ComputeRunRevocationVerifier is a separate trusted receipt check. Empty cgroups
// alone cannot prove that credentials or network authority were revoked.
type ComputeRunRevocationVerifier interface {
	VerifyComputeRunRevoked(context.Context, string, ComputeRunToken) error
}
type ComputeRunContextBackend interface {
	ComputeRunContext(context.Context, string, ComputeRunToken) (context.Context, error)
}
type ComputeRunContextBinder interface {
	BindComputeRunContext(context.Context, ComputeRunToken) context.Context
}

// ComputeRunPool is daemon-owned. Acquire before preparation/model waiting;
// Release only after final publication and joining all run workers. Cancellation
// must use CancelRun, never ReleaseRun. GetOrCreate never acquires implicitly.
type ComputeRunPool interface {
	AcquireRun(context.Context, string) (ComputeLease, error)
	ReleaseRun(context.Context, string, ComputeRunToken) error
	CancelRun(context.Context, string, ComputeRunToken) error
	RegisterRunCloser(string, ComputeRunToken, func(context.Context) error) error
	RunContext(context.Context, string, ComputeLease) (context.Context, func(), error)
	Shutdown(context.Context) error
}

// ManagedComputeView is implemented by narrowed pool views (e.g. a Chat
// turn's owner-pinned pool) that front a ComputeRunPool without exposing its
// admission methods. Consumers that must fence dispatch to an admitted run
// (browser launch) treat such views exactly like the managed pool itself.
type ManagedComputeView interface {
	ManagedCompute() bool
}

// IsManagedComputePool reports whether dispatch through pool requires an
// admitted run context (dispatch token).
func IsManagedComputePool(pool any) bool {
	if _, ok := pool.(ComputeRunPool); ok {
		return true
	}
	view, ok := pool.(ManagedComputeView)
	return ok && view.ManagedCompute()
}

// BackendPoolComputeConfig supplies a daemon clock; file access never updates it.
// EvictIdleRuns also permits deterministic watchdog ticks in tests.
type BackendPoolComputeConfig struct {
	IdleTimeout    time.Duration
	CleanupTimeout time.Duration
	Now            func() time.Time
}

// ComputeRunWatchdog is the optional daemon configuration/tick surface.
type ComputeRunWatchdog interface {
	ConfigureComputeLifecycle(BackendPoolComputeConfig) error
	EvictIdleRuns(context.Context) error
}

// BotComputeAdmissionBackend resolves trusted launch metadata without submission.
// AcquireComputeRun owns backend locking and is invoked only inside the SQL fence.
type BotComputeAdmissionBackend interface {
	BotComputeAdmissionSpec(context.Context, store.BotExecutorReservation, SessionSpec) (SessionSpec, store.BotExecutorSubmissionIntent, error)
	BotComputeIdentity(context.Context, store.BotExecutorReservation, ComputeRunToken) (*store.BotExecutorIdentity, error)
}

// BotComputeSubmissionAbsenceVerifier observes, under the same lifecycle lock as
// AcquireComputeRun, that no object for an uncertain submission exists. It must
// never delete; any present, ambiguous or unobservable object is an error.
type BotComputeSubmissionAbsenceVerifier interface {
	VerifyBotComputeSubmissionAbsent(context.Context, store.BotExecutorReservation, store.BotExecutorSubmissionIntent) error
}

// BotComputeAdmissionPool is an explicit durable bridge; legacy reservations cannot
// enter generic managed admission. Binding itself performs no compute I/O.
type BotComputeAdmissionPool interface {
	BindBotComputeAdmission(context.Context, string, store.BotExecutorReservation, store.BotExecutorAdmissionStore) error
	ReleaseBotComputeAdmission(context.Context, store.BotExecutorIdentity, func(context.Context, store.BotExecutorReleaseProof) error) error
}

type BotComputeRunContextPool interface {
	BotComputeRunContext(context.Context, string) (context.Context, func(), error)
}
