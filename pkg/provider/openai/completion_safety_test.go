package openai

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/SAP/astonish/pkg/provider/llmerror"
	"google.golang.org/adk/model"
)

func TestChatCompletionReasoningAndInvalidTools(t *testing.T) {
	for _, tt := range []struct {
		name, finish string
		message      map[string]any
		recoverable  bool
	}{
		{"reasoning_length", "length", map[string]any{"reasoning_content": "private thought"}, true},
		{"reasoning_stop", "stop", map[string]any{"reasoning_content": "private thought"}, true},
		{"bad_tool_arguments", "tool_calls", map[string]any{"tool_calls": []any{map[string]any{"id": "a", "function": map[string]any{"name": "lookup", "arguments": `{"q":`}}}}, false},
		{"legacy_tool", "stop", map[string]any{"function_call": map[string]any{"name": "lookup", "arguments": "{}"}}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"finish_reason": tt.finish, "message": tt.message}}, "usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 20, "total_tokens": 30}})
			p, _ := safetyProvider(string(raw), false)
			count := 0
			for response, err := range p.GenerateContent(context.Background(), &model.LLMRequest{}, false) {
				count++
				if err == nil || llmerror.IsRecoverableEmptyCompletion(err) != tt.recoverable {
					t.Errorf("error=%v recovery=%v", err, llmerror.IsRecoverableEmptyCompletion(err))
				}
				if response == nil || response.UsageMetadata == nil || response.UsageMetadata.TotalTokenCount != 30 {
					t.Fatalf("response=%+v", response)
				}
				if response.Content != nil {
					for _, part := range response.Content.Parts {
						if part.FunctionCall != nil {
							t.Error("invalid tool batch published")
						}
						if part.Text != "" && !part.Thought {
							t.Error("thought promoted to visible text")
						}
					}
				}
			}
			if count != 1 {
				t.Errorf("yields=%d", count)
			}
		})
	}
}

// Non-streaming Chat Completions must normalize "" / null arguments to a
// non-nil empty map (matching streaming and Responses), keep real arguments,
// and stay all-or-none when any call in the batch is invalid.
func TestChatCompletionZeroArgumentTools(t *testing.T) {
	tool := func(id, name, args string) map[string]any {
		return map[string]any{"id": id, "type": "function", "function": map[string]any{"name": name, "arguments": args}}
	}
	generate := func(t *testing.T, calls ...any) (*model.LLMResponse, error) {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"finish_reason": "tool_calls", "message": map[string]any{"role": "assistant", "tool_calls": calls}}}})
		p, _ := safetyProvider(string(raw), false)
		var resp *model.LLMResponse
		var gotErr error
		n := 0
		for r, err := range p.GenerateContent(context.Background(), &model.LLMRequest{}, false) {
			n++
			resp, gotErr = r, err
		}
		if n != 1 {
			t.Fatalf("yields=%d", n)
		}
		return resp, gotErr
	}

	t.Run("normalized", func(t *testing.T) {
		resp, err := generate(t,
			tool("a", "browser_snapshot", "null"),
			tool("b", "browser_take_screenshot", ""),
			tool("c", "browser_navigate", `{"url":"http://localhost:8765"}`))
		if err != nil {
			t.Fatalf("err=%v", err)
		}
		args := map[string]map[string]any{}
		for _, part := range resp.Content.Parts {
			if part.FunctionCall != nil {
				args[part.FunctionCall.ID] = part.FunctionCall.Args
			}
		}
		if len(args) != 3 {
			t.Fatalf("calls=%v", args)
		}
		for _, id := range []string{"a", "b"} {
			if args[id] == nil || len(args[id]) != 0 {
				t.Errorf("call %s args=%#v, want non-nil empty map", id, args[id])
			}
		}
		if args["c"]["url"] != "http://localhost:8765" {
			t.Errorf("call c args=%#v", args["c"])
		}
	})

	t.Run("all_or_none", func(t *testing.T) {
		resp, err := generate(t, tool("a", "browser_snapshot", "null"), tool("b", "lookup", `{"q":`))
		if err == nil {
			t.Fatal("expected error for invalid batch member")
		}
		if resp != nil && resp.Content != nil {
			for _, part := range resp.Content.Parts {
				if part.FunctionCall != nil {
					t.Fatalf("invalid batch published call %s", part.FunctionCall.ID)
				}
			}
		}
	})
}
