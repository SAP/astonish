package tui

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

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
	if m.workspaceHandoff == nil || b.request.SessionID != "" || b.request.CopyMode != backend.WorkspaceCurrentWork {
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

func workspaceCreateChooser(t *testing.T, m model, list bool) model {
	t.Helper()
	if list {
		n, cmd := m.openWorkspacePicker(true)
		m = workspaceReply(n.(model), cmd)
	} else {
		n, _ := m.startNewSession()
		m = n.(model)
		m.workspacePicker.cursor = 1
	}
	m, cmd := workspaceKey(m, "enter")
	if cmd != nil || m.workspacePicker.stage != WorkspaceChoosingCopy {
		t.Fatal("create did not reach read-only copy chooser")
	}
	return m
}

func TestCodeWorkspaceCreateFreshConversation(t *testing.T) {
	for _, list := range []bool{false, true} {
		for _, copyMode := range []backend.WorkspaceCopyMode{backend.WorkspaceCommitted, backend.WorkspaceCurrentWork} {
			t.Run(fmt.Sprintf("listing=%t/copy=%s", list, copyMode), func(t *testing.T) {
				m, b := workspaceModel(t)
				m.tr.SessionID = "session-A"
				owner := m.tr
				before := *owner
				m = workspaceCreateChooser(t, m, list)
				if m.workspacePicker.request.SessionID != "" {
					t.Errorf("new workspace chooser requests resume: %+v", m.workspacePicker.request)
				}
				// A stale request must not leak a session through copy-mode selection.
				m.workspacePicker.request.SessionID = "session-A"
				m.workspacePicker.cursor = 0
				if copyMode == backend.WorkspaceCurrentWork {
					m.workspacePicker.cursor = 1
				}
				m, cmd := workspaceKey(m, "enter")
				if cmd == nil || !m.workspacePicker.loading || m.workspaceHandoff != nil || m.quitting {
					t.Fatal("create did not prepare before handoff")
				}
				if m.tr != owner || !reflect.DeepEqual(*m.tr, before) || m.ta.Value() != "keep draft" {
					t.Fatal("preparation changed active conversation")
				}
				m = workspaceReply(m, cmd)
				if b.request.SessionID != "" || b.request.WorkspaceID != "" || b.request.Mode != backend.WorkspaceIndependent || b.request.CopyMode != copyMode {
					t.Fatalf("new conversation must not resume A: %+v", b.request)
				}
				if m.workspaceHandoff == nil || m.workspaceHandoff.Request.SessionID != "" || !m.quitting || b.newCalls != 0 || m.tr != owner || !reflect.DeepEqual(*m.tr, before) {
					t.Fatal("handoff changed or resumed active conversation")
				}
			})
		}
	}
}

func TestCodeWorkspaceCreateCancelCompactionErrorAndStale(t *testing.T) {
	for _, list := range []bool{false, true} {
		t.Run(fmt.Sprintf("listing=%t", list), func(t *testing.T) {
			m, b := workspaceModel(t)
			m.tr.SessionID = "session-A"
			owner := m.tr
			before := *owner
			m = workspaceCreateChooser(t, m, list)
			m, cmd := workspaceKey(m, "esc")
			want := WorkspaceChoosingMode
			if list {
				want = WorkspaceListing
			}
			if cmd != nil || m.workspacePicker.stage != want || b.calls != 0 || m.tr != owner || !reflect.DeepEqual(*m.tr, before) {
				t.Fatal("copy cancellation changed conversation")
			}
			m, _ = workspaceKey(m, "enter")
			m.compacting = true
			m, cmd = workspaceKey(m, "enter")
			if cmd != nil || b.calls != 0 || !strings.Contains(m.workspacePicker.err, "Finish") {
				t.Fatal("workspace creation allowed during compaction")
			}
			m.compacting = false
			b.fail = true
			m, cmd = workspaceKey(m, "enter")
			r := cmd().(workspaceResultMsg)
			m = workspaceReply(m, func() tea.Msg { return r })
			if m.workspacePicker.stage != WorkspaceError || m.workspaceHandoff != nil || m.quitting || m.tr != owner || !reflect.DeepEqual(*m.tr, before) || m.ta.Value() != "keep draft" {
				t.Fatal("prepare error discarded conversation")
			}
			b.fail = false
			m, cmd = workspaceKey(m, "r")
			r = cmd().(workspaceResultMsg)
			for _, change := range []string{"closed", "generation", "backend", "slot", "owner", "compacted-session"} {
				stale := m
				switch change {
				case "closed":
					stale.workspacePicker.open = false
				case "generation":
					stale.workspacePicker.generation++
				case "backend":
					stale.backend = &workspaceTestBackend{}
				case "slot":
					stale.activeBackendIdx++
				case "owner":
					stale.tr = events.NewTranscript()
				case "compacted-session":
					child := *stale.tr
					child.SessionID = "session-A-child"
					stale.tr = &child
					// Keep owner identity equal to prove the session guard itself.
					r.state.owner = stale.tr
				}
				n, quit := stale.applyWorkspaceResult(r)
				if n.(model).workspaceHandoff != nil || n.(model).quitting || quit != nil {
					t.Fatalf("accepted stale result after %s", change)
				}
			}
			r.state.owner = owner
			m = workspaceReply(m, func() tea.Msg { return r })
			if m.workspaceHandoff == nil || b.request.SessionID != "" || m.tr != owner || !reflect.DeepEqual(*m.tr, before) {
				t.Fatal("retry must launch fresh without changing A")
			}
		})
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
	if m.workspaceHandoff == nil || b.request.WorkspaceID != "private" || b.request.SessionID != "" || b.request.Mode != backend.WorkspaceCurrent {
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
