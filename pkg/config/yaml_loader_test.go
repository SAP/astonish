package config

import (
	"testing"

	"gopkg.in/yaml.v3"
)

// TestNodeSilentParsing verifies that the silent flag is correctly parsed from YAML
func TestNodeSilentParsing(t *testing.T) {
	tests := []struct {
		name           string
		yaml           string
		expectedSilent bool
	}{
		{
			name: "silent true should be parsed",
			yaml: `
name: init_vars
type: update_state
silent: true
updates:
  counter: "0"
`,
			expectedSilent: true,
		},
		{
			name: "silent false should be parsed",
			yaml: `
name: init_vars
type: update_state
silent: false
updates:
  counter: "0"
`,
			expectedSilent: false,
		},
		{
			name: "silent not specified should default to false",
			yaml: `
name: init_vars
type: update_state
updates:
  counter: "0"
`,
			expectedSilent: false,
		},
		{
			name: "llm node with silent should be parsed",
			yaml: `
name: process
type: llm
silent: true
prompt: "Do something"
`,
			expectedSilent: true,
		},
		{
			name: "tool node with silent should be parsed",
			yaml: `
name: run_tool
type: tool
silent: true
tools_selection:
  - shell_command
`,
			expectedSilent: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var node Node
			err := yaml.Unmarshal([]byte(tt.yaml), &node)
			if err != nil {
				t.Fatalf("failed to unmarshal YAML: %v", err)
			}

			if node.Silent != tt.expectedSilent {
				t.Errorf("Silent = %v, expected %v", node.Silent, tt.expectedSilent)
			}
		})
	}
}

func TestAgentConfigRegularFlowUnchanged(t *testing.T) {
	// Verify that regular flows (no type field) still parse correctly
	input := `
description: "Regular flow"
nodes:
  - name: start
    type: input
    prompt: "Enter name"
flow:
  - from: start
    to: end
`
	var cfg AgentConfig
	if err := yaml.Unmarshal([]byte(input), &cfg); err != nil {
		t.Fatalf("failed to unmarshal: %v", err)
	}
	if cfg.Type != "" {
		t.Errorf("Type = %q, want empty", cfg.Type)
	}
	if len(cfg.Nodes) != 1 || cfg.Nodes[0].Name != "start" {
		t.Fatalf("nodes = %+v", cfg.Nodes)
	}
}

// TestAgentConfigLegacyDrillYAMLStillLoads verifies that YAML persisted before
// drills were removed still decodes (non-strict): drill-only keys are ignored
// and the type is preserved so callers can reject legacy rows.
func TestAgentConfigLegacyDrillYAMLStillLoads(t *testing.T) {
	input := `
description: "Login drill"
type: drill
suite: myapp
template: "@myapp"
drill_config:
  tags: [smoke]
  mode: tutorial
test_config:
  timeout: 30
suite_config:
  setup: ["npm start &"]
parameters:
  - user: a
nodes:
  - name: open
    type: tool
    narration: "Hello"
    hold_ms: 1000
    record: start
    assert:
      type: contains
      expected: "Sign In"
flow: []
`
	var cfg AgentConfig
	if err := yaml.Unmarshal([]byte(input), &cfg); err != nil {
		t.Fatalf("legacy drill YAML failed to load: %v", err)
	}
	if cfg.Type != "drill" || cfg.Template != "@myapp" || cfg.Description != "Login drill" {
		t.Fatalf("cfg = %+v", cfg)
	}
	if len(cfg.Nodes) != 1 || cfg.Nodes[0].Name != "open" || cfg.Nodes[0].Type != "tool" {
		t.Fatalf("nodes = %+v", cfg.Nodes)
	}
}
