// Package tutorial owns the tutorial video script model (markdown) and the
// scene manifest (cut list) produced after screen scenes are recorded.
package tutorial

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ModeTutorial is the only manifest mode.
const ModeTutorial = "tutorial"

// SceneClip is one beat in a tutorial cut list (screen clip and/or scripted visual).
type SceneClip struct {
	ID                string  `json:"id"`
	Narration         string  `json:"narration,omitempty"`
	Voiceover         string  `json:"voiceover,omitempty"` // alias of narration for blueprint parity
	HoldMs            int     `json:"hold_ms,omitempty"`
	Path              string  `json:"path,omitempty"` // MP4 path for screen scenes; empty for avatar/broll
	DurationSeconds   float64 `json:"duration_seconds,omitempty"`
	VisualKind        string  `json:"visual_kind,omitempty"` // avatar | broll | screen
	VisualDescription string  `json:"visual_description,omitempty"`
}

// SceneManifest is the ordered cut list written after recording.
//
// Suite and Drill are legacy, read-only fields kept so manifests and
// persisted slideshow markers produced by the retired drill runner still
// decode. New manifests set Title.
type SceneManifest struct {
	Mode   string      `json:"mode"`
	Title  string      `json:"title,omitempty"`
	Suite  string      `json:"suite,omitempty"` // legacy
	Drill  string      `json:"drill,omitempty"` // legacy
	Scenes []SceneClip `json:"scenes"`
}

// DisplayTitle returns Title, else the legacy Drill name, else a default.
func (m SceneManifest) DisplayTitle() string {
	if t := strings.TrimSpace(m.Title); t != "" {
		return t
	}
	if d := strings.TrimSpace(m.Drill); d != "" {
		return d
	}
	return "Tutorial scenes"
}

var safeSceneName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// SanitizeSceneFilename turns a scene id into a safe MP4 basename.
func SanitizeSceneFilename(name string) string {
	s := strings.TrimSpace(name)
	if s == "" {
		s = "scene"
	}
	s = safeSceneName.ReplaceAllString(s, "_")
	s = strings.Trim(s, "._-")
	if s == "" {
		s = "scene"
	}
	if !strings.HasSuffix(strings.ToLower(s), ".mp4") {
		s += ".mp4"
	}
	return s
}

// WriteSceneManifest writes scene_manifest.json under dir and returns its path.
func WriteSceneManifest(dir string, m SceneManifest) (string, error) {
	if dir == "" {
		return "", fmt.Errorf("artifact dir is empty")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "scene_manifest.json")
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return "", err
	}
	return path, nil
}
