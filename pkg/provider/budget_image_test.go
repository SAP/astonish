package provider_test

import (
	"context"
	"errors"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/store"
	"iter"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/provider"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

type imageBudgetEstimator struct {
	*budgetTestLLM
	input     int64
	failure   error
	estimates int
}

func (m *imageBudgetEstimator) EstimateInputTokens(context.Context, *model.LLMRequest) (int64, error) {
	m.estimates++
	return m.input, m.failure
}
func TestBudgetModelImageEstimatorPreservesCaps(t *testing.T) {
	for _, tc := range []struct {
		name        string
		input       int64
		failure     error
		costCap     bool
		wantFailure bool
	}{
		{name: "admitted", input: 300},
		{name: "token-cap", input: 1001, wantFailure: true},
		{name: "unknown-price", input: 300, costCap: true, wantFailure: true},
		{name: "estimator-error", failure: errors.New("unsupported raster"), wantFailure: true},
		{name: "negative", input: -1, wantFailure: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := meter(t, 1000)
			// A model-cost cap requires a trusted price oracle; no image estimate may
			// invent a free price or bypass the decorator's admission.
			if tc.costCap {
				b = imageCostCapMeter(t)
			}
			inner := &imageBudgetEstimator{input: tc.input, failure: tc.failure, budgetTestLLM: &budgetTestLLM{generate: func(_ context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
				if req.Config.MaxOutputTokens > 700 {
					t.Error("output not clamped")
				}
				if req.Contents[0].Parts[0].InlineData == nil {
					t.Error("image stripped")
				}
				return func(yield func(*model.LLMResponse, error) bool) { yield(usageResponse(300, 20), nil) }
			}}}
			llm := wrap(t, provider.NewSwappableLLM(inner), b, provider.BudgetLLMOptions{MaxOutputTokens: 800, SupportsOutputLimit: true})
			req := &model.LLMRequest{Contents: []*genai.Content{{Parts: []*genai.Part{{InlineData: &genai.Blob{MIMEType: "image/png", Data: []byte("provider validated raster")}}}}}}
			_, err := consume(llm, context.Background(), req, false)
			if (err != nil) != tc.wantFailure {
				t.Fatalf("failure=%v want=%v", err, tc.wantFailure)
			}
			if inner.estimates != 1 || (inner.calls.Load() != 0) != !tc.wantFailure {
				t.Fatalf("estimates=%d calls=%d", inner.estimates, inner.calls.Load())
			}
			if !tc.wantFailure {
				if u := b.Usage(); u.InputTokens != 300 || u.OutputTokens != 20 {
					t.Fatal("actual usage lost", u)
				}
			}
		})
	}
}

func imageCostCapMeter(t *testing.T) *bot.SharedRunBudget {
	t.Helper()
	tokens, cost := int64(1000), int64(10000)
	b, err := bot.NewRunBudget(store.BudgetSpec{MaxRuntimeSeconds: 60, MaxTokens: &tokens, MaxModelCostMicros: &cost}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return b
}
