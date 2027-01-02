package tools

import (
	"context"
	"fmt"
	"strings"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/tutorial"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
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

type SaveTutorialScriptArgs struct {
	ScriptMarkdown string `json:"script_markdown" jsonschema:"required,Approved markdown tutorial script."`
	Name           string `json:"name,omitempty" jsonschema:"Skill name to save under (default tutorial-<slug of title>)."`
}

type SaveTutorialScriptResult struct {
	Status    string   `json:"status"` // ok | unavailable | error
	SkillName string   `json:"skill_name,omitempty"`
	Errors    []string `json:"errors,omitempty"`
	Message   string   `json:"message"`
}

// TutorialScriptSkillContent renders SKILL.md for a tutorial script.
func TutorialScriptSkillContent(name string, s *tutorial.Script) string {
	desc := strings.ReplaceAll("Tutorial video script: "+s.Title, `"`, `'`)
	return fmt.Sprintf("---\nname: %s\ndescription: \"%s\"\n---\n\n%s", name, desc, tutorial.RenderScriptMarkdown(s))
}

func saveTutorialScript(ctx tool.Context, args SaveTutorialScriptArgs) (SaveTutorialScriptResult, error) {
	var goCtx context.Context = ctx
	s, errs, err := ParseTutorialScript(args.ScriptMarkdown)
	if err != nil {
		return SaveTutorialScriptResult{Status: "error", Errors: []string{err.Error()}, Message: "Script parse failed"}, nil
	}
	if len(errs) > 0 {
		return SaveTutorialScriptResult{Status: "error", Errors: errs, Message: "Script invalid: " + strings.Join(errs, "; ")}, nil
	}
	name := strings.TrimSpace(args.Name)
	if name == "" {
		name = "tutorial-" + tutorial.Slug(s.Title)
	}
	if !validSkillName(name) {
		return SaveTutorialScriptResult{Status: "error", SkillName: name, Message: "invalid skill name: use ASCII letters, digits, hyphens, or underscores"}, nil
	}
	content := TutorialScriptSkillContent(name, s)

	// Team skill store (platform mode): upsert via SkillStore.Save.
	if ctx != nil {
		if ss := store.SkillStoresFromContext(goCtx); ss != nil && ss.Team != nil {
			skill := &store.Skill{
				Name:        name,
				Description: "Tutorial video script: " + s.Title,
				Content:     content,
				CreatedBy:   store.UserIDFromContext(goCtx),
			}
			if err := ss.Team.Save(goCtx, skill); err != nil {
				return SaveTutorialScriptResult{Status: "error", SkillName: name, Message: "failed to save team skill: " + err.Error()}, nil
			}
			return SaveTutorialScriptResult{Status: "ok", SkillName: name, Message: fmt.Sprintf("Saved script as team skill %q.", name)}, nil
		}
	}

	// Personal mode: same filesystem write path as create_skill.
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
	res, _ := CreateSkill(root)(ctx, CreateSkillArgs{Name: name, Content: content})
	if res.Error != "" {
		return SaveTutorialScriptResult{Status: "error", SkillName: name, Message: res.Error}, nil
	}
	return SaveTutorialScriptResult{Status: "ok", SkillName: name, Message: fmt.Sprintf("Saved script as skill %q.", name)}, nil
}

// NewSaveTutorialScriptTool creates the save_tutorial_script tool.
func NewSaveTutorialScriptTool() (tool.Tool, error) {
	return functiontool.New(functiontool.Config{
		Name: "save_tutorial_script",
		Description: "After the creator approves the blueprint, save the markdown tutorial script as a skill " +
			"(default name tutorial-<slug>) so it can be re-recorded later. Returns status unavailable " +
			"when no skill store exists — then just continue recording.",
	}, saveTutorialScript)
}
