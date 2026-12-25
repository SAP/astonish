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

func TestAgentTeamCompactionWindow(t *testing.T) {
	const big = 1_000_000
	cases := []struct {
		name string
		cfg  ChatFactoryConfig
		in   int
		want int
	}{
		{"plain chat keeps model window", ChatFactoryConfig{}, big, big},
		{"bot session capped", ChatFactoryConfig{RetainedSession: true}, big, agentTeamCompactionWindow},
		{"role turn capped", ChatFactoryConfig{OwnerSessionID: "main"}, big, agentTeamCompactionWindow},
		{"small window untouched", ChatFactoryConfig{RetainedSession: true}, 128_000, 128_000},
	}
	for _, c := range cases {
		if got := agentTeamCompactionWindowFor(c.cfg, c.in); got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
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
