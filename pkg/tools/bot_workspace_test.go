package tools

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/store"
)

// fakeBotWorkspace is an in-memory Bot workspace.
type fakeBotWorkspace struct{ files map[string]string }

func (f *fakeBotWorkspace) ReadFile(_ context.Context, rel string, max int) (string, bool, error) {
	c, ok := f.files[rel]
	if ok && len(c) > max {
		c = c[:max]
	}
	return c, ok, nil
}

func (f *fakeBotWorkspace) WriteFile(_ context.Context, rel, content string) error {
	f.files[rel] = content
	return nil
}

func (f *fakeBotWorkspace) ListFiles(_ context.Context, dir string, _ int) ([]string, error) {
	var out []string
	for p := range f.files {
		if rest, ok := strings.CutPrefix(p, dir+"/"); ok {
			out = append(out, rest)
		}
	}
	sort.Strings(out)
	return out, nil
}

type recordingMemoryStore struct {
	store.MemoryStore
	saves int
}

func (r *recordingMemoryStore) Add(context.Context, store.MemoryEntry) error {
	r.saves++
	return nil
}

func botCtx(ws BotWorkspace) *memorySearchToolCtx {
	return &memorySearchToolCtx{Context: WithBotWorkspace(context.Background(), ws)}
}

func TestMemorySaveInBotWritesMemoryMD(t *testing.T) {
	ws := &fakeBotWorkspace{files: map[string]string{BotMemoryFile: "# Memory\n\nLasting facts and preferences I learned (newest last).\n"}}
	team := &recordingMemoryStore{}
	ctx := botCtx(ws)
	ctx.Context = store.WithMemorySaveOrMerge(store.WithMemoryStore(ctx.Context, team), func(c context.Context, m store.MemoryStore, e store.MemoryEntry) error { return m.Add(c, e) })

	res, err := MemorySave()(ctx, MemorySaveArgs{Category: "Video workflow", Content: "- Use the uploaded kit."})
	if err != nil || !res.Saved || !strings.Contains(res.Message, "MEMORY.md") {
		t.Fatalf("save = %+v, %v", res, err)
	}
	if _, err := MemorySave()(ctx, MemorySaveArgs{Category: "video workflow", Content: "- Approve narration first."}); err != nil {
		t.Fatal(err)
	}
	if _, err := MemorySave()(ctx, MemorySaveArgs{Category: "Address", Content: "- Mr. Rafael"}); err != nil {
		t.Fatal(err)
	}
	got := ws.files[BotMemoryFile]
	want := "# Memory\n\nLasting facts and preferences I learned (newest last).\n\n## Video workflow\n- Use the uploaded kit.\n- Approve narration first.\n\n## Address\n- Mr. Rafael\n"
	if got != want {
		t.Fatalf("MEMORY.md =\n%q\nwant\n%q", got, want)
	}
	if team.saves != 0 {
		t.Fatal("a Bot must never write team memory")
	}

	if _, err := MemorySave()(ctx, MemorySaveArgs{Category: "Video workflow", Content: "- Only this.", Overwrite: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ws.files[BotMemoryFile], "## Video workflow\n- Only this.\n\n## Address") {
		t.Fatalf("overwrite: %q", ws.files[BotMemoryFile])
	}
	// The platform variant routes the same way.
	if res, err := PlatformMemorySave(nil, team)(ctx, MemorySaveArgs{Category: "Address", Content: "- Prefers short replies"}); err != nil || !res.Saved || team.saves != 0 {
		t.Fatalf("platform save = %+v, %v (team saves %d)", res, err, team.saves)
	}
}

func TestMemorySaveInBotRespectsLimit(t *testing.T) {
	ws := &fakeBotWorkspace{files: map[string]string{BotMemoryFile: strings.Repeat("x", BotMemoryMaxBytes-10)}}
	res, err := MemorySave()(botCtx(ws), MemorySaveArgs{Category: "More", Content: "- " + strings.Repeat("y", 100)})
	if err != nil || res.Saved || !strings.Contains(res.Message, "limit") {
		t.Fatalf("over-limit save = %+v, %v", res, err)
	}
}

func TestMemoryDeleteInBotRefused(t *testing.T) {
	res, err := MemoryDelete()(botCtx(&fakeBotWorkspace{files: map[string]string{}}), MemoryDeleteArgs{ID: "x"})
	if err != nil || res.Deleted || !strings.Contains(res.Message, "MEMORY.md") {
		t.Fatalf("delete = %+v, %v", res, err)
	}
}

const botTestSkill = "---\nname: cinematic-explainer\ndescription: Rafael's video workflow\n---\n# Cinematic Explainer\nRead references/workflow.md.\n"

func TestSkillLookupPrefersBotSkill(t *testing.T) {
	ws := &fakeBotWorkspace{files: map[string]string{
		"skills/cinematic-explainer/SKILL.md":                botTestSkill,
		"skills/cinematic-explainer/references/workflow.md":  "workflow body",
		"skills/cinematic-explainer/scripts/validate.py":     "print(1)",
		"skills/notes-only/SKILL.md":                         "no frontmatter here",
		"skills/cinematic-explainer/references/preflight.md": "preflight body",
	}}
	lookup := SkillLookup(nil, SkillLookupModePlatform)
	ctx := botCtx(ws)

	res, err := lookup(ctx, SkillLookupArgs{Name: "cinematic-explainer"})
	if err != nil || res.Error != "" || !strings.HasPrefix(res.Content, "# Cinematic Explainer") || res.Description != "Rafael's video workflow" {
		t.Fatalf("lookup = %+v, %v", res, err)
	}
	if res.Directory != "skills/cinematic-explainer" || len(res.Files) != 4 || len(res.FilesManifest["references"]) != 2 {
		t.Fatalf("manifest = %+v", res)
	}
	res, _ = lookup(ctx, SkillLookupArgs{Name: "Cinematic-Explainer", File: "references/preflight.md"})
	if res.Content != "preflight body" || res.File != "references/preflight.md" {
		t.Fatalf("file lookup = %+v", res)
	}
	res, _ = lookup(ctx, SkillLookupArgs{Name: "cinematic-explainer", File: "../MEMORY.md"})
	if res.Error == "" {
		t.Fatal("path escape must be refused")
	}
	res, _ = lookup(ctx, SkillLookupArgs{Name: "cinematic-explainer", File: "references/missing.md"})
	if !strings.Contains(res.Error, "not found") || !strings.Contains(res.Error, "skills/cinematic-explainer") {
		t.Fatalf("missing file = %+v", res)
	}
	// A folder without frontmatter is still a Bot skill, named after the folder.
	res, _ = lookup(ctx, SkillLookupArgs{Name: "notes-only"})
	if res.Error != "" || res.Content != "no frontmatter here" {
		t.Fatalf("plain skill = %+v", res)
	}
	// Unknown names list the Bot's skills.
	res, _ = lookup(ctx, SkillLookupArgs{Name: "nope"})
	if !strings.Contains(res.Error, "cinematic-explainer (Bot)") {
		t.Fatalf("unknown = %+v", res)
	}
}

func TestSkillLookupWithoutBotIsUnchanged(t *testing.T) {
	res, _ := SkillLookup(nil, SkillLookupModePlatform)(&memorySearchToolCtx{Context: context.Background()}, SkillLookupArgs{Name: "cinematic-explainer"})
	if !strings.Contains(res.Error, "not found") {
		t.Fatalf("non-Bot lookup must not see Bot skills: %+v", res)
	}
}

func TestMemorySaveOutsideBotStillUsesTeamMemory(t *testing.T) {
	team := &recordingMemoryStore{}
	ctx := &memorySearchToolCtx{Context: store.WithMemorySaveOrMerge(store.WithMemoryStore(context.Background(), team), func(c context.Context, m store.MemoryStore, e store.MemoryEntry) error { return m.Add(c, e) })}
	if res, err := MemorySave()(ctx, MemorySaveArgs{Category: "x", Content: "- y"}); err != nil || !res.Saved || team.saves != 1 {
		t.Fatalf("non-Bot save = %+v, %v (team saves %d)", res, err, team.saves)
	}
}

func TestSkillLookupLargeBotSkillFile(t *testing.T) {
	big := strings.Repeat("r", 350*1024)
	ws := &fakeBotWorkspace{files: map[string]string{
		"skills/kit/SKILL.md":               botTestSkill,
		"skills/kit/references/workflow.md": big,
		"skills/kit/references/dump.bin":    strings.Repeat("x", maxSkillFileBytes+10),
	}}
	lookup := SkillLookup(nil, SkillLookupModePlatform)
	res, _ := lookup(botCtx(ws), SkillLookupArgs{Name: "cinematic-explainer", File: "references/workflow.md"})
	if res.Error != "" || len(res.Content) != len(big) {
		t.Fatalf("350 KB skill file must load whole: error=%q len=%d", res.Error, len(res.Content))
	}
	res, _ = lookup(botCtx(ws), SkillLookupArgs{Name: "cinematic-explainer", File: "references/dump.bin"})
	if !strings.Contains(res.Error, "512KiB") || !strings.Contains(res.Error, "read_file") {
		t.Fatalf("over-limit file = %+v", res)
	}
}
