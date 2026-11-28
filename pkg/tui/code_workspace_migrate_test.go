package tui

import (
	"testing"

	"github.com/SAP/astonish/pkg/tui/backend"
	"github.com/SAP/astonish/pkg/tui/events"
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
