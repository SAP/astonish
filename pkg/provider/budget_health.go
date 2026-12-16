package provider

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/SAP/astonish/pkg/execution"
)

// CheckGenerationBudget checks liveness of an admitted generation without asking
// for capacity to admit another operation. Budgets without the optional contract
// retain their existing fail-closed Check behavior. This never grants admission.
func CheckGenerationBudget(ctx context.Context, budget execution.RunBudget) error {
	if inFlight, ok := budget.(interface{ CheckInFlight(context.Context) error }); ok {
		return inFlight.CheckInFlight(ctx)
	}
	return budget.Check(ctx)
}

// NonStreamingIdleFloor bounds silence for single-response generations. A
// non-streaming provider call sends no bytes until the whole answer is ready,
// so silence there is normal work, not a stall: a long draft can exceed the
// streaming idle window while the provider is healthy. Authority and budget
// checks still run on the policy cadence and can cancel at any time.
const NonStreamingIdleFloor = 15 * time.Minute

var nonStreamingIdleFloor atomic.Int64

func init() { nonStreamingIdleFloor.Store(int64(NonStreamingIdleFloor)) }

// SetNonStreamingIdleFloorForTest lets process-isolated acceptance journeys
// exercise the real stall path without a 15-minute wait. Production never
// calls it. The returned function restores the previous floor.
func SetNonStreamingIdleFloorForTest(d time.Duration) func() {
	previous := nonStreamingIdleFloor.Swap(int64(d))
	return func() { nonStreamingIdleFloor.Store(previous) }
}

// GenerationIdleTimeout is the silence limit for one generation. Streaming
// calls use the policy window; single-response calls use at least the floor.
func GenerationIdleTimeout(p *execution.BotGenerationHealthPolicy, stream bool) time.Duration {
	if p == nil {
		return 0
	}
	idle := time.Duration(p.IdleTimeoutSeconds) * time.Second
	if floor := time.Duration(nonStreamingIdleFloor.Load()); !stream && idle > 0 && idle < floor {
		return floor
	}
	return idle
}

type generationHealthCheckKey struct{}

// WithGenerationHealthCheck installs a trusted request-local authority recheck.
// It must honor cancellation, must not wait for generation to finish, and must
// not require the dispatch boundary to be idle. The monitor joins it on exit.
// This supplements, never replaces, the supervisor and shared budget checks.
func WithGenerationHealthCheck(ctx context.Context, check func(context.Context) error) context.Context {
	return context.WithValue(ctx, generationHealthCheckKey{}, check)
}
