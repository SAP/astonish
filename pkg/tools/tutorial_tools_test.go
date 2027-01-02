package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/common"
	"github.com/SAP/astonish/pkg/skills"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/tutorial"
	"google.golang.org/adk/tool"
)

func TestPresentTutorialBlueprintMarkdown(t *testing.T) {
	res, err := presentTutorialBlueprint(nil, PresentTutorialBlueprintArgs{ScriptMarkdown: testTutorialScript})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "awaiting_approval" || !res.Present || res.Title != "Open Studio" {
		t.Fatalf("unexpected: %+v", res)
	}
	if len(res.Scenes) != 2 || res.Scenes[1].VisualKind != "screen" || res.Scenes[0].VisualDescription != "Presenter" {
		t.Fatalf("scenes: %+v", res.Scenes)
	}
	if !strings.Contains(res.ScriptMarkdown, "## Scene: open_studio") {
		t.Fatalf("markdown: %s", res.ScriptMarkdown)
	}
	if !strings.Contains(res.Message, "Approve") {
		t.Fatalf("message: %s", res.Message)
	}
	data, _ := json.Marshal(res)
	if !strings.Contains(string(data), `"present_tutorial_blueprint":true`) || !strings.Contains(string(data), `"script_markdown"`) {
		t.Fatalf("json: %s", data)
	}

	bad, _ := presentTutorialBlueprint(nil, PresentTutorialBlueprintArgs{ScriptMarkdown: "# Tutorial: x\n"})
	if bad.Status != "error" || bad.Present {
		t.Fatalf("expected error, got %+v", bad)
	}
}

func TestDraftTutorialBlueprintFromScenes(t *testing.T) {
	scenes := `
- title: Welcome
  voiceover: Hi there friend.
  visual: avatar
  visual_description: Presenter
- id: open
  title: Open
  voiceover: Click the Studio link now.
  visual: screen
  visual_description: Click Studio
  steps: [Highlight Studio, Click Studio]
`
	res, err := draftTutorialBlueprint(nil, DraftTutorialBlueprintArgs{Title: "Open Studio", Audience: "devs", ScenesYAML: scenes})
	if err != nil {
		t.Fatal(err)
	}
	if res.SceneCount != 2 || res.ScreenCount != 1 {
		t.Fatalf("counts: %+v", res)
	}
	s, errs, err := ParseTutorialScript(res.ScriptMarkdown)
	if err != nil || len(errs) != 0 {
		t.Fatalf("draft not valid: %v %v\n%s", err, errs, res.ScriptMarkdown)
	}
	if s.Scenes[0].ID != "welcome" || s.Scenes[0].DurationHintS < 2 || s.Audience != "devs" {
		t.Fatalf("normalization: %+v", s)
	}
	if _, err := draftTutorialBlueprint(nil, DraftTutorialBlueprintArgs{Title: "x"}); err == nil {
		t.Fatal("expected error without scenes")
	}
}

func TestSaveTutorialScriptUnavailableWithoutStore(t *testing.T) {
	orig := tutorialLocalSkillsDir
	defer func() { tutorialLocalSkillsDir = orig }()
	tutorialLocalSkillsDir = func() string { return "" }
	res, err := saveTutorialScript(nil, SaveTutorialScriptArgs{ScriptMarkdown: testTutorialScript})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "unavailable" {
		t.Fatalf("got %+v", res)
	}
}

func TestSaveTutorialScriptWritesLocalSkill(t *testing.T) {
	root := t.TempDir()
	orig := tutorialLocalSkillsDir
	defer func() { tutorialLocalSkillsDir = orig }()
	tutorialLocalSkillsDir = func() string { return root }
	res, err := saveTutorialScript(nil, SaveTutorialScriptArgs{ScriptMarkdown: testTutorialScript})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "ok" || res.SkillName != "tutorial-open-studio" || res.Updated {
		t.Fatalf("got %+v", res)
	}
	skillFile := filepath.Join(root, "tutorial-open-studio", "SKILL.md")
	data, err := os.ReadFile(skillFile)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := skills.ParseSkillFile(skillFile, data)
	if err != nil {
		t.Fatalf("saved skill does not load: %v\n%s", err, data)
	}
	if parsed.Name != "tutorial-open-studio" || parsed.Description != "Tutorial video script: Open Studio" || !isTutorialSkillMetadata(parsed.Metadata) {
		t.Fatalf("frontmatter: %+v", parsed)
	}
	if strings.Count(string(data), "\n---\n") != 1 || !strings.Contains(string(data), "# Tutorial: Open Studio") {
		t.Fatalf("expected one frontmatter block then the script:\n%s", data)
	}
	invalid, _ := saveTutorialScript(nil, SaveTutorialScriptArgs{ScriptMarkdown: "# Tutorial: x\n"})
	if invalid.Status != "error" {
		t.Fatalf("expected error, got %+v", invalid)
	}
}

func TestSaveTutorialScriptLocalResaveUpdates(t *testing.T) {
	root := t.TempDir()
	orig := tutorialLocalSkillsDir
	defer func() { tutorialLocalSkillsDir = orig }()
	tutorialLocalSkillsDir = func() string { return root }

	if res, _ := saveTutorialScript(nil, SaveTutorialScriptArgs{ScriptMarkdown: testTutorialScript}); res.Status != "ok" {
		t.Fatalf("first save: %+v", res)
	}
	revised := strings.Replace(testTutorialScript, "Click Studio.", "Now click Studio.", 1)
	res, _ := saveTutorialScript(nil, SaveTutorialScriptArgs{ScriptMarkdown: revised})
	if res.Status != "ok" || !res.Updated || res.SkillName != "tutorial-open-studio" {
		t.Fatalf("re-save should update the same tutorial skill, got %+v", res)
	}
	data, _ := os.ReadFile(filepath.Join(root, "tutorial-open-studio", "SKILL.md"))
	if !strings.Contains(string(data), "Now click Studio.") {
		t.Fatalf("skill not updated:\n%s", data)
	}
}

func TestSaveTutorialScriptLocalNeverOverwritesOtherSkill(t *testing.T) {
	root := t.TempDir()
	orig := tutorialLocalSkillsDir
	defer func() { tutorialLocalSkillsDir = orig }()
	tutorialLocalSkillsDir = func() string { return root }

	// A hand-written skill that happens to use the tutorial's default name.
	other := "---\nname: tutorial-open-studio\ndescription: mine\n---\n\nkeep me\n"
	if err := os.MkdirAll(filepath.Join(root, "tutorial-open-studio"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "tutorial-open-studio", "SKILL.md"), []byte(other), 0o644); err != nil {
		t.Fatal(err)
	}
	res, _ := saveTutorialScript(nil, SaveTutorialScriptArgs{ScriptMarkdown: testTutorialScript})
	if res.Status != "ok" || res.SkillName != "tutorial-open-studio-2" {
		t.Fatalf("expected a numbered name, got %+v", res)
	}
	data, _ := os.ReadFile(filepath.Join(root, "tutorial-open-studio", "SKILL.md"))
	if string(data) != other {
		t.Fatalf("existing skill was overwritten:\n%s", data)
	}
}

// memSkillStore is a minimal in-memory team SkillStore with the entstore
// upsert semantics (Save updates by name and keeps the original CreatedBy).
type memSkillStore struct {
	store.SkillStore
	skills map[string]store.Skill
}

func (m *memSkillStore) Get(_ context.Context, name string) (*store.Skill, error) {
	sk, ok := m.skills[name]
	if !ok {
		return nil, fmt.Errorf("skill %q not found", name)
	}
	return &sk, nil
}

func (m *memSkillStore) Save(_ context.Context, sk *store.Skill) error {
	if old, ok := m.skills[sk.Name]; ok {
		old.Content, old.Description, old.Metadata = sk.Content, sk.Description, sk.Metadata
		m.skills[sk.Name] = old
		return nil
	}
	m.skills[sk.Name] = *sk
	return nil
}

func teamToolCtx(st store.SkillStore, userID string) tool.Context {
	ctx := store.WithSkillStores(context.Background(), &store.SkillStores{Team: st})
	return &mockToolCtx{Context: store.WithUserID(ctx, userID)}
}

func TestSaveTutorialScriptTeamStore(t *testing.T) {
	st := &memSkillStore{skills: map[string]store.Skill{
		// Someone else's unrelated skill squatting the default name.
		"tutorial-open-studio": {Name: "tutorial-open-studio", Content: "other", CreatedBy: "bob"},
	}}

	res, _ := saveTutorialScript(teamToolCtx(st, "alice"), SaveTutorialScriptArgs{ScriptMarkdown: testTutorialScript})
	if res.Status != "ok" || res.SkillName != "tutorial-open-studio-2" || res.Updated {
		t.Fatalf("expected a new numbered skill, got %+v", res)
	}
	if st.skills["tutorial-open-studio"].Content != "other" {
		t.Fatal("another user's skill was overwritten")
	}
	saved := st.skills["tutorial-open-studio-2"]
	if saved.CreatedBy != "alice" || !isTutorialSkillMetadata(saved.Metadata) || !strings.Contains(saved.Content, "# Tutorial: Open Studio") {
		t.Fatalf("saved skill: %+v", saved)
	}

	// The same author re-saving updates their own tutorial skill.
	revised := strings.Replace(testTutorialScript, "Click Studio.", "Now click Studio.", 1)
	res, _ = saveTutorialScript(teamToolCtx(st, "alice"), SaveTutorialScriptArgs{ScriptMarkdown: revised})
	if res.Status != "ok" || !res.Updated || res.SkillName != "tutorial-open-studio-2" {
		t.Fatalf("re-save should update alice's skill, got %+v", res)
	}
	if !strings.Contains(st.skills["tutorial-open-studio-2"].Content, "Now click Studio.") {
		t.Fatal("alice's skill was not updated")
	}

	// A different user with the same title never overwrites alice's tutorial.
	res, _ = saveTutorialScript(teamToolCtx(st, "carol"), SaveTutorialScriptArgs{ScriptMarkdown: testTutorialScript})
	if res.Status != "ok" || res.SkillName != "tutorial-open-studio-3" || res.Updated {
		t.Fatalf("expected carol to get her own skill, got %+v", res)
	}
	if !strings.Contains(st.skills["tutorial-open-studio-2"].Content, "Now click Studio.") {
		t.Fatal("alice's tutorial was overwritten by carol")
	}
}

func TestTutorialScriptSkillContentEscapesTitle(t *testing.T) {
	s := &tutorial.Script{Title: `Say "hi" \ back: now`, Scenes: []tutorial.Scene{{ID: "a", Voiceover: "x", Visual: tutorial.VisualScreen, Steps: []string{"y"}}}}
	content, err := TutorialScriptSkillContent("tutorial-x", s)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := skills.ParseSkillFile("SKILL.md", []byte(content))
	if err != nil {
		t.Fatalf("skill with special characters does not load: %v\n%s", err, content)
	}
	if parsed.Description != `Tutorial video script: Say "hi" \ back: now` {
		t.Fatalf("description = %q", parsed.Description)
	}
}

func TestSaveTutorialManifestResult(t *testing.T) {
	root := t.TempDir()
	orig := tutorialManifestRootDir
	defer func() { tutorialManifestRootDir = orig }()
	tutorialManifestRootDir = func() (string, error) { return root, nil }
	origNow := tutorialManifestNow
	defer func() { tutorialManifestNow = origNow }()
	tutorialManifestNow = func() time.Time { return time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC) }

	args := SaveTutorialManifestArgs{
		Title: "Open Studio",
		Scenes: []SaveTutorialManifestScene{
			{ID: "hook", Voiceover: "Welcome.", VisualKind: "avatar", VisualDescription: "Presenter"},
			{ID: "open", Voiceover: "Click Studio.", VisualKind: "screen", Path: "/tmp/open.mp4", DurationSeconds: 3.2, HoldMs: 3000},
			{ID: "later", Voiceover: "Then more.", VisualKind: "screen"},
		},
	}
	res, err := saveTutorialManifest(nil, args)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "ok" || res.Manifest == nil || res.Manifest.Mode != "tutorial" || res.Manifest.Title != "Open Studio" {
		t.Fatalf("got %+v", res)
	}
	if res.Manifest.Scenes[0].Narration != "Welcome." || res.Manifest.Scenes[0].HoldMs < 2000 {
		t.Fatalf("scene 0: %+v", res.Manifest.Scenes[0])
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "later") {
		t.Fatalf("warnings: %v", res.Warnings)
	}
	want := filepath.Join(root, "open-studio-20270102-030405", "scene_manifest.json")
	if res.ManifestPath != want {
		t.Fatalf("path %q want %q", res.ManifestPath, want)
	}
	data, err := os.ReadFile(want)
	if err != nil {
		t.Fatal(err)
	}
	var m tutorial.SceneManifest
	if err := json.Unmarshal(data, &m); err != nil || len(m.Scenes) != 3 {
		t.Fatalf("manifest file: %v %s", err, data)
	}

	// Recording the same title again never overwrites the first manifest.
	again, _ := saveTutorialManifest(nil, args)
	if again.Status != "ok" || again.ManifestPath == want || again.ManifestPath == "" {
		t.Fatalf("second recording should get its own path, got %+v", again)
	}
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("first manifest is gone: %v", err)
	}

	bad, _ := saveTutorialManifest(nil, SaveTutorialManifestArgs{Title: "x", Scenes: []SaveTutorialManifestScene{
		{ID: "a", VisualKind: "movie"}, {ID: "a", VisualKind: "screen"},
	}})
	if bad.Status != "error" || len(bad.Errors) != 2 {
		t.Fatalf("expected 2 errors, got %+v", bad)
	}
}

func TestSaveTutorialManifestUsesSessionArtifactSink(t *testing.T) {
	root := t.TempDir()
	orig := tutorialManifestRootDir
	defer func() { tutorialManifestRootDir = orig }()
	tutorialManifestRootDir = func() (string, error) { return root, nil }

	sink := &generatedCaptureSink{}
	ctx := &toolContextStub{Context: common.WithGeneratedArtifactSink(context.Background(), sink), sessionID: "owner-session"}
	res, err := saveTutorialManifest(ctx, SaveTutorialManifestArgs{
		Title:  "Open Studio",
		Scenes: []SaveTutorialManifestScene{{ID: "open", Voiceover: "Click Studio.", VisualKind: "screen", Path: "outputs/open.mp4"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "ok" || res.Artifact == nil || res.ManifestPath != res.Artifact.Path || sink.calls != 1 {
		t.Fatalf("expected a session artifact, got %+v (calls=%d)", res, sink.calls)
	}
	var m tutorial.SceneManifest
	if err := json.Unmarshal(sink.data, &m); err != nil || m.Title != "Open Studio" || len(m.Scenes) != 1 {
		t.Fatalf("artifact body: %v %s", err, sink.data)
	}
	if entries, _ := os.ReadDir(root); len(entries) != 0 {
		t.Fatalf("nothing may be written to the shared tutorials dir when a sink is bound, found %d entries", len(entries))
	}

	sink.fail = fmt.Errorf("quota")
	failed, _ := saveTutorialManifest(ctx, SaveTutorialManifestArgs{
		Title:  "Open Studio",
		Scenes: []SaveTutorialManifestScene{{ID: "open", Voiceover: "Click Studio.", VisualKind: "screen", Path: "outputs/open.mp4"}},
	})
	if failed.Status != "error" || !strings.Contains(failed.Message, "quota") {
		t.Fatalf("expected sink failure to surface, got %+v", failed)
	}
}

func TestGetTutorialToolsNames(t *testing.T) {
	ts, err := GetTutorialTools()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range ts {
		names = append(names, tl.Name())
	}
	got := strings.Join(names, ",")
	if got != "draft_tutorial_blueprint,validate_tutorial_blueprint,present_tutorial_blueprint,save_tutorial_script,save_tutorial_manifest" {
		t.Fatalf("tools: %s", got)
	}
}
