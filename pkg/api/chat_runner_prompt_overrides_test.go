package api

import (
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/agent"
)

func TestTurnPromptOverridesPreservesWebSearch(t *testing.T) {
	cr := newChatRunner("s1", "u1", "app", false)
	on := true
	base := &agent.PromptOverrides{
		SessionContext:     "a2a context",
		SkillIndex:         "skills: ai-mike",
		WebSearchAvailable: &on,
		WebSearchToolName:  "perplexity_web_search",
		PinnedToolGroups:   []string{"web"},
	}
	cr.ctx = agent.WithPromptOverrides(cr.ctx, base)
	cr.InjectSessionContext("bot context")

	po := cr.turnPromptOverrides("caller", []string{"browser"}, false)
	if po == nil {
		t.Fatal("expected overrides")
	}
	if po.WebSearchAvailable == nil || !*po.WebSearchAvailable || po.WebSearchToolName != "perplexity_web_search" {
		t.Fatalf("web search lost: %+v", po)
	}
	if po.SkillIndex != "skills: ai-mike" {
		t.Fatalf("skill index lost: %q", po.SkillIndex)
	}
	if want := "a2a context\n\ncaller\n\nbot context"; po.SessionContext != want {
		t.Fatalf("session context = %q, want %q", po.SessionContext, want)
	}
	if strings.Join(po.PinnedToolGroups, ",") != "web,browser" {
		t.Fatalf("pinned groups = %v", po.PinnedToolGroups)
	}
	// The base installed on the context is never mutated.
	if base.SessionContext != "a2a context" || len(base.PinnedToolGroups) != 1 {
		t.Fatalf("base overrides mutated: %+v", base)
	}
}
