package agent

import (
	"errors"
	"strings"
	"testing"

	"google.golang.org/adk/tool"
)

// A model that calls a catalog tool by name (as Qwen did with shell_command)
// is told to run it through execute_tool, not that it does not exist; a
// guessed name ("shell") is pointed at search_tools.
func TestDeferredToolCalledDirectly(t *testing.T) {
	idx := syncTestToolIndex(t, &ToolGroup{Name: "core", Tools: mockTools("shell_command", "web_fetch")})
	bridge, err := NewProgressiveToolBridge(idx)
	if err != nil {
		t.Fatal(err)
	}
	c := &ChatAgent{ToolIndex: idx, Tools: append(mockTools("read_file"), bridge...)}
	notFound := errors.New("tool 'shell_command' not found.\nAvailable tools: read_file, execute_tool")

	res, err := c.deferredToolCalledDirectly(nil, mockTool{name: "shell_command"}, nil, notFound)
	if err != nil || !strings.Contains(res["error"].(string), `execute_tool with {"name": "shell_command"`) {
		t.Fatalf("catalog tool: %v %v", res, err)
	}
	res, _ = c.deferredToolCalledDirectly(nil, mockTool{name: "shell"}, nil, errors.New("tool 'shell' not found.\nAvailable tools: read_file"))
	if !strings.Contains(res["error"].(string), "no tool named \"shell\"") || !strings.Contains(res["error"].(string), "search_tools") {
		t.Fatalf("guessed name: %v", res)
	}
	// Other tool errors, and agents without the bridge, keep ADK's handling.
	if res, err := c.deferredToolCalledDirectly(nil, mockTool{name: "web_fetch"}, nil, errors.New("fetch failed")); res != nil || err != nil {
		t.Fatalf("ordinary error intercepted: %v %v", res, err)
	}
	direct := &ChatAgent{ToolIndex: idx, Tools: mockTools("read_file", "shell_command")}
	if res, _ := direct.deferredToolCalledDirectly(nil, mockTool{name: "nope"}, nil, errors.New("tool 'nope' not found.\nAvailable tools: read_file")); res != nil {
		t.Fatalf("code mode (no bridge) intercepted: %v", res)
	}
	var _ tool.Tool = mockTool{}
}
