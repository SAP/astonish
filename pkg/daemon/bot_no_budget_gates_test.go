package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

type noBudgetModel struct {
	generationCaptureModel
	name string
}

func (m *noBudgetModel) Name() string { return m.name }

func TestBotProductionAccountingNoImageEstimation(t *testing.T) {
	zero := int64(0)
	for _, name := range []string{"gpt-6.1-sol", "unknown-configured-provider-model"} {
		t.Run(name, func(t *testing.T) {
			ledger, err := bot.NewRunAccounting(store.BudgetSpec{MaxTokens: &zero, MaxToolCalls: &zero, MaxModelCostMicros: &zero, MaxRuntimeSeconds: 0}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			raw := &noBudgetModel{name: name}
			estimates := 0
			// Same constructor/options used by the production worker.
			wrapped, err := provider.NewAccountingLLM(raw, ledger, botModelBudgetOptions(raw, provider.BudgetLLMOptions{EstimateInput: func(context.Context, *model.LLMRequest) (int64, error) {
				estimates++
				return 0, errors.New("estimator must not run")
			}}))
			if err != nil {
				t.Fatal(err)
			}
			req := &model.LLMRequest{Model: name, Config: &genai.GenerateContentConfig{}, Contents: []*genai.Content{{Role: "user", Parts: []*genai.Part{{InlineData: &genai.Blob{MIMEType: "image/png", Data: []byte("PNG")}}}}}}
			for _, err := range wrapped.GenerateContent(context.Background(), req, false) {
				if err != nil {
					t.Fatal(err)
				}
			}
			if estimates != 0 {
				t.Fatalf("estimator called %d", estimates)
			}
		})
	}
}
