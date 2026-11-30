package tui

import (
	"testing"

	"github.com/SAP/astonish/pkg/tui/backend"
	"github.com/SAP/astonish/pkg/tui/events"
	"strings"
)

func TestCodeWorkspaceCreateNewWorkspaceAction(t *testing.T) {
	m, b := workspaceModel(t)
	m.tr.SessionID = "existing"
	n, cmd := m.openWorkspacePicker(true)
	m = workspaceReply(n.(model), cmd)
	rows := m.workspaceRows()
	if rows[0] != "Create new workspace" {
		t.Fatalf("rows %v", rows)
	}
	m, cmd = workspaceKey(m, "enter")
	if cmd != nil || m.workspacePicker.stage != WorkspaceChoosingCopy || m.workspacePicker.cursor != 1 {
		t.Fatal("create did not choose copy mode")
	}
	m, cmd = workspaceKey(m, "enter")
	if cmd == nil {
		t.Fatal("create did not prepare")
	}
	m = workspaceReply(m, cmd)
	if m.workspaceHandoff == nil || b.request.SessionID != "existing" || b.request.CopyMode != backend.WorkspaceCurrentWork {
		t.Fatalf("request %+v", b.request)
	}
}

func TestCodeWorkspaceCreateNewWorkspaceWithoutSavedSession(t *testing.T) {
	m, b := workspaceModel(t)
	m.tr = events.NewTranscript()
	n, cmd := m.openWorkspacePicker(true)
	m = workspaceReply(n.(model), cmd)
	// Create new workspace is allowed even without a current session: a fresh
	// committed workspace is created (empty SessionID is accepted).
	m, cmd = workspaceKey(m, "enter")
	if cmd != nil || m.workspacePicker.stage != WorkspaceChoosingCopy {
		t.Fatal("create new workspace blocked without a session")
	}
	m, cmd = workspaceKey(m, "enter")
	if cmd == nil {
		t.Fatal("create did not prepare")
	}
	m = workspaceReply(m, cmd)
	if m.workspaceHandoff == nil || b.request.SessionID != "" {
		t.Fatalf("request %+v", b.request)
	}
}

// Enter on an existing workspace confirms switching an active session, then
// hands off; with no active session it opens the workspace immediately.
func TestCodeWorkspaceOpenConfirmsSwitch(t *testing.T) {
	// With an active session, Enter asks to confirm the switch.
	m, b := workspaceModel(t)
	n, cmd := m.openWorkspacePicker(true)
	m = workspaceReply(n.(model), cmd)
	m, _ = workspaceKey(m, "down") // move onto the workspace row
	m, cmd = workspaceKey(m, "enter")
	if cmd != nil || !m.workspacePicker.confirmSwitch {
		t.Fatal("Enter with an active session should confirm the switch, not hand off")
	}
	if !strings.Contains(m.renderWorkspacePicker(), "Switch current session") {
		t.Fatal("switch confirmation prompt missing")
	}
	// n cancels, staying on the list.
	m, _ = workspaceKey(m, "n")
	if m.workspacePicker.confirmSwitch || m.workspaceHandoff != nil {
		t.Fatal("n should cancel the switch")
	}
	// y confirms and hands off into the workspace.
	m, _ = workspaceKey(m, "enter")
	m, cmd = workspaceKey(m, "y")
	m = workspaceReply(m, cmd)
	if m.workspaceHandoff == nil || b.request.WorkspaceID != "private" || b.request.Mode != backend.WorkspaceCurrent {
		t.Fatalf("switch did not hand off: %+v", b.request)
	}

	// With no active session, Enter opens immediately (no confirmation).
	m2, b2 := workspaceModel(t)
	m2.tr = events.NewTranscript()
	n, cmd = m2.openWorkspacePicker(true)
	m2 = workspaceReply(n.(model), cmd)
	m2, _ = workspaceKey(m2, "down")
	m2, cmd = workspaceKey(m2, "enter")
	if m2.workspacePicker.confirmSwitch || cmd == nil {
		t.Fatal("Enter without a session should open directly")
	}
	m2 = workspaceReply(m2, cmd)
	if m2.workspaceHandoff == nil || b2.request.WorkspaceID != "private" {
		t.Fatalf("direct open did not hand off: %+v", b2.request)
	}
}
