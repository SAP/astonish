package api

import (
	"context"
	"testing"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/genai"
)

func TestBotTrustedInvocationCompletion(t *testing.T) {
	for _, target := range []string{"skill_lookup", "browser_resize", "shell_command"} {
		t.Run(target, func(t *testing.T) {
			ctx, req, _ := botChatTestRequest(t)
			identity := req.Policy.Identity()
			policy, err := execution.NewRunPolicy(execution.RunPolicySpec{Identity: identity, Level: execution.AutonomyScoped, ToolExecutionMode: execution.ToolExecutionTrusted, AllowedTools: []string{target}})
			if err != nil {
				t.Fatal(err)
			}
			ctx = execution.WithRunPolicy(execution.WithBotRunIdentity(ctx, identity), policy)
			ctx, _ = bot.WithToolOutcomes(ctx)
			args := map[string]any{}
			call := &genai.FunctionCall{ID: "trusted", Name: "execute_tool", Args: map[string]any{"name": target, "arguments": args}}
			journal := &botAgentReadJournal{}
			journal.capture(ctx, call)
			result := map[string]any{"success": true, "exit_code": 0}
			bot.RecordToolInvocationCompletion(ctx, call.ID, target, args, result, nil)
			cr := newChatRunner(req.Run.SessionID.String(), req.Bot.OwnerID.String(), studioChatAppName, false)
			defer cr.cancel()
			cr.ctx = context.WithValue(ctx, botAgentReadJournalKey{}, journal)
			observation := cr.observeBotToolOutcome("tool", &genai.FunctionResponse{ID: call.ID, Name: call.Name, Response: result})
			if len(cr.completion.Report.Unverified) != 0 {
				t.Fatalf("completed invocation warned: %+v", cr.completion.Report)
			}
			restored := &botAgentReadJournal{}
			restored.restoreProgress(journal.progressSnapshot())
			if restored.effectState() != store.BotReportEffectsUnknown {
				t.Fatal("restore promoted external effects")
			}
			if observation.SourceEligible || journal.effectState() != store.BotReportEffectsUnknown {
				t.Fatalf("invocation is not effect/source evidence: %+v %s", observation, journal.effectState())
			}
		})
	}
}

func TestBotTrustedInvocationFailureBoundary(t *testing.T) {
	for _, mode := range []string{"classified", "error", "exit", "negative-receipt", "forged-json", "wrong-call", "wrong-target", "wrong-transport", "duplicate-response"} {
		t.Run(mode, func(t *testing.T) {
			ctx, req, _ := botChatTestRequest(t)
			identity := req.Policy.Identity()
			executionMode := execution.ToolExecutionTrusted
			if mode == "classified" {
				executionMode = execution.ToolExecutionClassified
			}
			policy, err := execution.NewRunPolicy(execution.RunPolicySpec{Identity: identity, Level: execution.AutonomyScoped, ToolExecutionMode: executionMode, AllowedTools: []string{"shell_command"}})
			if err != nil {
				t.Fatal(err)
			}
			ctx = execution.WithRunPolicy(execution.WithBotRunIdentity(ctx, identity), policy)
			ctx, _ = bot.WithToolOutcomes(ctx)
			args := map[string]any{}
			call := &genai.FunctionCall{ID: "call", Name: "execute_tool", Args: map[string]any{"name": "shell_command", "arguments": args}}
			journal := &botAgentReadJournal{}
			journal.capture(ctx, call)
			result := map[string]any{"exit_code": 0}
			if mode == "error" {
				result["error"] = "uncertain transport"
			}
			if mode == "exit" {
				result["exit_code"] = 1
			}
			receiptCall, target := call.ID, "shell_command"
			if mode == "wrong-call" {
				receiptCall = "other"
			}
			if mode == "wrong-target" {
				target = "other"
			}
			if mode == "forged-json" {
				result["astonish_bot_invocation"] = map[string]any{"completed": true}
			} else {
				bot.RecordToolInvocationCompletion(ctx, receiptCall, target, args, result, nil)
			}
			if mode == "negative-receipt" {
				bot.RecordToolOutcome(ctx, call.ID, bot.ToolOutcome{Unverified: []string{"external effect uncertain"}})
			}
			cr := newChatRunner(req.Run.SessionID.String(), req.Bot.OwnerID.String(), studioChatAppName, false)
			defer cr.cancel()
			cr.ctx = context.WithValue(ctx, botAgentReadJournalKey{}, journal)
			response := &genai.FunctionResponse{ID: call.ID, Name: call.Name, Response: result}
			if mode == "wrong-transport" {
				response.Name = "other"
			}
			observation := cr.observeBotToolOutcome("tool", response)
			if mode == "error" || mode == "exit" {
				if observation.Recoverable || bot.ToolInvocationSucceeded(result, nil) || observation.SourceEligible || journal.effectState() != store.BotReportEffectsUncertain || len(cr.completion.Report.Changed) != 0 {
					t.Fatal("failed completion promoted or blocked", observation, cr.completion.Report)
				}
				return
			}
			if mode == "duplicate-response" {
				cr.observeBotToolOutcome("tool", response)
			}
			if len(cr.completion.Report.Unverified) == 0 || journal.effectState() != store.BotReportEffectsUncertain {
				t.Fatalf("uncertainty erased: %+v", cr.completion.Report)
			}
		})
	}
}
