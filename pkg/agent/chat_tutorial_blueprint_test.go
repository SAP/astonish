package agent

import "testing"

const testGateScript = `# Tutorial: Open Studio
## Scene: open — Open
Voiceover: "Click Studio."
Visual: screen — Click link
Steps:
- Click Studio
`

func TestTutorialBlueprintApprovedLifecycle(t *testing.T) {
	c := &ChatAgent{}
	const sid = "sess-approve"

	if c.HasTutorialBlueprintApproved(sid) {
		t.Fatal("expected no approval initially")
	}

	c.MarkTutorialBlueprintApproved(sid, testGateScript)
	if !c.HasTutorialBlueprintApproved(sid) {
		t.Fatal("expected approved after Mark")
	}
	if got := c.ApprovedTutorialScript(sid); got != CanonicalTutorialScript(testGateScript) {
		t.Fatalf("approved script = %q", got)
	}

	// Pending clear must not clear approved.
	c.SetPendingTutorialBlueprint(sid, &TutorialBlueprintPending{Markdown: "x", Title: "t"})
	c.CancelPendingTutorialBlueprint(sid)
	if !c.HasTutorialBlueprintApproved(sid) {
		t.Fatal("CancelPending must not clear approved flag")
	}

	c.ClearTutorialBlueprintApproved(sid)
	if c.HasTutorialBlueprintApproved(sid) {
		t.Fatal("expected cleared after Clear")
	}

	// An unparseable script is never recorded as approved.
	c.MarkTutorialBlueprintApproved(sid, "not a script")
	if c.HasTutorialBlueprintApproved(sid) {
		t.Fatal("unparseable script must not be approved")
	}
}

func TestTutorialGateUsesSessionApproval(t *testing.T) {
	c := &ChatAgent{}
	const sid = "sess-gate"
	args := map[string]any{"script_markdown": testGateScript}

	blocked, result := CheckTutorialToolGate("save_tutorial_manifest", nil, c.ApprovedTutorialScript(sid))
	if !blocked {
		t.Fatal("expected gate to block without approval")
	}
	if result["status"] != "error" {
		t.Fatalf("status = %v", result["status"])
	}

	c.MarkTutorialBlueprintApproved(sid, testGateScript)
	if blocked, _ = CheckTutorialToolGate("save_tutorial_manifest", nil, c.ApprovedTutorialScript(sid)); blocked {
		t.Fatal("expected manifest to be allowed after approval")
	}
	if blocked, _ = CheckTutorialToolGate("save_tutorial_script", args, c.ApprovedTutorialScript(sid)); blocked {
		t.Fatal("expected the approved script to be allowed")
	}
}
