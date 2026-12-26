package agent

import (
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/skills"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

func responsePart(name, content string) *genai.Part {
	return &genai.Part{FunctionResponse: &genai.FunctionResponse{Name: name, Response: map[string]any{"content": content}}}
}

// TestTruncateKeepsLargeSkillFiles: a 350 KB skill reference (the size of a
// real workflow.md) reaches the model whole; other tools keep the 50 KB cap.
func TestTruncateKeepsLargeSkillFiles(t *testing.T) {
	body := strings.Repeat("workflow rule line\n", 350*1024/19)
	skill := responsePart("skill_lookup", body)
	truncateFunctionResponse(skill)
	if got, _ := skill.FunctionResponse.Response["content"].(string); got != body {
		t.Fatalf("skill_lookup response was truncated (%d of %d bytes)", len(got), len(body))
	}

	other := responsePart("read_file", body)
	truncateFunctionResponse(other)
	if _, cut := other.FunctionResponse.Response["_truncated"]; !cut {
		t.Fatal("other tools must keep the 50 KB cap")
	}

	// Beyond the skill bound the safety net still applies.
	huge := responsePart("skill_lookup", strings.Repeat("x", skills.MaxSkillFileBytes*3))
	truncateFunctionResponse(huge)
	if _, cut := huge.FunctionResponse.Response["_truncated"]; !cut {
		t.Fatal("an oversized skill_lookup response must still be truncated")
	}
}

// TestTruncateKeepsSkillFileThroughExecuteTool: a Bot Employee calls deferred
// skill_lookup through execute_tool; its response keeps the skill limit.
func TestTruncateKeepsSkillFileThroughExecuteTool(t *testing.T) {
	body := strings.Repeat("workflow rule line\n", 350*1024/19)
	for _, inner := range []string{"skill_lookup", "skill/skill_lookup"} {
		call := &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "c1", Name: executeToolName, Args: map[string]any{"name": inner, "arguments": map[string]any{"name": "kit", "file": "references/workflow.md"}}}}}}
		resp := &genai.Content{Role: "user", Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{ID: "c1", Name: executeToolName, Response: map[string]any{"content": body}}}}}
		other := &genai.Content{Role: "user", Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{ID: "c2", Name: executeToolName, Response: map[string]any{"content": body}}}}}
		req := &model.LLMRequest{Contents: []*genai.Content{call, resp, other}}
		if _, err := TruncateToolResponsesCallback()(nil, req); err != nil {
			t.Fatal(err)
		}
		if got, _ := resp.Parts[0].FunctionResponse.Response["content"].(string); got != body {
			t.Fatalf("%s via execute_tool was truncated (%d of %d bytes)", inner, len(got), len(body))
		}
		if _, cut := other.Parts[0].FunctionResponse.Response["_truncated"]; !cut {
			t.Fatal("an unknown execute_tool response keeps the 50 KB cap")
		}
	}
}

func TestTruncateNoticeKeepsReadFilePaging(t *testing.T) {
	part := &genai.Part{FunctionResponse: &genai.FunctionResponse{Name: "read_file", Response: map[string]any{
		"content":     strings.Repeat("line\n", 20000),
		"range":       "lines 1-400 of 2751 (auto-capped; this file is large. Read more with offset=401)",
		"total_lines": 2751,
	}}}
	truncateFunctionResponse(part)
	notice, _ := part.FunctionResponse.Response["_truncated"].(string)
	for _, want := range []string{"MISSING", "lines 1-400 of 2751", "2751 lines", "offset/limit"} {
		if !strings.Contains(notice, want) {
			t.Errorf("notice missing %q: %s", want, notice)
		}
	}
}
