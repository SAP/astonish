package launcher

import (
	"testing"

	"github.com/SAP/astonish/pkg/agent"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
)

func teamTestTool(t *testing.T, name string) tool.Tool {
	t.Helper()
	tl, err := functiontool.New(functiontool.Config{Name: name, Description: name}, func(tool.Context, struct{}) (map[string]any, error) { return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	return tl
}

func viewToolNames(v ChatToolView) map[string]bool {
	names := map[string]bool{}
	for _, tl := range v.Tools {
		names[tl.Name()] = true
	}
	for _, g := range v.Groups {
		for _, tl := range g.Tools {
			names[tl.Name()] = true
		}
	}
	return names
}

func TestRestrictToolViewKeepsConfiguredSearchForWeb(t *testing.T) {
	search := teamTestTool(t, "perplexity_web_search")
	fetch := teamTestTool(t, "web_fetch")
	mcpTool := teamTestTool(t, "jira_search")
	view := ChatToolView{Groups: map[string]*agent.ToolGroup{
		"configured_search": {Name: "configured_search", Tools: []tool.Tool{search}},
		"web":               {Name: "web", Tools: []tool.Tool{fetch}},
		"jira":              {Name: "jira", Tools: []tool.Tool{mcpTool}},
	}}

	web := viewToolNames(restrictToolViewToGroups(view, []string{"web", "files"}))
	if !web["perplexity_web_search"] || !web["web_fetch"] {
		t.Fatalf("web role must see the configured search tool: %v", web)
	}
	if web["jira_search"] {
		t.Fatalf("MCP tools still require the mcp group: %v", web)
	}
	if mcpOnly := viewToolNames(restrictToolViewToGroups(view, []string{"mcp"})); mcpOnly["perplexity_web_search"] {
		t.Fatalf("configured search is a web tool, not an MCP one: %v", mcpOnly)
	}
}

func TestHasToolDiscovery(t *testing.T) {
	if hasToolDiscovery([]tool.Tool{teamTestTool(t, "read_file")}) {
		t.Fatal("no discovery tool present")
	}
	if !hasToolDiscovery(nil, []tool.Tool{teamTestTool(t, "execute_tool")}) {
		t.Fatal("execute_tool means discovery is available")
	}
}

func TestRestrictToolViewKeepsViewImageForFiles(t *testing.T) {
	view := ChatToolView{Groups: map[string]*agent.ToolGroup{
		"core": {Name: "core", Tools: []tool.Tool{teamTestTool(t, "view_image")}},
	}}
	if files := viewToolNames(restrictToolViewToGroups(view, []string{"files"})); !files["view_image"] {
		t.Fatalf("files role must keep view_image: %v", files)
	}
	if web := viewToolNames(restrictToolViewToGroups(view, []string{"web"})); web["view_image"] {
		t.Fatalf("web-only role must not get view_image: %v", web)
	}
}

// TestRestrictToolViewAlwaysKeepsSkillLookup: every Bot role can load the
// skills it must follow, whatever its tool groups.
func TestRestrictToolViewAlwaysKeepsSkillLookup(t *testing.T) {
	view := ChatToolView{Groups: map[string]*agent.ToolGroup{
		"skill": {Name: "skill", Tools: []tool.Tool{teamTestTool(t, "skill_lookup")}},
	}}
	for _, groups := range [][]string{{"files"}, {"web"}, {"browser"}, {"files", "shell"}} {
		if got := viewToolNames(restrictToolViewToGroups(view, groups)); !got["skill_lookup"] {
			t.Fatalf("groups %v lost skill_lookup: %v", groups, got)
		}
	}
}
