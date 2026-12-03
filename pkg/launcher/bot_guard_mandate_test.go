package launcher

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
)

type guardCountingRuntime struct {
	*factoryMandateRuntime
	checks int
}

func (r *guardCountingRuntime) VerifyBotMandate(ctx context.Context, ref execution.BotMandateRef, purpose execution.BotMandatePurpose) (execution.BotMandate, error) {
	r.checks++
	return r.factoryMandateRuntime.VerifyBotMandate(ctx, ref, purpose)
}

func TestBotGuardMandateSingleCheckAndFreshBoundary(t *testing.T) {
	for _, generation := range []bool{false, true} {
		t.Run(map[bool]string{false: "admission", true: "inflight"}[generation], func(t *testing.T) {
			f, r, _ := discoveryMandateFixture(t)
			counted := &guardCountingRuntime{factoryMandateRuntime: r}
			f.req.Mandate.Runtime = counted
			meter, err := bot.NewRunBudget(store.BudgetSpec{MaxRuntimeSeconds: 60}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			f.req.Budget = &bot.MandateBudget{SharedRunBudget: meter, Mandate: f.req.Mandate}
			isolation := 0
			b := &botFactoryBinding{owner: store.WithServices(f.ctx, f.services), req: f.req, verifyIsolation: func(context.Context) error { isolation++; return nil }}
			check := b.check
			if generation {
				check = b.checkDuringGeneration
			}
			if err := check(f.ctx); err != nil {
				t.Fatal(err)
			}
			if counted.checks != 1 || isolation != 1 {
				t.Fatalf("single synchronous guard: verifier=%d isolation=%d, want 1 each", counted.checks, isolation)
			}
			r.revoked = true
			if err := check(f.ctx); !errors.Is(err, store.ErrBotForbidden) {
				t.Fatalf("revoked next boundary: %v", err)
			}
			if counted.checks != 2 || isolation != 1 {
				t.Fatalf("fresh denial: verifier=%d isolation=%d", counted.checks, isolation)
			}
		})
	}
}

// Arbitrary optional-method implementations cannot supply trusted acknowledgement.
type guardPretendBudget struct {
	execution.RunBudget
	checked    *bot.MandateExecution
	proofCalls int
}

func (b *guardPretendBudget) CheckGuard(context.Context, bot.MandateGuardMode) (*bot.MandateExecution, error) {
	b.proofCalls++
	return b.checked, nil
}

func TestBotGuardMandateFallback(t *testing.T) {
	for _, kind := range []string{"generic", "pretend", "wrapped", "mismatch", "custom"} {
		t.Run(kind, func(t *testing.T) {
			f, r, _ := discoveryMandateFixture(t)
			counted := &guardCountingRuntime{factoryMandateRuntime: r}
			f.req.Mandate.Runtime = counted
			meter, err := bot.NewRunBudget(store.BudgetSpec{MaxRuntimeSeconds: 60}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			mb := &bot.MandateBudget{SharedRunBudget: meter, Mandate: f.req.Mandate}
			pretend := &guardPretendBudget{RunBudget: meter, checked: f.req.Mandate}
			switch kind {
			case "generic":
				f.req.Budget = meter
			case "pretend":
				f.req.Budget = pretend
			case "wrapped":
				pretend.RunBudget = mb
				f.req.Budget = pretend
			case "mismatch":
				other := *f.req.Mandate
				mb.Mandate = &other
				f.req.Budget = mb
			case "custom":
				f.req.Budget = mb
			}
			b := &botFactoryBinding{owner: store.WithServices(f.ctx, f.services), req: f.req, verifyIsolation: func(context.Context) error { return nil }}
			check := b.check
			if kind == "custom" {
				check = func(ctx context.Context) error {
					return b.checkWithBudget(ctx, func(context.Context) error { return nil })
				}
			}
			if err := check(f.ctx); err != nil {
				t.Fatal(err)
			}
			want := 1
			if kind == "mismatch" || kind == "wrapped" {
				want = 2
			}
			if counted.checks != want || pretend.proofCalls != 0 {
				t.Fatalf("fallback verifier=%d want=%d untrusted-proof=%d", counted.checks, want, pretend.proofCalls)
			}
			r.revoked = true
			if err := check(f.ctx); !errors.Is(err, store.ErrBotForbidden) {
				t.Fatalf("fallback revocation: %v", err)
			}
			ctx, cancel := context.WithCancel(f.ctx)
			cancel()
			before := counted.checks
			if err := check(ctx); !errors.Is(err, context.Canceled) || counted.checks != before {
				t.Fatalf("cancellation precedence: %v checks=%d", err, counted.checks)
			}
		})
	}
}
