package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	adkagent "google.golang.org/adk/agent"
	"google.golang.org/adk/model"
	"google.golang.org/adk/session"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
	"google.golang.org/genai"
)

func TestToolDiscoveryGuardStopsRepeatedIdenticalCalls(t *testing.T) {
	guard := newToolDiscoveryGuard()
	if err := guard.validateHistory(nil); err != nil {
		t.Fatal(err)
	}
	var contents []*genai.Content
	// The second attempt receives feedback; persistent repetition stops dispatch.
	for i := 1; i <= maxIdenticalDiscoveryCalls; i++ {
		contents = append(contents, &genai.Content{Role: "model", Parts: []*genai.Part{{
			FunctionCall: &genai.FunctionCall{ID: fmt.Sprintf("call-%d", i), Name: "search_tools", Args: map[string]any{"query": "cinematic documentary"}},
		}}})
		err := guard.validateHistory(contents)
		if i < maxIdenticalDiscoveryCalls && err != nil {
			t.Fatalf("first discovery unexpectedly blocked: %v", err)
		}
		if i == maxIdenticalDiscoveryCalls && !errors.Is(err, errToolDiscoveryLoop) {
			t.Fatalf("second discovery error = %v, want errToolDiscoveryLoop", err)
		}
	}
}

func TestToolDiscoveryGuardStopsNonProgressingDiscoveryCycle(t *testing.T) {
	guard := newToolDiscoveryGuard()
	if err := guard.validateHistory(nil); err != nil {
		t.Fatal(err)
	}
	var contents []*genai.Content
	for i := 1; i <= 12; i++ {
		name := []string{"search_tools", "describe_tools"}[(i-1)%2]
		contents = append(contents, &genai.Content{Role: "model", Parts: []*genai.Part{{
			FunctionCall: &genai.FunctionCall{ID: fmt.Sprintf("call-%d", i), Name: name, Args: map[string]any{"attempt": i}},
		}}})
		err := guard.validateHistory(contents)
		if i < 12 && err != nil {
			t.Fatalf("call %d unexpectedly blocked: %v", i, err)
		}
		if i == 12 && !errors.Is(err, errToolDiscoveryLoop) {
			t.Fatalf("discovery budget error = %v, want errToolDiscoveryLoop", err)
		}
	}
}

func TestToolDiscoveryGuardValidatesMixedHistoryAndExecuteTool(t *testing.T) {
	guard := newToolDiscoveryGuard()
	if err := guard.validateHistory(nil); err != nil {
		t.Fatalf("initialize history: %v", err)
	}

	var contents []*genai.Content
	for i := 0; i < maxDiscoveryCallsPerTurn; i++ {
		name := []string{"search_tools", "describe_tools"}[i%2]
		args := map[string]any{"attempt": i}
		contents = append(contents, &genai.Content{Role: "model", Parts: []*genai.Part{{
			FunctionCall: &genai.FunctionCall{ID: fmt.Sprintf("call-%d", i), Name: name, Args: args},
		}}})
	}
	// Skill reads count by their underlying tool also through execute_tool:
	// wrapped skill_lookup calls are budget-exempt exactly like direct ones,
	// so the budget error below comes from the search/describe calls alone.
	for i := 0; i < maxDiscoveryCallsPerTurn; i++ {
		contents = append(contents, &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: fmt.Sprintf("skill-%d", i), Name: executeToolName,
			Args: map[string]any{"name": "skill_lookup", "arguments": map[string]any{"name": "s", "file": fmt.Sprintf("f%d.md", i)}}}}}})
	}

	err := guard.validateHistory(contents)
	if !errors.Is(err, errToolDiscoveryLoop) {
		t.Fatalf("validateHistory error = %v, want errToolDiscoveryLoop", err)
	}
}

// TestToolDiscoveryGuardSkillReadsDoNotSpendBudget: loading a skill and its
// files is the work an agent must do, not a capability search. A role that
// reads a multi-file skill and then needs a few tool searches keeps going;
// an identical skill read repeated is still stopped.
func TestToolDiscoveryGuardSkillReadsDoNotSpendBudget(t *testing.T) {
	guard := newToolDiscoveryGuard()
	if err := guard.validateHistory(nil); err != nil {
		t.Fatal(err)
	}
	var contents []*genai.Content
	add := func(name string, args map[string]any) {
		contents = append(contents, &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: fmt.Sprint(len(contents)), Name: name, Args: args}}}})
	}
	for i := 0; i < 20; i++ {
		add("skill_lookup", map[string]any{"name": "cinematic-explainer", "file": fmt.Sprintf("references/f%d.md", i)})
		if r := guard.beforeCall("skill_lookup", map[string]any{"name": "cinematic-explainer", "file": fmt.Sprintf("references/f%d.md", i)}); r != nil {
			t.Fatalf("skill read %d blocked: %v", i, r)
		}
	}
	for i := 0; i < maxDiscoveryCallsPerTurn-1; i++ {
		add("search_tools", map[string]any{"query": fmt.Sprint("q", i)})
		if r := guard.beforeCall("search_tools", map[string]any{"query": fmt.Sprint("q", i)}); r != nil {
			t.Fatalf("search %d blocked after skill reads: %v", i, r)
		}
	}
	if err := guard.validateHistory(contents); err != nil {
		t.Fatalf("skill reads spent the discovery budget: %v", err)
	}
	same := map[string]any{"name": "cinematic-explainer"}
	for i := 0; i < maxIdenticalDiscoveryCalls; i++ {
		add("skill_lookup", same)
	}
	if err := guard.validateHistory(contents); !errors.Is(err, errToolDiscoveryLoop) {
		t.Fatalf("identical skill reads not stopped: %v", err)
	}
}

func TestToolDiscoveryGuardAllowsDirectFailureThenDeferredSuccess(t *testing.T) {
	guard := newToolDiscoveryGuard()
	if err := guard.validateHistory(nil); err != nil {
		t.Fatalf("initialize history: %v", err)
	}

	args := map[string]any{"name": "cinematic-documentary"}
	contents := []*genai.Content{
		{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "direct", Name: "skill_lookup", Args: args}}}},
		{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "deferred", Name: executeToolName, Args: map[string]any{"name": "skill_lookup", "arguments": args}}}}},
	}
	if err := guard.validateHistory(contents); err != nil {
		t.Fatalf("successful deferred retry after unavailable direct tool was blocked: %v", err)
	}
}

func TestToolDiscoveryGuardDoesNotRecountFailedPriorTurn(t *testing.T) {
	guard := newToolDiscoveryGuard()
	priorTurn := []*genai.Content{
		{Role: "user", Parts: []*genai.Part{{Text: "create a large documentary"}}},
		{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "old-1", Name: "search_tools", Args: map[string]any{"query": "cinematic documentary"}}}}},
		{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "old-2", Name: "search_tools", Args: map[string]any{"query": "cinematic documentary"}}}}},
		{Role: "user", Parts: []*genai.Part{{Text: "continue"}}},
	}
	if err := guard.validateHistory(priorTurn); err != nil {
		t.Fatalf("baseline prior failed turn: %v", err)
	}

	current := append(append([]*genai.Content{}, priorTurn...),
		&genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "new-1", Name: "read_file", Args: map[string]any{"path": "report.md"}}}}},
	)
	if err := guard.validateHistory(current); err != nil {
		t.Fatalf("productive recovery after prior failed turn was blocked: %v", err)
	}
}

func TestToolDiscoveryGuardIgnoresProductiveTools(t *testing.T) {
	guard := newToolDiscoveryGuard()
	if err := guard.validateHistory(nil); err != nil {
		t.Fatal(err)
	}
	var contents []*genai.Content
	for i := 0; i < maxDiscoveryCallsPerTurn*2; i++ {
		contents = append(contents, &genai.Content{Role: "model", Parts: []*genai.Part{{
			FunctionCall: &genai.FunctionCall{Name: "read_file", Args: map[string]any{"path": "file.go"}},
		}}})
		if err := guard.validateHistory(contents); err != nil {
			t.Fatalf("productive tool call %d blocked: %v", i+1, err)
		}
	}
}

func TestChatAgentRunStopsRepeatedDiscoveryLoop(t *testing.T) {
	service := session.InMemoryService()
	var executions atomic.Int32
	discovery, err := functiontool.New(
		functiontool.Config{Name: "search_tools", Description: "find tools"},
		func(_ tool.Context, _ struct {
			Query string `json:"query"`
		}) (map[string]any, error) {
			executions.Add(1)
			return map[string]any{"count": 0, "message": "No matching tools found"}, nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	llm := &memoryCaptureModel{respond: func(_ context.Context, i int, _ *model.LLMRequest) (*model.LLMResponse, error) {
		if i > 10 {
			return nil, fmt.Errorf("test safety cap: executions=%d", executions.Load())
		}
		return &model.LLMResponse{
			Content: &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{
				ID:   fmt.Sprintf("call-%d", i),
				Name: "search_tools",
				Args: map[string]any{"query": "cinematic documentary"},
			}}}},
			TurnComplete: true,
		}, nil
	}}
	chat := NewChatAgent(llm, []tool.Tool{discovery}, nil, service, &SystemPromptBuilder{CustomPrompt: "CORE"}, false, false)
	runner := memoryTestRunner(t, chat, service)

	var runErr error
	for _, err := range runner.Run(context.Background(), "u", "loop", genai.NewContentFromText("continue", genai.RoleUser), adkagent.RunConfig{}) {
		if err != nil {
			runErr = err
			break
		}
	}
	if !errors.Is(runErr, errToolDiscoveryLoop) && (runErr == nil || !strings.Contains(runErr.Error(), errToolDiscoveryLoop.Error())) {
		t.Fatalf("run error = %v, want tool discovery loop error", runErr)
	}
	if got := executions.Load(); got != 1 {
		t.Fatalf("tool executions = %d, want one before duplicate suppression", got)
	}
	if got := len(llm.requests); got != maxIdenticalDiscoveryCalls {
		t.Fatalf("provider calls = %d, want %d; the next dispatch must be blocked", got, maxIdenticalDiscoveryCalls)
	}
}
