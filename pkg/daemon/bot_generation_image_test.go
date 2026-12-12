package daemon

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

type generationEstimatorModel struct {
	generationCaptureModel
	estimates int
}

func (m *generationEstimatorModel) EstimateInputTokens(context.Context, *model.LLMRequest) (int64, error) {
	m.estimates++
	return 1024, nil
}
func TestBotGenerationImageEstimatorAdmission(t *testing.T) {
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 128, 128))); err != nil {
		t.Fatal(err)
	}
	req := &model.LLMRequest{Contents: []*genai.Content{{Role: "user", Parts: []*genai.Part{{InlineData: &genai.Blob{MIMEType: "image/png", Data: data.Bytes()}}}}}}
	b, err := bot.NewRunBudget(store.BudgetSpec{MaxRuntimeSeconds: 60}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	inner := &generationEstimatorModel{}
	observed := &botObservedModel{inner: inner}
	llm := provider.NewSwappableLLM(NewBotGenerationModel(observed, 200000, 4096))
	wrapped, err := provider.NewBudgetLLM(llm, b, provider.BudgetLLMOptions{MaxOutputTokens: 4096, SupportsOutputLimit: true})
	if err != nil {
		t.Fatal(err)
	}
	n, err := wrapped.EstimateInputTokens(context.Background(), req)
	if err != nil || n != 1024 || inner.estimates != 1 {
		t.Fatalf("estimator lost: n=%d calls=%d err=%v", n, inner.estimates, err)
	}
}
