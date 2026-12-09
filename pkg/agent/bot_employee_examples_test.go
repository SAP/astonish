package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

// These contracts prove example delivery and isolation, not model adherence.
func TestBotEmployeeWorkedExamples(t *testing.T) {
	for _, interactive := range []bool{true, false} {
		req := bot.RunRequest{Bot: store.Bot{ID: uuid.New()}, Run: store.BotRun{ID: uuid.New()}, Version: store.BotVersion{Version: 1}, Interactive: interactive, Instructions: "Prepare the requested result"}
		req.Work = store.NewBotAgentWorkState(store.BotWorkContract{BotID: req.Bot.ID, RunID: req.Run.ID, Version: 1, Instructions: req.Instructions})
		po := NewBotPromptOverrides(nil, req)
		b := &SystemPromptBuilder{}
		b.applyBotPrompt(po)
		ctx := bot.WithBotWorkServices(context.Background(), botPromptWorkReader{read: func(context.Context, bot.BotWorkReadRequest) (*bot.BotWorkReadResult, error) {
			return &bot.BotWorkReadResult{Work: store.BuildBotWorkProjection(req.Work)}, nil
		}})
		for mode, prompt := range map[string]string{"initial": b.Build(), "clone": b.Clone().Build(), "refreshed": b.BuildBotPrompt(ctx, po)} {
			if strings.Count(prompt, "Employee worked examples") != 1 {
				t.Errorf("%s: examples must appear exactly once", mode)
			}
			for _, want := range []string{"Image example:", "Content example:", "Research example:", "Data formatting example:", "same worker", "check the replacement", "preserve leading zeros", "independent support", "not a mandatory checklist", "already satisfies the requested outcome", "ask_user", "partial or blocked", "Routine correction is your decision", "Do not ask the owner whether to fix a recognized defect", "specific information could not be confirmed", "Only escalate when the missing choice materially changes", "explicit runtime authorization boundary", "natural conversational message", "thumbnail is displayed first", "completing an assignment does not end the conversation", "compose the accompanying message as part of the accepted response", "Explain the result to the person who requested it", "owner's stated purpose or established goal", "conversation's language", "not a fixed paragraph template", "Never invent an owner goal, timestamp, inspected content", "Response example", "Do not claim import readiness unless"} {
				if !strings.Contains(prompt, want) {
					t.Errorf("%s: missing example contract %q", mode, want)
				}
			}
		}
		if buildTurnContextContent(po, "", "") != nil || req.Instructions != req.Work.Contract.Instructions {
			t.Fatal("examples changed owner text")
		}
	}
}

func TestBotEmployeeWorkedExamplesExcludedModes(t *testing.T) {
	for _, mode := range []string{"worker", "control", "title", "code", "ordinary-chat"} {
		req := bot.RunRequest{}
		if mode == "control" {
			req.Run.Intent = store.BotIntentConversation
		}
		if mode == "title" {
			req.Run.TitleConfirmation = &store.BotTitleConfirmation{State: store.BotTitleConfirmationNeedsQuestion}
		}
		po := NewBotPromptOverrides(nil, req)
		if mode == "worker" {
			po = NewBotWorkerPromptOverrides(req)
		}
		if mode == "ordinary-chat" {
			po = nil
		}
		b := &SystemPromptBuilder{CodeMode: mode == "code"}
		b.applyBotPrompt(po)
		if strings.Contains(b.Build(), "Employee worked examples") {
			t.Errorf("examples leaked into %s", mode)
		}
	}
}
