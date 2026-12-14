package api

import (
	"context"
	"encoding/json"
	"errors"
	"google.golang.org/adk/model"
	"iter"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
	"google.golang.org/genai"
)

func TestBotTrustedToolFailureModelCorrectionJourney(t *testing.T) {
	ctx, req, ss := botChatTestRequest(t)
	identity := req.Policy.Identity()
	policy, err := execution.NewRunPolicy(execution.RunPolicySpec{Identity: identity, Level: execution.AutonomyScoped, ToolExecutionMode: execution.ToolExecutionTrusted, AllowedTools: []string{"browser_evaluate", "browser_screenshot"}})
	if err != nil {
		t.Fatal(err)
	}
	ctx = execution.WithRunPolicy(execution.WithBotRunIdentity(ctx, identity), policy)
	ctx = agent.WithBotPolicyRuntime(ctx, agent.BotPolicyRuntime{Guard: botChatTestGuard{}})
	ctx, _ = bot.WithToolOutcomes(ctx)
	journal := &botAgentReadJournal{}
	ctx = context.WithValue(ctx, botAgentReadJournalKey{}, journal)
	calls := 0
	evaluate, err := functiontool.New(functiontool.Config{Name: "browser_evaluate", Description: "Controlled joined evaluation"}, func(c tool.Context, args map[string]any) (map[string]any, error) {
		calls++
		result := map[string]any{"result": "corrected"}
		if calls == 1 {
			result = map[string]any{"error": "TypeError: Cannot read properties of null"}
		}
		var callErr error
		if calls == 1 {
			callErr = errors.New("TypeError: Cannot read properties of null")
		}
		if !bot.RecordToolInvocationCompletion(c, c.FunctionCallID(), "browser_evaluate", args, result, callErr, bot.ToolInvocationPinnedRead) {
			t.Fatal("missing bound completion")
		}
		return result, callErr
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "screenshot.png")
	screenshot, err := functiontool.New(functiontool.Config{Name: "browser_screenshot", Description: "Controlled saved screenshot"}, func(c tool.Context, args map[string]any) (map[string]any, error) {
		if calls != 2 {
			t.Fatal("screenshot before correction")
		}
		if err := os.WriteFile(path, []byte("controlled screenshot"), 0600); err != nil {
			return nil, err
		}
		result := map[string]any{"saved_path": path}
		bot.RecordToolInvocationCompletion(c, c.FunctionCallID(), "browser_screenshot", args, result, nil)
		return result, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	turns := NewMockLLM(ToolCallTurn("browser_evaluate", map[string]any{"expression": "missing.textContent"}), ToolCallTurn("browser_evaluate", map[string]any{"expression": "document.body.textContent"}), ToolCallTurn("browser_screenshot", map[string]any{}), TextTurn("The screenshot was saved after correcting the expression."))
	modelCalls := 0
	producer := &agentCheckModel{run: func(c context.Context, q *model.LLMRequest) iter.Seq2[*model.LLMResponse, error] {
		modelCalls++
		if modelCalls == 2 {
			raw, _ := json.Marshal(q.Contents)
			if !strings.Contains(string(raw), "TypeError") {
				t.Fatal("tool failure did not reach model", string(raw))
			}
		}
		return turns.GenerateContent(c, q, false)
	}}
	llm := &botAgentReadModel{LLM: producer, journal: journal}
	resources := &BotChatResources{Agent: agent.NewChatAgent(llm, []tool.Tool{evaluate, screenshot}, nil, ss, &agent.SystemPromptBuilder{}, false, false), AppName: studioChatAppName}
	cr := newChatRunner(req.Run.SessionID.String(), req.Bot.OwnerID.String(), resources.AppName, false)
	cr.cancel()
	cr.ctx, cr.cancel = context.WithCancel(ctx)
	defer cr.cancel()
	cr.SetEventSink(func(context.Context, ChatEvent) error { return nil })
	cr.Run(resources.Agent, ss, llm, nil, genai.NewContentFromText("Correct evaluation and save screenshot", "user"), "", false, "", nil, false)
	c := cr.Completion()
	if c.Err != nil || !c.Final || calls != 2 || c.toolResponses != 3 {
		t.Fatalf("recovery did not complete: %+v calls=%d", c, calls)
	}
	if bytes, err := os.ReadFile(path); err != nil || string(bytes) != "controlled screenshot" {
		t.Fatal("screenshot missing", err)
	}
	if journal.effectState() != store.BotReportEffectsUnknown || len(c.Report.Changed) != 0 || len(c.Report.Artifacts) != 0 {
		t.Fatal("invented independently verified effects", c.Report)
	}
}

func TestBotProgressFailureConcreteDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		cause    error
		category string
	}{
		{store.ErrBotConflict, "lease or work revision changed"},
		{store.ErrBotForbidden, "authorization was denied or revoked"},
	} {
		failed, failure := botChatFailure(bot.ErrorPermanent, errors.Join(errors.New("PRIVATE payload"), tc.cause))
		if !errors.Is(failure, tc.cause) || !strings.Contains(failed.Report.Summary, tc.category) || strings.Contains(failed.Report.Summary, "PRIVATE") {
			t.Fatal("concrete diagnostic boundary", failed, failure)
		}
	}
	cause := errors.Join(errors.New("PRIVATE provider payload"), bot.ErrProgressBoundaryUnsafe)
	result, err := botChatFailure(bot.ErrorPermanent, cause)
	if !errors.Is(err, bot.ErrProgressBoundaryUnsafe) {
		t.Fatal("cause lost")
	}
	if !strings.Contains(result.Report.Summary, "dispatch remains unsettled") {
		t.Fatal("public final lost concrete stop", result.Report.Summary)
	}
	if !strings.Contains(result.Report.Failure.TechnicalDetails, "unsettled tool or model dispatch") || strings.Contains(result.Report.Failure.TechnicalDetails, "PRIVATE") {
		t.Fatal("missing safe concrete boundary diagnostic", result.Report.Failure)
	}
}
