package daemon

import (
	"testing"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/google/uuid"
)

func TestProductionBotPolicyServerSelectedMode(t *testing.T) {
	identity := execution.BotRunIdentity{BotID: uuid.New(), RunID: uuid.New(), Version: 1, ActorID: uuid.NewString(), OrgSlug: "org", TeamSlug: "team"}
	for _, mode := range []execution.ToolExecutionMode{execution.ToolExecutionClassified, execution.ToolExecutionTrusted} {
		t.Run(string(mode), func(t *testing.T) {
			runtime := productionBotPolicyRuntime(botLiveGuard{request: bot.RunRequest{ToolExecutionMode: mode}})
			if runtime.ToolExecutionMode != mode {
				t.Fatal("server-selected registry mode lost")
			}
			if runtime.Guard == nil || runtime.Classifier == nil || runtime.Mandate != nil {
				t.Fatal("guard/classifier/optional mandate changed")
			}
			policy, err := execution.NewRunPolicy(execution.RunPolicySpec{Identity: identity, Level: execution.AutonomyAsk, ToolExecutionMode: mode})
			if err != nil {
				t.Fatal(err)
			}
			other := execution.ToolExecutionTrusted
			if mode == other {
				other = execution.ToolExecutionClassified
			}
			runtime = productionBotPolicyRuntime(botLiveGuard{request: bot.RunRequest{ToolExecutionMode: other, Policy: policy}})
			if runtime.ToolExecutionMode != mode {
				t.Fatal("policy mode not authoritative")
			}
		})
	}
	defaultRuntime := productionBotPolicyRuntime(botLiveGuard{})
	if defaultRuntime.ToolExecutionMode != execution.ToolExecutionClassified {
		t.Fatal("nil request inferred trust")
	}
	worker := &BotWorker{}
	if worker.toolExecutionMode() != execution.ToolExecutionTrusted {
		t.Fatal("production worker default changed")
	}
	worker.config.ToolExecutionMode = classifiedBotExecutionMode()
	if worker.toolExecutionMode() != execution.ToolExecutionClassified {
		t.Fatal("classified composition ignored")
	}
}
