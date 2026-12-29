package agent

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"

	"github.com/SAP/astonish/pkg/common"
	"github.com/SAP/astonish/pkg/skills"

	adkagent "google.golang.org/adk/agent"
	"google.golang.org/adk/agent/llmagent"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

// maxToolResponseBytes is the maximum size of a single tool response before
// it gets truncated. 50KB is generous enough for most useful tool outputs
// while preventing oversized responses (e.g., file_tree on /) from blowing
// up the model's context window and causing 400 errors.
const maxToolResponseBytes = 50 * 1024 // 50KB

// skillResponseMaxBytes is the response cap for skill_lookup: skill files are
// instructions the agent must follow in full, and skill_lookup already bounds
// each file at skills.MaxSkillFileBytes. The extra room covers JSON escaping
// and the result's other fields.
const skillResponseMaxBytes = skills.MaxSkillFileBytes*2 + 64*1024

// toolResponseLimitFor returns the response cap for a tool.
func toolResponseLimitFor(name string) int {
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:] // group-qualified deferred name, e.g. skill/skill_lookup
	}
	if name == "skill_lookup" {
		return skillResponseMaxBytes
	}
	return maxToolResponseBytes
}

// TruncateToolResponsesCallback returns a BeforeModelCallback that scans the
// conversation history for oversized FunctionResponse parts and truncates them.
// This is a safety net that prevents a single large tool response from causing
// a 400 Bad Request when the payload exceeds the model's limits.
//
// The truncation replaces the original response map with a trimmed version
// that includes the first portion of the content plus a truncation notice.
func TruncateToolResponsesCallback() llmagent.BeforeModelCallback {
	return func(_ adkagent.CallbackContext, req *model.LLMRequest) (*model.LLMResponse, error) {
		if req == nil || len(req.Contents) == 0 {
			return nil, nil
		}

		// execute_tool runs a deferred tool; its response limit is the inner
		// tool's, found through the matching call.
		inner := executeToolTargets(req.Contents)
		for _, content := range req.Contents {
			if content == nil {
				continue
			}
			for _, part := range content.Parts {
				if part == nil || part.FunctionResponse == nil {
					continue
				}
				truncateFunctionResponseAs(part, inner[part.FunctionResponse.ID])
			}
		}

		return nil, nil // proceed with (potentially truncated) contents
	}
}

// executeToolTargets maps execute_tool call IDs to the tool each one ran.
func executeToolTargets(contents []*genai.Content) map[string]string {
	out := map[string]string{}
	for _, c := range contents {
		if c == nil {
			continue
		}
		for _, p := range c.Parts {
			if p == nil || p.FunctionCall == nil || p.FunctionCall.Name != executeToolName || p.FunctionCall.ID == "" {
				continue
			}
			if name, _, err := common.NormalizeExecuteToolArgs(p.FunctionCall.Args); err == nil && name != "" {
				out[p.FunctionCall.ID] = name
			}
		}
	}
	return out
}

// truncateFunctionResponse checks if a FunctionResponse part's serialized
// size exceeds the limit and replaces it with a truncated version if so.
func truncateFunctionResponse(part *genai.Part) { truncateFunctionResponseAs(part, "") }

// truncateFunctionResponseAs truncates using logical's limit when set (the
// tool an execute_tool call ran), otherwise the response's own tool name.
func truncateFunctionResponseAs(part *genai.Part, logical string) {
	fr := part.FunctionResponse
	if fr == nil || fr.Response == nil {
		return
	}

	// Serialize to check size
	data, err := json.Marshal(fr.Response)
	if err != nil {
		return
	}

	name := fr.Name
	if logical != "" {
		name = logical
	}
	limit := toolResponseLimitFor(name)
	if len(data) <= limit {
		return // within limits
	}

	originalSize := len(data)
	toolName := fr.Name

	// Truncate the serialized JSON to the limit, then wrap in a new response
	truncated := string(data[:limit])

	slog.Info("truncating tool response", "component", "tool-truncate", "tool", toolName, "original_bytes", originalSize, "truncated_bytes", limit)

	notice := fmt.Sprintf("Response truncated from %d to %d bytes: the end of the output is MISSING. ", originalSize, limit)
	// Keep the paging hint (read_file's "range"/"total_lines") visible so
	// the model knows how much it has not seen and where to continue.
	if r, ok := fr.Response["range"].(string); ok && r != "" {
		notice += "The tool reported: " + r + ". "
	}
	if n, ok := fr.Response["total_lines"]; ok {
		notice += fmt.Sprintf("The file has %v lines. ", n)
	}
	notice += "Read it in smaller parts (read_file offset/limit of about 150 lines, or grep_search for the section you need) before relying on it."
	fr.Response = map[string]any{
		"_truncated": notice,
		"output":     truncated,
	}
}
