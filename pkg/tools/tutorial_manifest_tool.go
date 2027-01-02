package tools

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/SAP/astonish/pkg/common"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/tutorial"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
)

// tutorialManifestRootDir resolves the local (personal/code mode) directory
// under which save_tutorial_manifest writes <slug>-<timestamp>/scene_manifest.json
// when no session artifact sink is bound. Platform sessions always bind a sink,
// so the manifest is a session artifact there and never lands in a shared
// server directory. Tests override it.
var tutorialManifestRootDir = func() (string, error) {
	dir, err := config.GetConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "tutorials"), nil
}

// SaveTutorialManifestScene is one recorded/scripted scene in save_tutorial_manifest.
type SaveTutorialManifestScene struct {
	ID                string  `json:"id" jsonschema:"required,Scene id from the script."`
	Voiceover         string  `json:"voiceover,omitempty" jsonschema:"Scene voiceover / narration."`
	VisualKind        string  `json:"visual_kind" jsonschema:"required,screen | avatar | broll"`
	VisualDescription string  `json:"visual_description,omitempty" jsonschema:"Visual description."`
	HoldMs            int     `json:"hold_ms,omitempty" jsonschema:"Hold time in ms."`
	Path              string  `json:"path,omitempty" jsonschema:"MP4 path returned by browser_stop_recording (screen scenes)."`
	DurationSeconds   float64 `json:"duration_seconds,omitempty" jsonschema:"Clip duration returned by browser_stop_recording."`
}

type SaveTutorialManifestArgs struct {
	Title  string                      `json:"title" jsonschema:"required,Tutorial title."`
	Scenes []SaveTutorialManifestScene `json:"scenes" jsonschema:"required,All scenes in script order (avatar/broll/screen)."`
}

type SaveTutorialManifestResult struct {
	Status       string                           `json:"status"` // ok | error
	Manifest     *tutorial.SceneManifest          `json:"manifest,omitempty"`
	ManifestPath string                           `json:"manifest_path,omitempty"`
	Artifact     *common.GeneratedArtifactReceipt `json:"artifact,omitempty"`
	Warnings     []string                         `json:"warnings,omitempty"`
	Errors       []string                         `json:"errors,omitempty"`
	Message      string                           `json:"message"`
}

// BuildTutorialManifest validates args and builds the scene manifest.
func BuildTutorialManifest(args SaveTutorialManifestArgs) (tutorial.SceneManifest, []string, []string) {
	var errs, warnings []string
	title := strings.TrimSpace(args.Title)
	if title == "" {
		errs = append(errs, "title is required")
	}
	if len(args.Scenes) == 0 {
		errs = append(errs, "at least one scene is required")
	}
	m := tutorial.SceneManifest{Mode: tutorial.ModeTutorial, Title: title}
	seen := map[string]bool{}
	for i, sc := range args.Scenes {
		id := strings.TrimSpace(sc.ID)
		label := fmt.Sprintf("scenes[%d]", i)
		if id == "" {
			errs = append(errs, label+": id is required")
		} else if seen[id] {
			errs = append(errs, label+": duplicate id "+id)
		} else {
			seen[id] = true
		}
		kind := tutorial.VisualKind(strings.ToLower(strings.TrimSpace(sc.VisualKind)))
		if !kind.Valid() {
			errs = append(errs, label+`: visual_kind must be "screen", "avatar", or "broll"`)
		}
		if kind == tutorial.VisualScreen && strings.TrimSpace(sc.Path) == "" {
			warnings = append(warnings, fmt.Sprintf("screen scene %q has no recorded clip path", id))
		}
		hold := sc.HoldMs
		if hold <= 0 && sc.Voiceover != "" {
			hold = tutorial.EstimateHoldMs(sc.Voiceover)
		}
		m.Scenes = append(m.Scenes, tutorial.SceneClip{
			ID:                id,
			Narration:         sc.Voiceover,
			Voiceover:         sc.Voiceover,
			HoldMs:            hold,
			Path:              strings.TrimSpace(sc.Path),
			DurationSeconds:   sc.DurationSeconds,
			VisualKind:        string(kind),
			VisualDescription: sc.VisualDescription,
		})
	}
	return m, warnings, errs
}

// tutorialManifestNow is the clock used for unique local manifest directories.
var tutorialManifestNow = time.Now

func saveTutorialManifest(ctx tool.Context, args SaveTutorialManifestArgs) (SaveTutorialManifestResult, error) {
	m, warnings, errs := BuildTutorialManifest(args)
	if len(errs) > 0 {
		return SaveTutorialManifestResult{
			Status:   "error",
			Errors:   errs,
			Warnings: warnings,
			Message:  "Manifest invalid: " + strings.Join(errs, "; "),
		}, nil
	}
	msg := fmt.Sprintf("Saved tutorial manifest with %d scene(s); the scene slideshow is shown in chat.", len(m.Scenes))

	// Session artifact sink (Studio/platform): the manifest becomes a
	// session-owned artifact, like the recorded clips. Nothing is written to a
	// shared server directory.
	if ctx != nil {
		if sink := common.GeneratedArtifactSinkFromContext(ctx); sink != nil {
			data, err := json.MarshalIndent(m, "", "  ")
			if err != nil {
				return SaveTutorialManifestResult{}, err
			}
			receipt, err := sink.Produce(ctx, common.GeneratedArtifactInput{
				Producer:  "save_tutorial_manifest",
				CallID:    ctx.FunctionCallID(),
				Basename:  "scene_manifest.json",
				MediaType: "application/json",
				SizeBytes: int64(len(data)),
				Body:      bytes.NewReader(data),
			})
			if err != nil {
				return SaveTutorialManifestResult{Status: "error", Warnings: warnings, Message: "failed to save scene_manifest.json: " + err.Error()}, nil
			}
			return SaveTutorialManifestResult{
				Status:       "ok",
				Manifest:     &m,
				ManifestPath: receipt.Path,
				Artifact:     receipt,
				Warnings:     warnings,
				Message:      msg,
			}, nil
		}
	}

	// Local (code/personal) mode: a unique directory per recording so repeated
	// recordings of the same title never overwrite each other.
	path := ""
	if tutorialManifestRootDir != nil {
		root, err := tutorialManifestRootDir()
		if err != nil {
			warnings = append(warnings, "could not resolve tutorials dir: "+err.Error())
		} else if dir, derr := uniqueTutorialManifestDir(root, tutorial.Slug(m.Title)); derr != nil {
			warnings = append(warnings, "could not create tutorial dir: "+derr.Error())
		} else if p, werr := tutorial.WriteSceneManifest(dir, m); werr != nil {
			warnings = append(warnings, "could not write scene_manifest.json: "+werr.Error())
		} else {
			path = p
		}
	}
	return SaveTutorialManifestResult{
		Status:       "ok",
		Manifest:     &m,
		ManifestPath: path,
		Warnings:     warnings,
		Message:      msg,
	}, nil
}

// uniqueTutorialManifestDir creates and returns root/<slug>-<timestamp>[-n].
func uniqueTutorialManifestDir(root, slug string) (string, error) {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", err
	}
	base := slug + "-" + tutorialManifestNow().UTC().Format("20060102-150405")
	for i := 0; i < 100; i++ {
		name := base
		if i > 0 {
			name = fmt.Sprintf("%s-%d", base, i+1)
		}
		dir := filepath.Join(root, name)
		err := os.Mkdir(dir, 0o755)
		if err == nil {
			return dir, nil
		}
		if !os.IsExist(err) {
			return "", err
		}
	}
	return "", fmt.Errorf("too many recordings named %q", base)
}

// NewSaveTutorialManifestTool creates the save_tutorial_manifest tool.
func NewSaveTutorialManifestTool() (tool.Tool, error) {
	return functiontool.New(functiontool.Config{
		Name: "save_tutorial_manifest",
		Description: "After recording every screen scene (browser_start_recording → highlight/click/pause → " +
			"browser_stop_recording), save the full ordered cut list (all scenes, with clip path and duration for " +
			"screen scenes). Saves scene_manifest.json as a session artifact and shows the scene slideshow in chat.",
	}, saveTutorialManifest)
}
