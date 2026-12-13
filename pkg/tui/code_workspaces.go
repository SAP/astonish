package tui

import (
	"fmt"
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/tui/backend"
	"github.com/SAP/astonish/pkg/tui/events"
)

// WorkspacePickerStage is the /new workspace chooser. Workspaces are owned by
// their session (1:1); there is no separate workspace inventory.
type WorkspacePickerStage uint8

const (
	WorkspaceChoosingMode WorkspacePickerStage = iota
	WorkspaceChoosingCopy
	WorkspacePreparing
	WorkspaceError
)

type workspaceOperation uint8

const (
	workspaceLaunch workspaceOperation = iota
)

type workspacePickerState struct {
	open        bool
	stage       WorkspacePickerStage
	cursor      int
	generation  uint64
	slot        int
	backend     backend.Backend
	owner       *events.Transcript
	session     string
	request     backend.WorkspaceLaunchRequest
	op          workspaceOperation
	loading     bool
	err, notice string
}
type workspaceResultMsg struct {
	state   workspacePickerState
	request backend.WorkspaceLaunchRequest
	err     error
}

func (m model) workspaceCap() backend.CodeWorkspaceBackend {
	if m.info.Mode != "code" || m.botSelected() {
		return nil
	}
	c, _ := m.backend.(backend.CodeWorkspaceBackend)
	return c
}
func (m model) workspaceBusy() bool {
	return m.tr.Streaming || m.tr.Awaiting || m.compacting || m.planApprovalPending || m.turnCancel != nil || m.verificationLabel() != "" || m.workspacePicker.loading || m.reintegrateBusy()
}
func (m model) openWorkspacePicker() (tea.Model, tea.Cmd) {
	if m.workspaceCap() == nil {
		return m, m.workspaceUnavailable()
	}
	m.workspaceGeneration++
	m.workspacePicker = workspacePickerState{open: true, stage: WorkspaceChoosingMode, generation: m.workspaceGeneration, slot: m.activeBackendIdx, backend: m.backend, owner: m.tr, session: m.tr.SessionID}
	m.slash = slashCompletion{}
	m.files = fileCompletion{}
	if value := strings.TrimSpace(m.ta.Value()); value == "/new" {
		m.ta.Reset()
	}
	p, err := config.LoadCodeWorkspacePreferences()
	if err != nil {
		m.workspacePicker.notice = err.Error()
	} else if p.NewSessionMode == "independent" {
		m.workspacePicker.cursor = 1
	}
	return m, nil
}
func (m *model) workspaceUnavailable() tea.Cmd {
	m.tr.Apply(events.NewSystem("Workspaces are available only in initialized local Code."))
	m.refreshViewport()
	return nil
}
func (m model) workspaceCmd(op workspaceOperation) tea.Cmd {
	p := m.workspacePicker
	p.op = op
	cap := m.workspaceCap()
	return func() tea.Msg {
		r := workspaceResultMsg{state: p}
		if cap == nil {
			r.err = fmt.Errorf("Code workspace support unavailable")
			return r
		}
		r.request, r.err = cap.PrepareWorkspaceLaunch(m.ctx, p.request)
		return r
	}
}
func (m model) dispatchWorkspace(op workspaceOperation) (tea.Model, tea.Cmd) {
	if m.workspaceBusy() {
		m.workspacePicker.err = "Finish or cancel the current operation first"
		return m, nil
	}
	p := &m.workspacePicker
	p.op = op
	p.loading = true
	p.err = ""
	m.workspaceGeneration++
	p.generation = m.workspaceGeneration
	p.stage = WorkspacePreparing
	return m, m.workspaceCmd(op)
}
func (m model) applyWorkspaceResult(r workspaceResultMsg) (tea.Model, tea.Cmd) {
	p := &m.workspacePicker
	if !p.open || p.generation != r.state.generation || m.backend != r.state.backend || m.activeBackendIdx != r.state.slot || m.tr != r.state.owner || m.tr.SessionID != r.state.session {
		return m, nil
	}
	p.loading = false
	if r.err != nil {
		p.stage = WorkspaceError
		p.err = r.err.Error()
		p.notice = "Existing conversation and workspace files retained."
		return m, nil
	}
	m.workspaceHandoff = &backend.WorkspaceHandoffError{Request: r.request}
	m.quitting = true
	return m, tea.Quit
}
func (m model) handleWorkspaceKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	p := &m.workspacePicker
	k := msg.String()
	if p.loading {
		p.notice = "Operation in progress"
		return m, nil
	}
	if k == "esc" || k == "ctrl+c" {
		if p.stage == WorkspaceChoosingCopy {
			p.stage = WorkspaceChoosingMode
			p.cursor = 1
			return m, nil
		}
		p.open = false
		m.workspaceGeneration++
		return m, nil
	}
	if p.stage == WorkspaceError {
		if k == "r" {
			return m.dispatchWorkspace(p.op)
		}
		return m, nil
	}
	rows := m.workspaceRows()
	if k == "up" || k == "k" {
		p.cursor = max(0, p.cursor-1)
		return m, nil
	}
	if k == "down" || k == "j" {
		p.cursor = min(max(0, len(rows)-1), p.cursor+1)
		return m, nil
	}
	if k != "enter" {
		return m, nil
	}
	switch p.stage {
	case WorkspaceChoosingMode:
		if m.workspaceBusy() {
			p.err = "Finish or cancel the current operation first"
			return m, nil
		}
		if p.cursor == 0 {
			// "Work in current branch" must land in the project's original
			// checkout. Inside a workspace, hand off to the original checkout
			// instead of opening a new session in this workspace.
			if m.info.WorkspaceID != "" && m.info.ProjectRoot != "" && filepath.Clean(m.info.ProjectRoot) != filepath.Clean(m.info.WorkingDir) {
				p.request = backend.WorkspaceLaunchRequest{Mode: backend.WorkspaceCurrent, WorkingDir: m.info.ProjectRoot, ProjectRoot: m.info.ProjectRoot}
				return m.dispatchWorkspace(workspaceLaunch)
			}
			p.open = false
			return m.startCurrentSession()
		}
		// "Work in a workspace" always creates a NEW workspace owned by the new session.
		p.request = backend.WorkspaceLaunchRequest{Mode: backend.WorkspaceIndependent}
		p.stage = WorkspaceChoosingCopy
		p.cursor = 1 // Default to preserving current files, not the conversation.
		return m, nil
	case WorkspaceChoosingCopy:
		p.request = backend.WorkspaceLaunchRequest{Mode: backend.WorkspaceIndependent, CopyMode: backend.WorkspaceCommitted}
		if p.cursor == 1 {
			p.request.CopyMode = backend.WorkspaceCurrentWork
		}
		return m.dispatchWorkspace(workspaceLaunch)
	}
	return m, nil
}

func (m model) workspaceRows() []string {
	p := m.workspacePicker
	switch p.stage {
	case WorkspaceChoosingMode:
		return []string{"Work in current branch", "Work in a workspace"}
	case WorkspaceChoosingCopy:
		return []string{"Committed HEAD (clean base)", "Include current staged, unstaged and untracked work"}
	case WorkspaceError:
		return []string{p.err, "r retry · Esc close"}
	default:
		return []string{"Operation in progress"}
	}
}
func (m model) renderWorkspacePicker() string {
	p := m.workspacePicker
	box := m.theme.InputBorder.Width(max(1, min(76, m.width-4))).Padding(0, 1)
	if m.width < 6 || m.screenHeight() < 5 {
		box = box.Border(lipgloss.Border{}).Padding(0).Width(max(1, m.width))
	}
	width := max(1, box.GetWidth()-box.GetHorizontalFrameSize())
	height := max(1, m.screenHeight()-box.GetVerticalFrameSize())
	lines := []string{m.theme.Brand.Render(truncateToWidth("Code workspaces", width))}
	rows := m.workspaceRows()
	budget := max(1, height-3)
	start := max(0, p.cursor-budget+1)
	for i := start; i < min(len(rows), start+budget); i++ {
		s := "  " + rows[i]
		style := m.theme.Text
		if i == p.cursor {
			s = "› " + rows[i]
			style = m.theme.Brand
		}
		lines = append(lines, style.Render(truncateToWidth(s, width)))
	}
	footer := first(p.err, p.notice, workspaceFooterHelp(p.stage))
	lines = append(lines, m.theme.Muted.Render(truncateToWidth(footer, width)))
	if len(lines) > height {
		lines = lines[:height]
	}
	return box.Render(strings.Join(lines, "\n"))
}

// workspaceFooterHelp returns the key legend for the given stage.
func workspaceFooterHelp(stage WorkspacePickerStage) string {
	if stage == WorkspaceError {
		return "r retry · Esc close"
	}
	return "↑/↓ select · Enter choose · Esc back"
}
