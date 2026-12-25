package agentteam

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SAP/astonish/pkg/process"
)

// Recovery of runs whose driver died.
//
// A run whose driver's process stopped (a deploy, a crash, kill -9) still
// reads as running, but its lease expires. A sweep on every API-serving
// process finds such runs and continues each as its owner. Recovery is
// exact and bounded (process.Run.Recover): submitted reports are applied,
// cut-off handoffs re-run at most process.MaxRecoveries times, a cut-off
// Orchestrator turn is repeated with the same inputs.

// RecoverOutcome is what one recovery attempt did.
type RecoverOutcome string

const (
	RecoverRecovered RecoverOutcome = "recovered"
	RecoverSkipped   RecoverOutcome = "skipped"
	RecoverLeased    RecoverOutcome = "leased"
	RecoverRevoked   RecoverOutcome = "revoked"
	RecoverFailed    RecoverOutcome = "failed"
	// RecoverBusy: this process is already preparing as many recovered runs
	// as it allows; the run is left for the next sweep.
	RecoverBusy RecoverOutcome = "busy"
)

// Recoverable reports whether a run is taken over by recovery: only a
// running run (including one with a delivery requested); paused, waiting
// and closed runs never are.
func Recoverable(run *process.Run) bool { return run != nil && run.Status == process.RunRunning }

// Slots bounds how many recoveries prepare at once in a process. The sweep
// takes a run's lease only when a slot is free.
type Slots chan struct{}

// NewSlots returns a semaphore of n slots.
func NewSlots(n int) Slots { return make(Slots, n) }

// TryAcquire takes a slot without waiting.
func (s Slots) TryAcquire() bool {
	select {
	case s <- struct{}{}:
		return true
	default:
		return false
	}
}

// Release frees a slot.
func (s Slots) Release() { <-s }

// HoldLease renews owner's lease on a run (preparation can outlast the TTL)
// until stop is called, ctx ends or shutdown begins. The returned context is
// cancelled as soon as the lease is lost: another process took it, or
// renewals kept failing until it would have expired. stop is idempotent and
// must always be called.
func HoldLease(ctx context.Context, s RunStore, mainID, owner string, ttl, renew time.Duration, shutdown context.Context) (lost context.Context, stop func()) {
	lostCtx, markLost := context.WithCancel(context.Background())
	done := make(chan struct{})
	var once sync.Once
	stop = func() { once.Do(func() { close(done) }) }
	if shutdown == nil {
		shutdown = context.Background()
	}
	go func() {
		t := time.NewTicker(renew)
		defer t.Stop()
		validUntil := time.Now().Add(ttl)
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-shutdown.Done():
				return
			case <-t.C:
				now := time.Now()
				err := s.AcquireLease(ctx, mainID, owner, now.Add(ttl))
				switch {
				case err == nil:
					validUntil = now.Add(ttl)
				case errors.Is(err, ErrLeased) || !now.Before(validUntil):
					slog.Warn("agent team recover: lease lost while preparing", "session", mainID, "error", err)
					markLost()
					return
				}
			}
		}
	}()
	return lostCtx, stop
}

// RefuseRecovery interrupts a run the server must not continue, under the
// run's lease, so it never races a process that has just taken it over.
func RefuseRecovery(ctx context.Context, s RunStore, mainID, owner string, ttl time.Duration, reason string) RecoverOutcome {
	ctx = context.WithoutCancel(ctx)
	if err := s.AcquireLease(ctx, mainID, owner, time.Now().Add(ttl)); err != nil {
		if errors.Is(err, ErrLeased) {
			return RecoverLeased
		}
		return RecoverFailed
	}
	defer func() { _ = s.ReleaseLease(ctx, mainID, owner) }()
	slog.Warn("agent team recover: refused", "session", mainID, "reason", reason)
	if err := MarkInterrupted(ctx, s, mainID, reason); err != nil {
		return RecoverFailed
	}
	return RecoverRevoked
}

// MarkInterrupted stops a running run with a reason the user sees.
func MarkInterrupted(ctx context.Context, s RunStore, mainID, reason string) error {
	_, err := Update(ctx, s, mainID, func(run *process.Run) (bool, error) {
		return run.Interrupt(reason) == nil, nil
	})
	return err
}

// ApplyRecover applies process.Run.Recover to a running run.
func ApplyRecover(ctx context.Context, s RunStore, mainID string) (process.RecoverReport, error) {
	var report process.RecoverReport
	_, err := Update(ctx, s, mainID, func(run *process.Run) (bool, error) {
		if run.Status != process.RunRunning {
			return false, nil
		}
		report = run.Recover(time.Now())
		return report.Any(), nil
	})
	return report, err
}

// SweepJitter is a random delay in [0, interval/2).
func SweepJitter(interval time.Duration) time.Duration {
	if interval < 2 {
		return 0
	}
	return time.Duration(rand.Int64N(int64(interval / 2))) // #nosec G404 -- scheduling jitter, not security
}

// RunSweep calls tick after a startup delay (min(5s, interval) plus a
// random offset, so processes started together do not sweep in lockstep)
// and then every interval until ctx ends. Ticks never overlap; a panic in a
// tick is contained.
func RunSweep(ctx context.Context, interval time.Duration, tick func(context.Context)) {
	if interval <= 0 || tick == nil {
		return
	}
	var busy atomic.Bool
	run := func() {
		if !busy.CompareAndSwap(false, true) {
			return
		}
		defer busy.Store(false)
		defer func() {
			if p := recover(); p != nil {
				slog.Error("agent team recover: sweep panic", "panic", p)
			}
		}()
		tick(ctx)
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(min(5*time.Second, interval) + SweepJitter(interval)):
	}
	run()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			run()
		}
	}
}
