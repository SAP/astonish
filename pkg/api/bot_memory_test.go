package api

import (
	"context"
	"errors"
	"iter"
	"testing"

	"google.golang.org/adk/model"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/tools"
)

type botMemoryNopLLM struct{}

func (botMemoryNopLLM) Name() string { return "nop" }
func (botMemoryNopLLM) GenerateContent(context.Context, *model.LLMRequest, bool) iter.Seq2[*model.LLMResponse, error] {
	return func(func(*model.LLMResponse, error) bool) {}
}

type botMemoryWS struct{}

func (botMemoryWS) ReadFile(context.Context, string, int) (string, bool, error) {
	return "", false, nil
}
func (botMemoryWS) WriteFile(context.Context, string, string) error          { return nil }
func (botMemoryWS) ListFiles(context.Context, string, int) ([]string, error) { return nil, nil }

// TestBotReflectMemoryTrigger: the memory review runs once for a finished
// user turn with the Employee, with the user's text and the reply, and never
// for empty or slash-command input, failed or empty turns, scripted Bots or
// turns without a Bot workspace.
func TestBotReflectMemoryTrigger(t *testing.T) {
	var calls []tools.BotMemoryExchange
	prev := botMemoryReflect
	botMemoryReflect = func(_ context.Context, llm model.LLM, ws tools.BotWorkspace, key string, ex tools.BotMemoryExchange) (int, error) {
		if llm == nil || ws == nil || key != "b1" {
			t.Fatalf("llm=%v ws=%v key=%q", llm, ws, key)
		}
		calls = append(calls, ex)
		return 1, nil
	}
	t.Cleanup(func() { botMemoryReflect = prev })

	bt := &botTeam{bot: &store.BotRecord{ID: "b1"}}
	runner := func(final string, err error, ws bool) *ChatRunner {
		cr := newChatRunner("main", "u", BotAppName, false)
		cr.ctx = agent.WithLLM(cr.ctx, botMemoryNopLLM{})
		if ws {
			cr.ctx = tools.WithBotWorkspace(cr.ctx, botMemoryWS{})
		}
		cr.completion.FinalText, cr.completion.Err = final, err
		return cr
	}

	botReflectMemory(runner("Understood.", nil, true), bt, "main", "The Video Producer owns generation.", false)
	if len(calls) != 1 || calls[0].UserText != "The Video Producer owns generation." || calls[0].Reply != "Understood." {
		t.Fatalf("calls = %+v", calls)
	}
	for name, c := range map[string]struct {
		r        *ChatRunner
		text     string
		scripted bool
	}{
		"empty user text":  {runner("ok", nil, true), "  ", false},
		"slash command":    {runner("ok", nil, true), "/status", false},
		"failed turn":      {runner("", errors.New("model down"), true), "hello", false},
		"empty reply":      {runner(" ", nil, true), "hello", false},
		"scripted Bot":     {runner("ok", nil, true), "hello", true},
		"no Bot workspace": {runner("ok", nil, false), "hello", false},
	} {
		botReflectMemory(c.r, bt, "main", c.text, c.scripted)
		if len(calls) != 1 {
			t.Fatalf("%s: memory review ran", name)
		}
	}
}
