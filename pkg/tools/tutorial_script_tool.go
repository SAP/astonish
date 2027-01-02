package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/skills"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/tutorial"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
	"gopkg.in/yaml.v3"
)

// tutorialLocalSkillsDir resolves the personal skills directory used by
// save_tutorial_script when no team skill store is bound to the request
// context. It mirrors the root create_skill is bound to in the chat factory.
// Tests override it.
var tutorialLocalSkillsDir = func() string {
	cfg, err := config.LoadAppConfig()
	if err != nil || cfg == nil {
		return ""
	}
	return cfg.Skills.GetUserSkillsDir()
}

// tutorialSkillMarker is the frontmatter metadata key that marks a skill as a
// saved tutorial script. save_tutorial_script only ever updates skills that
// carry it (and, in team stores, were created by the same user); every other
// name collision gets a new numbered name instead.
const tutorialSkillMarker = "astonish_tutorial_script"

// maxTutorialSkillNameAttempts bounds the numbered-suffix search.
const maxTutorialSkillNameAttempts = 50

type SaveTutorialScriptArgs struct {
	ScriptMarkdown string `json:"script_markdown" jsonschema:"required,The approved markdown tutorial script, unchanged."`
}

type SaveTutorialScriptResult struct {
	Status    string   `json:"status"` // ok | unavailable | error
	SkillName string   `json:"skill_name,omitempty"`
	Updated   bool     `json:"updated,omitempty"` // an existing tutorial skill of this author was updated
	Errors    []string `json:"errors,omitempty"`
	Message   string   `json:"message"`
}

// tutorialSkillBaseName is the default skill name for a script.
func tutorialSkillBaseName(s *tutorial.Script) string {
	return "tutorial-" + tutorial.Slug(s.Title)
}

// tutorialSkillCandidate returns the i-th candidate name (0 = base name).
func tutorialSkillCandidate(base string, i int) string {
	if i == 0 {
		return base
	}
	return fmt.Sprintf("%s-%d", base, i+1)
}

// TutorialScriptSkillContent renders SKILL.md for a tutorial script. The
// frontmatter is YAML-marshalled so any title characters stay valid.
func TutorialScriptSkillContent(name string, s *tutorial.Script) (string, error) {
	front := struct {
		Name        string         `yaml:"name"`
		Description string         `yaml:"description"`
		Metadata    map[string]any `yaml:"metadata"`
	}{
		Name:        name,
		Description: tutorialSkillDescription(s),
		Metadata:    map[string]any{tutorialSkillMarker: true},
	}
	data, err := yaml.Marshal(front)
	if err != nil {
		return "", err
	}
	return "---\n" + string(data) + "---\n\n" + tutorial.RenderScriptMarkdown(s), nil
}

func tutorialSkillDescription(s *tutorial.Script) string {
	return "Tutorial video script: " + strings.TrimSpace(s.Title)
}

// isTutorialSkillMetadata reports whether skill metadata carries the marker.
func isTutorialSkillMetadata(meta any) bool {
	switch m := meta.(type) {
	case map[string]any:
		v, _ := m[tutorialSkillMarker].(bool)
		return v
	case map[any]any:
		v, _ := m[tutorialSkillMarker].(bool)
		return v
	}
	return false
}

func saveTutorialScript(ctx tool.Context, args SaveTutorialScriptArgs) (SaveTutorialScriptResult, error) {
	s, errs, err := ParseTutorialScript(args.ScriptMarkdown)
	if err != nil {
		return SaveTutorialScriptResult{Status: "error", Errors: []string{err.Error()}, Message: "Script parse failed"}, nil
	}
	if len(errs) > 0 {
		return SaveTutorialScriptResult{Status: "error", Errors: errs, Message: "Script invalid: " + strings.Join(errs, "; ")}, nil
	}

	var goCtx context.Context
	if ctx != nil {
		goCtx = ctx
	}
	// Team skill store (platform mode).
	if goCtx != nil {
		if ss := store.SkillStoresFromContext(goCtx); ss != nil && ss.Team != nil {
			return saveTutorialTeamSkill(goCtx, ss.Team, s), nil
		}
	}

	// Personal mode: the local skills directory create_skill uses.
	root := ""
	if tutorialLocalSkillsDir != nil {
		root = tutorialLocalSkillsDir()
	}
	if root == "" {
		return SaveTutorialScriptResult{
			Status:  "unavailable",
			Message: "No skill store is available; the script stays in this chat. Continue recording.",
		}, nil
	}
	return saveTutorialLocalSkill(root, s), nil
}

// saveTutorialTeamSkill saves into the team store. It updates only a tutorial
// skill created by the same user; any other existing skill keeps its name and
// content and the script gets the next free numbered name. A read failure
// other than "not found" stops the save (it is never taken to mean the name is
// free), and new skills are created through the store's create-only path so a
// concurrent save of the same name cannot overwrite another user's skill.
func saveTutorialTeamSkill(ctx context.Context, st store.SkillStore, s *tutorial.Script) SaveTutorialScriptResult {
	userID := store.UserIDFromContext(ctx)
	creator, canCreate := st.(store.SkillCreator)
	base := tutorialSkillBaseName(s)
	for i := 0; i < maxTutorialSkillNameAttempts; i++ {
		name := tutorialSkillCandidate(base, i)
		existing, err := st.Get(ctx, name)
		if err != nil && !errors.Is(err, store.ErrSkillNotFound) {
			return SaveTutorialScriptResult{Status: "error", SkillName: name, Message: "failed to check existing team skill: " + err.Error()}
		}
		if err != nil {
			existing = nil
		}
		if existing != nil && (!isTutorialSkillMetadata(existing.Metadata) || userID == "" || existing.CreatedBy != userID) {
			continue // someone else's skill: never overwrite
		}
		content, rerr := TutorialScriptSkillContent(name, s)
		if rerr != nil {
			return SaveTutorialScriptResult{Status: "error", SkillName: name, Message: "failed to render skill: " + rerr.Error()}
		}
		skill := &store.Skill{
			Name:        name,
			Description: tutorialSkillDescription(s),
			Metadata:    map[string]any{tutorialSkillMarker: true},
			Content:     content,
			CreatedBy:   userID,
		}
		if existing != nil {
			// The caller's own tutorial skill: update it.
			if err := st.Save(ctx, skill); err != nil {
				return SaveTutorialScriptResult{Status: "error", SkillName: name, Message: "failed to save team skill: " + err.Error()}
			}
			return tutorialSavedResult(name, true, "team skill")
		}
		if !canCreate {
			return SaveTutorialScriptResult{Status: "error", SkillName: name, Message: "team skill store cannot create skills without overwriting; script not saved"}
		}
		if err := creator.CreateSkill(ctx, skill); err != nil {
			if errors.Is(err, store.ErrSkillExists) {
				continue // created concurrently by someone else: try the next name
			}
			return SaveTutorialScriptResult{Status: "error", SkillName: name, Message: "failed to save team skill: " + err.Error()}
		}
		return tutorialSavedResult(name, false, "team skill")
	}
	return SaveTutorialScriptResult{Status: "error", SkillName: base, Message: fmt.Sprintf("too many skills named %q; rename the tutorial title", base)}
}

// saveTutorialLocalSkill saves into the personal skills directory. An existing
// directory is updated only when its SKILL.md is a tutorial script (personal
// mode has one user); other skills are never touched.
func saveTutorialLocalSkill(root string, s *tutorial.Script) SaveTutorialScriptResult {
	base := tutorialSkillBaseName(s)
	for i := 0; i < maxTutorialSkillNameAttempts; i++ {
		name := tutorialSkillCandidate(base, i)
		content, err := TutorialScriptSkillContent(name, s)
		if err != nil {
			return SaveTutorialScriptResult{Status: "error", SkillName: name, Message: "failed to render skill: " + err.Error()}
		}
		skillFile := filepath.Join(root, name, "SKILL.md")
		if data, err := os.ReadFile(skillFile); err == nil {
			parsed, perr := skills.ParseSkillFile(skillFile, data)
			if perr != nil || !isTutorialSkillMetadata(parsed.Metadata) {
				continue // not a tutorial script: never overwrite
			}
			if err := os.WriteFile(skillFile, []byte(content), 0o644); err != nil {
				return SaveTutorialScriptResult{Status: "error", SkillName: name, Message: "failed to update skill: " + err.Error()}
			}
			return tutorialSavedResult(name, true, "skill")
		}
		res, _ := CreateSkill(root)(nil, CreateSkillArgs{Name: name, Content: content})
		if res.Error != "" {
			if strings.Contains(res.Error, "already exists") {
				continue // e.g. a case-insensitive name clash
			}
			return SaveTutorialScriptResult{Status: "error", SkillName: name, Message: res.Error}
		}
		return tutorialSavedResult(name, false, "skill")
	}
	return SaveTutorialScriptResult{Status: "error", SkillName: base, Message: fmt.Sprintf("too many skills named %q; rename the tutorial title", base)}
}

func tutorialSavedResult(name string, updated bool, kind string) SaveTutorialScriptResult {
	verb := "Saved"
	if updated {
		verb = "Updated"
	}
	return SaveTutorialScriptResult{
		Status:    "ok",
		SkillName: name,
		Updated:   updated,
		Message:   fmt.Sprintf("%s script as %s %q. Continue recording.", verb, kind, name),
	}
}

// NewSaveTutorialScriptTool creates the save_tutorial_script tool.
func NewSaveTutorialScriptTool() (tool.Tool, error) {
	return functiontool.New(functiontool.Config{
		Name: "save_tutorial_script",
		Description: "After the creator approves the blueprint, save the approved markdown tutorial script (unchanged) " +
			"as a skill named tutorial-<slug>, so it can be re-recorded later. Re-saving updates your own tutorial skill; " +
			"other skills are never overwritten (a numbered name is used instead). Returns status unavailable " +
			"when no skill store exists — then just continue recording.",
	}, saveTutorialScript)
}
