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

func workspaceCreateChooser(t *testing.T, m model) model {
	t.Helper()
	n, _ := m.startNewSession()
	m = n.(model)
	m.workspacePicker.cursor = 1
	m, cmd := workspaceKey(m, "enter")
	if cmd != nil || m.workspacePicker.stage != WorkspaceChoosingCopy {
		t.Fatal("create did not reach read-only copy chooser")
	}
	return m
}

func TestCodeWorkspaceCreateFreshConversation(t *testing.T) {
	{
		for _, copyMode := range []backend.WorkspaceCopyMode{backend.WorkspaceCommitted, backend.WorkspaceCurrentWork} {
			t.Run(fmt.Sprintf("copy=%s", copyMode), func(t *testing.T) {
				m, b := workspaceModel(t)
				m.tr.SessionID = "session-A"
				owner := m.tr
				before := *owner
				m = workspaceCreateChooser(t, m)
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
	{
		t.Run("new", func(t *testing.T) {
			m, b := workspaceModel(t)
			m.tr.SessionID = "session-A"
			owner := m.tr
			before := *owner
			m = workspaceCreateChooser(t, m)
			m, cmd := workspaceKey(m, "esc")
			want := WorkspaceChoosingMode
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
