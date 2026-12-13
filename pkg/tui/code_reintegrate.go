package tui

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/SAP/astonish/pkg/tui/backend"
	"github.com/SAP/astonish/pkg/tui/events"
)

// reintegrateStage is the /reintegrate state machine. Git steps run in the
// backend; conflict resolution runs as ordinary visible agent turns.
type reintegrateStage uint8

const (
	reintegrateIdle reintegrateStage = iota
	reintegratePreparing
	reintegrateResolvingWorkspace
	reintegrateConfirmStash
	reintegrateFinishing
	reintegrateResolvingPop
	reintegrateCompletingPop
)

const reintegrateMaxAttempts = 3

var reintegrateSlashCommand = slashCommand{Name: "reintegrate", Description: "Squash-merge this workspace back into its source branch"}

type reintegrateState struct {
	stage      reintegrateStage
	generation uint64
	slot       int
	backend    backend.Backend
	owner      *events.Transcript
	session    string
	status     backend.ReintegrationStatus
	attempts   int
	moves      int
}

type reintegrateResultMsg struct {
	state  reintegrateState
	op     reintegrateStage
	status backend.ReintegrationStatus
	err    error
}

func (m model) reintegrateCap() backend.CodeReintegrationBackend {
	if m.info.Mode != "code" || m.botSelected() || m.info.WorkspaceID == "" || m.info.WorkingDir == "" || m.info.ProjectRoot == "" {
		return nil
	}
	if filepath.Clean(m.info.WorkingDir) == filepath.Clean(m.info.ProjectRoot) {
		return nil
	}
	c, _ := m.backend.(backend.CodeReintegrationBackend)
	return c
}

// reintegrateBusy reports whether a /reintegrate Git step or prompt is active.
func (m model) reintegrateBusy() bool {
	switch m.reintegrate.stage {
	case reintegratePreparing, reintegrateFinishing, reintegrateCompletingPop, reintegrateConfirmStash:
		return true
	}
	return false
}

func (m model) startReintegrate() (tea.Model, tea.Cmd) {
	if m.reintegrateCap() == nil {
		m.tr.Apply(events.NewSystem("/reintegrate is available only in a Code session that owns a workspace."))
		m.refreshViewport()
		return m, nil
	}
	if m.workspaceBusy() || m.reintegrate.stage != reintegrateIdle {
		m.tr.Apply(events.NewSystem("Finish or cancel the current operation first"))
		m.refreshViewport()
		return m, nil
	}
	m.reintegrateGeneration++
	m.reintegrate = reintegrateState{generation: m.reintegrateGeneration, slot: m.activeBackendIdx, backend: m.backend, owner: m.tr, session: m.tr.SessionID}
	return m.dispatchReintegrate(reintegratePreparing, false)
}

func (m model) dispatchReintegrate(op reintegrateStage, allowStash bool) (tea.Model, tea.Cmd) {
	m.reintegrate.stage = op
	switch op {
	case reintegratePreparing:
		m.tr.Status = "Reintegrating: syncing source into workspace…"
	case reintegrateFinishing:
		m.tr.Status = "Reintegrating: squash-merging into " + first(m.reintegrate.status.SourceBranch, "source") + "…"
	case reintegrateCompletingPop:
		m.tr.Status = "Reintegrating: restoring your uncommitted changes…"
	}
	m.refreshViewport()
	cap := m.reintegrateCap()
	state := m.reintegrate
	ctx := m.ctx
	tip := state.status.SourceTip
	return m, func() tea.Msg {
		r := reintegrateResultMsg{state: state, op: op}
		if cap == nil {
			r.err = errors.New("/reintegrate is available only in a Code session that owns a workspace")
			return r
		}
		switch op {
		case reintegratePreparing:
			r.status, r.err = cap.PrepareReintegration(ctx)
		case reintegrateFinishing:
			r.status, r.err = cap.FinishReintegration(ctx, allowStash, tip)
		case reintegrateCompletingPop:
			r.status, r.err = cap.CompleteReintegrationStashPop(ctx)
		}
		return r
	}
}

func (m model) reintegrateIdleWith(item events.Event) (tea.Model, tea.Cmd) {
	m.reintegrate = reintegrateState{}
	m.reintegrateGeneration++
	m.tr.Status = ""
	m.tr.Apply(item)
	m.refreshViewport()
	return m, nil
}

func (m model) applyReintegrateResult(r reintegrateResultMsg) (tea.Model, tea.Cmd) {
	s := m.reintegrate
	if s.stage != r.op || s.generation != r.state.generation || m.backend != r.state.backend || m.activeBackendIdx != r.state.slot || m.tr != r.state.owner || m.tr.SessionID != r.state.session {
		return m, nil
	}
	if r.err != nil {
		if errors.Is(r.err, backend.ErrReintegrateSourceMoved) && s.moves < reintegrateMaxAttempts {
			m.reintegrate.moves++
			return m.dispatchReintegrate(reintegratePreparing, false)
		}
		msg := "Reintegration stopped: " + r.err.Error()
		if ref := first(r.status.StashRef, s.status.StashRef); ref != "" && !strings.Contains(msg, ref) {
			msg += " — your uncommitted changes are kept in stash " + ref
		}
		return m.reintegrateIdleWith(events.NewError(msg))
	}
	m.reintegrate.status = r.status
	switch {
	case r.status.NeedsStash:
		m.reintegrate.stage = reintegrateConfirmStash
		m.tr.Status = ""
		m.refreshViewport()
		return m, nil
	case r.status.Phase == backend.ReintegrateWorkspaceConflicts:
		return m.resolveReintegrateConflicts(false)
	case r.status.Phase == backend.ReintegratePopConflicts:
		return m.resolveReintegrateConflicts(true)
	case r.status.Phase == backend.ReintegrateNoChanges:
		return m.reintegrateIdleWith(events.NewSystem("Nothing to reintegrate."))
	case r.status.Phase == backend.ReintegrateDone:
		sha := r.status.CommitSHA
		if len(sha) > 7 {
			sha = sha[:7]
		}
		return m.reintegrateIdleWith(events.NewSystem(fmt.Sprintf("Reintegrated into %s as %s '%s'. Workspace synced; you can keep working.", r.status.SourceBranch, sha, r.status.Subject)))
	case r.status.Phase == backend.ReintegrateReady && r.op == reintegratePreparing:
		return m.dispatchReintegrate(reintegrateFinishing, false)
	}
	return m.reintegrateIdleWith(events.NewError(fmt.Sprintf("Reintegration stopped: unexpected state %q", r.status.Phase)))
}

func (m model) resolveReintegrateConflicts(pop bool) (tea.Model, tea.Cmd) {
	st := m.reintegrate.status
	m.reintegrate.attempts++
	if m.reintegrate.attempts > reintegrateMaxAttempts {
		msg := "Could not resolve conflicts after 3 attempts; the merge is still in progress in the workspace. Fix it and run /reintegrate again."
		if pop {
			msg = "Could not resolve stash-pop conflicts after 3 attempts; your uncommitted changes are kept in stash " + st.StashRef + ". Fix the files and run /reintegrate again."
		}
		return m.reintegrateIdleWith(events.NewError(msg))
	}
	files := strings.Join(st.Conflicts, ", ")
	n := len(st.Conflicts)
	m.tr.Status = ""
	if pop {
		m.reintegrate.stage = reintegrateResolvingPop
		display := fmt.Sprintf("/reintegrate: resolve stash-pop conflicts in %d files (your uncommitted work)", n)
		msg := fmt.Sprintf("The squash merge into %s succeeded, but restoring the user's uncommitted changes (`git stash pop`) conflicted in %s: %s. Edit those files in %s so the user's uncommitted intent is kept on top of the merged code, and remove all conflict markers. Do NOT commit, stage, reset, checkout, or drop/apply stashes.", st.SourceBranch, st.OriginalRoot, files, st.OriginalRoot)
		opts := m.turnOptions()
		opts.ExtraAllowedDirs = []string{st.OriginalRoot}
		return m.startAgentTurn(display, msg, opts)
	}
	m.reintegrate.stage = reintegrateResolvingWorkspace
	display := fmt.Sprintf("/reintegrate: resolve merge conflicts in %d files", n)
	msg := fmt.Sprintf("You are reintegrating this workspace. `git merge %s` produced conflicts in: %s. Resolve every conflict by editing the files (preserve the intent of both sides), remove all conflict markers, run the project's build/tests relevant to these files, and `git add` the resolved files. Do NOT commit, abort the merge, or switch branches.", st.SourceBranch, files)
	return m.startAgentTurn(display, msg, m.turnOptions())
}

// afterReintegrateTurn continues reintegration once a resolution turn ends.
func (m model) afterReintegrateTurn(cancelled bool) (tea.Model, tea.Cmd) {
	stage := m.reintegrate.stage
	if stage != reintegrateResolvingWorkspace && stage != reintegrateResolvingPop {
		return m, nil
	}
	if m.tr.Awaiting {
		return m, nil // approval pause: the same turn continues later
	}
	if cancelled || m.lastTranscriptItemIsError() {
		return m.reintegrateIdleWith(events.NewSystem("Reintegration paused; run /reintegrate to continue."))
	}
	if stage == reintegrateResolvingWorkspace {
		return m.dispatchReintegrate(reintegratePreparing, false)
	}
	return m.dispatchReintegrate(reintegrateCompletingPop, false)
}

func (m model) lastTranscriptItemIsError() bool {
	for i := len(m.tr.Items) - 1; i >= 0; i-- {
		it := m.tr.Items[i]
		if it.Kind == events.ItemSystem && strings.HasPrefix(it.Content, "Completed in ") {
			continue
		}
		return it.Kind == events.ItemError || (it.Kind == events.ItemSystem && it.Content == "Turn cancelled.")
	}
	return false
}

func (m model) handleReintegrateKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "y", "enter":
		return m.dispatchReintegrate(reintegrateFinishing, true)
	case "n", "esc":
		return m.reintegrateIdleWith(events.NewSystem("Reintegration cancelled; nothing in your checkout was changed."))
	}
	return m, nil
}

func (m model) renderReintegratePrompt() string {
	st := m.reintegrate.status
	box := m.theme.InputBorder.Width(max(1, min(84, m.width-4))).Padding(0, 1)
	if m.width < 6 || m.screenHeight() < 5 {
		box = box.Border(lipgloss.Border{}).Padding(0).Width(max(1, m.width))
	}
	width := max(1, box.GetWidth()-box.GetHorizontalFrameSize())
	lines := []string{
		m.theme.Brand.Render(truncateToWidth("Reintegrate into "+first(st.SourceBranch, "source branch"), width)),
		m.theme.Text.Render(truncateToWidth(fmt.Sprintf("Your checkout has uncommitted changes in %d files:", len(st.TargetDirty)), width)),
	}
	for i, p := range st.TargetDirty {
		if i == 5 {
			lines = append(lines, m.theme.Muted.Render("  …"))
			break
		}
		lines = append(lines, m.theme.Muted.Render(truncateToWidth("  "+p, width)))
	}
	for _, line := range wrapReintegrate("Allow stash → merge → stash pop? Other sessions working in the original checkout may be affected.", width) {
		lines = append(lines, m.theme.Text.Render(line))
	}
	lines = append(lines, m.theme.Muted.Render(truncateToWidth("y allow · n/Esc cancel", width)))
	if h := max(1, m.screenHeight()-box.GetVerticalFrameSize()); len(lines) > h {
		lines = lines[:h]
	}
	return box.Render(strings.Join(lines, "\n"))
}

func wrapReintegrate(s string, width int) []string {
	var out []string
	line := ""
	for _, w := range strings.Fields(s) {
		if line != "" && lipgloss.Width(line+" "+w) > width {
			out = append(out, line)
			line = w
			continue
		}
		if line == "" {
			line = w
		} else {
			line += " " + w
		}
	}
	if line != "" {
		out = append(out, truncateToWidth(line, width))
	}
	return out
}
