package agent

import (
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"strings"
	"testing"
)

func TestBotTrustedPromptModes(t *testing.T) {
	ctx := trustedAgentContext(t, []string{"new_tool"}, nil, nil)
	for _, mode := range []string{"background", "interactive", "worker", "title", "code"} {
		t.Run(mode, func(t *testing.T) {
			req := bot.RunRequest{Policy: execution.RunPolicyFromContext(ctx), Interactive: mode == "interactive"}
			po := NewBotPromptOverrides(nil, req)
			if mode == "worker" {
				po = NewBotWorkerPromptOverrides(req)
			}
			if mode == "title" {
				po.Bot.questionOnly = true
			}
			b := &SystemPromptBuilder{CodeMode: mode == "code"}
			b.applyBotPrompt(po)
			text := b.Build()
			enabled := mode != "title" && mode != "code"
			if strings.Contains(text, "Unknown effect classification alone does not require approval") != enabled {
				t.Fatal("wrong trusted guidance")
			}
			if enabled && strings.Contains(text, "unknown effects are never allowed") {
				t.Fatal("contradictory effect guidance")
			}
		})
	}
	b := &SystemPromptBuilder{}
	b.applyBotPrompt(NewBotPromptOverrides(nil, bot.RunRequest{}))
	if !strings.Contains(b.Build(), "unknown effects are never allowed") {
		t.Fatal("classified guidance changed")
	}
}
