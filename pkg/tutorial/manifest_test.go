package tutorial

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func TestSceneManifestJSONShapeStable(t *testing.T) {
	m := SceneManifest{
		Mode:  ModeTutorial,
		Title: "Demo",
		Scenes: []SceneClip{{
			ID: "a", Narration: "n", Voiceover: "v", HoldMs: 100, Path: "/a.mp4",
			DurationSeconds: 1.5, VisualKind: "screen", VisualDescription: "d",
		}},
	}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for k := range top {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if got := strings.Join(keys, ","); got != "mode,scenes,title" {
		t.Fatalf("top-level keys = %s", got)
	}
	var scenes []map[string]any
	_ = json.Unmarshal(top["scenes"], &scenes)
	var sk []string
	for k := range scenes[0] {
		sk = append(sk, k)
	}
	sort.Strings(sk)
	if got := strings.Join(sk, ","); got != "duration_seconds,hold_ms,id,narration,path,visual_description,visual_kind,voiceover" {
		t.Fatalf("scene keys = %s", got)
	}

	var legacy SceneManifest
	if err := json.Unmarshal([]byte(`{"mode":"tutorial","suite":"s","drill":"x","scenes":[]}`), &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.DisplayTitle() != "x" {
		t.Fatalf("legacy title = %q", legacy.DisplayTitle())
	}
	if (SceneManifest{}).DisplayTitle() != "Tutorial scenes" {
		t.Fatal("default title")
	}
	if m.DisplayTitle() != "Demo" {
		t.Fatal("title")
	}
}

func TestWriteSceneManifest(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested")
	m := SceneManifest{Mode: ModeTutorial, Title: "T", Scenes: []SceneClip{{ID: "a"}}}
	path, err := WriteSceneManifest(dir, m)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(path) != "scene_manifest.json" {
		t.Fatalf("path = %s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got SceneManifest
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.Title != "T" || len(got.Scenes) != 1 {
		t.Fatalf("got %+v", got)
	}
	if _, err := WriteSceneManifest("", m); err == nil {
		t.Fatal("expected error for empty dir")
	}
}

func TestSanitizeSceneFilename(t *testing.T) {
	cases := map[string]string{
		"open studio": "open_studio.mp4",
		"":            "scene.mp4",
		"../x":        "x.mp4",
		"clip.MP4":    "clip.MP4",
		"___":         "scene.mp4",
	}
	for in, want := range cases {
		if got := SanitizeSceneFilename(in); got != want {
			t.Errorf("SanitizeSceneFilename(%q) = %q, want %q", in, got, want)
		}
	}
}
