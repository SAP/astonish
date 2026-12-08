package provider

import (
	"context"
	"errors"
	"time"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/provider/streaming"
	"google.golang.org/adk/model"
)

// NewAccountingLLM records provider usage without token estimation, price admission,
// output clamping, or budget capacity checks. The shared ledger still verifies
// cancellation and durable authority before dispatch. Options.Price is optional
// post-call accounting only; all estimation/output options are ignored.
func NewAccountingLLM(inner model.LLM, ledger execution.RunBudget, options BudgetLLMOptions) (*BudgetLLM, error) {
	if inner == nil || ledger == nil {
		return nil, errors.New("accounting model requires model and ledger")
	}
	return &BudgetLLM{inner: inner, budget: ledger, options: BudgetLLMOptions{Price: options.Price}, accountingOnly: true}, nil
}

func (b *BudgetLLM) generateAccounting(parent context.Context, req *model.LLMRequest, stream bool, yield func(*model.LLMResponse, error) bool) {
	if req == nil {
		EndModelPreflight(parent)
		yield(nil, errors.New("nil accounting model request"))
		return
	}
	ctx := parent
	if t, ok := b.budget.(interface{ ModelCallTimeout() time.Duration }); ok && t.ModelCallTimeout() > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, t.ModelCallTimeout())
		defer cancel()
	}
	r, err := func() (execution.BudgetReservation, error) {
		defer EndModelPreflight(ctx)
		preflight := ctx
		if scoped, ok := b.budget.(interface {
			BeginModelPreflight(context.Context) (context.Context, func())
		}); ok {
			var end func()
			preflight, end = scoped.BeginModelPreflight(ctx)
			defer end()
		}
		if err := b.budget.Check(preflight); err != nil {
			return execution.BudgetReservation{}, err
		}
		// Zero-valued accounting identity, not an estimated hold or allowance.
		return b.budget.ReserveModel(preflight, execution.BudgetReservation{})
	}()
	if err != nil {
		yield(nil, err)
		return
	}
	usage := execution.BudgetUsage{}
	seenUsage := false
	settled := false
	settle := func() error {
		if settled {
			return nil
		}
		settled = true
		// Pricing failure means unknown cost, never a failed generation.
		if seenUsage {
			usage.CostMicros, _ = b.price(usage.InputTokens, usage.OutputTokens)
		}
		return b.budget.SettleModel(context.WithoutCancel(ctx), r.ID, usage)
	}
	defer func() { _ = settle() }()
	var stop func() error
	if health, ok := b.budget.(interface {
		GenerationHealth() *execution.BotGenerationHealthPolicy
	}); ok {
		if p := health.GenerationHealth(); p != nil {
			check, _ := ctx.Value(generationHealthCheckKey{}).(func(context.Context) error)
			ctx, stop = streaming.StartHealthMonitor(ctx, streaming.HealthOptions{IdleTimeout: time.Duration(p.IdleTimeoutSeconds) * time.Second, CheckInterval: time.Duration(p.CheckIntervalSeconds) * time.Second, Check: func(c context.Context) error {
				if err := CheckGenerationBudget(c, b.budget); err != nil {
					return err
				}
				if check != nil {
					return check(c)
				}
				return nil
			}})
			defer func() { _ = stop() }()
		}
	}
	for response, callErr := range b.inner.GenerateContent(ctx, req, stream) {
		if response != nil && response.UsageMetadata != nil {
			seenUsage = true
			m := response.UsageMetadata
			in := max(int64(m.PromptTokenCount), 0) + max(int64(m.ToolUsePromptTokenCount), 0)
			out := max(int64(m.CandidatesTokenCount), 0) + max(int64(m.ThoughtsTokenCount), 0)
			out = max(out, int64(m.TotalTokenCount)-in)
			usage.InputTokens = max(usage.InputTokens, in)
			usage.OutputTokens = max(usage.OutputTokens, out)
		}
		if !yield(response, callErr) {
			return
		}
	}
	contextErr := ctx.Err()
	if stop != nil {
		contextErr = stop()
	}
	if err := errors.Join(contextErr, settle()); err != nil {
		yield(nil, err)
	}
}
