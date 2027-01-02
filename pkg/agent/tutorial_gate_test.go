package agent

import (
	"strings"
	"testing"
)

func TestCheckTutorialToolGate(t *testing.T) {
	approved := CanonicalTutorialScript(testGateScript)
	// Same script with different whitespace/quoting normalizes to the approved one.
	equivalent := "# Tutorial: Open Studio\n\n## Scene: open — Open\nVoiceover: Click Studio.\nVisual: screen — Click link\nSteps:\n- Click Studio\n"
	changed := strings.Replace(testGateScript, "Click Studio.", "Delete everything.", 1)

	cases := []struct {
		name     string
		tool     string
		args     map[string]any
		approved string
		wantMsg  string // "" = allowed
	}{
		{"script without approval", "save_tutorial_script", map[string]any{"script_markdown": testGateScript}, "", "approves the blueprint"},
		{"manifest without approval", "save_tutorial_manifest", nil, "", "approves the blueprint"},
		{"approved script", "save_tutorial_script", map[string]any{"script_markdown": testGateScript}, approved, ""},
		{"equivalent script", "save_tutorial_script", map[string]any{"script_markdown": equivalent}, approved, ""},
		{"changed script", "save_tutorial_script", map[string]any{"script_markdown": changed}, approved, "approved script unchanged"},
		{"missing script", "save_tutorial_script", map[string]any{}, approved, "approved script unchanged"},
		{"unparseable script", "save_tutorial_script", map[string]any{"script_markdown": "hello"}, approved, "approved script unchanged"},
		{"manifest after approval", "save_tutorial_manifest", nil, approved, ""},
		{"other tool", "present_tutorial_blueprint", nil, "", ""},
		{"browser tool", "browser_start_recording", nil, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			blocked, result := CheckTutorialToolGate(tc.tool, tc.args, tc.approved)
			if tc.wantMsg == "" {
				if blocked || result != nil {
					t.Fatalf("expected allowed, got blocked=%v result=%v", blocked, result)
				}
				return
			}
			if !blocked || result["status"] != "error" || !strings.Contains(result["message"].(string), tc.wantMsg) {
				t.Fatalf("expected block with %q, got blocked=%v result=%v", tc.wantMsg, blocked, result)
			}
		})
	}
}
