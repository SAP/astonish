package agent

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	adkagent "google.golang.org/adk/agent"
	"google.golang.org/adk/model"
	"google.golang.org/adk/session"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
	"google.golang.org/genai"
)

// Reproduce the live pr-review failure through the actual ADK model/tool loop.
func TestDiscoveryFeedbackBoundsAndRecovery(t *testing.T) {
	args := map[string]any{"name": "pr-review"}
	t.Run("failed direct to deferred", func(t *testing.T) {
		g := newToolDiscoveryGuard()
		if out := g.beforeCall("skill_lookup", args); out != nil {
			t.Fatal(out)
		}
		g.recordResult("skill_lookup", args, map[string]any{"error": "unavailable"}, nil)
		if out := g.beforeCall(executeToolName, map[string]any{"name": "skill_lookup", "arguments": args}); out != nil {
			t.Fatalf("failed direct blocks bridge: %v", out)
		}
		g.recordResult("skill_lookup", args, map[string]any{"content": "instructions"}, nil)
		if out := g.beforeCall("skill_lookup", args); out["already_loaded"] != true || out["recoverable"] != true {
			t.Fatal(out)
		}
	})
	t.Run("total execution budget", func(t *testing.T) {
		g := newToolDiscoveryGuard()
		for i := 1; i <= maxDiscoveryCallsPerTurn; i++ {
			out := g.beforeCall("search_tools", map[string]any{"query": fmt.Sprint(i)})
			if i < maxDiscoveryCallsPerTurn && out != nil {
				t.Fatal(out)
			}
			if i == maxDiscoveryCallsPerTurn && (out == nil || !errors.Is(g.validateHistory(nil), errToolDiscoveryLoop)) {
				t.Fatal("budget not terminal")
			}
		}
	})
	t.Run("parallel reservations", func(t *testing.T) {
		g := newToolDiscoveryGuard()
		var executed atomic.Int32
		var wg sync.WaitGroup
		for i := 0; i < 20; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if g.beforeCall("skill_lookup", args) == nil {
					executed.Add(1)
				}
			}()
		}
		wg.Wait()
		if executed.Load() != 1 || !errors.Is(g.validateHistory(nil), errToolDiscoveryLoop) {
			t.Fatalf("executed=%d", executed.Load())
		}
	})
	t.Run("new invocation never reuses success", func(t *testing.T) {
		g := newToolDiscoveryGuard()
		g.recordResult("skill_lookup", args, map[string]any{"content": "instructions"}, nil)
		if out := newToolDiscoveryGuard().beforeCall("skill_lookup", args); out != nil {
			t.Fatal(out)
		}
	})
}
func TestChatAgentRunDuplicatePRReviewRecovers(t *testing.T) {
	for _, scenario := range []struct {
		name                                     string
		codeMode, bridge, parallel, failedDirect bool
	}{
		{name: "chat"}, {name: "code", codeMode: true}, {name: "bridge", bridge: true}, {name: "failed-direct", bridge: true, failedDirect: true}, {name: "parallel", parallel: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			codeMode := scenario.codeMode
			service := session.InMemoryService()
			var lookups, productive atomic.Int32
			skill, err := functiontool.New(functiontool.Config{Name: "skill_lookup", Description: "load skill"}, func(_ tool.Context, _ struct {
				Name string `json:"name"`
			}) (map[string]any, error) {
				lookups.Add(1)
				if scenario.failedDirect && lookups.Load() == 1 {
					return map[string]any{"error": "unavailable direct transport"}, nil
				}
				return map[string]any{"content": "PR review instructions"}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			read, err := functiontool.New(functiontool.Config{Name: "read_file", Description: "read source"}, func(_ tool.Context, _ struct {
				Path string `json:"path"`
			}) (map[string]any, error) {
				productive.Add(1)
				return map[string]any{"content": "source"}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			llm := &memoryCaptureModel{respond: func(_ context.Context, i int, req *model.LLMRequest) (*model.LLMResponse, error) {
				if scenario.parallel && i > 0 {
					i++
				}
				if i == 2 && !scenario.failedDirect {
					found := false
					for _, c := range req.Contents {
						for _, p := range c.Parts {
							if p.FunctionResponse != nil && p.FunctionResponse.Response["status"] == "blocked_duplicate_discovery" {
								if p.FunctionResponse.Response["recoverable"] != true {
									return nil, fmt.Errorf("duplicate feedback is terminal")
								}
								if !scenario.parallel && p.FunctionResponse.Response["already_loaded"] != true {
									return nil, fmt.Errorf("successful skill was not tracked")
								}
								found = true
							}
						}
					}
					if !found {
						return nil, fmt.Errorf("duplicate skill did not return recoverable feedback")
					}
				}
				if i >= 3 {
					return &model.LLMResponse{Content: genai.NewContentFromText("Review completed", genai.RoleModel), TurnComplete: true}, nil
				}
				name, args := "skill_lookup", map[string]any{"name": "pr-review"}
				if i == 2 {
					name, args = "read_file", map[string]any{"path": "source.go"}
				}
				if scenario.bridge && i == 1 {
					name, args = executeToolName, map[string]any{"name": "skill_lookup", "arguments": `{"name":"pr-review"}`}
				}
				parts := []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: fmt.Sprintf("call-%d", i), Name: name, Args: args}}}
				if scenario.parallel && i == 0 {
					parts = append(parts, &genai.Part{FunctionCall: &genai.FunctionCall{ID: "duplicate", Name: name, Args: map[string]any{"name": "pr-review"}}})
				}
				return &model.LLMResponse{Content: &genai.Content{Role: "model", Parts: parts}, TurnComplete: true}, nil
			}}
			catalog := []tool.Tool{skill, read}
			if scenario.bridge {
				bridge, err := NewProgressiveToolBridge(nil)
				if err != nil {
					t.Fatal(err)
				}
				catalog = append(catalog, bridge...)
			}
			chat := NewChatAgent(llm, catalog, nil, service, &SystemPromptBuilder{CustomPrompt: "CORE", CodeMode: codeMode}, false, false)
			runner := memoryTestRunner(t, chat, service)
			final := false
			for event, err := range runner.Run(WithPromptOverrides(context.Background(), &PromptOverrides{AdditionalTools: []tool.Tool{skill}}), "u", "loop", genai.NewContentFromText("review this PR", genai.RoleUser), adkagent.RunConfig{}) {
				if err != nil {
					t.Fatalf("duplicate successful pr-review aborted turn: %v", err)
				}
				if event != nil && event.Content != nil {
					for _, p := range event.Content.Parts {
						if p.Text == "Review completed" {
							final = true
						}
					}
				}
			}
			wantLookups := int32(1)
			if scenario.failedDirect {
				wantLookups = 2
			}
			if !final || lookups.Load() != wantLookups || productive.Load() != 1 {
				t.Fatalf("final=%v lookups=%d productive=%d", final, lookups.Load(), productive.Load())
			}
		})
	}
}
