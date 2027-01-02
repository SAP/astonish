package skills

import (
	"strings"
	"testing"
)

func findSkill(skills []Skill, name string) (Skill, bool) {
	for _, s := range skills {
		if s.Name == name {
			return s, true
		}
	}
	return Skill{}, false
}

func TestBuiltinSkills_IncludesDebugRegression(t *testing.T) {
	if _, ok := findSkill(BuiltinSkills(), "debug-regression"); ok {
		t.Fatal("debug-regression must not appear in Studio BuiltinSkills")
	}
	sk, ok := findSkill(BuiltinSkillsForCode(), "debug-regression")
	if !ok {
		t.Fatal("BuiltinSkillsForCode() must contain debug-regression")
	}
	if sk.Content == "" || sk.Content != BuiltinDebugRegression {
		t.Error("debug-regression Content must be BuiltinDebugRegression")
	}
	for _, want := range []string{
		"regression", "still broken", "zero difference", "doesn't show",
		"used to work", "live vs restore", "badge",
	} {
		if !strings.Contains(sk.Description, want) {
			t.Errorf("debug-regression Description should mention %q, got %q", want, sk.Description)
		}
	}
	for _, want := range []string{
		"git log", "git blame", "git show", "user-visible",
		"failing test", "source of truth", "Do **not** blame the binary",
	} {
		if !strings.Contains(sk.Content, want) {
			t.Errorf("debug-regression content missing %q", want)
		}
	}
	if !strings.Contains(BuildCodeSkillIndex(nil), "debug-regression") {
		t.Error("BuildCodeSkillIndex must list debug-regression")
	}
	if strings.Contains(BuildSkillIndex(nil), "debug-regression") {
		t.Error("BuildSkillIndex (Studio) must not list debug-regression")
	}
}

func TestBuiltinSkills_IncludesSlides(t *testing.T) {
	slides, ok := findSkill(BuiltinSkills(), "slides")
	if !ok {
		t.Fatal("BuiltinSkills() must contain a skill named \"slides\"")
	}
	if slides.Content == "" {
		t.Error("slides skill Content must be non-empty")
	}
	if slides.Content != BuiltinSlides {
		t.Error("slides skill Content must be BuiltinSlides")
	}
	for _, want := range []string{"slides", "slide deck", "slideshow", "slide show", "presentation", "PowerPoint"} {
		if !strings.Contains(slides.Description, want) {
			t.Errorf("slides skill Description should mention %q, got %q", want, slides.Description)
		}
	}
	if slides.ExcludeFromCodeMode {
		t.Error("slides skill must not be ExcludeFromCodeMode")
	}
	for _, want := range []string{
		"slidesTemplatePicker",
		"slidesPalettePicker",
		"You pick what fits",
		"Modern",
		"classic",
		"Inferring a tone",
		"list_slide_templates",
		"complete thought",
		"Fill every required text slot",
		"Title and Text is last resort",
		"fill_slides",
		"one LLM round-trip per slide",
		"recipe-cover",
		"recipe-split-narrative",
		"recipe-data-table",
		"recipe-process-terminal",
		"headline_accent",
		"Pick layout by job",
		"modern",
		"official title",
		"titleKind",
		"research constraint",
		"next tool call is",
		"cannot generate them",
		"slidesImagePicker",
		"titleImage",
		"I'll provide my own image",
		"proceed without a logo",
		"never skip the title-variant question",
		"example photos",
		"add_deck_image",
		"rehost an attached file",
		"per-session slug",
		"slideshow",
		"slide show",
		"always-on system-prompt pointer is not a substitute",
		"cover-like",
		"at least once when comparing",
		"all-card deck",
	} {
		if !strings.Contains(slides.Content, want) {
			t.Errorf("slides skill must contain %q (visual template picker is mandatory)", want)
		}
	}
}

func TestBuiltinSkills_IncludesLiveEvidenceSkills(t *testing.T) {
	for _, name := range []string{"inspect-live-surface", "verify-live-behavior", "watch-long-running"} {
		sk, ok := findSkill(BuiltinSkills(), name)
		if !ok {
			t.Fatalf("BuiltinSkills() must contain %q (Studio + Code)", name)
		}
		if sk.Content == "" {
			t.Errorf("%s Content must be non-empty", name)
		}
		if _, ok := findSkill(BuiltinSkillsForCode(), name); !ok {
			t.Errorf("BuiltinSkillsForCode() must contain %q", name)
		}
		if !strings.Contains(BuildSkillIndex(nil), name) {
			t.Errorf("BuildSkillIndex (Studio) must list %s", name)
		}
		if !strings.Contains(BuildCodeSkillIndex(nil), name) {
			t.Errorf("BuildCodeSkillIndex must list %s", name)
		}
	}

	inspect, _ := findSkill(BuiltinSkills(), "inspect-live-surface")
	for _, want := range []string{"chromium", "browser_navigate", "/usr/bin/chromium", "executable and PATH", "overlay"} {
		if !strings.Contains(inspect.Description, want) && !strings.Contains(inspect.Content, want) {
			t.Errorf("inspect-live-surface should mention %q in description or content", want)
		}
	}
	for _, want := range []string{"executable and PATH", "/usr/bin/chromium", "browser_navigate", "Do not start with", "build time", "no Xvfb/headless fallback", "runtime download/install", "9223", "6901", "auto-discover"} {
		if !strings.Contains(inspect.Content, want) {
			t.Errorf("inspect-live-surface content missing %q", want)
		}
	}

	verify, _ := findSkill(BuiltinSkills(), "verify-live-behavior")
	for _, want := range []string{"Playwright", "tui-test", "@microsoft/tui-test", "bats", "browser_navigate", "verify_kind", "go test", "/usr/bin/chromium"} {
		if !strings.Contains(verify.Content, want) {
			t.Errorf("verify-live-behavior content missing %q", want)
		}
	}
	for _, banned := range []string{"run" + "_drill", "drill"} {
		if strings.Contains(strings.ToLower(verify.Content), banned) || strings.Contains(strings.ToLower(verify.Description), banned) {
			t.Errorf("verify-live-behavior must not mention %q", banned)
		}
	}
	watchSkill, _ := findSkill(BuiltinSkills(), "watch-long-running")
	if strings.Contains(strings.ToLower(watchSkill.Content), "drill") {
		t.Error("watch-long-running must not mention drills")
	}

	watch, _ := findSkill(BuiltinSkills(), "watch-long-running")
	for _, want := range []string{"process_read", "background=true", "Starting the job is not done"} {
		if !strings.Contains(watch.Content, want) {
			t.Errorf("watch-long-running content missing %q", want)
		}
	}
}

func TestBuiltinSkillsForCode_IncludesSlidesExcludesGenerativeUI(t *testing.T) {
	forCode := BuiltinSkillsForCode()
	if _, ok := findSkill(forCode, "slides"); !ok {
		t.Error("BuiltinSkillsForCode() must include \"slides\" (not excluded from code mode)")
	}
	if _, ok := findSkill(forCode, "generative-ui"); ok {
		t.Error("BuiltinSkillsForCode() must still exclude \"generative-ui\"")
	}
}
