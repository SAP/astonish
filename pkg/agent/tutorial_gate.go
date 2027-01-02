package agent

const tutorialApprovalRequiredMsg = "Cannot save a tutorial script or manifest until the creator approves the blueprint. Call present_tutorial_blueprint and wait for Approve & generate."

// Tutorial tools gated on creator approval.
const (
	toolSaveTutorialScript   = "save_tutorial_script"
	toolSaveTutorialManifest = "save_tutorial_manifest"
)

// CheckTutorialToolGate blocks save_tutorial_script and save_tutorial_manifest
// until the session has an approved blueprint. Returns (true, result) when the
// tool must not run.
func CheckTutorialToolGate(toolName string, approved bool) (bool, map[string]any) {
	switch toolName {
	case toolSaveTutorialScript, toolSaveTutorialManifest:
		if approved {
			return false, nil
		}
		return true, map[string]any{
			"status":  "error",
			"message": tutorialApprovalRequiredMsg,
		}
	default:
		return false, nil
	}
}
