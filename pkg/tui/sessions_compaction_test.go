package tui

import (
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/SAP/astonish/pkg/tui/backend"
)

func TestApplyHistoryWorkspaceHandoff(t *testing.T) {
	handoff := &backend.WorkspaceHandoffError{Request: backend.WorkspaceLaunchRequest{WorkingDir: "/workspace", SessionID: "root"}}
	initial, _ := codeSessionDeleteModel(t)
	next, cmd := initial.applyHistory(historyLoadedMsg{sessionID: "root", err: handoff})
	m := next.(model)
	if !m.quitting || m.workspaceHandoff != handoff || cmd == nil {
		t.Fatal("workspace resume must quit for handoff instead of rendering a load error")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatal("handoff must request terminal shutdown")
	}
}
