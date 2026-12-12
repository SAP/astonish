package api

import (
	"encoding/json"
	"reflect"
	"testing"

	"google.golang.org/genai"
)

// Exercise the exact scalar responses observed in ordinary Chat, through both
// live ChatEvent JSON and persisted/reloaded FunctionResponse projection.
func TestChatScalarToolResultProjection(t *testing.T) {
	for _, tc := range []struct {
		name     string
		response map[string]any
		want     any
	}{
		{"successful evaluate", map[string]any{"result": "Clicked Agree", "type": "string"}, "Clicked Agree"},
		{"EOF error", map[string]any{"error": "EOF"}, map[string]any{"error": "EOF"}},
		{"closed pipe", map[string]any{"error": "failed to get browser page: failed to create page: write |1: file already closed"}, map[string]any{"error": "failed to get browser page: failed to create page: write |1: file already closed"}},
		{"error with partial output", map[string]any{"error": "EOF", "result": "partial"}, map[string]any{"error": "EOF", "result": "partial"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			event := textEvent("scalar-turn", "user", "")
			event.Content.Parts = []*genai.Part{{FunctionResponse: &genai.FunctionResponse{ID: "scalar-call", Name: "browser_evaluate", Response: tc.response}}}
			persisted, err := json.Marshal(event)
			if err != nil {
				t.Fatal(err)
			}
			restored := textEvent("", "", "")
			if err := json.Unmarshal(persisted, restored); err != nil {
				t.Fatal(err)
			}
			messages := eventsToMessages(testEvents{restored}, nil)
			if len(messages) != 1 || !reflect.DeepEqual(messages[0].ToolResult, tc.want) {
				t.Fatalf("restored result = %#v, want %#v", messages, tc.want)
			}
			live := ChatEvent{Type: "tool_result", Data: map[string]any{"name": "browser_evaluate", "result": summarizeToolResult(tc.response)}}
			wire, err := json.Marshal(live)
			if err != nil {
				t.Fatal(err)
			}
			var decoded ChatEvent
			if err := json.Unmarshal(wire, &decoded); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(decoded.Data["result"], tc.want) {
				t.Fatalf("live result = %#v, want %#v", decoded.Data["result"], tc.want)
			}
		})
	}
}
