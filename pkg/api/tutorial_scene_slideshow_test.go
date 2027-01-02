package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/tutorial"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

// Legacy markers persisted by the drill runner carry suite/drill keys; they
// must keep restoring.
func TestTryParseTutorialSceneSlideshowMessage(t *testing.T) {
	payload := map[string]any{
		"title":         "JuicyTrade overview",
		"suite":         "juicytrade-tutorial",
		"drill":         "juicytrade-overview",
		"manifest_path": "/tmp/scene_manifest.json",
		"scenes": []any{
			map[string]any{
				"id": "intro", "voiceover": "Welcome.", "visual_kind": "avatar",
			},
		},
	}
	data, _ := json.Marshal(payload)
	text := tutorialSceneSlideshowPrefix + string(data)

	msg := tryParseTutorialSceneSlideshowMessage(text)
	if msg == nil {
		t.Fatal("expected parsed slideshow message")
	}
	if msg.Type != "tutorial_scene_slideshow" {
		t.Fatalf("type = %q", msg.Type)
	}
	if msg.TutorialTitle != "JuicyTrade overview" {
		t.Fatalf("title = %q", msg.TutorialTitle)
	}
	delete(payload, "title")
	legacyData, _ := json.Marshal(payload)
	if legacy := tryParseTutorialSceneSlideshowMessage(tutorialSceneSlideshowPrefix + string(legacyData)); legacy == nil || legacy.TutorialTitle != "juicytrade-overview" {
		t.Fatalf("legacy drill key not mapped to title: %+v", legacy)
	}
	if msg.ManifestPath != "/tmp/scene_manifest.json" {
		t.Fatalf("manifest = %q", msg.ManifestPath)
	}
}

func testSceneManifest() tutorial.SceneManifest {
	return tutorial.SceneManifest{
		Mode:  tutorial.ModeTutorial,
		Title: "Open Studio",
		Scenes: []tutorial.SceneClip{
			{ID: "hook", Voiceover: "Hi.", Narration: "Hi.", VisualKind: "avatar", VisualDescription: "Presenter"},
			{ID: "click", Voiceover: "Click.", Narration: "Click.", VisualKind: "screen", Path: "/tmp/click.mp4", DurationSeconds: 4.2},
		},
	}
}

// manifestToolResponse mirrors the JSON-decoded save_tutorial_manifest result
// as it appears in session events.
func manifestToolResponse(t *testing.T, manifestPath string) map[string]any {
	t.Helper()
	res := map[string]any{
		"status":        "ok",
		"manifest":      testSceneManifest(),
		"manifest_path": manifestPath,
		"message":       "Saved",
	}
	data, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestTutorialSlideshowPayload(t *testing.T) {
	payload := tutorialSlideshowPayload(testSceneManifest(), "/tmp/m/scene_manifest.json")
	if payload["title"] != "Open Studio" || payload["manifest_path"] != "/tmp/m/scene_manifest.json" {
		t.Fatalf("payload = %#v", payload)
	}
	if _, ok := payload["suite"]; ok {
		t.Fatal("payload must not carry legacy suite key")
	}
	if _, ok := payload["drill"]; ok {
		t.Fatal("payload must not carry legacy drill key")
	}
	rows, ok := payload["scenes"].([]map[string]any)
	if !ok || len(rows) != 2 {
		t.Fatalf("scenes = %#v", payload["scenes"])
	}
	if rows[1]["path"] != "/tmp/click.mp4" || rows[1]["duration_seconds"] != 4.2 {
		t.Fatalf("screen row = %#v", rows[1])
	}
	legacy := tutorialSlideshowPayload(tutorial.SceneManifest{Drill: "old"}, "")
	if legacy["title"] != "old" {
		t.Fatalf("legacy title = %v", legacy["title"])
	}
}

func TestSaveTutorialManifestEmitsSlideshow(t *testing.T) {
	cr := newChatRunner("sess-slide", "user1", studioChatAppName, false)
	resp := manifestToolResponse(t, "/tmp/open-studio/scene_manifest.json")

	// Only save_tutorial_manifest triggers the slideshow.
	cr.maybeEmitTutorialSceneSlideshow(nil, "run_flow", resp)
	cr.maybeEmitTutorialSceneSlideshow(nil, toolSaveTutorialManifest, map[string]any{"status": "error", "manifest": resp["manifest"]})
	cr.maybeEmitTutorialSceneSlideshow(nil, toolSaveTutorialManifest, map[string]any{"status": "ok"})
	for _, ev := range cr.snapshotEvents() {
		if ev.Type == "tutorial_scene_slideshow" {
			t.Fatalf("unexpected slideshow event %#v", ev)
		}
	}

	cr.maybeEmitTutorialSceneSlideshow(nil, toolSaveTutorialManifest, resp)
	var found *ChatEvent
	for _, ev := range cr.snapshotEvents() {
		if ev.Type == "tutorial_scene_slideshow" {
			ev := ev
			found = &ev
		}
	}
	if found == nil {
		t.Fatal("expected tutorial_scene_slideshow event")
	}
	if found.Data["title"] != "Open Studio" || found.Data["manifest_path"] != "/tmp/open-studio/scene_manifest.json" {
		t.Fatalf("payload = %#v", found.Data)
	}
	if rows, ok := found.Data["scenes"].([]map[string]any); !ok || len(rows) != 2 {
		t.Fatalf("scenes = %#v", found.Data["scenes"])
	}
}

func manifestToolEvents(resp map[string]any) testEvents {
	return testEvents{
		{
			LLMResponse: model.LLMResponse{
				Content: &genai.Content{
					Role: "model",
					Parts: []*genai.Part{
						{FunctionCall: &genai.FunctionCall{Name: toolSaveTutorialManifest, ID: "stm1", Args: map[string]any{"title": "Open Studio"}}},
					},
				},
			},
		},
		{
			LLMResponse: model.LLMResponse{
				Content: &genai.Content{
					Role: "user",
					Parts: []*genai.Part{
						{FunctionResponse: &genai.FunctionResponse{Name: toolSaveTutorialManifest, ID: "stm1", Response: resp}},
					},
				},
			},
		},
	}
}

func TestTutorialSlideshowRestoredFromHistory(t *testing.T) {
	const manifestPath = "/tmp/open-studio/scene_manifest.json"
	events := manifestToolEvents(manifestToolResponse(t, manifestPath))

	messages := eventsToMessages(events, nil)
	resultIdx := findToolResultIndex(messages, toolSaveTutorialManifest, 0)
	if resultIdx < 0 {
		t.Fatalf("no save_tutorial_manifest tool_result in %#v", messages)
	}
	if resultIdx+1 >= len(messages) || messages[resultIdx+1].Type != "tutorial_scene_slideshow" {
		t.Fatalf("slideshow not restored after tool result: %#v", messages)
	}
	slide := messages[resultIdx+1]
	if slide.TutorialTitle != "Open Studio" || slide.ManifestPath != manifestPath {
		t.Fatalf("restored slideshow = %#v", slide)
	}
	scenes, ok := slide.TutorialScenes.([]any)
	if !ok || len(scenes) != 2 {
		t.Fatalf("restored scenes = %#v", slide.TutorialScenes)
	}

	// A persisted marker for the same manifest must not be duplicated.
	withMarker := []StudioMessage{
		{Type: "tool_result", ToolName: toolSaveTutorialManifest},
		{Type: "tutorial_scene_slideshow", ManifestPath: manifestPath},
	}
	if out := injectTutorialSceneSlideshows(withMarker, events); len(out) != 2 {
		t.Fatalf("expected no duplicate, got %d messages", len(out))
	}

	// Without a manifest_path, dedupe falls back to the title.
	noPath := manifestToolResponse(t, "")
	delete(noPath, "manifest_path")
	titleEvents := manifestToolEvents(noPath)
	withTitleMarker := []StudioMessage{
		{Type: "tool_result", ToolName: toolSaveTutorialManifest},
		{Type: "tutorial_scene_slideshow", TutorialTitle: "Open Studio"},
	}
	if out := injectTutorialSceneSlideshows(withTitleMarker, titleEvents); len(out) != 2 {
		t.Fatalf("expected title dedupe, got %d messages", len(out))
	}
	if out := injectTutorialSceneSlideshows([]StudioMessage{{Type: "tool_result", ToolName: toolSaveTutorialManifest}}, titleEvents); len(out) != 2 || out[1].TutorialTitle != "Open Studio" {
		t.Fatalf("expected injected slideshow without path, got %#v", out)
	}

	// Two recordings of the same title in one session (no path, as on the
	// platform) are both restored: each save carries its own manifest_id.
	first := manifestToolResponse(t, "")
	first["manifest_id"] = "call:stm1"
	second := manifestToolResponse(t, "")
	second["manifest_id"] = "call:stm2"
	twice := append(manifestToolEvents(first), manifestToolEvents(second)...)
	twoResults := []StudioMessage{
		{Type: "tool_result", ToolName: toolSaveTutorialManifest},
		{Type: "tool_result", ToolName: toolSaveTutorialManifest},
	}
	out := injectTutorialSceneSlideshows(twoResults, twice)
	if len(out) != 4 || out[1].ManifestID != "call:stm1" || out[3].ManifestID != "call:stm2" {
		t.Fatalf("both same-title recordings must be restored, got %#v", out)
	}
	// ...and a persisted marker for the first hides only the first.
	withFirstMarker := []StudioMessage{
		{Type: "tool_result", ToolName: toolSaveTutorialManifest},
		{Type: "tutorial_scene_slideshow", TutorialTitle: "Open Studio", ManifestID: "call:stm1"},
		{Type: "tool_result", ToolName: toolSaveTutorialManifest},
	}
	if out := injectTutorialSceneSlideshows(withFirstMarker, twice); len(out) != 4 || out[3].ManifestID != "call:stm2" {
		t.Fatalf("second recording must still be restored, got %#v", out)
	}

	// Error results are ignored.
	errEvents := manifestToolEvents(map[string]any{"status": "error", "message": "bad"})
	if out := injectTutorialSceneSlideshows([]StudioMessage{{Type: "tool_result", ToolName: toolSaveTutorialManifest}}, errEvents); len(out) != 1 {
		t.Fatalf("error result must not inject slideshow, got %#v", out)
	}
}

func TestTutorialSlashRedirect(t *testing.T) {
	env := setupMemoryHTTPAcceptance(t, NewMockLLM(TextTurn("hello")), nil)
	events := env.Turn(t, "", "hello", false)
	id := toString(assertHasEvent(t, events, "session").Data["sessionId"])

	for _, msg := range []string{"/tutorial demo", "/tutorial-drill demo"} {
		reply := consumeMemoryAcceptanceSSE(t, env.Request(t, http.MethodPost, "/api/studio/chat", StudioChatRequest{SessionID: id, Message: msg}, memoryIdentityAdmin))
		ev := assertHasEvent(t, reply, "tutorial_redirect")
		if ev.Data["hint"] != "demo" || ev.Data["wizard_kind"] != "tutorial" {
			t.Fatalf("%s: payload = %#v", msg, ev.Data)
		}
		groups, _ := ev.Data["pinned_tool_groups"].([]any)
		if len(groups) != 2 || groups[0] != "tutorial" || groups[1] != "browser" {
			t.Fatalf("%s: pinned groups = %#v", msg, ev.Data["pinned_tool_groups"])
		}
		prompt, _ := ev.Data["wizard_system_prompt"].(string)
		if prompt == "" {
			t.Fatalf("%s: missing wizard prompt", msg)
		}
		for _, e := range reply {
			if len(e.Type) >= 5 && e.Type[:5] == "drill" {
				t.Fatalf("%s: unexpected drill event %s", msg, e.Type)
			}
		}
	}
}

func TestRemovedDrillCommands(t *testing.T) {
	for _, msg := range []string{"/drill", "/drill my-suite", "/drill-add s", "/tutorial-drill-add s", "/tutorial-add s"} {
		if !isRemovedDrillCommand(msg) {
			t.Errorf("%q should be recognized as a removed drill command", msg)
		}
	}
	for _, msg := range []string{"/tutorial", "/tutorial-drill", "/drills", "/distill", "hello"} {
		if isRemovedDrillCommand(msg) {
			t.Errorf("%q must not be treated as a removed drill command", msg)
		}
	}
	if !strings.Contains(removedDrillCommandMessage, "/tutorial") {
		t.Fatal("message should point to /tutorial")
	}
}

func TestTutorialHintParser(t *testing.T) {
	cases := []struct {
		in   string
		hint string
		ok   bool
	}{
		{"/tutorial", "", true},
		{"/tutorial teach login", "teach login", true},
		{"/tutorial-drill", "", true},
		{"/tutorial-drill teach login", "teach login", true},
		{"/tutorial-add foo", "", false},
		{"/tutorial-drill-add foo", "", false},
		{"/tutorials", "", false},
	}
	for _, tc := range cases {
		hint, ok := tutorialHint(tc.in)
		if ok != tc.ok || hint != tc.hint {
			t.Errorf("tutorialHint(%q) = %q,%v want %q,%v", tc.in, hint, ok, tc.hint, tc.ok)
		}
	}
}
