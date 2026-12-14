package provider_test

import (
	"context"
	"errors"
	"iter"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

type accountingProbe struct {
	calls   int
	request *model.LLMRequest
}

func (*accountingProbe) Name() string { return "unknown-configured-model" }
func (p *accountingProbe) GenerateContent(_ context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		p.calls++
		p.request = req
		for range 2 {
			if !yield(&model.LLMResponse{UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 7, CandidatesTokenCount: 3, ThoughtsTokenCount: 2, TotalTokenCount: 12}}, nil) {
				return
			}
		}
	}
}

type accountingAuthority struct {
	*bot.SharedRunBudget
	revoked bool
}

func (b *accountingAuthority) Check(ctx context.Context) error {
	if b.revoked {
		return store.ErrBotForbidden
	}
	return b.SharedRunBudget.Check(ctx)
}
func (b *accountingAuthority) ReserveModel(ctx context.Context, r execution.BudgetReservation) (execution.BudgetReservation, error) {
	if err := b.Check(ctx); err != nil {
		return r, err
	}
	return b.SharedRunBudget.ReserveModel(ctx, r)
}

func TestAccountingLLMActualUsageNoGatesAndCancellation(t *testing.T) {
	zero := int64(0)
	ledger, err := bot.RestoreRunAccounting(store.BudgetSpec{MaxTokens: &zero, MaxToolCalls: &zero, MaxModelCostMicros: &zero, MaxRuntimeSeconds: 0}, time.Now(), store.BotUsage{InputTokens: 1000, OutputTokens: 500, ToolCalls: 42})
	if err != nil {
		t.Fatal(err)
	}
	authority := &accountingAuthority{SharedRunBudget: ledger}
	probe := &accountingProbe{}
	prices := 0
	llm, err := provider.NewAccountingLLM(probe, authority, provider.BudgetLLMOptions{MaxOutputTokens: 1, SupportsOutputLimit: true, EstimateInput: func(context.Context, *model.LLMRequest) (int64, error) { t.Fatal("estimator called"); return 0, nil }, Price: func(in, out int64) (*int64, error) {
		prices++
		if probe.calls == 0 {
			t.Fatal("preflight price")
		}
		return nil, errors.New("unknown price")
	}})
	if err != nil {
		t.Fatal(err)
	}
	req := &model.LLMRequest{Model: "gpt-6.1-sol", Contents: []*genai.Content{{Parts: []*genai.Part{{InlineData: &genai.Blob{MIMEType: "image/png", Data: []byte("PNG")}}}}}, Config: &genai.GenerateContentConfig{MaxOutputTokens: 99999}}
	// Two calls represent the original saved-image inspection and its correction;
	// both use the original shared ledger, never a new allowance.
	for range 2 {
		for _, err := range llm.GenerateContent(context.Background(), req, false) {
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if probe.calls != 2 || probe.request != req || req.Config.MaxOutputTokens != 99999 || prices != 2 {
		t.Fatalf("dispatch mutated/clamped: %+v prices=%d", probe, prices)
	}
	u := ledger.Usage()
	if u.InputTokens != 1014 || u.OutputTokens != 510 || u.ToolCalls != 42 || u.CostMicros != nil {
		t.Fatalf("usage duplicated or estimated: %+v", u)
	}
	if err := ledger.ReserveTool(context.Background(), "web_fetch"); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, err := range llm.GenerateContent(canceled, req, false) {
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
	authority.revoked = true
	for _, err := range llm.GenerateContent(context.Background(), req, false) {
		if !errors.Is(err, store.ErrBotForbidden) {
			t.Fatal(err)
		}
	}
	if probe.calls != 2 {
		t.Fatal("canceled/revoked call dispatched")
	}
}
