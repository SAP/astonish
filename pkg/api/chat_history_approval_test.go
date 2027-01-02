package api

import (
	"encoding/json"
	"testing"

	"google.golang.org/genai"
)

// An authorization prompt (awaiting_approval) is restored as an approval
// message with its options, kind, paths and arguments, not as prose, so a
// reopened session still offers the choice. It survives a JSON round trip
// (the transcript on disk stores options as []any).
func TestEventsToMessagesRestoresApproval(t *testing.T) {
	call := textEvent("inv", "model", "")
	call.Content.Parts = []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "c1", Name: "read_file", Args: map[string]any{"path": "/x/a.md"}}}}
	prompt := textEvent("inv", "model", "`read_file` wants to access files outside the project directory:\n  • /x/a.md\n")
	prompt.Actions.StateDelta = map[string]any{
		"awaiting_approval": true,
		"approval_tool":     "read_file",
		"approval_kind":     "folder",
		"approval_options":  []string{"Allow once", "Always allow this folder", "Always allow any folder for this session", "Deny"},
		"approval_paths":    []string{"/x/a.md"},
		"approval_args":     map[string]any{"path": "/x/a.md"},
	}
	raw, err := json.Marshal(prompt)
	if err != nil {
		t.Fatal(err)
	}
	restored := textEvent("", "", "")
	if err := json.Unmarshal(raw, restored); err != nil {
		t.Fatal(err)
	}
	msgs := eventsToMessages(testEvents{call, restored}, nil)
	if len(msgs) != 2 || msgs[0].Type != "tool_call" {
		t.Fatalf("messages = %+v", msgs)
	}
	a := msgs[1]
	if a.Type != "approval" || a.ToolName != "read_file" || a.ApprovalKind != "folder" || len(a.ApprovalOptions) != 4 || a.ApprovalOptions[0] != "Allow once" {
		t.Fatalf("approval = %+v", a)
	}
	if len(a.ApprovalPaths) != 1 || a.ApprovalPaths[0] != "/x/a.md" || a.ApprovalArgs["path"] != "/x/a.md" {
		t.Fatalf("approval details = %+v", a)
	}
	if a.Content == "" {
		t.Fatal("approval lost its prompt text")
	}
}

// Without options an awaiting_approval event is ordinary prose.
func TestEventsToMessagesApprovalNeedsOptions(t *testing.T) {
	ev := textEvent("inv", "model", "waiting")
	ev.Actions.StateDelta = map[string]any{"awaiting_approval": true, "approval_tool": "x"}
	msgs := eventsToMessages(testEvents{ev}, nil)
	if len(msgs) != 1 || msgs[0].Type != "agent" || msgs[0].Content != "waiting" {
		t.Fatalf("messages = %+v", msgs)
	}
}
