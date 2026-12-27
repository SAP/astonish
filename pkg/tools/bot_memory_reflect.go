package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

// Bot memory reflection: after each of the user's own turns with a Bot's
// Employee, the server reviews the exchange and updates MEMORY.md. Remembering
// is not the Bot's task, so it is not left to the model calling memory_save.
// Only Employee turns feed it: the user talks only to the Employee, and the
// specialists' results reach the Employee as team updates.

// BotMemoryExchange is one finished Employee turn.
type BotMemoryExchange struct {
	// UserText is what the user wrote in this turn.
	UserText string
	// Reply is the Employee's final answer.
	Reply string
	// Skills are the Bot's own skills: process rules live there, not in memory.
	Skills []BotSkill
}

// botMemoryUpdate is one change the reflection model proposes.
type botMemoryUpdate struct {
	// Section is the "## heading" of MEMORY.md to add or replace.
	Section string `json:"section"`
	// Content is the section body: short bullet points.
	Content string `json:"content"`
	// Replace rewrites the section (merging what it held) instead of appending.
	Replace bool `json:"replace"`
}

// botMemoryReflectMaxIn bounds each part of the exchange sent to the model.
const (
	botMemoryReflectMaxIn   = 12 * 1024
	botMemoryReflectTimeout = 60 * time.Second
)

// botMemoryLocks serializes reflections per workspace key (one Bot).
var botMemoryLocks sync.Map

// botMemoryWriteLocks serializes read-modify-write of one workspace's
// MEMORY.md (memory_save and the post-turn review).
var botMemoryWriteLocks sync.Map

// BotWorkspaceKeyer is implemented by workspaces that identify the Bot
// computer they belong to, so writes to its MEMORY.md share one lock.
type BotWorkspaceKeyer interface {
	WorkspaceKey() string
}

// lockBotMemory locks ws's MEMORY.md for a read-modify-write and returns the
// unlock function. Workspaces without a key share a lock by identity.
func lockBotMemory(ws BotWorkspace) func() {
	var key any = ws
	if k, ok := ws.(BotWorkspaceKeyer); ok && k.WorkspaceKey() != "" {
		key = k.WorkspaceKey()
	}
	mu, _ := botMemoryWriteLocks.LoadOrStore(key, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	return mu.(*sync.Mutex).Unlock
}

const botMemoryReflectPrompt = `You maintain MEMORY.md, the long-term memory of an AI assistant ("the Bot") that works for one user with a team of agents. The Bot reads MEMORY.md at the start of every conversation. Conversations are short-lived; MEMORY.md is how the Bot remembers the user.

You get the current MEMORY.md, the Bot's own skills (name and description), and the user's latest message with the Bot's reply. Decide what, if anything, the Bot must remember for future, unrelated requests.

Remember:
- The user's lasting preferences: how they want results, tone, formats, length, what to deliver or not.
- Corrections of how the Bot or its team works: who should do what, what the Bot must not bring back to the user, mistakes the user had to point out.
- Decisions the user made that still apply, and standing facts about the user, their people, projects, accounts and tools.

Do not remember:
- Anything a skill covers: when the user's instruction is about a process the Bot has a skill for (and the Bot was asked to change that skill), it belongs to the skill, not to memory. Keep only what applies beyond that skill.
- The state or results of the current work, task ids, file paths of drafts, one-off details, and anything already in MEMORY.md.
- Secrets, passwords, tokens or keys.

Most turns need no change. When something must be remembered, prefer updating an existing section (replace=true, carrying over what it still needs) over adding a new one, and keep MEMORY.md short: it is limited to about 12 KB.

Reply with JSON only: {"updates":[{"section":"<short heading>","content":"- bullet\n- bullet","replace":<true|false>}]}. Reply {"updates":[]} when nothing must be remembered.`

// ReflectBotMemory reviews one finished Employee turn and updates MEMORY.md.
// It returns the number of sections written. Failures leave MEMORY.md as it
// was. key identifies the Bot (reflections of one Bot never overlap).
func ReflectBotMemory(ctx context.Context, llm model.LLM, ws BotWorkspace, key string, ex BotMemoryExchange) (int, error) {
	if llm == nil || ws == nil || strings.TrimSpace(ex.UserText) == "" {
		return 0, nil
	}
	// Reviews of one Bot never overlap.
	mu, _ := botMemoryLocks.LoadOrStore(key, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	defer mu.(*sync.Mutex).Unlock()

	ctx, cancel := context.WithTimeout(ctx, botMemoryReflectTimeout)
	defer cancel()
	snapshot, _, err := ws.ReadFile(ctx, BotMemoryFile, BotMemoryMaxBytes*4)
	if err != nil {
		return 0, fmt.Errorf("read %s: %w", BotMemoryFile, err)
	}
	text, err := generateText(ctx, llm, botMemoryReflectPrompt, botMemoryReflectInput(snapshot, ex))
	if err != nil {
		return 0, err
	}
	updates, err := parseBotMemoryUpdates(text)
	if err != nil || len(updates) == 0 {
		return 0, err
	}
	// The model call can take a while: apply the updates to MEMORY.md as it
	// is now, under the workspace's memory lock shared with memory_save, so
	// a save made meanwhile is never overwritten by the older snapshot.
	unlock := lockBotMemory(ws)
	defer unlock()
	current, _, err := ws.ReadFile(ctx, BotMemoryFile, BotMemoryMaxBytes*4)
	if err != nil {
		return 0, fmt.Errorf("read %s: %w", BotMemoryFile, err)
	}
	next := current
	written := 0
	for _, u := range updates {
		content, _ := placeholderizeContent(ctx, u.Content)
		if strings.TrimSpace(u.Section) == "" || strings.TrimSpace(content) == "" {
			continue
		}
		// A replacement was written from the snapshot: when the section
		// changed since (memory_save or an edit meanwhile), replacing it
		// would drop that newer text, so the update is skipped. An append
		// never loses anything and still applies.
		if u.Replace && botMemorySectionChanged(snapshot, current, u.Section) {
			continue
		}
		next = mergeBotMemory(next, u.Section, content, u.Replace)
		written++
	}
	if written == 0 || next == current {
		return 0, nil
	}
	if len(next) > BotMemoryMaxBytes {
		return 0, fmt.Errorf("%s would be %d bytes, over its %d-byte limit; not updated", BotMemoryFile, len(next), BotMemoryMaxBytes)
	}
	if err := ws.WriteFile(ctx, BotMemoryFile, next); err != nil {
		return 0, fmt.Errorf("write %s: %w", BotMemoryFile, err)
	}
	return written, nil
}

// botMemorySectionChanged reports whether section differs between the
// snapshot the model saw and the current MEMORY.md.
func botMemorySectionChanged(snapshot, current, section string) bool {
	before, hadBefore := botMemorySection(snapshot, section)
	now, hasNow := botMemorySection(current, section)
	return hadBefore != hasNow || before != now
}

func botMemoryReflectInput(current string, ex BotMemoryExchange) string {
	var b strings.Builder
	b.WriteString("## Current MEMORY.md\n")
	if strings.TrimSpace(current) == "" {
		b.WriteString("(empty)\n")
	} else {
		b.WriteString(current + "\n")
	}
	b.WriteString("\n## The Bot's skills\n")
	if len(ex.Skills) == 0 {
		b.WriteString("(none)\n")
	}
	for _, s := range ex.Skills {
		fmt.Fprintf(&b, "- %s: %s\n", s.Name, clipText(s.Description, 300))
	}
	b.WriteString("\n## The user's message\n" + clipText(ex.UserText, botMemoryReflectMaxIn) + "\n")
	b.WriteString("\n## The Bot's reply\n" + clipText(ex.Reply, botMemoryReflectMaxIn) + "\n")
	return b.String()
}

func clipText(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	return s[:max] + " …"
}

// parseBotMemoryUpdates reads the model's JSON reply (tolerating text around it).
func parseBotMemoryUpdates(text string) ([]botMemoryUpdate, error) {
	s := text
	if i, j := strings.Index(s, "{"), strings.LastIndex(s, "}"); i >= 0 && j > i {
		s = s[i : j+1]
	}
	var v struct {
		Updates []botMemoryUpdate `json:"updates"`
	}
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		return nil, fmt.Errorf("memory reflection reply is not JSON: %w", err)
	}
	return v.Updates, nil
}

// generateText runs one non-streaming model call and returns its text.
func generateText(ctx context.Context, llm model.LLM, system, user string) (string, error) {
	req := &model.LLMRequest{
		Contents: []*genai.Content{{Role: "user", Parts: []*genai.Part{{Text: user}}}},
		// No sampling settings: some models reject temperature (as the main
		// agent loop, use the model's defaults).
		Config: &genai.GenerateContentConfig{
			SystemInstruction: &genai.Content{Parts: []*genai.Part{{Text: system}}},
		},
	}
	var out strings.Builder
	for resp, err := range llm.GenerateContent(ctx, req, false) {
		if err != nil {
			return "", err
		}
		if resp != nil && resp.Content != nil {
			for _, p := range resp.Content.Parts {
				if p != nil && !p.Thought {
					out.WriteString(p.Text)
				}
			}
		}
	}
	return out.String(), nil
}
