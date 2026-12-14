package launcher

import (
	"context"
	"github.com/SAP/astonish/pkg/provider"
	"google.golang.org/adk/model"
)

// Preserve model-aware accounting through Employee preparation wrappers. Actual
// admission still runs after the private raster is attached to the cloned request.
func (l *employeeArtifactInspectionLLM) EstimateInputTokens(ctx context.Context, req *model.LLMRequest) (int64, error) {
	return provider.EstimateModelInput(ctx, l.LLM, req)
}
func (l *botFactoryLLM) EstimateInputTokens(ctx context.Context, req *model.LLMRequest) (int64, error) {
	return provider.EstimateModelInput(ctx, l.LLM, req)
}
