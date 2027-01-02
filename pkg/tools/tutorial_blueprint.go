package tools

import (
	"fmt"
	"strings"

	"github.com/SAP/astonish/pkg/tutorial"
)

// TutorialBlueprintSceneInput is one scene passed to draft_tutorial_blueprint
// via scenes_yaml (or JSON).
type TutorialBlueprintSceneInput struct {
	ID                string   `json:"id" yaml:"id"`
	Title             string   `json:"title,omitempty" yaml:"title,omitempty"`
	Voiceover         string   `json:"voiceover" yaml:"voiceover"`
	Visual            string   `json:"visual" yaml:"visual"` // screen | avatar | broll
	VisualDescription string   `json:"visual_description,omitempty" yaml:"visual_description,omitempty"`
	Steps             []string `json:"steps,omitempty" yaml:"steps,omitempty"`
	DurationHintS     int      `json:"duration_hint_s,omitempty" yaml:"duration_hint_s,omitempty"`
}

// TutorialBlueprintSceneView is the per-scene row shown in the approval card.
type TutorialBlueprintSceneView struct {
	ID                string `json:"id"`
	Title             string `json:"title"`
	Voiceover         string `json:"voiceover"`
	VisualKind        string `json:"visual_kind"`
	VisualDescription string `json:"visual_description"`
	DurationHintS     int    `json:"duration_hint_s,omitempty"`
}

// ParseTutorialScript parses and validates a markdown tutorial script.
// It returns the parsed script and any validation errors (parse errors are
// returned as err).
func ParseTutorialScript(md string) (*tutorial.Script, []string, error) {
	s, err := tutorial.ParseScriptMarkdown(md)
	if err != nil {
		return nil, nil, err
	}
	return s, tutorial.ValidateScript(s), nil
}

// TutorialSceneViews converts script scenes to approval-card rows.
func TutorialSceneViews(s *tutorial.Script) []TutorialBlueprintSceneView {
	if s == nil {
		return nil
	}
	out := make([]TutorialBlueprintSceneView, 0, len(s.Scenes))
	for _, sc := range s.Scenes {
		out = append(out, TutorialBlueprintSceneView{
			ID:                sc.ID,
			Title:             sc.Title,
			Voiceover:         sc.Voiceover,
			VisualKind:        string(sc.Visual),
			VisualDescription: sc.VisualDescription,
			DurationHintS:     sc.DurationHintS,
		})
	}
	return out
}

// normalizeTutorialScript fills missing scene ids and duration hints.
func normalizeTutorialScript(s *tutorial.Script) {
	seen := map[string]bool{}
	for i := range s.Scenes {
		sc := &s.Scenes[i]
		sc.Visual = tutorial.VisualKind(strings.ToLower(strings.TrimSpace(string(sc.Visual))))
		if strings.TrimSpace(sc.ID) == "" {
			id := strings.ReplaceAll(tutorial.Slug(sc.Title), "-", "_")
			if sc.Title == "" || id == "tutorial" || seen[id] {
				id = fmt.Sprintf("scene_%d", i+1)
			}
			sc.ID = id
		}
		seen[sc.ID] = true
		if sc.DurationHintS <= 0 && sc.Voiceover != "" {
			sc.DurationHintS = tutorial.EstimateHoldMs(sc.Voiceover) / 1000
			if sc.DurationHintS < 2 {
				sc.DurationHintS = 2
			}
		}
	}
}
