package daemon

import (
	"context"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/store"
	"testing"
	"time"
)

// Auxiliary accounting uses the same detached selected tariff with one meter,
// without wrapping the extraction model in a second BudgetLLM.
func TestBotKnowledgeWorkerRestoresAccounting(t *testing.T) {
	for _, unknown := range []bool{false, true} {
		initial := store.BotUsage{InputTokens: 17, CostMicros: new(int64(10))}
		if unknown {
			initial.CostMicros = nil
		}
		budget, err := bot.RestoreRunAccounting(store.DefaultBotVersion().Budget, time.Now(), initial)
		if err != nil {
			t.Fatal(err)
		}
		selected := &botGenerationModel{price: botDecimalModelPrice("0.000001", "0.000002")}
		price := botModelBudgetOptions(selected, provider.BudgetLLMOptions{}).Price
		estimate, _ := price(3, 4)
		reservation, err := budget.ReserveModel(context.Background(), execution.BudgetReservation{InputTokens: 3, OutputTokens: 4, CostMicros: estimate})
		if err != nil {
			t.Fatal(err)
		}
		if err = budget.SettleModel(context.Background(), reservation.ID, execution.BudgetUsage{InputTokens: 3, OutputTokens: 4, CostMicros: estimate}); err != nil {
			t.Fatal(err)
		}
		got := budget.Usage()
		if got.InputTokens != 20 || got.OutputTokens != 4 || (got.CostMicros == nil) != unknown || got.CostMicros != nil && *got.CostMicros != 21 {
			t.Fatalf("double charged or reset historic cost: %+v", got)
		}
	}
}
