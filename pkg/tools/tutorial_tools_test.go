package tools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/tutorial"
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
	if res.Status != "ok" || res.SkillName != "tutorial-open-studio" {
		t.Fatalf("got %+v", res)
	}
	data, err := os.ReadFile(filepath.Join(root, "tutorial-open-studio", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"name: tutorial-open-studio", "Tutorial video script: Open Studio", "# Tutorial: Open Studio"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("missing %q in %s", want, data)
		}
	}
	invalid, _ := saveTutorialScript(nil, SaveTutorialScriptArgs{ScriptMarkdown: "# Tutorial: x\n"})
	if invalid.Status != "error" {
		t.Fatalf("expected error, got %+v", invalid)
	}
}

func TestSaveTutorialManifestResult(t *testing.T) {
	root := t.TempDir()
	orig := tutorialManifestRootDir
	defer func() { tutorialManifestRootDir = orig }()
	tutorialManifestRootDir = func() (string, error) { return root, nil }

	res, err := saveTutorialManifest(nil, SaveTutorialManifestArgs{
		Title: "Open Studio",
		Scenes: []SaveTutorialManifestScene{
			{ID: "hook", Voiceover: "Welcome.", VisualKind: "avatar", VisualDescription: "Presenter"},
			{ID: "open", Voiceover: "Click Studio.", VisualKind: "screen", Path: "/tmp/open.mp4", DurationSeconds: 3.2, HoldMs: 3000},
			{ID: "later", Voiceover: "Then more.", VisualKind: "screen"},
		},
	})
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
	want := filepath.Join(root, "open-studio", "scene_manifest.json")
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

	bad, _ := saveTutorialManifest(nil, SaveTutorialManifestArgs{Title: "x", Scenes: []SaveTutorialManifestScene{
		{ID: "a", VisualKind: "movie"}, {ID: "a", VisualKind: "screen"},
	}})
	if bad.Status != "error" || len(bad.Errors) != 2 {
		t.Fatalf("expected 2 errors, got %+v", bad)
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
