package agent

import (
	"strings"
	"testing"
)

func TestCheckTutorialToolGate(t *testing.T) {
	cases := []struct {
		tool        string
		approved    bool
		wantBlocked bool
	}{
		{"save_tutorial_script", false, true},
		{"save_tutorial_manifest", false, true},
		{"save_tutorial_script", true, false},
		{"save_tutorial_manifest", true, false},
		{"present_tutorial_blueprint", false, false},
		{"browser_start_recording", false, false},
		{"save_drill", false, false},
	}
	for _, tc := range cases {
		blocked, result := CheckTutorialToolGate(tc.tool, tc.approved)
		if blocked != tc.wantBlocked {
			t.Fatalf("%s approved=%v: blocked=%v want %v", tc.tool, tc.approved, blocked, tc.wantBlocked)
		}
		if blocked {
			if result["status"] != "error" || !strings.Contains(result["message"].(string), "approves the blueprint") {
				t.Fatalf("result = %v", result)
			}
		} else if result != nil {
			t.Fatalf("unexpected result %v", result)
		}
	}
}
