package bot

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
)

func TestMandateGuardModesAndFailureAcknowledgement(t *testing.T) {
	m, r := mandateTestExecution(t)
	cap := int64(10)
	meter, err := NewRunBudget(store.BudgetSpec{MaxRuntimeSeconds: 60, MaxTokens: &cap}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	b := &MandateBudget{SharedRunBudget: meter, Mandate: m}
	// Reserve via the meter only: CheckGuard must not change reservation semantics.
	if _, err := meter.ReserveModel(context.Background(), execution.BudgetReservation{InputTokens: 5, OutputTokens: 5}); err != nil {
		t.Fatal(err)
	}
	if checked, err := b.CheckGuard(context.Background(), MandateGuardInFlight); err != nil || checked != m {
		t.Fatalf("in-flight full ceiling: %p %v", checked, err)
	}
	if checked, err := b.CheckGuard(context.Background(), MandateGuardAdmission); !errors.Is(err, ErrBudgetExceeded) || checked != nil {
		t.Fatalf("admission at ceiling: %p %v", checked, err)
	}
	// Preserve the historical mandate-before-budget error precedence even though
	// the pure local meter now runs before the last authority observation.
	r.revoked = true
	if checked, err := b.CheckGuard(context.Background(), MandateGuardAdmission); !errors.Is(err, store.ErrBotForbidden) || checked != nil {
		t.Fatalf("authority error precedence: %p %v", checked, err)
	}
	r.revoked = false
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, mode := range []MandateGuardMode{MandateGuardAdmission, MandateGuardInFlight} {
		if checked, err := b.CheckGuard(ctx, mode); !errors.Is(err, context.Canceled) || checked != nil {
			t.Fatalf("canceled check: %p %v", checked, err)
		}
	}
	if checked, err := b.CheckGuard(context.Background(), MandateGuardMode(255)); !errors.Is(err, store.ErrBotInvalid) || checked != nil {
		t.Fatalf("invalid mode: %p %v", checked, err)
	}
}
