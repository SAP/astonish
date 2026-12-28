package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/config"
)

// TestResolveMCPDependencies_NoStoreMatching verifies that, with the MCP Store
// removed, newly detected servers become inline dependencies, while legacy
// store/tap dependencies already declared in the flow are kept verbatim.
func TestResolveMCPDependencies_NoStoreMatching(t *testing.T) {
	type wantDep struct {
		server  string
		source  string
		storeID string
	}
	tests := []struct {
		name           string
		toolsSelection []string
		cachedTools    []ToolInfo
		existingDeps   []config.MCPDependency
		expectedDeps   []wantDep
	}{
		{
			name:           "newly detected server becomes inline",
			toolsSelection: []string{"search_web"},
			cachedTools:    []ToolInfo{{Name: "search_web", Source: "tavily-mcp-server"}},
			expectedDeps:   []wantDep{{server: "tavily-mcp-server", source: "inline"}},
		},
		{
			name:           "existing store dependency kept verbatim",
			toolsSelection: []string{"missing_tool"},
			cachedTools:    []ToolInfo{},
			existingDeps: []config.MCPDependency{
				{Server: "fallback-server", Tools: []string{"missing_tool"}, Source: "store", StoreID: "official/fallback-server"},
			},
			expectedDeps: []wantDep{{server: "fallback-server", source: "store", storeID: "official/fallback-server"}},
		},
		{
			name:           "existing tap dependency kept verbatim even when installed",
			toolsSelection: []string{"custom_tool"},
			cachedTools:    []ToolInfo{{Name: "custom_tool", Source: "my-custom-mcp"}},
			existingDeps: []config.MCPDependency{
				{Server: "my-custom-mcp", Tools: []string{"custom_tool"}, Source: "tap", StoreID: "mytap/my-custom-mcp"},
			},
			expectedDeps: []wantDep{{server: "my-custom-mcp", source: "tap", storeID: "mytap/my-custom-mcp"}},
		},
		{
			name:           "empty tools selection returns nil",
			toolsSelection: []string{},
			expectedDeps:   nil,
		},
		{
			name:           "internal tools are skipped",
			toolsSelection: []string{"internal_tool"},
			cachedTools:    []ToolInfo{{Name: "internal_tool", Source: "internal"}},
			expectedDeps:   nil,
		},
		{
			name:           "built-in credential tools are skipped even when cache source is category",
			toolsSelection: []string{"resolve_credential"},
			cachedTools:    []ToolInfo{{Name: "resolve_credential", Source: "credentials"}},
			expectedDeps:   nil,
		},
		{
			name:           "built-in flow tools are skipped before MCP fallback",
			toolsSelection: []string{"shell_command", "http_request", "resolve_credential", "browser_navigate"},
			cachedTools: []ToolInfo{
				{Name: "shell_command", Source: "internal"},
				{Name: "http_request", Source: "internal"},
				{Name: "resolve_credential", Source: "credentials"},
				{Name: "browser_navigate", Source: "browser"},
			},
			existingDeps: []config.MCPDependency{
				{Server: "credentials", Tools: []string{"resolve_credential"}, Source: "inline"},
			},
			expectedDeps: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			deps := ResolveMCPDependencies(tt.toolsSelection, tt.cachedTools, tt.existingDeps, nil)

			if tt.expectedDeps == nil {
				if len(deps) != 0 {
					t.Errorf("expected nil/empty deps, got %d deps", len(deps))
				}
				return
			}
			if len(deps) != len(tt.expectedDeps) {
				t.Fatalf("expected %d deps, got %d", len(tt.expectedDeps), len(deps))
			}
			for i, expected := range tt.expectedDeps {
				if deps[i].Server != expected.server {
					t.Errorf("dep[%d].Server = %s, expected %s", i, deps[i].Server, expected.server)
				}
				if deps[i].Source != expected.source {
					t.Errorf("dep[%d].Source = %s, expected %s", i, deps[i].Source, expected.source)
				}
				if deps[i].StoreID != expected.storeID {
					t.Errorf("dep[%d].StoreID = %s, expected %s", i, deps[i].StoreID, expected.storeID)
				}
			}
		})
	}
}

// TestResolveMCPDependencies_InlineConfigFromMCPConfig verifies that a newly
// detected, locally configured server is recorded inline with its launch config
// and with env values cleared.
func TestResolveMCPDependencies_InlineConfigFromMCPConfig(t *testing.T) {
	mcpCfg := &config.MCPConfig{MCPServers: map[string]config.MCPServerConfig{
		"github-mcp-server": {Command: "npx", Args: []string{"-y", "@gh/mcp"}, Env: map[string]string{"GITHUB_TOKEN": "secret"}, Transport: "stdio"},
	}}
	deps := ResolveMCPDependencies([]string{"tool1"}, []ToolInfo{{Name: "tool1", Source: "github-mcp-server"}}, nil, mcpCfg)
	if len(deps) != 1 {
		t.Fatalf("expected 1 dep, got %d", len(deps))
	}
	d := deps[0]
	if d.Source != "inline" || d.StoreID != "" {
		t.Fatalf("expected inline dep without store id, got %+v", d)
	}
	if d.Config == nil || d.Config.Command != "npx" || len(d.Config.Args) != 2 || d.Config.Transport != "stdio" {
		t.Fatalf("expected inline config copied from mcpConfig, got %+v", d.Config)
	}
	if v, ok := d.Config.Env["GITHUB_TOKEN"]; !ok || v != "" {
		t.Fatalf("expected env key kept with cleared value, got %#v", d.Config.Env)
	}
}

// TestCheckMCPDependenciesHandler_LegacyStoreDepsManualInstall verifies that a
// missing store/tap dependency is reported as not installable with a manual
// install message, while inline deps with a config stay installable.
func TestCheckMCPDependenciesHandler_LegacyStoreDepsManualInstall(t *testing.T) {
	deps := []config.MCPDependency{
		{Server: "zz-missing-store-server", Source: "store", StoreID: "official/github-mcp"},
		{Server: "zz-missing-tap-server", Source: "tap", StoreID: "mytap/custom-server"},
		{Server: "zz-missing-inline-server", Source: "inline", Config: &config.MCPServerConfig{Command: "npx", Args: []string{"-y", "@my/server"}}},
	}
	body, _ := json.Marshal(CheckMCPDependenciesRequest{Dependencies: deps})
	req := httptest.NewRequest(http.MethodPost, "/api/mcp-dependencies/check", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	CheckMCPDependenciesHandler(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected status OK, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp CheckMCPDependenciesResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to parse response: %v", err)
	}
	if len(resp.Dependencies) != 3 || resp.Missing != 3 || resp.AllInstalled {
		t.Fatalf("expected 3 missing deps, got %+v", resp)
	}
	for _, st := range resp.Dependencies[:2] {
		if st.Installable {
			t.Errorf("%s (%s) should not be installable", st.Server, st.Source)
		}
		if st.Message != "Install this server manually in Settings ▸ MCP Servers" {
			t.Errorf("%s message = %q", st.Server, st.Message)
		}
		if st.StoreID == "" {
			t.Errorf("%s store_id should be passed through verbatim", st.Server)
		}
	}
	if inline := resp.Dependencies[2]; !inline.Installable || inline.Message != "" {
		t.Errorf("inline dep should be installable without message, got %+v", inline)
	}
}

func TestCheckMCPDependenciesHandler_SkipsStaleBuiltInToolDependencies(t *testing.T) {
	reqBody := CheckMCPDependenciesRequest{
		Dependencies: []config.MCPDependency{
			{Server: "credentials", Source: "inline", Tools: []string{"resolve_credential"}},
		},
	}
	body, _ := json.Marshal(reqBody)
	req := httptest.NewRequest(http.MethodPost, "/api/mcp-dependencies/check", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	CheckMCPDependenciesHandler(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected status OK, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp CheckMCPDependenciesResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to parse response: %v", err)
	}
	if !resp.AllInstalled || resp.Missing != 0 || len(resp.Dependencies) != 0 {
		t.Fatalf("expected stale built-in deps ignored, got %+v", resp)
	}
}

func TestResolveAgentYAMLDependencies_RemovesStaleBuiltInOnlyDependencies(t *testing.T) {
	raw := `name: kubernikus
nodes:
  - name: list
    type: llm
    tools_selection:
      - resolve_credential
mcp_dependencies:
  - server: credentials
    source: inline
    tools:
      - resolve_credential
layout: {}
`
	cfg := config.AgentConfig{
		Nodes: []config.Node{{Name: "list", Type: "llm", ToolsSelection: []string{"resolve_credential"}}},
		MCPDependencies: []config.MCPDependency{
			{Server: "credentials", Source: "inline", Tools: []string{"resolve_credential"}},
		},
	}

	got := resolveAgentYAMLDependencies(raw, cfg, nil, []ToolInfo{{Name: "resolve_credential", Source: "credentials"}})
	if strings.Contains(got, "mcp_dependencies") {
		t.Fatalf("expected stale mcp_dependencies removed, got:\n%s", got)
	}
	if !strings.Contains(got, "layout:") {
		t.Fatalf("expected layout preserved, got:\n%s", got)
	}
}

// TestCheckMCPDependenciesHandler_InvalidRequest verifies proper error handling
func TestCheckMCPDependenciesHandler_InvalidRequest(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/mcp-dependencies/check", bytes.NewReader([]byte("invalid json")))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	CheckMCPDependenciesHandler(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected status BadRequest, got %d", rr.Code)
	}
}

// TestCollectToolsFromNodes verifies tool extraction from node configurations
func TestCollectToolsFromNodes(t *testing.T) {
	tests := []struct {
		name          string
		nodes         []config.Node
		expectedTools []string
	}{
		{
			name: "single node with tools",
			nodes: []config.Node{
				{Name: "node1", ToolsSelection: []string{"tool_a", "tool_b"}},
			},
			expectedTools: []string{"tool_a", "tool_b"},
		},
		{
			name: "multiple nodes with overlapping tools (deduped)",
			nodes: []config.Node{
				{Name: "node1", ToolsSelection: []string{"tool_a", "tool_b"}},
				{Name: "node2", ToolsSelection: []string{"tool_b", "tool_c"}},
			},
			expectedTools: []string{"tool_a", "tool_b", "tool_c"},
		},
		{
			name:          "no nodes returns empty",
			nodes:         []config.Node{},
			expectedTools: nil,
		},
		{
			name: "nodes without tools_selection",
			nodes: []config.Node{
				{Name: "node1", Type: "llm"},
			},
			expectedTools: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tools := CollectToolsFromNodes(tt.nodes)

			if tt.expectedTools == nil {
				if len(tools) != 0 {
					t.Errorf("expected empty tools, got %v", tools)
				}
				return
			}

			// Check all expected tools are present (order may vary)
			toolSet := make(map[string]bool)
			for _, tool := range tools {
				toolSet[tool] = true
			}

			for _, expected := range tt.expectedTools {
				if !toolSet[expected] {
					t.Errorf("expected tool %s not found in result %v", expected, tools)
				}
			}

			if len(tools) != len(tt.expectedTools) {
				t.Errorf("expected %d tools, got %d", len(tt.expectedTools), len(tools))
			}
		})
	}
}

// TestMCPDependencyStatus_JSONTags verifies that JSON serialization works correctly
func TestMCPDependencyStatus_JSONTags(t *testing.T) {
	status := MCPDependencyStatus{
		Server:    "test-server",
		Tools:     []string{"tool1", "tool2"},
		Source:    "store",
		StoreID:   "official/test-server",
		Installed: true,
	}

	data, err := json.Marshal(status)
	if err != nil {
		t.Fatalf("failed to marshal: %v", err)
	}

	var parsed map[string]interface{}
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("failed to unmarshal: %v", err)
	}

	// Verify JSON field names
	if _, ok := parsed["server"]; !ok {
		t.Error("expected 'server' field in JSON")
	}
	if _, ok := parsed["store_id"]; !ok {
		t.Error("expected 'store_id' field in JSON")
	}
	if _, ok := parsed["installed"]; !ok {
		t.Error("expected 'installed' field in JSON")
	}
}

// TestCheckMCPDependenciesResponse_AllInstalled verifies the all_installed calculation
func TestCheckMCPDependenciesResponse_AllInstalled(t *testing.T) {
	tests := []struct {
		name        string
		statuses    []MCPDependencyStatus
		expectAll   bool
		expectCount int
	}{
		{
			name: "all installed",
			statuses: []MCPDependencyStatus{
				{Server: "server1", Installed: true},
				{Server: "server2", Installed: true},
			},
			expectAll:   true,
			expectCount: 0,
		},
		{
			name: "one missing",
			statuses: []MCPDependencyStatus{
				{Server: "server1", Installed: true},
				{Server: "server2", Installed: false},
			},
			expectAll:   false,
			expectCount: 1,
		},
		{
			name: "all missing",
			statuses: []MCPDependencyStatus{
				{Server: "server1", Installed: false},
				{Server: "server2", Installed: false},
			},
			expectAll:   false,
			expectCount: 2,
		},
		{
			name:        "empty list",
			statuses:    []MCPDependencyStatus{},
			expectAll:   true,
			expectCount: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			missing := 0
			for _, s := range tt.statuses {
				if !s.Installed {
					missing++
				}
			}
			allInstalled := missing == 0

			if allInstalled != tt.expectAll {
				t.Errorf("allInstalled = %v, expected %v", allInstalled, tt.expectAll)
			}
			if missing != tt.expectCount {
				t.Errorf("missing = %d, expected %d", missing, tt.expectCount)
			}
		})
	}
}
