package agent

import "testing"

func TestTutorialBlueprintApprovedLifecycle(t *testing.T) {
	c := &ChatAgent{}
	const sid = "sess-approve"

	if c.HasTutorialBlueprintApproved(sid) {
		t.Fatal("expected no approval initially")
	}

	c.MarkTutorialBlueprintApproved(sid)
	if !c.HasTutorialBlueprintApproved(sid) {
		t.Fatal("expected approved after Mark")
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
}

func TestTutorialGateUsesSessionApproval(t *testing.T) {
	c := &ChatAgent{}
	const sid = "sess-gate"

	blocked, result := CheckTutorialToolGate("save_tutorial_manifest", c.HasTutorialBlueprintApproved(sid))
	if !blocked {
		t.Fatal("expected gate to block without approval")
	}
	if result["status"] != "error" {
		t.Fatalf("status = %v", result["status"])
	}

	c.MarkTutorialBlueprintApproved(sid)
	blocked, _ = CheckTutorialToolGate("save_tutorial_manifest", c.HasTutorialBlueprintApproved(sid))
	if blocked {
		t.Fatal("expected gate to allow after MarkTutorialBlueprintApproved")
	}
}
