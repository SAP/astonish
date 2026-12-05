package daemon

import (
	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/execution"
)

// classifiedBotPolicyRuntime keeps approval/resume fixtures explicitly classified
// without changing production's trusted default or weakening exact-action assertions.
func classifiedBotPolicyRuntime(guard botLiveGuard) agent.BotPolicyRuntime {
	runtime := productionBotPolicyRuntime(guard)
	runtime.ToolExecutionMode = execution.ToolExecutionClassified
	return runtime
}

func classifiedBotExecutionMode() *execution.ToolExecutionMode {
	mode := execution.ToolExecutionClassified
	return &mode
}
