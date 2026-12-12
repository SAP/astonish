package launcher

import (
	"context"
	"fmt"
	"iter"
	"testing"
	"time"

	"google.golang.org/adk/model"
	"google.golang.org/genai"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/provider/bedrock"
	"github.com/SAP/astonish/pkg/tools"
	"github.com/SAP/astonish/pkg/tui/backend"
)

// Enforce the same native-message constraint as models without assistant prefill.
type noPrefillCodeModel struct{ model.LLM }

func (m noPrefillCodeModel) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	wire, err := bedrock.ConvertRequest(req, 4096, false)
	if err != nil {
		return func(yield func(*model.LLMResponse, error) bool) { yield(nil, err) }
	}
	if len(wire.Messages) == 0 || wire.Messages[len(wire.Messages)-1].Role != "user" {
		return func(yield func(*model.LLMResponse, error) bool) {
			yield(nil, fmt.Errorf("This model does not support assistant message prefill. The conversation must end with a user message."))
		}
	}
	return m.LLM.GenerateContent(ctx, req, stream)
}

func TestCodePlanNoAssistantPrefillRunTurnAcceptance(t *testing.T) {
	b, m := codePlanAcceptanceBackend(t, t.TempDir(), t.TempDir(), "")
	codePlanAnnounce(t, b, m, false)
	s := codePlanSnapshot(t, b)
	b.result.ChatAgent.LLM = noPrefillCodeModel{LLM: b.result.ChatAgent.LLM}
	stage := 0
	m.next = func(req *model.LLMRequest) *genai.Content {
		stage++
		switch stage {
		case 1, 2:
			return genai.NewContentFromText("Shall I continue?", "model")
		case 3:
			return codePlanCall("update_plan", tools.UpdatePlanArgs{Step: "phase-1", Status: "complete"}, m.calls)
		case 4:
			return codePlanCall("update_plan", tools.UpdatePlanArgs{Step: "phase-2", Status: "complete"}, m.calls)
		case 5:
			return codePlanCall("announce_completion", tools.AnnounceCompletionArgs{OutcomeObserved: "Both ordered markers verified"}, m.calls)
		default:
			return genai.NewContentFromText("Done.", "model")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	codePlanRun(t, ctx, b, "approve", backend.TurnOptions{ApprovedPlanExecution: true, CodePlanExecutionMode: agent.CodePlanRunToCompletion, CodePlanApprovalID: s.PlanID, CodePlanApprovalRevision: s.Revision})
	if stage != 6 {
		t.Fatalf("model calls=%d, want 6", stage)
	}
	codePlanAssertFinished(t, b, agent.CodePlanRunToCompletion)
	codePlanAssertUserTurns(t, b, 3)
}
