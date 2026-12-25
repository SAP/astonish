// Package usage carries request-local billable-usage provenance independently
// from ADK final-answer completion. No record is stored on a shared model.
package usage

import (
	"context"
	"sync"

	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

type Provenance uint8

const (
	Unknown Provenance = iota
	CompatibleFinalResponse
	ProviderAttested
)

// Usage is settled token and cost accounting for one model call.
type Usage struct {
	InputTokens  int64
	OutputTokens int64
	CostMicros   *int64
}

type Settlement struct {
	Usage      Usage
	Provenance Provenance
}

type settlementKey struct{}

// ObserveSettlement installs a per-invocation sink; wrappers need only forward
// context, not implement a pricing or provenance capability interface.
func ObserveSettlement(ctx context.Context, sink func(Settlement)) context.Context {
	return context.WithValue(ctx, settlementKey{}, sink)
}
func PublishSettlement(ctx context.Context, s Settlement) {
	if sink, ok := ctx.Value(settlementKey{}).(func(Settlement)); ok {
		sink(s)
	}
}

type attestationKey struct{}
type Attestation struct {
	mu                 sync.Mutex
	required, complete bool
}

func WithAttestation(ctx context.Context) (context.Context, *Attestation) {
	a := new(Attestation)
	return context.WithValue(ctx, attestationKey{}, a), a
}

// Require disables compatibility inference for an adapter that explicitly
// attests its wire-level final usage (even when that usage never arrives).
func Require(ctx context.Context) {
	if a, ok := ctx.Value(attestationKey{}).(*Attestation); ok {
		a.mu.Lock()
		a.required = true
		a.mu.Unlock()
	}
}
func Complete(ctx context.Context) {
	if a, ok := ctx.Value(attestationKey{}).(*Attestation); ok {
		a.mu.Lock()
		a.complete = true
		a.mu.Unlock()
	}
}
func (a *Attestation) Final(compatible bool) Provenance {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.required {
		if a.complete {
			return ProviderAttested
		}
		return Unknown
	}
	if compatible {
		return CompatibleFinalResponse
	}
	return Unknown
}

// CompatibleFinal is used only for adapters without explicit attestation. Their
// non-streaming usage, successful terminal response or validated tool handoff
// retains the existing ADK contract. Errors and exhaustion are checked by caller.
func CompatibleFinal(r *model.LLMResponse, stream bool) bool {
	if r == nil || r.UsageMetadata == nil || r.Partial {
		return false
	}
	if !stream || r.TurnComplete {
		return true
	}
	switch r.FinishReason {
	case genai.FinishReasonStop, genai.FinishReasonMaxTokens, genai.FinishReasonSafety:
		return true
	}
	if r.Content != nil {
		for _, p := range r.Content.Parts {
			if p != nil && p.FunctionCall != nil {
				return true
			}
		}
	}
	return false
}
