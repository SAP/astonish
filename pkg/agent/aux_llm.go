package agent

import (
	"context"

	"google.golang.org/adk/model"
)

// auxiliaryLLM returns the per-request LLM override from ctx when present,
// otherwise fallback. Auxiliary calls (error recovery, distillation,
// reflection, sub-agents) use the same model as the turn.
func auxiliaryLLM(ctx context.Context, fallback model.LLM) model.LLM {
	if override := LLMFromContext(ctx); override != nil {
		return override
	}
	return fallback
}
