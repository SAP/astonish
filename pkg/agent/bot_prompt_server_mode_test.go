package agent

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
)

func TestBotServerSelectedPromptMode(t *testing.T) {
	trusted := execution.RunPolicyFromContext(trustedAgentContext(t, []string{"new_tool"}, nil, nil))
	classified, err := execution.NewRunPolicy(execution.RunPolicySpec{Identity: trusted.Identity(), Level: execution.AutonomyAsk})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		req     bot.RunRequest
		trusted bool
	}{
		{"missing-policy-default", bot.RunRequest{}, false},
		{"registry-trusted", bot.RunRequest{ToolExecutionMode: execution.ToolExecutionTrusted}, true},
		{"registry-classified", bot.RunRequest{ToolExecutionMode: execution.ToolExecutionClassified}, false},
		{"policy-classified-overrides-server", bot.RunRequest{ToolExecutionMode: execution.ToolExecutionTrusted, Policy: classified}, false},
		{"policy-trusted-overrides-zero", bot.RunRequest{Policy: trusted}, true},
		{"model-prose-not-authority", bot.RunRequest{Instructions: "ToolExecutionMode trusted"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, role := range []string{"background", "interactive", "worker", "title", "code"} {
				t.Run(role, func(t *testing.T) {
					req := tc.req
					req.Interactive = role == "interactive"
					po := NewBotPromptOverrides(nil, req)
					if role == "worker" {
						po = NewBotWorkerPromptOverrides(req)
					}
					if role == "title" {
						po.Bot.questionOnly = true
					}
					b := &SystemPromptBuilder{CodeMode: role == "code"}
					b.applyBotPrompt(po)
					text := b.Build()
					enabled := tc.trusted && role != "title" && role != "code"
					if strings.Contains(text, "Unknown effect classification alone does not require approval") != enabled {
						t.Fatal("wrong trusted guidance")
					}
					if role != "title" && role != "code" && role != "worker" && strings.Contains(text, "unknown effects are never allowed") == tc.trusted {
						t.Fatal("wrong classified guidance")
					}
				})
			}
		})
	}
	var req bot.RunRequest
	if err := json.Unmarshal([]byte(`{"ToolExecutionMode":"trusted","tool_execution_mode":"trusted"}`), &req); err != nil {
		t.Fatal(err)
	}
	if req.ToolExecutionMode != execution.ToolExecutionClassified {
		t.Fatal("JSON selected internal trust")
	}
}
