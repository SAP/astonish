package tools

import (
	"strings"
	"testing"
)

const testTutorialScript = `# Tutorial: Open Studio
## Scene: hook — Hook
Voiceover: "Welcome."
Visual: avatar — Presenter
## Scene: open_studio — Open
Voiceover: "Click Studio."
Visual: screen — Click link
Steps:
- Click Studio
`

func TestValidateTutorialBlueprintMarkdown(t *testing.T) {
	res, err := validateTutorialBlueprint(nil, ValidateTutorialBlueprintArgs{ScriptMarkdown: testTutorialScript})
	if err != nil || !res.Valid {
		t.Fatalf("expected valid, got %+v %v", res, err)
	}
	bad := "# Tutorial: x\n## Scene: a\nVoiceover: hi\nVisual: avatar — x\n"
	res, _ = validateTutorialBlueprint(nil, ValidateTutorialBlueprintArgs{ScriptMarkdown: bad})
	if res.Valid || !strings.Contains(strings.Join(res.Errors, ";"), "screen scene") {
		t.Fatalf("expected missing screen error, got %+v", res)
	}
	res, _ = validateTutorialBlueprint(nil, ValidateTutorialBlueprintArgs{ScriptMarkdown: "nonsense"})
	if res.Valid || res.Status != "error" {
		t.Fatalf("expected parse error, got %+v", res)
	}
}
