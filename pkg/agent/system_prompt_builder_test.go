package agent

import (
	"strings"
	"testing"
)

func TestAgentIdentity_IsConfigured(t *testing.T) {
	tests := []struct {
		name     string
		identity *AgentIdentity
		want     bool
	}{
		{"nil", nil, false},
		{"empty", &AgentIdentity{}, false},
		{"name only", &AgentIdentity{Name: "Bot"}, true},
		{"username only", &AgentIdentity{Username: "bot"}, true},
		{"email only", &AgentIdentity{Email: "bot@example.com"}, true},
		{"bio only (not enough)", &AgentIdentity{Bio: "A bot"}, false},
		{"full identity", &AgentIdentity{
			Name:     "Astonish Bot",
			Username: "astonish_ai",
			Email:    "bot@example.com",
			Bio:      "An AI assistant",
			Website:  "https://example.com",
			Locale:   "en-US",
			Timezone: "America/New_York",
		}, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.identity.IsConfigured()
			if got != tt.want {
				t.Errorf("IsConfigured() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSystemPromptBuilder_IdentitySection(t *testing.T) {
	builder := &SystemPromptBuilder{
		Identity: &AgentIdentity{
			Name:     "Astonish Bot",
			Username: "astonish_ai",
			Email:    "bot@example.com",
			Bio:      "An AI assistant",
			Website:  "https://example.com",
			Locale:   "en-US",
			Timezone: "America/New_York",
		},
	}

	prompt := builder.Build()

	checks := []string{
		"## Agent Identity",
		"**Name:** Astonish Bot",
		"**Username:** astonish_ai",
		"**Email:** bot@example.com",
		"**Bio:** An AI assistant",
		"**Website:** https://example.com",
		"**Locale:** en-US",
		"**Timezone:** America/New_York",
		"email_wait",
		"browser_request_human",
		"credential store for passwords",
	}
	for _, check := range checks {
		if !strings.Contains(prompt, check) {
			t.Errorf("expected prompt to contain %q", check)
		}
	}
}

func TestSystemPromptBuilder_IdentitySection_Partial(t *testing.T) {
	builder := &SystemPromptBuilder{
		Identity: &AgentIdentity{
			Name:  "Bot",
			Email: "bot@example.com",
		},
	}

	prompt := builder.Build()

	if !strings.Contains(prompt, "## Agent Identity") {
		t.Error("expected identity section")
	}
	if !strings.Contains(prompt, "**Name:** Bot") {
		t.Error("expected name")
	}
	if !strings.Contains(prompt, "**Email:** bot@example.com") {
		t.Error("expected email")
	}
	// Username not set, should not appear
	if strings.Contains(prompt, "**Username:**") {
		t.Error("username should not appear when not set")
	}
	// Bio not set
	if strings.Contains(prompt, "**Bio:**") {
		t.Error("bio should not appear when not set")
	}
}

func TestSystemPromptBuilder_NoIdentitySection(t *testing.T) {
	// Without identity
	builder := &SystemPromptBuilder{}
	prompt := builder.Build()

	if strings.Contains(prompt, "## Agent Identity") {
		t.Error("identity section should not appear when identity is nil")
	}

	// With empty identity
	builder2 := &SystemPromptBuilder{
		Identity: &AgentIdentity{},
	}
	prompt2 := builder2.Build()

	if strings.Contains(prompt2, "## Agent Identity") {
		t.Error("identity section should not appear when identity is unconfigured")
	}
}

func TestSystemPromptBuilder_HasHandoffTool(t *testing.T) {
	builder := &SystemPromptBuilder{
		Tools: mockTools("browser_navigate", "browser_request_human"),
	}
	if !builder.hasHandoffTool() {
		t.Error("expected hasHandoffTool() to return true")
	}

	builder2 := &SystemPromptBuilder{
		Tools: mockTools("browser_navigate"),
	}
	if builder2.hasHandoffTool() {
		t.Error("expected hasHandoffTool() to return false without handoff tool")
	}

	builder3 := &SystemPromptBuilder{}
	if builder3.hasHandoffTool() {
		t.Error("expected hasHandoffTool() to return false with no tools")
	}
}

func TestSystemPromptBuilder_ViewImageGuidance(t *testing.T) {
	const line = "use view_image (up to 4 at once)"
	if got := (&SystemPromptBuilder{Tools: mockTools("read_file", "view_image")}).Build(); !strings.Contains(got, line) {
		t.Errorf("prompt with view_image lacks guidance:\n%s", got)
	}
	if got := (&SystemPromptBuilder{ToolDiscoveryAvailable: true}).Build(); !strings.Contains(got, line) {
		t.Error("prompt with tool discovery lacks view_image guidance")
	}
	if got := (&SystemPromptBuilder{Tools: mockTools("read_file")}).Build(); strings.Contains(got, line) {
		t.Error("prompt without view_image must not mention it")
	}
}

func TestSystemPromptBuilder_SlimPrompt(t *testing.T) {
	// A fully-loaded builder should produce a compact prompt
	builder := &SystemPromptBuilder{
		WorkspaceDir:          "/root",
		InstructionsContent:   "Be helpful.",
		BrowserAvailable:      true,
		MemorySearchAvailable: true,
		WebSearchAvailable:    true,
		Timezone:              "America/New_York",
		Tools: mockTools(
			"read_file", "shell_command", "save_credential",
			"schedule_job", "process_read", "http_request",
			"delegate_tasks", "email_list",
		),
	}

	prompt := builder.Build()

	// Should have compact sections
	if !strings.Contains(prompt, "## Tool Use") {
		t.Error("expected Tool Use section")
	}
	if !strings.Contains(prompt, "## Environment") {
		t.Error("expected Environment section")
	}
	if !strings.Contains(prompt, "## Capabilities") {
		t.Error("expected Capabilities section")
	}
	if !strings.Contains(prompt, "Timezone: America/New_York") {
		t.Error("expected timezone in environment")
	}

	// Capabilities line should list all detected capabilities
	for _, cap := range []string{
		"browser automation", "credential management", "job scheduling",
		"process management", "task delegation", "persistent memory",
		"web search", "email",
	} {
		if !strings.Contains(prompt, cap) {
			t.Errorf("expected capabilities to include %q", cap)
		}
	}

	// Should NOT have old verbose sections (these are now in guidance docs)
	for _, removed := range []string{
		"## Available Tools",
		"## Browser Automation",
		"## Job Scheduling",
		"## Credential Management",
		"## Interactive Commands",
		"## Commands That Open Text Editors",
		"## HTTP Requests",
		"## Task Delegation",
		"## Persistent Memory",
		"## Knowledge Recall",
		"## Self-Configuration",
	} {
		if strings.Contains(prompt, removed) {
			t.Errorf("prompt should NOT contain removed section %q", removed)
		}
	}

	// Should reference memory_search for guidance
	if !strings.Contains(prompt, "memory_search") {
		t.Error("expected guidance hint referencing memory_search")
	}

	// Verify prompt is reasonably compact. Budget includes the always-on
	// Credential System hint, Reports contract, and Live Evidence (claim-done
	// + installed Chromium in the overlay). Live Evidence must stay in the static
	// prefix: vector guidance does not retrieve on a `which chromium` probe.
	// See pkg/agent/live_evidence.go and docs/architecture/code-agent-investigation.md.
	if len(prompt) > 7400 {
		t.Errorf("prompt too large for slim design: %d chars (target < 7400)", len(prompt))
	}
}

func TestSystemPromptBuilder_SlideGuidanceIsConditional(t *testing.T) {
	withoutSlides := (&SystemPromptBuilder{}).Build()
	if strings.Contains(withoutSlides, "**Slide decks:**") {
		t.Fatal("slide guidance should be absent when slide tools are unavailable")
	}

	withSlides := (&SystemPromptBuilder{Tools: mockTools("create_deck", "write_slide")}).Build()
	for _, want := range []string{"**Slide decks:**", "skill_lookup", "ask_user", "create_deck", "write_slide", "validate_deck", "title variant", "cover image", "fixed 1920×1080 canvas", "never percentages or 0–100 coordinates", "never put Markdown markers", "shapes and theme tokens", "Do not substitute an `astonish-app`", "slideshow", "slide show", "chat text"} {
		if !strings.Contains(withSlides, want) {
			t.Errorf("slide-enabled prompt missing %q", want)
		}
	}
	if !strings.Contains(withSlides, "slide deck authoring") {
		t.Error("slide capability missing")
	}
}

func TestSystemPromptBuilder_DynamicSections(t *testing.T) {
	builder := &SystemPromptBuilder{
		ChannelHints:   "Format as plain text.",
		SchedulerHints: "This is a scheduled run.",
		SessionContext: "You are in setup wizard mode.",
	}

	prompt := builder.Build()

	if !strings.Contains(prompt, "## Output Constraints") {
		t.Error("expected Output Constraints section")
	}
	if !strings.Contains(prompt, "## Execution Context") {
		t.Error("expected Execution Context section")
	}
	if !strings.Contains(prompt, "## Session Task") {
		t.Error("expected Session Task section")
	}
}

func TestSystemPromptBuilder_KnowledgeInBuild(t *testing.T) {
	// When knowledge/plan fields are set, Build() includes them at the end.
	builder := &SystemPromptBuilder{
		RelevantKnowledge: "**infra/portainer.md** (53%)\nPortainer at 192.168.1.223",
	}
	prompt := builder.Build()

	if !strings.Contains(prompt, "## Knowledge For This Task") {
		t.Error("expected Knowledge For This Task section when RelevantKnowledge is set")
	}
	if !strings.Contains(prompt, "Portainer at 192.168.1.223") {
		t.Error("expected knowledge content in prompt")
	}
}

func TestSystemPromptBuilder_KnowledgeNotInBuildWhenEmpty(t *testing.T) {
	// When no knowledge is set, Build() should not include those sections.
	builder := &SystemPromptBuilder{}
	prompt := builder.Build()

	for _, section := range []string{
		"## Knowledge For This Task",
	} {
		if strings.Contains(prompt, section) {
			t.Errorf("Build() should NOT contain %q when fields are empty", section)
		}
	}
}

func TestSystemPromptBuilder_RelevantTools(t *testing.T) {
	builder := &SystemPromptBuilder{
		RelevantTools: "**browser** group (access via `delegate_tasks` with `tools: [\"browser\"]`):\n  - `browser_take_screenshot` — Capture a screenshot\n",
	}
	prompt := builder.Build()

	if !strings.Contains(prompt, "## Relevant Tools For This Request") {
		t.Error("expected Relevant Tools section when RelevantTools is set")
	}
	if !strings.Contains(prompt, "browser_take_screenshot") {
		t.Error("expected tool content in prompt")
	}
	if !strings.Contains(prompt, "search_tools") {
		t.Error("expected search_tools mention in prompt")
	}
}

func TestSystemPromptBuilder_PlatformVariants(t *testing.T) {
	for _, memory := range []bool{false, true} {
		b := &SystemPromptBuilder{
			MemorySearchAvailable: memory,
			CustomPrompt:          "CUSTOM_SENTINEL",
			InstructionsContent:   "INSTRUCTIONS_SENTINEL",
			ChannelHints:          "CHANNEL_SENTINEL",
			SchedulerHints:        "SCHEDULER_SENTINEL",
			RelevantTools:         "TOOL_SENTINEL",
			RelevantKnowledge:     "KNOWLEDGE_SENTINEL",
		}
		p := b.Build()
		for _, want := range []string{"CUSTOM_SENTINEL", "INSTRUCTIONS_SENTINEL", "CHANNEL_SENTINEL", "SCHEDULER_SENTINEL", "TOOL_SENTINEL", "KNOWLEDGE_SENTINEL", "catalog hints", "describe_tools", "execute_tool"} {
			assertContains(t, p, want, "platform options preserved without catalog")
		}
		if strings.Contains(p, "Use memory_search for missing how-to guidance") != memory {
			t.Error("memory retrieval hint must follow availability")
		}
		assertNotContains(t, p, "call them directly", "catalog hints do not declare tools")
		external := b.BuildExternal()
		for _, want := range []string{"## Judgment", "## Communication", "## External MCP Tool Loop", "get_agent_context", "context token", "never request, resolve, or return credential values"} {
			assertContains(t, external, want, "external policy and protocol preserved")
		}
		assertNotContains(t, external, "KNOWLEDGE_SENTINEL", "external knowledge remains per-turn")
		assertNotContains(t, external, "TOOL_SENTINEL", "external tool hints remain per-turn")
	}
	b := &SystemPromptBuilder{BuildOverride: func(*SystemPromptBuilder) string { return "OVERRIDE" }}
	if b.Build() != "OVERRIDE" {
		t.Fatal("BuildOverride must bypass platform policy")
	}
}

func TestSystemPromptBuilder_RelevantToolsEmpty(t *testing.T) {
	builder := &SystemPromptBuilder{}
	prompt := builder.Build()

	if strings.Contains(prompt, "## Relevant Tools For This Request") {
		t.Error("Build() should NOT contain Relevant Tools section when empty")
	}
}

func TestSystemPromptBuilder_SearchToolsGuidance(t *testing.T) {
	// With search_tools available, prompt should include guidance
	builder := &SystemPromptBuilder{
		Tools: mockTools("read_file", "search_tools"),
	}
	prompt := builder.Build()

	if !strings.Contains(prompt, "search_tools") {
		t.Error("expected search_tools guidance when tool is available")
	}
	if !strings.Contains(prompt, `search_tools(query="*")`) {
		t.Error("expected list-all guidance with query=\"*\"")
	}

	// Without search_tools, no guidance
	builder2 := &SystemPromptBuilder{
		Tools: mockTools("read_file"),
	}
	prompt2 := builder2.Build()

	if strings.Contains(prompt2, `search_tools(query="*")`) {
		t.Error("should not contain search_tools guidance when tool is unavailable")
	}
}

func TestSystemPromptBuilder_ToolDiscoveryAvailableWithoutSearchToolsInTools(t *testing.T) {
	builder := &SystemPromptBuilder{
		Tools:                  mockTools("read_file"),
		ToolDiscoveryAvailable: true,
		WebSearchAvailable:     true,
		WebSearchToolName:      "perplexity_web_search",
	}
	prompt := builder.Build()
	for _, want := range []string{
		"## Finding Tools",
		`search_tools(query="*")`,
		"`describe_tools`",
		"`execute_tool`",
		"never conclude a capability is missing without searching",
		"use `perplexity_web_search` first",
		"Web search tool:** `perplexity_web_search`",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt missing %q", want)
		}
	}
}
