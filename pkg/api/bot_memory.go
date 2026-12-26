package api

import (
	"context"
	"log/slog"
	"strings"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/tools"
)

// botReflectMemory reviews a finished user turn with a Bot's Employee and
// updates the Bot's MEMORY.md (docs/architecture/bots.md, "Memory"). It runs
// only for the user's own Employee turns (never for role turns, team updates
// or routines), never for scripted Bots, and its failures are only logged.
func botReflectMemory(runner *ChatRunner, t *botTeam, sessionID, userText string, scripted bool) {
	if runner == nil || t == nil || scripted || strings.TrimSpace(userText) == "" || strings.HasPrefix(strings.TrimSpace(userText), "/") {
		return
	}
	c := runner.Completion()
	if c.Err != nil || strings.TrimSpace(c.FinalText) == "" {
		return
	}
	rctx := runner.Context()
	ws := tools.BotWorkspaceFromContext(rctx)
	llm := agent.LLMFromContext(rctx)
	if llm == nil {
		if cm := GetChatManager(); cm != nil && cm.components != nil {
			llm = cm.components.LLM
		}
	}
	if ws == nil || llm == nil {
		return
	}
	// The runner context ends with the turn; keep its values (tenant stores,
	// credentials for redaction) without its cancellation.
	ctx := context.WithoutCancel(rctx)
	skills, _ := tools.ListBotSkills(ctx, ws)
	n, err := botMemoryReflect(ctx, llm, ws, t.bot.ID, tools.BotMemoryExchange{UserText: userText, Reply: c.FinalText, Skills: skills})
	switch {
	case err != nil:
		slog.Warn("bot memory: reflection failed", "bot", t.bot.ID, "session", sessionID, "error", err)
	case n > 0:
		slog.Info("bot memory: MEMORY.md updated", "bot", t.bot.ID, "sections", n)
	}
}

// botMemoryReflect is tools.ReflectBotMemory (tests swap it).
var botMemoryReflect = tools.ReflectBotMemory
