package agent

import (
	"strings"

	"github.com/SAP/astonish/pkg/tutorial"
)

const tutorialApprovalRequiredMsg = "Cannot save a tutorial script or manifest until the creator approves the blueprint. Call present_tutorial_blueprint and wait for Approve & generate."

const tutorialScriptMismatchMsg = "save_tutorial_script must save the approved script unchanged. Pass the approved script_markdown from the recording checklist exactly, or call present_tutorial_blueprint again to get a changed script approved."

// Tutorial tools gated on creator approval.
const (
	toolSaveTutorialScript   = "save_tutorial_script"
	toolSaveTutorialManifest = "save_tutorial_manifest"
)

// CanonicalTutorialScript normalizes a markdown tutorial script to its
// canonical rendering so equivalent scripts compare equal. It returns "" when
// the markdown does not parse.
func CanonicalTutorialScript(md string) string {
	s, err := tutorial.ParseScriptMarkdown(md)
	if err != nil {
		return ""
	}
	return tutorial.RenderScriptMarkdown(s)
}

// CheckTutorialToolGate blocks save_tutorial_script and save_tutorial_manifest
// until the session has an approved script. approvedScript is the canonical
// approved markdown ("" when nothing is approved). save_tutorial_script is also
// blocked when its script_markdown differs from the approved script, so the
// saved skill is always the script the creator approved. Returns (true, result)
// when the tool must not run.
func CheckTutorialToolGate(toolName string, args map[string]any, approvedScript string) (bool, map[string]any) {
	switch toolName {
	case toolSaveTutorialScript, toolSaveTutorialManifest:
	default:
		return false, nil
	}
	if approvedScript == "" {
		return true, map[string]any{"status": "error", "message": tutorialApprovalRequiredMsg}
	}
	if toolName == toolSaveTutorialScript {
		md, _ := args["script_markdown"].(string)
		if strings.TrimSpace(md) == "" || CanonicalTutorialScript(md) != approvedScript {
			return true, map[string]any{"status": "error", "message": tutorialScriptMismatchMsg}
		}
	}
	return false, nil
}
