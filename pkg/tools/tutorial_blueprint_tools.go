package tools

import (
	"fmt"
	"strings"

	"github.com/SAP/astonish/pkg/tutorial"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
	"gopkg.in/yaml.v3"
)

// --- draft_tutorial_blueprint ---

type DraftTutorialBlueprintArgs struct {
	Title          string `json:"title" jsonschema:"required,Video title."`
	Audience       string `json:"audience,omitempty" jsonschema:"Target audience."`
	Tone           string `json:"tone,omitempty" jsonschema:"Narration tone."`
	ScriptMarkdown string `json:"script_markdown,omitempty" jsonschema:"Optional full markdown script (# Tutorial: / ## Scene: / Voiceover: / Visual: / Steps:) to normalize. If empty, scenes_yaml is required."`
	ScenesYAML     string `json:"scenes_yaml,omitempty" jsonschema:"YAML list of scenes {id,title,voiceover,visual (screen|avatar|broll),visual_description,steps} when not passing script_markdown."`
}

type DraftTutorialBlueprintResult struct {
	Status         string `json:"status"`
	ScriptMarkdown string `json:"script_markdown"`
	SceneCount     int    `json:"scene_count"`
	ScreenCount    int    `json:"screen_count"`
	Message        string `json:"message"`
}

func draftTutorialBlueprint(_ tool.Context, args DraftTutorialBlueprintArgs) (DraftTutorialBlueprintResult, error) {
	var s *tutorial.Script
	switch {
	case strings.TrimSpace(args.ScriptMarkdown) != "":
		parsed, err := tutorial.ParseScriptMarkdown(args.ScriptMarkdown)
		if err != nil {
			return DraftTutorialBlueprintResult{}, fmt.Errorf("parse script_markdown: %w", err)
		}
		s = parsed
	case strings.TrimSpace(args.ScenesYAML) != "":
		var scenes []TutorialBlueprintSceneInput
		if err := yaml.Unmarshal([]byte(args.ScenesYAML), &scenes); err != nil {
			return DraftTutorialBlueprintResult{}, fmt.Errorf("parse scenes_yaml: %w", err)
		}
		s = &tutorial.Script{}
		for _, in := range scenes {
			s.Scenes = append(s.Scenes, tutorial.Scene{
				ID:                in.ID,
				Title:             in.Title,
				Voiceover:         in.Voiceover,
				Visual:            tutorial.VisualKind(in.Visual),
				VisualDescription: in.VisualDescription,
				Steps:             in.Steps,
				DurationHintS:     in.DurationHintS,
			})
		}
	default:
		return DraftTutorialBlueprintResult{}, fmt.Errorf("script_markdown or scenes_yaml is required")
	}
	if strings.TrimSpace(args.Title) != "" {
		s.Title = strings.TrimSpace(args.Title)
	}
	if args.Audience != "" {
		s.Audience = args.Audience
	}
	if args.Tone != "" {
		s.Tone = args.Tone
	}
	normalizeTutorialScript(s)
	return DraftTutorialBlueprintResult{
		Status:         "ok",
		ScriptMarkdown: tutorial.RenderScriptMarkdown(s),
		SceneCount:     len(s.Scenes),
		ScreenCount:    s.ScreenCount(),
		Message:        "Draft script ready. Call validate_tutorial_blueprint then present_tutorial_blueprint.",
	}, nil
}

// --- validate_tutorial_blueprint ---

type ValidateTutorialBlueprintArgs struct {
	ScriptMarkdown string `json:"script_markdown" jsonschema:"required,Markdown tutorial script to validate."`
}

type ValidateTutorialBlueprintResult struct {
	Status  string   `json:"status"`
	Valid   bool     `json:"valid"`
	Errors  []string `json:"errors,omitempty"`
	Message string   `json:"message"`
}

func validateTutorialBlueprint(_ tool.Context, args ValidateTutorialBlueprintArgs) (ValidateTutorialBlueprintResult, error) {
	s, errs, err := ParseTutorialScript(args.ScriptMarkdown)
	if err != nil {
		return ValidateTutorialBlueprintResult{
			Status:  "error",
			Valid:   false,
			Errors:  []string{err.Error()},
			Message: "Markdown parse failed",
		}, nil
	}
	if len(errs) > 0 {
		return ValidateTutorialBlueprintResult{
			Status:  "ok",
			Valid:   false,
			Errors:  errs,
			Message: fmt.Sprintf("%d validation error(s)", len(errs)),
		}, nil
	}
	return ValidateTutorialBlueprintResult{
		Status:  "ok",
		Valid:   true,
		Message: fmt.Sprintf("Script valid (%d scenes)", len(s.Scenes)),
	}, nil
}

// --- present_tutorial_blueprint ---

type PresentTutorialBlueprintArgs struct {
	ScriptMarkdown string `json:"script_markdown" jsonschema:"required,Validated markdown script to show in the chat approval card."`
}

type PresentTutorialBlueprintResult struct {
	Status         string                       `json:"status"`
	Message        string                       `json:"message"`
	Title          string                       `json:"title"`
	ScriptMarkdown string                       `json:"script_markdown"`
	Scenes         []TutorialBlueprintSceneView `json:"scenes"`
	Present        bool                         `json:"present_tutorial_blueprint"` // signal for chat_runner SSE
}

func presentTutorialBlueprint(_ tool.Context, args PresentTutorialBlueprintArgs) (PresentTutorialBlueprintResult, error) {
	s, errs, err := ParseTutorialScript(args.ScriptMarkdown)
	if err != nil {
		return PresentTutorialBlueprintResult{Status: "error", Message: "Script parse failed: " + err.Error()}, nil
	}
	if len(errs) > 0 {
		return PresentTutorialBlueprintResult{
			Status:  "error",
			Message: "Script invalid: " + strings.Join(errs, "; "),
		}, nil
	}
	return PresentTutorialBlueprintResult{
		Status: "awaiting_approval",
		Message: "Script presented for creator approval. The turn ends here — wait for Approve & generate, " +
			"Request changes, or Cancel. Do not record, call save_tutorial_script, or save_tutorial_manifest until the creator approves.",
		Title:          s.Title,
		ScriptMarkdown: tutorial.RenderScriptMarkdown(s),
		Scenes:         TutorialSceneViews(s),
		Present:        true,
	}, nil
}

// GetTutorialBlueprintTools returns the script authoring tools (draft, validate, present).
func GetTutorialBlueprintTools() ([]tool.Tool, error) {
	draftTool, err := functiontool.New(functiontool.Config{
		Name: "draft_tutorial_blueprint",
		Description: "Normalize a tutorial video script (Scene | Voiceover | Visual | Steps) into canonical markdown " +
			"from interview/explore notes (scenes_yaml) or a markdown draft. Call validate_tutorial_blueprint next, then present_tutorial_blueprint.",
	}, draftTutorialBlueprint)
	if err != nil {
		return nil, err
	}
	validateTool, err := functiontool.New(functiontool.Config{
		Name:        "validate_tutorial_blueprint",
		Description: "Validate a markdown tutorial script (voiceover per scene, visual screen|avatar|broll, steps on screen scenes, at least one screen scene).",
	}, validateTutorialBlueprint)
	if err != nil {
		return nil, err
	}
	presentTool, err := functiontool.New(functiontool.Config{
		Name: "present_tutorial_blueprint",
		Description: "Show the script in an in-chat Scene|Voiceover|Visual approval card. " +
			"Call only after validate_tutorial_blueprint passes. The agent turn ends after this tool; " +
			"do not call further tools until the creator Approves, Requests changes, or Cancels.",
	}, presentTutorialBlueprint)
	if err != nil {
		return nil, err
	}
	return []tool.Tool{draftTool, validateTool, presentTool}, nil
}

// GetTutorialTools returns every tool in the "tutorial" group: the blueprint
// tools plus save_tutorial_script and save_tutorial_manifest.
func GetTutorialTools() ([]tool.Tool, error) {
	out, err := GetTutorialBlueprintTools()
	if err != nil {
		return nil, err
	}
	scriptTool, err := NewSaveTutorialScriptTool()
	if err != nil {
		return nil, err
	}
	manifestTool, err := NewSaveTutorialManifestTool()
	if err != nil {
		return nil, err
	}
	return append(out, scriptTool, manifestTool), nil
}
