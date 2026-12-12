package bot

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

func TestMandateAccountingRetainsExpiryAndRevocation(t *testing.T) {
	for _, name := range []string{"expiry", "revocation"} {
		t.Run(name, func(t *testing.T) {
			mandate, runtime := mandateTestExecution(t)
			accounting, err := RestoreRunAccounting(store.BudgetSpec{}, time.Now(), store.BotUsage{ToolCalls: 1000, RuntimeNanos: int64(24 * time.Hour)})
			if err != nil {
				t.Fatal(err)
			}
			budget := &MandateBudget{SharedRunBudget: accounting, Mandate: mandate}
			if err := budget.ReserveTool(context.Background(), "filter_json"); err != nil {
				t.Fatal(err)
			}
			if name == "expiry" {
				runtime.m.ExpiresAt = time.Now().Add(-time.Second)
			} else {
				runtime.revoked = true
			}
			if budget.ReserveTool(context.Background(), "filter_json") == nil || runtime.tools != 1 {
				t.Fatal("accounting bypassed authority or charged denied dispatch")
			}
		})
	}
}

type refusedAccountingSettlement struct{ store.BotMandateRuntime }

func (r refusedAccountingSettlement) SettleBotMandateModel(context.Context, store.BotMandateRef, uuid.UUID, uuid.UUID, int64) error {
	return store.ErrBotForbidden
}

func TestMandateAccountingRetainsActualUsageAfterRevocation(t *testing.T) {
	mandate, _ := mandateTestExecution(t)
	accounting, err := NewRunAccounting(store.BudgetSpec{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	budget := &MandateBudget{SharedRunBudget: accounting, Mandate: mandate}
	reservation, err := budget.ReserveModel(context.Background(), execution.BudgetReservation{})
	if err != nil {
		t.Fatal(err)
	}
	mandate.Runtime = refusedAccountingSettlement{mandate.Runtime}
	usage := execution.BudgetUsage{InputTokens: 17, OutputTokens: 9}
	if err := budget.SettleModel(context.Background(), reservation.ID, usage); !errors.Is(err, store.ErrBotForbidden) {
		t.Fatal(err)
	}
	if u := accounting.Usage(); u.InputTokens != 17 || u.OutputTokens != 9 {
		t.Fatal("incurred usage erased", u)
	}
}
