package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// AgentConfig represents the top-level structure of the agent YAML.
//
// Decoding is non-strict: legacy drill keys (suite, suite_config,
// drill_config, test_config, parameters) in old YAML are ignored.
type AgentConfig struct {
	Description     string          `yaml:"description"`
	Type            string          `yaml:"type,omitempty"`     // empty for regular flows; legacy rows may carry "drill"/"drill_suite"
	Template        string          `yaml:"template,omitempty"` // Sandbox template
	Nodes           []Node          `yaml:"nodes"`
	Flow            []FlowItem      `yaml:"flow"`
	MCPDependencies []MCPDependency `yaml:"mcp_dependencies,omitempty"`
}

// MCPDependency represents a required MCP server for the flow.
// Source can be: "store" (official MCP store), "tap" (same tap repo), or "inline" (embedded config).
type MCPDependency struct {
	Server  string           `yaml:"server" json:"server"`                         // MCP server name
	Tools   []string         `yaml:"tools,omitempty" json:"tools,omitempty"`       // Which tools from this server are used
	Source  string           `yaml:"source" json:"source"`                         // "store", "tap", or "inline"
	StoreID string           `yaml:"store_id,omitempty" json:"store_id,omitempty"` // For store source: the store entry ID
	Config  *MCPServerConfig `yaml:"config,omitempty" json:"config,omitempty"`     // For inline source: uses MCPServerConfig from mcp_config.go
}

// Node represents a single step in the agent's execution.
type Node struct {
	Name              string                 `yaml:"name" json:"name"`
	Type              string                 `yaml:"type" json:"type"` // "input", "llm", "tool"
	Prompt            string                 `yaml:"prompt,omitempty" json:"prompt,omitempty"`
	System            string                 `yaml:"system,omitempty" json:"system,omitempty"`
	RawContext        string                 `yaml:"raw_context,omitempty" json:"raw_context,omitempty"` // Verbatim context appended to system instruction (no state interpolation)
	OutputModel       map[string]string      `yaml:"output_model,omitempty" json:"output_model,omitempty"`
	Tools             bool                   `yaml:"tools,omitempty" json:"tools,omitempty"`
	ToolsSelection    []string               `yaml:"tools_selection,omitempty" json:"tools_selection,omitempty"`
	Options           []string               `yaml:"options,omitempty" json:"options,omitempty"`
	UserMessage       []string               `yaml:"user_message,omitempty" json:"user_message,omitempty"`
	Args              map[string]interface{} `yaml:"args,omitempty" json:"args,omitempty"`
	RawToolOutput     map[string]string      `yaml:"raw_tool_output,omitempty" json:"raw_tool_output,omitempty"`
	ToolsAutoApproval bool                   `yaml:"tools_auto_approval,omitempty" json:"tools_auto_approval,omitempty"`
	ContinueOnError   bool                   `yaml:"continue_on_error,omitempty" json:"continue_on_error,omitempty"`
	Updates           map[string]string      `yaml:"updates,omitempty" json:"updates,omitempty"`
	Action            string                 `yaml:"action,omitempty" json:"action,omitempty"`
	Value             interface{}            `yaml:"value,omitempty" json:"value,omitempty"`
	SourceVariable    string                 `yaml:"source_variable,omitempty" json:"source_variable,omitempty"`
	Parallel          *ParallelConfig        `yaml:"parallel,omitempty" json:"parallel,omitempty"`
	OutputAction      string                 `yaml:"output_action,omitempty" json:"output_action,omitempty"`   // "append" or other aggregation strategies
	MaxRetries        int                    `yaml:"max_retries,omitempty" json:"max_retries,omitempty"`       // Maximum retry attempts (default: 3)
	RetryStrategy     string                 `yaml:"retry_strategy,omitempty" json:"retry_strategy,omitempty"` // "intelligent" or "simple" (default: intelligent)
	Silent            bool                   `yaml:"silent,omitempty" json:"silent,omitempty"`                 // If true, node execution is not shown in UI/CLI
}

// ParallelConfig defines configuration for parallel execution.
type ParallelConfig struct {
	ForEach        string `yaml:"forEach"`
	As             string `yaml:"as"`
	IndexAs        string `yaml:"index_as,omitempty"`
	MaxConcurrency int    `yaml:"maxConcurrency,omitempty"`
}

// FlowItem represents a transition in the flow.
type FlowItem struct {
	From  string `yaml:"from"`
	To    string `yaml:"to,omitempty"`
	Edges []Edge `yaml:"edges,omitempty"`
}

// Edge represents a conditional transition.
type Edge struct {
	To        string `yaml:"to"`
	Condition string `yaml:"condition"`
}

// LoadAgent loads an AgentConfig from a YAML file.
func LoadAgent(path string) (*AgentConfig, error) {
	// Sanitize the path: resolve to absolute and ensure it doesn't escape
	// via path traversal (e.g., "../../etc/passwd").
	cleaned := filepath.Clean(path)
	if strings.Contains(cleaned, "..") {
		return nil, fmt.Errorf("invalid agent path: must not contain '..'")
	}
	absPath, err := filepath.Abs(cleaned)
	if err != nil {
		return nil, fmt.Errorf("invalid agent path: %w", err)
	}

	data, err := os.ReadFile(absPath)
	if err != nil {
		return nil, err
	}

	return LoadAgentFromBytes(data)
}

// LoadAgentFromBytes parses an AgentConfig from raw YAML bytes.
func LoadAgentFromBytes(data []byte) (*AgentConfig, error) {
	var config AgentConfig
	if err := yaml.Unmarshal(data, &config); err != nil {
		return nil, err
	}
	return &config, nil
}
