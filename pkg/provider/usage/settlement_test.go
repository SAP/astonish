package usage

import (
	"context"
	"testing"

	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

func TestAttestationOverridesCompatibility(t *testing.T) {
	ctx, a := WithAttestation(context.Background())
	if a.Final(true) != CompatibleFinalResponse {
		t.Fatal("compatibility lost")
	}
	Require(ctx)
	if a.Final(true) != Unknown {
		t.Fatal("missing explicit evidence inferred from final answer")
	}
	Complete(ctx)
	if a.Final(false) != ProviderAttested {
		t.Fatal("pause usage needs no final answer")
	}
}

func TestCompatibleFinalResponse(t *testing.T) {
	for _, tc := range []struct {
		name         string
		r            *model.LLMResponse
		stream, want bool
	}{
		{"nonstream", &model.LLMResponse{UsageMetadata: &genai.GenerateContentResponseUsageMetadata{}}, false, true},
		{"start_only", &model.LLMResponse{UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 7}}, true, false},
		{"partial_terminal", &model.LLMResponse{Partial: true, TurnComplete: true, UsageMetadata: &genai.GenerateContentResponseUsageMetadata{}}, true, false},
		{"adk_terminal", &model.LLMResponse{TurnComplete: true, UsageMetadata: &genai.GenerateContentResponseUsageMetadata{}}, true, true},
		{"openai_stop", &model.LLMResponse{FinishReason: genai.FinishReasonStop, UsageMetadata: &genai.GenerateContentResponseUsageMetadata{}}, true, true},
		{"bedrock_handoff", &model.LLMResponse{Content: &genai.Content{Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: "lookup"}}}}, UsageMetadata: &genai.GenerateContentResponseUsageMetadata{}}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if CompatibleFinal(tc.r, tc.stream) != tc.want {
				t.Fatal("wrong compatibility provenance")
			}
		})
	}
}
