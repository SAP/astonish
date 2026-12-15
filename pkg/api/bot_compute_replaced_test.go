package api

import (
	"context"
	"encoding/json"
	"iter"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/adk/model"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
	"google.golang.org/genai"
)

// When the sandbox compute is replaced during a shell call, the Employee gets
// the restart feedback, inspects its preserved files and still answers; the run
// is not ended as an unsettled dispatch and no effect is invented.
func TestBotRunContinuesAfterComputeReplaced(t *testing.T) {
	ctx, req, ss := botChatTestRequest(t)
	identity := req.Policy.Identity()
	policy, err := execution.NewRunPolicy(execution.RunPolicySpec{Identity: identity, Level: execution.AutonomyScoped, ToolExecutionMode: execution.ToolExecutionTrusted, AllowedTools: []string{"shell_command"}})
	if err != nil {
		t.Fatal(err)
	}
	ctx = execution.WithRunPolicy(execution.WithBotRunIdentity(ctx, identity), policy)
	ctx = agent.WithBotPolicyRuntime(ctx, agent.BotPolicyRuntime{Guard: botChatTestGuard{}})
	ctx, _ = bot.WithToolOutcomes(ctx)
	journal := &botAgentReadJournal{}
	ctx = context.WithValue(ctx, botAgentReadJournalKey{}, journal)
	calls := 0
	shell, err := functiontool.New(functiontool.Config{Name: "shell_command", Description: "Controlled sandbox shell"}, func(c tool.Context, args map[string]any) (map[string]any, error) {
		calls++
		if calls == 1 {
			// Exactly what the trusted progress wrapper returns for a replaced call.
			result := map[string]any{"compute_restarted": true, "completed": false, "success": false, "cause": "gone", "message": "The compute environment was restarted; /workspace and installed packages are preserved. This command did not finish and may have partly run - check its outputs before re-running it."}
			if !bot.RecordToolInvocationCompletion(c, c.FunctionCallID(), "shell_command", args, result, nil, bot.ToolInvocationComputeReplaced) {
				t.Fatal("replacement completion not recorded")
			}
			return result, nil
		}
		result := map[string]any{"stdout": "x.txt\n", "exit_code": 0}
		bot.RecordToolInvocationCompletion(c, c.FunctionCallID(), "shell_command", args, result, nil)
		return result, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	turns := NewMockLLM(ToolCallTurn("shell_command", map[string]any{"command": "sleep 30"}), ToolCallTurn("shell_command", map[string]any{"command": "ls /workspace/outputs"}), TextTurn("The environment restarted mid-command; outputs/x.txt is intact and the work is done."))
	modelCalls := 0
	producer := &agentCheckModel{run: func(c context.Context, q *model.LLMRequest) iter.Seq2[*model.LLMResponse, error] {
		modelCalls++
		if modelCalls == 2 {
			raw, _ := json.Marshal(q.Contents)
			if !strings.Contains(string(raw), "compute_restarted") {
				t.Fatal("restart feedback did not reach the model", string(raw))
			}
		}
		return turns.GenerateContent(c, q, false)
	}}
	llm := &botAgentReadModel{LLM: producer, journal: journal}
	resources := &BotChatResources{Agent: agent.NewChatAgent(llm, []tool.Tool{shell}, nil, ss, &agent.SystemPromptBuilder{}, false, false), AppName: studioChatAppName}
	cr := newChatRunner(req.Run.SessionID.String(), req.Bot.OwnerID.String(), resources.AppName, false)
	cr.cancel()
	cr.ctx, cr.cancel = context.WithCancel(ctx)
	defer cr.cancel()
	cr.SetEventSink(func(context.Context, ChatEvent) error { return nil })
	cr.Run(resources.Agent, ss, llm, nil, genai.NewContentFromText("Build the package", "user"), "", false, "", nil, false)
	c := cr.Completion()
	if c.Err != nil || !c.Final || calls != 2 || c.toolResponses != 2 {
		t.Fatalf("run did not continue after replacement: err=%v final=%t calls=%d responses=%d", c.Err, c.Final, calls, c.toolResponses)
	}
	if !strings.Contains(c.FinalText, "outputs/x.txt is intact") {
		t.Fatalf("Employee answer lost: %q", c.FinalText)
	}
	if journal.effectState() != store.BotReportEffectsUnknown || len(c.Report.Changed) != 0 {
		t.Fatal("invented independently verified effects", c.Report)
	}
}
