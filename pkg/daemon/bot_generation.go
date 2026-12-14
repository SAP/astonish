package daemon

import (
	"context"
	"math/big"
	"regexp"

	"github.com/SAP/astonish/pkg/provider/openrouter"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/provider"
	"google.golang.org/adk/model"
)

// botGenerationModel carries only numeric capabilities with the request-local
// adapter. It retains no provider settings, credentials or mutable global map.
type botGenerationModel struct {
	model.LLM
	contextWindow  int
	outputCapacity int
	price          func(int64, int64) (*int64, error)
}

func (m *botGenerationModel) EstimateInputTokens(ctx context.Context, req *model.LLMRequest) (int64, error) {
	return provider.EstimateModelInput(ctx, m.LLM, req)
}

// The worker installs observation inside botGenerationModel; it must preserve
// request-local accounting without generating model-observation events.
func (m *botObservedModel) EstimateInputTokens(ctx context.Context, req *model.LLMRequest) (int64, error) {
	return provider.EstimateModelInput(ctx, m.inner, req)
}

// Price returns the construction-time tariff, never a live provider lookup.
func (m *botGenerationModel) Price(in, out int64) (*int64, error) {
	if m.price == nil {
		return nil, nil
	}
	return m.price(in, out)
}

// NewBotGenerationModel attaches already-resolved numeric capabilities to a model
// returned by a custom BotWorkerConfig.ResolveModel composition root. Resolve the
// values with provider.ResolveContextWindow and ResolveModelOutputCapacity before
// calling this function; no provider configuration or credentials are retained.
// Non-positive values preserve the worker's existing finite fallback behavior.
func NewBotGenerationModel(llm model.LLM, contextWindow, outputCapacity int) model.LLM {
	return &botGenerationModel{LLM: llm, contextWindow: contextWindow, outputCapacity: outputCapacity}
}

func newBotGenerationModel(ctx context.Context, llm model.LLM, name, modelName string, cfg *config.AppConfig) model.LLM {
	resolved := NewBotGenerationModel(llm,
		provider.ResolveContextWindow(ctx, name, modelName, cfg),
		provider.ResolveModelOutputCapacity(ctx, name, modelName, cfg)).(*botGenerationModel)
	resolved.price = botResolvedModelPrice(name, modelName, cfg)
	return resolved
}

func botModelContextWindow(ctx context.Context, llm model.LLM) int {
	if configured, ok := llm.(*botGenerationModel); ok && configured.contextWindow > 0 {
		return configured.contextWindow
	}
	// Custom/test resolvers need no provider configuration. Missing metadata uses
	// ordinary Chat's curated context/default rather than the old Bot 32K limit.
	return provider.ResolveContextWindow(ctx, "", llm.Name(), nil)
}

func botModelBudgetOptions(llm model.LLM, options provider.BudgetLLMOptions) provider.BudgetLLMOptions {
	capacity := 0
	if configured, ok := llm.(*botGenerationModel); ok {
		capacity = configured.outputCapacity
		if options.Price == nil {
			options.Price = configured.Price
		}
	}
	if options.MaxOutputTokens == 0 {
		options.SupportsOutputLimit = true
	}
	options.MaxOutputTokens = provider.BudgetOutputTokens(capacity, options.MaxOutputTokens)
	return options
}

func botResolvedModelPrice(name, modelID string, cfg *config.AppConfig) func(int64, int64) (*int64, error) {
	if cfg == nil {
		return nil
	}
	instance, ok := cfg.Providers[name]
	if !ok || config.GetProviderType(name, instance) != "openrouter" {
		return nil
	}
	metadata, ok := openrouter.CachedModelMetadata(modelID)
	if !ok {
		return nil
	}
	return botDecimalModelPrice(metadata.Pricing.Prompt, metadata.Pricing.Completion)
}

// Prices are USD/token decimals. Sum exactly before rounding up to micro-USD.
// Reject missing, negative, non-decimal and oversized data rather than inventing zero.
func botDecimalModelPrice(prompt, completion string) func(int64, int64) (*int64, error) {
	decimal := regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)?$`)
	parse := func(s string) *big.Rat {
		if len(s) == 0 || len(s) > 128 || !decimal.MatchString(s) {
			return nil
		}
		r, ok := new(big.Rat).SetString(s)
		if !ok || r.Sign() < 0 {
			return nil
		}
		return r
	}
	p, c := parse(prompt), parse(completion)
	if p == nil || c == nil {
		return nil
	}
	return func(in, out int64) (*int64, error) {
		if in < 0 || out < 0 {
			return nil, nil
		}
		total := new(big.Rat).Add(new(big.Rat).Mul(p, new(big.Rat).SetInt64(in)), new(big.Rat).Mul(c, new(big.Rat).SetInt64(out)))
		total.Mul(total, new(big.Rat).SetInt64(1_000_000))
		n, remainder := new(big.Int), new(big.Int)
		n.QuoRem(total.Num(), total.Denom(), remainder)
		if remainder.Sign() != 0 {
			n.Add(n, big.NewInt(1))
		}
		if !n.IsInt64() {
			return nil, nil
		}
		cost := n.Int64()
		return &cost, nil
	}
}
