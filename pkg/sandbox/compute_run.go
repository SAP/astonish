package sandbox

import (
	"context"
	"time"
)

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
