package api

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/store"
)

// Parallel tool calls in one Employee turn each run parentPermit. The first
// takes the effect lane for the parent; the rest must see it held instead of
// blocking on the lane until the next boundary (which waits for them).
func TestParentPermitParallelCallsShareHeldLane(t *testing.T) {
	budget, err := bot.NewRunAccounting(store.BudgetSpec{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	s := &botEmployeeChatService{req: bot.RunRequest{Budget: budget}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for round := 0; round < 50; round++ {
		var wg sync.WaitGroup
		errs := make(chan error, 8)
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() { defer wg.Done(); errs <- s.parentPermit(ctx) }()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("round %d: parallel permit blocked: %v", round, err)
			}
		}
		s.releaseParent()
	}
}
