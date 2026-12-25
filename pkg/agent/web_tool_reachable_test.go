package agent

import (
	"testing"

	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
)

func reachTool(t *testing.T, name string) tool.Tool {
	t.Helper()
	tl, err := functiontool.New(functiontool.Config{Name: name, Description: name}, func(tool.Context, struct{}) (map[string]any, error) { return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	return tl
}

func TestWebToolReachable(t *testing.T) {
	c := &ChatAgent{Tools: []tool.Tool{reachTool(t, "read_file")}}
	if c.webToolReachable("tavily-extract", nil) {
		t.Fatal("an extract tool missing from the turn must not be advertised")
	}
	po := &PromptOverrides{AdditionalTools: []tool.Tool{reachTool(t, "perplexity_web_search")}}
	if !c.webToolReachable("perplexity_web_search", po) {
		t.Fatal("per-request search tool is reachable")
	}
	c.Tools = append(c.Tools, reachTool(t, "tavily_extract"))
	if !c.webToolReachable("tavily-extract", nil) {
		t.Fatal("hyphen name matches the underscore tool")
	}
	if !(&ChatAgent{}).webToolReachable("anything", nil) {
		t.Fatal("nothing to check against: keep advertising")
	}
}
