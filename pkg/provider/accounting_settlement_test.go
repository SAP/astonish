package provider_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/provider"
	billable "github.com/SAP/astonish/pkg/provider/usage"
	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

func TestAccountingSettlementConcurrentInvocationIsolation(t *testing.T) {
	ledger, err := bot.NewRunAccounting(store.BudgetSpec{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	inner := &accountingSequence{responses: []*model.LLMResponse{{TurnComplete: true, UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 7, CandidatesTokenCount: 3}}}}
	llm, err := provider.NewAccountingLLM(inner, ledger, provider.BudgetLLMOptions{Price: func(in, out int64) (*int64, error) { cost := in + 2*out; return &cost, nil }})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Go(func() {
			seen := 0
			ctx := billable.ObserveSettlement(context.Background(), func(s billable.Settlement) {
				seen++
				known := i%2 == 0
				if s.Usage.InputTokens != 7 || s.Usage.OutputTokens != 3 || (s.Usage.CostMicros != nil) != known {
					t.Errorf("call=%d settlement=%+v", i, s)
				}
				if known && (s.Provenance != billable.CompatibleFinalResponse || *s.Usage.CostMicros != 13) {
					t.Error("wrong compatible settlement", s)
				}
				if !known && s.Provenance != billable.Unknown {
					t.Error("early consumer certified", s)
				}
			})
			for range llm.GenerateContent(ctx, &model.LLMRequest{}, true) {
				if i%2 != 0 {
					break
				}
			}
			if seen != 1 {
				t.Errorf("call=%d settlements=%d", i, seen)
			}
		})
	}
	wg.Wait()
	u := ledger.Usage()
	if u.InputTokens != 32*7 || u.OutputTokens != 32*3 || u.CostMicros != nil {
		t.Fatal("ledger aggregate", u)
	}
}
