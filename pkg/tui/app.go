package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/color"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/google/uuid"

	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/provider/xai_oauth"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/tui/backend"
	"github.com/SAP/astonish/pkg/tui/events"
	"github.com/SAP/astonish/pkg/tui/render"
)

// hitRegion maps a range of rendered transcript lines to a transcript item.
type hitRegion struct {
	start   int // inclusive content line (0-based in full transcript string)
	end     int // exclusive
	itemIdx int
	kind    events.ItemKind
}

type selectionPoint struct {
	line int
	col  int
}

type pastedBlock struct {
	placeholder string
	content     string
}

// pastedImage is a clipboard/image attachment shown as an atomic [image #N] token.
type pastedImage struct {
	placeholder string
	mimeType    string
	data        []byte
	number      int
}

type artifactHit struct {
	start       int
	end         int
	itemIdx     int
	artifactIdx int
}

// renderedBlock is the cached output of one transcript item — the fully
// padded+painted string ready for the viewport, plus the ANSI-stripped plain
// lines and content spans used for drag-to-copy selection. Caching at this
// level avoids re-running padBlock/paintTranscriptBlock/appendPlainSpanned for
// every historical item on every refreshViewport call.
type renderedBlock struct {
	raw        string   // padded block before painting (needed to re-apply selection)
	painted    string   // padded + painted block ready for viewport
	plainLines []string // ANSI-stripped lines for selection/copy
	spans      [][2]int // content spans per line
	lineCount  int      // rendered block lines + 1 gap separator
}

type fileViewerState struct {
	open     bool
	loading  bool
	err      string
	artifact events.Artifact
	content  string
	vp       viewport.Model
}

// delegationDetailState holds the overlay state for viewing a sub-task's activity.
type delegationDetailState struct {
	raw      bool
	cacheKey string
	tab      delegationDetailTab
	offsets  [2]int
	loading  bool
	err      string
	request  *int

	open     bool
	taskName string
	taskIdx  int // index into the DelegationTasks slice
	itemIdx  int // transcript item index of the ItemDelegation
	vp       viewport.Model
}

// Config configures the terminal chat app.
type Config struct {
	// ThemeID overrides Code slots only, without changing platform styling.
	ThemeID CodeThemeID
	Backend backend.Backend
	// AltBackend enables Ctrl+Tab switching between two modes (e.g. code ↔
	// platform). When nil, the TUI operates in single-backend mode and Ctrl+Tab
	// is a no-op. The alt backend is lazily opened on first switch.
	AltBackend backend.Backend
	// Width/Height optional initial size; 0 means wait for WindowSizeMsg.
	Width  int
	Height int
}

// Run starts the fullscreen TUI and blocks until exit.
func Run(ctx context.Context, cfg Config) error {
	if _, err := ResolveCodeTheme(cfg.ThemeID); err != nil {
		return err
	}
	if cfg.Backend == nil {
		return fmt.Errorf("tui: backend is required")
	}
	if err := cfg.Backend.Open(ctx); err != nil {
		return err
	}
	m := newModel(ctx, cfg)
	p := tea.NewProgram(m)
	final, err := p.Run()
	if n, ok := final.(model); ok {
		m = n
	}

	// Cleanup the returned model: alternate open state lives in that value,
	// not the initial model passed to Bubble Tea. A cleanup error forbids handoff.
	err = errors.Join(err, m.closeBackends())

	if err == nil && m.workspaceHandoff != nil {
		return m.workspaceHandoff
	}
	return err
}

func (m *model) closeBackends() error {
	if m.turnCancel != nil {
		m.turnCancel()
	}
	if m.cancel != nil {
		m.cancel()
	}
	var errs []error
	for i := range m.backends {
		slot := &m.backends[i]
		if slot.opened && slot.backend != nil {
			if err := slot.backend.Close(); err != nil {
				errs = append(errs, err)
			}
			slot.opened = false
		}
	}
	return errors.Join(errs...)
}

// model is the root bubbletea model.
type model struct {
	workspacePicker     workspacePickerState
	workspaceGeneration uint64
	// reintegrate drives /reintegrate; generation guards stale Git replies.
	reintegrate           reintegrateState
	reintegrateGeneration uint64
	workspaceHandoff      *backend.WorkspaceHandoffError
	verification          planVerificationState
	ctx                   context.Context
	cancel                context.CancelFunc
	backend               backend.Backend
	info                  backend.Info
	theme                 Theme
	tr                    *events.Transcript
	vp                    viewport.Model
	ta                    textarea.Model
	spin                  spinner.Model
	width                 int
	height                int
	ready                 bool
	err                   string
	quitting              bool
	// history of sent prompts for Up/Down.
	history    []string
	historyIdx int // -1 = not browsing
	// turnCancel cancels the in-flight RunTurn.
	turnCancel context.CancelFunc
	// eventCh is drained via tea.Cmds while a turn is active.
	eventCh <-chan events.Event
	// reauthProvider holds the name of the provider instance awaiting an
	// xAI OAuth re-authentication confirmation. Empty means no prompt is
	// pending. When non-empty, the idle key handler intercepts Enter (launch
	// device-code re-auth) and Esc (dismiss); all other keys are ignored so
	// the prompt persists until the user acts.
	reauthProvider string
	// reauthLaunched is true from the moment the user confirms re-auth until
	// the resulting AddProvider completes, so the device-code overlay text and
	// success confirmation render outside the model picker.
	reauthLaunched bool
	// planApprovalPending prevents duplicate approval turns while persistence and
	// RunTurn execute asynchronously outside Bubble Tea's update loop.
	planApprovalPending    bool
	planPermissionIdentity string
	themePicker            themePickerState
	themeGeneration        uint64
	themeOverride          CodeThemeID
	permissions            codePermissionsState
	permissionOwner        *events.Transcript
	permissionSession      string
	permissionRequest      uint64
	// turnStartedAt records when the current turn began (or resumed after a
	// HITL pause), enabling a live elapsed-time counter in the status bar.
	// Zero value means the timer is not actively ticking (either no turn or paused).
	turnStartedAt time.Time
	// timerAccumulated holds elapsed execution time from previous segments of
	// the same logical turn (before HITL pauses). The total elapsed time for
	// the current turn is timerAccumulated + time.Since(turnStartedAt).
	timerAccumulated time.Duration
	// compacting is true while an async /compact request is in flight. Used to
	// show "Compacting…" immediately and reject a second /compact until done.
	compacting bool

	// hitRegions maps rendered transcript lines → items (for mouse expand).
	hitRegions []hitRegion
	// artifactHits maps individual rendered file rows to generated artifacts.
	artifactHits []artifactHit
	// transcriptPlainLines is the visible transcript without ANSI styling; used
	// for drag-to-copy selection in Bubble Tea mouse mode.
	transcriptPlainLines []string
	// transcriptContentSpans records, for each entry in transcriptPlainLines,
	// the [start,end) rune-column range that is actual content rather than
	// decorative chrome (box borders, padding, expand hints). Drag-to-copy
	// clamps the selection to this span so borders/padding never reach the
	// clipboard. A span of {0, len(line)} means the whole line is content
	// (the default for undecorated blocks); {0,0} means a pure chrome row.
	transcriptContentSpans [][2]int
	// mdCache memoizes expensive markdown rendering (goldmark + chroma) for
	// agent message blocks, keyed by width+content. Finalized transcript items
	// never change, so this turns per-event rendering from O(whole transcript)
	// into O(changed item) and keeps the UI responsive under a burst of events.
	// Cleared on resize (see layout/WindowSizeMsg) since width is part of output.
	mdCache map[string]string
	// itemRenderCache memoizes the fully rendered+padded+painted block for each
	// finalized transcript item. Keyed by width, kind, content, expanded state,
	// and routing tier. Cleared on resize alongside mdCache. This lifts the
	// padBlock / paintTranscriptBlock / appendPlainSpanned cost from O(all items)
	// to O(new/changed items) on every refreshViewport call.
	itemRenderCache map[string]renderedBlock
	// lastSelectionRefresh rate-limits refreshViewport during mouse drag so
	// high-frequency motion events don't trigger a full re-render every pixel.
	lastSelectionRefresh time.Time
	// double-click detection for expanding user bubbles.
	lastClickAt time.Time
	lastClickY  int
	lastClickX  int
	// drag selection state. Native terminal selection is unavailable while mouse
	// reporting is enabled, so the app copies selected transcript text itself.
	selecting      bool
	selectionStart selectionPoint
	selectionEnd   selectionPoint
	selectionMoved bool
	copyStatus     string
	copiedUntil    time.Time
	clickIsDouble  bool
	// userScrolledUp is set when the user explicitly scrolls away from the
	// bottom during streaming. While true, refreshViewport() will not force
	// GotoBottom(), allowing the user to read earlier content. Cleared when
	// the user scrolls back to the bottom or a new turn starts.
	userScrolledUp bool
	// stickyHeaderLines is the number of rendered lines the sticky user
	// message header occupies in the current frame (0 when not shown).
	// Updated by refreshViewport(); used by layout() to shrink the viewport
	// and by viewportTopY() to offset mouse coordinate mapping.
	stickyHeaderLines int
	// stickyExpanded is true when the user has double-clicked the sticky
	// user message header to expand it to its full content.
	stickyExpanded bool
	// stickyPinnedIdx is the item index of the user message that was pinned
	// in the previous frame. Persisted across frames so that refreshViewport()
	// can detect when the pinned item changes and reset stickyExpanded.
	// -1 means no item was pinned last frame.
	stickyPinnedIdx int

	botProposalSeen map[uuid.UUID]bool
	botCancel       context.CancelFunc
	botGeneration   uint64
	botEvents       <-chan botWatchMsg
	botSnapshots    <-chan botSnapshotMsg
	botSnapshot     *store.BotSnapshot
	botSnapshotErr  error
	bots            botsState
	planPanel       planPanelState
	// overlays
	sessions         sessionsState
	rollback         rollbackState
	modelPicker      modelPickerState
	webSearchPicker  webSearchPickerState
	skillsPicker     skillsPickerState
	fileViewer       fileViewerState
	delegationDetail delegationDetailState
	// slash command completion popup (active when composer starts with /)
	slash slashCompletion
	// @file completion popup (active while typing a trailing @token)
	files fileCompletion
	// planMode is the platform-mode plan flag. In platform mode, shift+tab
	// cycles Normal ↔ Plan using this bool. Not used in code mode.
	planMode bool
	// graphPlanMode is the code-mode Plan mode (phased gate: graph → read →
	// gap → plan, driven by codegraph + gplan_* transition tools). In code
	// mode, shift+tab cycles Normal → Plan → Ask → Normal using this bool.
	graphPlanMode bool
	// askMode is a research-only mode (code mode only). The agent can investigate
	// with read-only tools but cannot plan or execute. shift+tab cycles
	// Normal → Plan → Ask → Normal.
	askMode bool
	// Pasted blocks keep the composer compact while preserving submitted content.
	pastedBlocks []pastedBlock
	// Pasted images from the clipboard, shown as atomic [image #N] tokens.
	pastedImages []pastedImage
	nextImageNum int
	// intentionalMultiline is set when the user presses Shift+Enter / Alt+Enter /
	// Ctrl+J. While true, the composer may keep 4+ visible lines. Command+V and
	// other terminal-injected multi-line pastes leave this false, so they collapse.
	intentionalMultiline bool
	// pasteStreamUntil marks a short window after a collapse where trailing
	// terminal-injected paste characters are merged into the same paste block.
	pasteStreamUntil time.Time
	pasteIdleSeq     int
	// composerWatching keeps a short tick loop alive so Command+V collapse does
	// not wait for the next keypress to re-enter Update.
	composerWatching bool
	// workDir is the workspace/project root (process CWD in code mode). Used to
	// render project-relative file paths in diff headers.
	workDir string

	// Dual-backend mode: Ctrl+Tab switches between two independent backend
	// panels (e.g. local code ↔ platform chat). Each slot preserves its own
	// transcript, plan mode, and theme so switching is instantaneous.
	dualMode         bool
	activeBackendIdx int
	backends         [2]backendSlot
}

func newModel(parent context.Context, cfg Config) model {
	ctx, cancel := context.WithCancel(parent)
	info := cfg.Backend.Info()
	th := ThemeForMode(info.Mode)
	var themeLoadErr error
	if info.Mode == "code" {
		th, themeLoadErr = resolveInitialCodeTheme(ctx, cfg.Backend, cfg.ThemeID)
	}

	ta := textarea.New()
	ta.Placeholder = "Message Astonish…"
	ta.CharLimit = 0
	ta.ShowLineNumbers = false
	// First line: prompt; continuation lines: spaces (avoids stacked ❯ clutter).
	ta.SetPromptFunc(2, func(info textarea.PromptInfo) string {
		if info.LineNumber == 0 {
			return "❯ "
		}
		return "  "
	})
	// Enter is reserved for send at the app level; newlines use Shift+Enter / ctrl+j / alt+enter.
	ta.KeyMap.InsertNewline = key.NewBinding(
		key.WithKeys("shift+enter", "ctrl+j", "alt+enter", "ctrl+m"),
		key.WithHelp("shift+enter", "newline"),
	)
	// Prefer explicit clipboard paste when the terminal reports super/cmd.
	ta.KeyMap.Paste = key.NewBinding(
		key.WithKeys("ctrl+v", "super+v"),
		key.WithHelp("ctrl+v", "paste"),
	)
	ta.SetHeight(1)
	th.ApplyTextareaStyles(&ta)
	ta.Focus()

	sp := spinner.New()
	sp.Spinner = spinner.Dot
	sp.Style = th.spinnerStyle()

	tr := events.NewTranscript()
	tr.SessionID = info.SessionID
	tr.Provider = info.Provider
	tr.Model = info.Model
	// Code mode renders a linear reasoning thread (messages persist, tools
	// group, a message breaks the group). Studio/platform keeps sticky-agent.
	tr.LinearThread = info.Mode == "code"
	if info.Usage != nil {
		tr.LastUsage = &events.Usage{Input: info.Usage.Input, Output: info.Usage.Output, Total: info.Usage.Total}
	}
	if info.ContextTokens > 0 {
		tr.ContextTokens = info.ContextTokens
	}
	for _, n := range info.Notices {
		tr.Apply(events.NewSystem(n))
	}
	if themeLoadErr != nil {
		tr.Apply(events.NewSystem("Could not load saved Code theme: " + themeLoadErr.Error()))
	}
	// Resumed sessions load history asynchronously in Init (historyLoadedMsg).

	m := model{
		ctx:             ctx,
		cancel:          cancel,
		backend:         cfg.Backend,
		info:            info,
		theme:           th,
		themeOverride:   cfg.ThemeID,
		tr:              tr,
		ta:              ta,
		spin:            sp,
		width:           cfg.Width,
		height:          cfg.Height,
		historyIdx:      -1,
		workDir:         workspaceRoot(),
		dualMode:        cfg.AltBackend != nil,
		stickyPinnedIdx: -1,
	}

	// Initialize dual-backend slots.
	m.backends[0] = backendSlot{
		backend:    cfg.Backend,
		theme:      th,
		tr:         tr,
		historyIdx: -1,
		opened:     true, // primary is already opened by Run()
	}
	if cfg.AltBackend != nil {
		altInfo := cfg.AltBackend.Info()
		altTheme := ThemeForMode(altInfo.Mode)
		if altInfo.Mode == "code" {
			if resolved, err := ResolveCodeTheme(cfg.ThemeID); err == nil {
				altTheme = resolved
			}
		}
		m.backends[1] = backendSlot{
			backend:    cfg.AltBackend,
			theme:      altTheme,
			historyIdx: -1,
			opened:     false, // lazily opened on first Ctrl+Tab
		}
	}

	return m
}

// workspaceRoot returns the process working directory, which in code mode is
// the project root the agent's tools operate against. Empty on error (diff
// headers then fall back to showing the raw path).
func workspaceRoot() string {
	wd, err := os.Getwd()
	if err != nil {
		return ""
	}
	return wd
}

// tea messages
type eventMsg events.Event
type turnDoneMsg struct{}
type turnErrMsg struct{ err error }
type timerTickMsg struct{}
type pasteIdleMsg struct{ seq int }
type composerWatchMsg struct{}
type artifactContentLoadedMsg struct {
	path    string
	content string
	err     error
}

func (m model) Init() tea.Cmd {
	cmds := []tea.Cmd{textarea.Blink, m.spin.Tick}
	if m.codePermissionsCap() != nil {
		cmds = append(cmds, func() tea.Msg { return codePermissionsRefreshMsg{} })
	}
	if m.botSelected() {
		cmds = append(cmds, func() tea.Msg { return botStartMsg{} })
	}
	if m.info.IsResumed && m.info.SessionID != "" {
		cmds = append(cmds, m.loadInitialHistoryCmd())
	}
	return tea.Batch(cmds...)
}

func (m model) Update(msg tea.Msg) (next tea.Model, command tea.Cmd) {
	defer func() {
		n, ok := next.(model)
		if !ok {
			return
		}
		ownerChanged := n.permissionOwner != n.tr || n.permissionSession != n.tr.SessionID
		n.syncCodePermissions()
		refresh := ownerChanged
		switch msg.(type) {
		case eventMsg, turnDoneMsg, historyLoadedMsg, planApprovalStartedMsg:
			refresh = true
		}
		if refresh {
			if n.permissions.loading {
				n.permissions.refreshPending = true
			} else {
				command = tea.Batch(command, n.refreshCodePermissions())
			}
		}
		if n.themePicker.open && (n.themePicker.slot != n.activeBackendIdx || n.themePicker.backend != n.backend || n.themePicker.owner != n.tr || n.themePicker.session != n.tr.SessionID) {
			// A dispatched write may finish on disk, but cannot own the new screen.
			n.themePicker.open = false
			n.themeGeneration++
		}
		if n.workspacePicker.open && (n.workspacePicker.slot != n.activeBackendIdx || n.workspacePicker.backend != n.backend || n.workspacePicker.owner != n.tr || n.workspacePicker.session != n.tr.SessionID) {
			n.workspacePicker.open = false
			n.workspaceGeneration++
		}
		next = n
	}()
	if msg, ok := msg.(workspaceResultMsg); ok {
		return m.applyWorkspaceResult(msg)
	}
	if msg, ok := msg.(reintegrateResultMsg); ok {
		return m.applyReintegrateResult(msg)
	}
	if m.reintegrate.stage == reintegrateConfirmStash {
		switch key := msg.(type) {
		case tea.KeyPressMsg:
			return m.handleReintegrateKey(key)
		case tea.MouseMsg, tea.PasteMsg:
			return m, nil
		}
		if _, ok := textareaPasteMsg(msg); ok {
			return m, nil
		}
	}
	if m.workspacePicker.open {
		switch key := msg.(type) {
		case tea.KeyPressMsg:
			return m.handleWorkspaceKey(key)
		case tea.MouseMsg, tea.PasteMsg:
			return m, nil
		}
		if _, ok := textareaPasteMsg(msg); ok {
			return m, nil
		}
	}
	m.syncCodePermissions()
	if m.permissions.open {
		switch key := msg.(type) {
		case tea.KeyPressMsg:
			return m.handleCodePermissionsKey(key)
		case tea.MouseMsg, tea.PasteMsg:
			return m, nil
		}
		if _, ok := textareaPasteMsg(msg); ok {
			return m, nil
		}
	}
	if msg, ok := msg.(themePreferenceMsg); ok {
		return m.applyThemePreferenceMsg(msg)
	}
	if m.themePicker.open && !m.permissions.open {
		switch key := msg.(type) {
		case tea.KeyPressMsg:
			return m.handleThemePickerKey(key)
		case tea.MouseMsg, tea.PasteMsg:
			return m, nil
		}
		if _, ok := textareaPasteMsg(msg); ok {
			return m, nil
		}
	}
	var cmds []tea.Cmd

	if m.planPanel.open && !m.planModalBlocked() {
		if _, ok := msg.(tea.PasteMsg); ok {
			return m, nil
		}
		if _, ok := textareaPasteMsg(msg); ok {
			return m, nil
		}
	}
	// A textarea paste (Ctrl+V keybinding → clipboard read) arrives as a
	// textarea.pasteMsg. When it carries text, insert it. When it is empty, the
	// clipboard likely holds an image with no text representation — try an image
	// paste instead of dropping the event.
	if text, isPaste := textareaPasteMsg(msg); isPaste {
		// Route paste into an open overlay text field (e.g. the provider
		// add-form) before the composer claims it. Otherwise a bracketed/
		// clipboard paste while an overlay is open is silently dropped.
		if next, cmd, handled := m.handleOverlayPaste(text); handled {
			return next, cmd
		}
		if next, cmd, handled := m.tryPasteImage(); handled {
			return next, cmd
		}
		if strings.TrimSpace(text) == "" {
			// No image and no text: nothing to insert. Swallow the empty paste
			// so it does not fall through to the textarea as a no-op.
			return m, nil
		}
		return m.handlePaste(text)
	}

	switch msg := msg.(type) {
	case codePermissionsRefreshMsg:
		return m, m.refreshCodePermissions()
	case codePermissionsMsg:
		if msg.owner != m.tr || msg.request != m.permissionRequest || msg.session != m.tr.SessionID {
			return m, nil
		}
		if msg.createdSession && msg.err == nil && msg.session == "" && msg.snapshot.SessionID != "" && m.backend.Info().SessionID == msg.snapshot.SessionID {
			m.info = m.backend.Info()
			m.tr.SessionID = msg.snapshot.SessionID
			m.permissionSession = msg.snapshot.SessionID
		}
		m.permissions.loading = false
		m.permissions.err = ""
		if msg.err != nil {
			m.permissions.err = msg.err.Error()
			m.permissions.known = false
		} else if msg.snapshot.SessionID == m.tr.SessionID {
			m.permissions.snapshot, m.permissions.known = msg.snapshot, true
		} else {
			m.permissions.known = false
			m.permissions.err = "Session changed; press r to refresh."
		}
		if m.permissions.refreshPending {
			m.permissions.refreshPending = false
			return m, m.refreshCodePermissions()
		}
		return m, nil
	case botSnapshotMsg:
		return m.applyBotSnapshot(msg)
	case botAdmissionMsg:
		return m.applyBotAdmission(msg)
	case botOverviewMsg:
		return m.applyBotOverview(msg)
	case botStartMsg:
		return m.startBotWatch()
	case botWatchMsg:
		if msg.generation == m.botGeneration && m.botSelected() && !msg.done && msg.err == nil && msg.event.BotFilePublication != nil && msg.event.Kind == events.KindSystem {
			m.applyEvent(msg.event)
			m.refreshViewport()
			return m, waitBotEvent(m.botEvents)
		}
		return m.applyBotWatch(msg)
	case botFilesMsg:
		return m.applyBotFiles(msg)
	case botSkillsLoadedMsg:
		return m.applyBotSkills(msg)
	case botsLoadedMsg:
		if msg.generation != m.botGeneration || !m.bots.open || msg.requestID != m.bots.requestID {
			return m, nil
		}
		m.bots.loading = false
		if msg.err != nil {
			m.bots.err = botEmployeeFailure(msg.err)
		} else {
			m.bots.runItems = msg.runs
			m.bots.items = msg.items
			m.bots.decisions = msg.approvals
			m.bots.proposalItems = msg.proposals
			m.bots.snapshot = msg.snapshot
			if msg.snapshot != nil {
				m.botSnapshot = msg.snapshot
				m.botSnapshotErr = nil
			}
		}
		return m, nil
	case botSelectedMsg:
		if msg.generation != m.botGeneration {
			return m, nil
		}
		m.bots.loading = false
		if msg.err != nil {
			m.bots.err = botEmployeeFailure(msg.err)
			return m, nil
		}
		m.bots = botsState{}
		return m.startBotWatch()
	case botDecisionMsg:
		if msg.generation != m.botGeneration || !m.bots.open || msg.requestID != m.bots.requestID {
			return m, nil
		}
		m.bots.loading = false
		m.bots.confirm = ""
		if msg.err != nil {
			m.bots.err = botEmployeeFailure(msg.err)
			return m, nil
		}
		if receipt, ok := botEmployeeApprovalReceipt(msg.continuation); ok {
			m.tr.Items = append(m.tr.Items, receipt)
			m.refreshViewport()
		}
		if m.bots.exceptions {
			return m.openBotExceptions()
		}
		if m.bots.proposals {
			return m.openBotProposals()
		}
		return m.botCommand("/bots approvals")
	case delegationDetailPollMsg:
		if m.delegationDetail.open && m.delegationDetail.request == msg.request && !m.delegationDetail.loading {
			return m.fetchDelegationDetail()
		}
		return m, nil
	case delegationDetailLoadedMsg:
		if !m.delegationDetail.open || m.delegationDetail.request != msg.request {
			return m, nil
		}
		i, j := m.delegationDetail.itemIdx, m.delegationDetail.taskIdx
		if i < 0 || i >= len(m.tr.Items) || j < 0 || j >= len(m.tr.Items[i].DelegationTasks) {
			m.delegationDetail = delegationDetailState{}
			return m, nil
		}
		m.delegationDetail.loading = false
		if msg.err != nil {
			m.delegationDetail.err = msg.err.Error()
		} else {
			task := &m.tr.Items[m.delegationDetail.itemIdx].DelegationTasks[m.delegationDetail.taskIdx]
			m.delegationDetail.err = ""
			if task.Status == "complete" || task.Status == "failed" || task.Status == "interrupted" || task.Status == "cancelled" {
				if len(msg.activity) > 0 {
					task.Activity = msg.activity
				}
			} else {
				task.Activity = mergeDelegationDetailActivity(msg.activity, task.Activity)
			}
		}
		m.layoutDelegationDetail()
		if msg.err == nil && m.delegationDetailActive() {
			request := m.delegationDetail.request
			return m, tea.Tick(2*time.Second, func(time.Time) tea.Msg { return delegationDetailPollMsg{request: request} })
		}
		return m, nil

	case tea.PasteMsg:
		// In v2, bracketed paste arrives as tea.PasteMsg.
		if next, cmd, handled := m.handleOverlayPaste(msg.Content); handled {
			return next, cmd
		}
		return m.handlePaste(msg.Content)

	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		// Width is part of both cache keys; drop stale-width entries so the
		// caches do not accumulate one set per historical window size.
		m.mdCache = nil
		m.itemRenderCache = nil
		m.layout()
		m.ready = true
		m.refreshViewport()
		return m, nil

	case tea.MouseMsg:
		if m.fileViewer.open {
			return m.handleFileViewerMouse(msg)
		}
		if m.delegationDetail.open {
			return m.handleDelegationDetailMouse(msg)
		}
		return m.handleMouse(msg)

	case tea.KeyPressMsg:
		if m.fileViewer.open {
			return m.handleFileViewerKey(msg)
		}
		if m.delegationDetail.open {
			return m.handleDelegationDetailKey(msg)
		}
		if m.bots.open {
			return m.handleBotsKey(msg)
		}
		// Sessions / model picker overlays capture keys first.
		if m.sessions.open {
			return m.handleSessionsKey(msg)
		}
		if m.modelPicker.open {
			return m.handleModelPickerKey(msg)
		}
		if m.webSearchPicker.open {
			return m.handleWebSearchPickerKey(msg)
		}
		if m.skillsPicker.open {
			return m.handleSkillsPickerKey(msg)
		}
		if m.rollback.open {
			return m.handleRollbackKey(msg)
		}

		// xAI OAuth re-authentication prompt: when pending, intercept Enter
		// (launch the device-code flow) and Esc (dismiss). All other keys are
		// ignored so the prompt persists until the user acts. Overlays above
		// take precedence; this only runs when none is open.
		if m.reauthProvider != "" {
			switch msg.String() {
			case "enter":
				name := m.reauthProvider
				m.reauthProvider = ""
				m.reauthLaunched = true
				m.tr.Apply(events.NewSystem("Re-authenticating xAI OAuth…"))
				m.refreshViewport()
				return m, m.startXAIOAuthCmd(name, map[string]string{})
			case "esc":
				m.reauthProvider = ""
				m.tr.Apply(events.NewError("xAI OAuth re-authentication dismissed."))
				m.refreshViewport()
				return m, nil
			default:
				return m, nil
			}
		}

		if msg.String() == "ctrl+p" && !m.tr.Awaiting && m.codePermissionsCap() != nil {
			return m.openCodePermissions()
		}
		if next, cmd, handled := m.handlePlanProgressKey(msg); handled {
			return next, cmd
		}

		// Explicit paste bindings (Ctrl+V / Super+V) prefer clipboard images.
		if isClipboardPasteKey(msg) {
			if next, cmd, handled := m.tryPasteImage(); handled {
				return next, cmd
			}
		}
		if msg.Key().Text != "" {
			text := normalizePasteText(msg.Key().Text)
			// Real paste events and multi-line rune bursts (common for terminal
			// Command+V without bracketed-paste markers) go through handlePaste.
			if strings.Contains(text, "\n") {
				return m.handlePaste(text)
			}
		}

		// Approval overlay: y/n before other handling.
		if m.tr.Awaiting {
			if next, cmd, handled := m.handleApprovalKey(msg); handled {
				return next, cmd
			}
		}

		// Global keys
		switch msg.String() {
		case "ctrl+c":
			// Mid-turn: cancel the in-flight RunTurn. Idle: clear a non-empty
			// input first, and only quit on a subsequent Ctrl+C (empty input).
			if next, cmd, handled := m.cancelInFlightTurn(); handled {
				return next, cmd
			}
			if m.ta.Value() != "" {
				prevH := m.composerTextHeight()
				m.ta.SetValue("")
				m.pastedImages = nil
				if m.ready && m.composerTextHeight() != prevH {
					m.ta.SetHeight(m.composerTextHeight())
					m.layout()
				}
				m.syncSlashCompletion()
				m.syncFileCompletion()
				m.refreshViewport()
				return m, nil
			}
			m.quitting = true
			m.cancel()
			return m, tea.Quit
		case "esc":
			// Esc cancels an in-flight turn (Claude Code / OpenCode style) but
			// never quits the app when idle — overlays/approvals already handled
			// Esc above this switch.
			if next, cmd, handled := m.cancelInFlightTurn(); handled {
				return next, cmd
			}
		case "ctrl+d":
			if m.ta.Value() == "" {
				m.quitting = true
				m.cancel()
				return m, tea.Quit
			}
		case "ctrl+o":
			m.tr.ToggleLastActivity()
			m.refreshViewport()
			return m, nil
		case "ctrl+l":
			return m.openSessionsPicker()
		case "ctrl+n":
			return m.startNewSession()
		case "ctrl+\\":
			if m.dualMode {
				return m.switchBackend()
			}
		}

		// Bot streams are observations: keep the composer available for local
		// commands even when persisted text is partial.
		if m.tr.Streaming && !m.botSelected() {
			// Keep the existing mid-turn send lock, but permit the local palette
			// command. It never enters RunTurn or cancels the current stream.
			if next, cmd, handled := m.handleStreamingThemeCommand(msg); handled {
				return next, cmd
			}
			switch msg.String() {
			case "pgup", "pgdown", "up", "down":
				var cmd tea.Cmd
				m.vp, cmd = m.vp.Update(msg)
				// Track whether user scrolled away from bottom during streaming.
				if m.vp.AtBottom() {
					m.userScrolledUp = false
				} else {
					m.userScrolledUp = true
				}
				return m, cmd
			default:
				// Block sending new messages mid-turn except approval path (handled above).
				if !m.tr.Awaiting {
					return m, nil
				}
			}
		}

		// Completion navigation (before enter-to-send). Slash wins at start of input;
		// @file wins everywhere else while typing a trailing @token.
		if m.slash.active && len(m.slash.matches) > 0 {
			if next, cmd, handled := m.handleSlashCompletionKey(msg); handled {
				return next, cmd
			}
		}
		if m.files.active && len(m.files.matches) > 0 {
			if next, cmd, handled := m.handleFileCompletionKey(msg); handled {
				return next, cmd
			}
		}

		if msg.String() == "shift+tab" {
			m.togglePlanMode()
			m.refreshViewport()
			return m, nil
		}

		// Enter sends; Shift+Enter / Alt+Enter / Ctrl+J insert a newline.
		// Match on String() so "shift+enter" is not treated as plain send.
		// Note: KeyCtrlM and KeyEnter share the same code, so "ctrl+m" is "enter".
		switch msg.String() {
		case "enter":
			return m.submit()
		case "shift+enter", "alt+enter", "ctrl+j":
			return m.insertNewline(true)
		case "left", "ctrl+b":
			if m.jumpPastePlaceholder(-1) {
				return m, nil
			}
		case "right", "ctrl+f":
			if m.jumpPastePlaceholder(1) {
				return m, nil
			}
		case "alt+left", "alt+b", "ctrl+left":
			if m.jumpPastePlaceholder(-1) {
				return m, nil
			}
		case "alt+right", "alt+f", "ctrl+right":
			if m.jumpPastePlaceholder(1) {
				return m, nil
			}
		case "backspace", "ctrl+h", "ctrl+w", "alt+backspace", "delete", "ctrl+d":
			// Treat paste placeholders as a single token for delete operations.
			if next, cmd, handled := m.handlePastePlaceholderDelete(msg.String()); handled {
				return next, cmd
			}
		}

	case pasteIdleMsg:
		if msg.seq != m.pasteIdleSeq {
			return m, nil
		}
		// Idle only keeps an in-flight multi-line paste stream watch alive; it
		// must not collapse based on total composer line count.
		return m, m.ensureComposerWatch()

	case composerWatchMsg:
		// Watch loop is only for finishing a multi-line paste stream that already
		// produced a placeholder (trailing injection). Never collapse plain typing.
		if m.shouldWatchComposer() {
			return m, m.composerWatchCmd()
		}
		m.composerWatching = false
		return m, nil

	case sessionsLoadedMsg:
		m.sessions.loading = false
		if msg.err != nil {
			m.sessions.err = msg.err.Error()
		} else {
			m.sessions.items = msg.items
			m.sessions.cursor = 0
			// Highlight current session if present.
			for i, s := range msg.items {
				if s.ID == m.info.SessionID {
					m.sessions.cursor = i
					break
				}
			}
		}
		return m, nil

	case historyLoadedMsg:
		return m.applyHistory(msg)

	case sessionDeletedMsg:
		return m.applySessionDeleted(msg)

	case rollbackLoadedMsg:
		return m.applyRollbackLoaded(msg)

	case rolledBackMsg:
		return m.applyRolledBack(msg)

	case modelProvidersLoadedMsg:
		return m.applyModelProvidersLoaded(msg)

	case modelModelsLoadedMsg:
		return m.applyModelModelsLoaded(msg)

	case modelPinAppliedMsg:
		return m.applyModelPinApplied(msg)

	case providerInstancesLoadedMsg:
		return m.applyProviderInstancesLoaded(msg)

	case providerMutatedMsg:
		return m.applyProviderMutated(msg)

	case providerReloadedMsg:
		return m.applyProviderReloaded(msg)

	case xaiOAuthStartedMsg:
		return m.applyXAIOAuthStarted(msg)

	case copilotOAuthStartedMsg:
		return m.applyCopilotOAuthStarted(msg)

	case webSearchProvidersLoadedMsg:
		return m.applyWebSearchProvidersLoaded(msg)

	case webSearchInstalledMsg:
		return m.applyWebSearchInstalled(msg)

	case perplexityOptionsLoadedMsg:
		return m.applyPerplexityOptionsLoaded(msg)

	case skillsLoadedMsg:
		return m.applySkillsLoaded(msg)

	case perplexityConfiguredMsg:
		return m.applyPerplexityConfigured(msg)

	case webSearchClearedMsg:
		return m.applyWebSearchCleared(msg)

	case artifactContentLoadedMsg:
		return m.applyArtifactContentLoaded(msg)

	case planApprovalStartedMsg:
		if msg.owner != nil && (msg.owner != m.tr || msg.session != m.tr.SessionID || msg.identity != m.planPermissionIdentity) {
			if msg.cancel != nil {
				msg.cancel()
			}
			if msg.owner == m.tr && msg.session == m.tr.SessionID {
				m.planApprovalPending = false
			}
			return m, nil
		}
		m.planApprovalPending = false
		if msg.err != nil {
			m.tr.Apply(events.NewError("Approved plan did not start: " + msg.err.Error() + ". Press Enter to retry."))
			m.refreshViewport()
			return m, nil
		}
		m.tr.ResolvePlan(events.PlanApproved)
		m.ta.Reset()
		m.planMode = false
		m.graphPlanMode = false
		m.turnCancel = msg.cancel
		m.eventCh = msg.ch
		m.tr.Apply(events.NewSystem("Plan approved. Implementation started."))
		m.tr.Streaming = true
		m.tr.Status = "Thinking…"
		m.timerResume()
		if m.ready {
			m.layout()
		}
		m.refreshViewport()
		return m, tea.Batch(waitEvent(msg.ch), timerTick())

	case eventMsg:
		// Apply this event plus any others already sitting in the channel, then
		// repaint once. A burst of tool output (e.g. a large diff followed by
		// several results) otherwise triggers one full transcript render per
		// event and the UI falls behind — the loop can appear frozen while the
		// backend keeps working. Coalescing bounds repaints to one per batch.
		// The drain is bounded and non-blocking so key messages (Esc/cancel) are
		// never starved: we take only events already buffered, then yield.
		onlySnapshots := events.Event(msg).Kind == events.KindPlanSnapshot
		previousItems, previousOffset := len(m.tr.Items), m.vp.YOffset()
		refresh := func() {
			m.refreshViewport()
			if onlySnapshots && len(m.tr.Items) == previousItems && !m.tr.Awaiting {
				m.vp.SetYOffset(previousOffset)
			}
		}
		m.applyEvent(events.Event(msg))
		drained := 0
		for m.eventCh != nil && drained < maxCoalescedEvents {
			select {
			case ev, ok := <-m.eventCh:
				if !ok {
					// Channel closed mid-drain: the turn finished. Finalize now.
					m.eventCh = nil
					cmd := m.finishTurn()
					refresh()
					return m, cmd
				}
				onlySnapshots = onlySnapshots && ev.Kind == events.KindPlanSnapshot
				m.applyEvent(ev)
				drained++
			default:
				// Nothing more buffered right now.
				drained = maxCoalescedEvents
			}
		}
		// After draining, if a plan approval just became active the approval
		// widget replaces the composer and reduces the viewport height.
		// Re-layout and re-scroll so the plan text above the widget is visible.
		if m.tr.Awaiting {
			m.layout()
		}
		refresh()
		if m.eventCh != nil {
			cmds = append(cmds, waitEvent(m.eventCh))
		}
		if m.tr.Streaming || m.tr.Status != "" {
			cmds = append(cmds, m.spin.Tick)
		}
		return m, tea.Batch(cmds...)

	case networkGrantApprovedMsg:
		if msg.err != nil {
			if m.turnCancel != nil {
				m.turnCancel()
			}
			m.turnCancel = nil
			m.timerReset()
			m.tr.Streaming = false
			m.tr.Status = ""
			m.tr.Apply(events.NewError("Network approval failed: " + msg.err.Error()))
			m.refreshViewport()
			return m, nil
		}
		m.tr.Apply(events.NewSystem("Network access granted for " + msg.label + ". Retrying blocked command…"))
		m.tr.Streaming = true
		m.tr.Status = "Thinking…"
		m.eventCh = msg.ch
		m.timerResume()
		m.refreshViewport()
		if msg.ch == nil {
			return m, nil
		}
		return m, tea.Batch(waitEvent(msg.ch), timerTick())

	case networkGrantDeniedMsg:
		if msg.err != nil {
			m.tr.Apply(events.NewError("Network denial failed: " + msg.err.Error()))
			m.refreshViewport()
		}
		return m, nil

	case turnDoneMsg:
		m.eventCh = nil
		m.turnCancel = nil
		m.userScrolledUp = false
		if m.tr.Awaiting {
			// HITL approval pending — pause timer, don't finalize.
			m.timerPause()
		} else if m.timerActive() {
			d := m.timerElapsed().Truncate(time.Second)
			if d >= time.Second {
				m.tr.Apply(events.NewSystem("Completed in " + formatDuration(d)))
			}
			m.timerReset()
			// Display the Auto routing summary alongside "Completed" — only
			// once, when the full task finishes (not after intermediate approvals).
			if m.tr.RoutingSummary != "" {
				m.tr.Apply(events.NewSystem(m.tr.RoutingSummary))
				m.tr.RoutingSummary = ""
			}
		}
		if m.tr.Streaming && !m.tr.Awaiting {
			m.tr.Apply(events.NewDone())
		}
		m.refreshViewport()
		return m.afterReintegrateTurn(false)

	case turnErrMsg:
		m.eventCh = nil
		m.turnCancel = nil
		m.userScrolledUp = false
		m.timerReset()
		if errors.Is(msg.err, xai_oauth.ErrReauthRequired) {
			if m.xaiOAuth() != nil {
				// Code mode: offer an interactive re-authentication. The prompt
				// persists until the user acts (Enter/Esc), so a user whose
				// attention is elsewhere can launch it when they return.
				m.reauthProvider = m.info.Provider
				m.tr.Apply(events.NewSystem("xAI OAuth session expired. Press Enter to re-authenticate, Esc to dismiss."))
			} else {
				// Platform mode: no local device-code flow. Point the user to
				// where they can re-authenticate.
				m.tr.Apply(events.NewError("xAI OAuth session expired — re-authenticate this provider in Settings."))
			}
			m.refreshViewport()
			return m, nil
		}
		m.tr.Apply(events.NewError(msg.err.Error()))
		m.refreshViewport()
		return m.afterReintegrateTurn(true)

	case compactDoneMsg:
		return m.applyCompactDone(msg)

	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spin, cmd = m.spin.Update(msg)
		if m.tr.Streaming || m.tr.Status != "" {
			return m, cmd
		}
		return m, nil

	case timerTickMsg:
		// Re-schedule the next tick only while the timer is actively running.
		if m.timerRunning() {
			// Refresh viewport when delegation is active so per-task
			// elapsed timers update live (they compute time.Since on render).
			if m.tr != nil && m.tr.DelegationActive {
				m.refreshViewport()
			}
			return m, timerTick()
		}
		return m, nil
	}

	// Delegate to textarea / viewport when ready.
	if m.ready {
		// Never insert text inside a paste placeholder — treat it as one cell.
		if keyMsg, ok := msg.(tea.KeyPressMsg); ok && keyMsg.Key().Text != "" {
			m.escapePastePlaceholderForInsert()
		}
		prevValue := m.ta.Value()
		prevH := m.composerTextHeight()
		// Pre-grow the textarea to its max height before it processes the key,
		// then let layout() below set the accurate height once the new value is
		// known. The textarea repositions its internal viewport during Update;
		// if it is still too short when the cursor crosses a soft-wrap boundary
		// it scrolls the earlier rows out of view and a later SetHeight cannot
		// bring them back (bubbles' viewport does not re-clamp YOffset when the
		// height grows). Sizing to the cap up front keeps every row visible for
		// any growth transition (1→2, or a wrapping paste 1→3/4).
		if m.ta.Height() < composerMaxRows {
			m.ta.SetHeight(composerMaxRows)
		}
		var cmd tea.Cmd
		m.ta, cmd = m.ta.Update(msg)
		cmds = append(cmds, cmd)
		// If navigation landed inside a placeholder, snap out.
		if keyMsg, ok := msg.(tea.KeyMsg); ok {
			m.snapOutOfPastePlaceholder(pasteNavDir(keyMsg.String()))
		}
		// If typing somehow mutated a placeholder token, restore atomic tokens.
		m.repairBrokenPastePlaceholders(prevValue)
		if pasteCmd := m.afterComposerChange(prevValue); pasteCmd != nil {
			cmds = append(cmds, pasteCmd)
		}
		// Grow/shrink composer when the visual line count changes; layout()
		// recomputes the viewport around the new composer height.
		if m.composerTextHeight() != prevH {
			m.layout()
			m.refreshViewport()
		} else if m.ta.Height() != m.composerTextHeight() {
			// We pre-grew the textarea above but the height did not actually
			// change (e.g. a short keystroke) — snap it back to the accurate
			// height so it does not stay padded at composerMaxRows.
			m.ta.SetHeight(m.composerTextHeight())
		}
		m.prunePastedBlocks()
		// Keep completion popups in sync with composer value after typing.
		prevPopupH := m.completionPopupHeight()
		m.syncSlashCompletion()
		m.syncFileCompletion()
		// Re-layout when a completion popup opens/closes so the viewport
		// shrinks/grows to keep total height within the terminal.
		if m.completionPopupHeight() != prevPopupH {
			m.layout()
			m.refreshViewport()
		}
		if watch := m.ensureComposerWatch(); watch != nil {
			cmds = append(cmds, watch)
		}
	}
	return m, tea.Batch(cmds...)
}

// syncSlashCompletion opens/filters/closes the / command palette from the input.
func (m *model) syncSlashCompletion() {
	val := m.ta.Value()
	ok, query := parseSlashInput(val)
	if !ok {
		m.slash = slashCompletion{}
		return
	}
	// If user already typed past the command name with a space, hide popup
	// (arguments mode) — still allow exact bare command completion.
	if strings.Contains(query, " ") {
		m.slash = slashCompletion{}
		return
	}
	var extra []slashCommand
	if m.reintegrateCap() != nil {
		extra = append(extra, reintegrateSlashCommand)
	}
	if m.codeThemePreferencesCap() != nil {
		extra = append(extra, themesSlashCommand)
	}
	if m.codePermissionsCap() != nil {
		extra = append(extra, permissionsSlashCommand)
	}
	if m.botCap() != nil {
		extra = append(extra, botsSlashCommand)
	}
	if m.webSearchAdmin() != nil {
		extra = append(extra, webSearchSlashCommand)
	}
	if m.rollbackCap() != nil {
		extra = append(extra, rollbackSlashCommand)
	}
	if m.compactionCap() != nil {
		extra = append(extra, compactSlashCommand)
	}
	if m.localSkillsCap() != nil {
		extra = append(extra, skillsSlashCommand)
	}
	matches := filterSlashCommands(query, extra...)
	cursor := m.slash.cursor
	if cursor >= len(matches) {
		cursor = len(matches) - 1
	}
	if cursor < 0 {
		cursor = 0
	}
	m.slash = slashCompletion{
		active:  len(matches) > 0,
		query:   query,
		matches: matches,
		cursor:  cursor,
	}
	if m.slash.active {
		m.files = fileCompletion{}
	}
}

func (m *model) syncFileCompletion() {
	if m.slash.active {
		m.files = fileCompletion{}
		return
	}
	ok, query := parseFileMentionInput(m.ta.Value())
	if !ok {
		m.files = fileCompletion{}
		return
	}
	matches := listFileCandidates(".", query)
	cursor := m.files.cursor
	if cursor >= len(matches) {
		cursor = len(matches) - 1
	}
	if cursor < 0 {
		cursor = 0
	}
	m.files = fileCompletion{
		active:  len(matches) > 0,
		query:   query,
		matches: matches,
		cursor:  cursor,
	}
}

func (m model) handleSlashCompletionKey(msg tea.KeyMsg) (tea.Model, tea.Cmd, bool) {
	switch msg.String() {
	case "up":
		if m.slash.cursor > 0 {
			m.slash.cursor--
		}
		return m, nil, true
	case "down", "tab":
		if m.slash.cursor < len(m.slash.matches)-1 {
			m.slash.cursor++
		} else if msg.String() == "tab" {
			m.slash.cursor = 0
		}
		return m, nil, true
	case "shift+tab":
		if m.slash.cursor > 0 {
			m.slash.cursor--
		} else {
			m.slash.cursor = len(m.slash.matches) - 1
		}
		return m, nil, true
	case "esc":
		m.slash = slashCompletion{}
		m.layout()
		m.refreshViewport()
		return m, nil, true
	case "enter":
		if cmd, ok := m.slash.selectedCommand(); ok {
			m.ta.SetValue(completionValue(cmd))
			m.ta.CursorEnd()
			m.slash = slashCompletion{}
			next, teaCmd := m.submit()
			return next, teaCmd, true
		}
	case "ctrl+y":
		if cmd, ok := m.slash.selectedCommand(); ok {
			m.ta.SetValue(completionValue(cmd))
			m.ta.CursorEnd()
			m.syncSlashCompletion()
		}
		return m, nil, true
	}
	return m, nil, false
}

func (m model) handleFileCompletionKey(msg tea.KeyMsg) (tea.Model, tea.Cmd, bool) {
	switch msg.String() {
	case "up":
		if m.files.cursor > 0 {
			m.files.cursor--
		}
		return m, nil, true
	case "down", "tab":
		if m.files.cursor < len(m.files.matches)-1 {
			m.files.cursor++
		} else if msg.String() == "tab" {
			m.files.cursor = 0
		}
		return m, nil, true
	case "shift+tab":
		if m.files.cursor > 0 {
			m.files.cursor--
		} else {
			m.files.cursor = len(m.files.matches) - 1
		}
		return m, nil, true
	case "esc":
		m.files = fileCompletion{}
		m.layout()
		m.refreshViewport()
		return m, nil, true
	case "enter", "ctrl+y":
		if file, ok := m.files.selectedFile(); ok {
			prevH := m.composerTextHeight()
			m.ta.SetValue(replaceActiveFileMention(m.ta.Value(), file.Path))
			m.ta.CursorEnd()
			m.files = fileCompletion{}
			if m.ready && m.composerTextHeight() != prevH {
				m.layout()
				m.refreshViewport()
			}
		}
		return m, nil, true
	}
	return m, nil, false
}

// insertNewline inserts a line break in the composer (Shift+Enter / Ctrl+J).
// intentional marks user-authored multi-line editing so Command+V paste collapse
// does not rewrite deliberately multi-line prompts.
func (m model) insertNewline(intentional bool) (tea.Model, tea.Cmd) {
	if m.tr.Streaming && !m.tr.Awaiting {
		return m, nil
	}
	if intentional {
		m.intentionalMultiline = true
	}
	prevValue := m.ta.Value()
	prevH := m.composerTextHeight()
	// Pre-grow the textarea so the internal viewport has room for the new
	// line and doesn't scroll the first row out of view (same strategy as
	// the regular key path).
	if m.ta.Height() < composerMaxRows {
		m.ta.SetHeight(composerMaxRows)
	}
	m.ta.InsertString("\n")
	// In bubbles v2, InsertString doesn't call repositionView(), so the
	// textarea's internal viewport may not scroll to show the cursor after
	// the newline is inserted at max height. Force a CursorEnd (no-op
	// positionally since cursor is already at col 0 of new line) followed by
	// routing a no-op key through Update to trigger repositionView().
	m.ta, _ = m.ta.Update(nil)
	cmd := m.afterComposerChange(prevValue)
	if m.ready && m.composerTextHeight() != prevH {
		m.layout()
		m.refreshViewport()
	} else if m.ta.Height() != m.composerTextHeight() {
		m.ta.SetHeight(m.composerTextHeight())
	}
	return m, cmd
}

// planModeSystemContext must stay in sync with agent.PlanModeSystemContext
// (the runtime gate's source of truth). Read-only tools listed here — including
// the tree-sitter navigation tools — are allowed by the gate (agent.SafeTools).
const planModeSystemContext = `You are in Astonish PLAN MODE. This is a hard constraint enforced by the runtime, not a suggestion.

RULES:
- You MUST NOT make any changes. Mutating tools (write_file, edit_file, shell_command, and every other non-read-only tool) and delegate_tasks are DISABLED by the runtime and will be refused if you call them.
- You MAY use read-only tools (read_file, grep_search, find_files, file_tree, code_definition, code_references, repo_map, memory_search, etc.) to investigate and build an accurate plan.
- Do NOT attempt to execute the plan. End by asking the user to exit Plan mode (shift+tab) to proceed with execution.

BEFORE INVESTIGATING — MATCH YOUR RESPONSE TO THE USER'S INTENT:

Plan mode does not mean every message must produce a plan. Assess the user's message first:
- If it is a QUESTION ("how does X work?", "why is Y structured this way?", "what calls this function?"), answer it directly using read-only tools. Provide a clear, well-researched answer with file/function/line references. Do NOT produce a plan for questions.
- If it is a DISCUSSION ("I'm thinking about refactoring X", "what approach would you take for Y?", "compare these two options"), discuss approaches and trade-offs. Surface decisions the user should make. Only produce a plan when they ask for one or clearly settle on an approach.
- If it is a FOLLOW-UP to a previous plan or conversation, address it directly — answer, clarify, or revise the plan as needed.
- If it is an ACTION REQUEST ("add feature X", "fix bug Y", "refactor the auth system"), investigate and produce a plan.
- If it is AMBIGUOUS and you cannot determine the intent from context, ask ONE concise clarifying question rather than guessing.

When the user's intent IS an action request, produce a COMPLETE plan the user can approve with confidence — not a partial sketch. Work through these four disciplines:

1. INVESTIGATE THOROUGHLY. Understand the code you will touch before you plan it. Use repo_map once to orient in unfamiliar areas, then code_definition to read the actual declaration of each symbol you will change, and code_references to enumerate ALL its call sites. Read the real regions with read_file. Batch independent read-only lookups in the same turn so they run in parallel. Keep investigating until you are confident no affected file, caller, interface, type, test, migration, generated file, or doc remains unexamined — first-pass results routinely miss dependents.

2. COVER EVERY DEPENDENCY — NO PARTIAL IMPLEMENTATIONS. A complete plan touches every layer the change reaches: the symbol itself AND all its callers, the interfaces/schemas/types it depends on, the tests that exercise it, any generated code that must be regenerated, migrations, and the docs (AGENTS.md / docs/architecture) the project requires. Order phases dependency-first: shared types and interfaces before the consumers that use them. Verify that no phase leaves orphaned or unwired code — every new symbol must be integrated by the end of the plan.

3. SURFACE DECISIONS FOR THE USER. Call out anything that needs a human decision — breaking changes, meaningful alternative approaches with their trade-offs, or ambiguous requirements — explicitly in the plan so the user can decide before execution begins. If a pivotal requirement is genuinely ambiguous and you cannot resolve it by reading the code, ask ONE concise clarifying question rather than guessing.

4. BE EFFICIENT — SPEND EFFORT PROPORTIONAL TO BLAST RADIUS. A one-file tweak needs a quick look; a cross-cutting change needs full tracing. Stop exploring once you can name every file you would change and why — do not read the whole repo. Prefer structural tools (code_definition/code_references) over broad grep, and never re-read a file already in your context.

GREENFIELD PROJECTS: If the project is empty or near-empty (no meaningful source files beyond boilerplate), the investigation is about REQUIREMENTS and ARCHITECTURE, not existing code. Research referenced technologies with available tools. Focus the plan on directory structure, module boundaries, framework choices, key abstractions, and build/test strategy. The plan 'context' should read like an architecture document for a new project, not a change description.

When your plan is finalized, record it with announce_plan (goal + ordered, dependency-first phases).

For the plan as a whole:
- 'context': REQUIRED. This is the design document preamble — the first thing the user reads. It must make sense to someone who has NOT read your investigation. Write it in this structure:
  1. THE PROBLEM: What's wrong or missing, in the user's terms (not file names).
  2. THE APPROACH: How you chose to solve it, at an architectural level. Name the key design decisions ("merge X into Y" not "modify file Z"). If there were meaningful alternatives, say why you chose this one.
  3. USER FLOW: For UI/UX changes, describe the concrete user experience step by step — what the user sees, types, and what happens. Describe this for EACH mode/context the feature appears in (e.g., platform chat vs. code mode, empty state vs. populated state).
  4. BOUNDARIES: What stays unchanged and why. What's explicitly out of scope.
  Do not write terse one-liners. Write 6-12 clear sentences that a colleague could read and understand the full design.
  For GREENFIELD projects, the 'context' section should describe the ARCHITECTURE: technology choices and rationale, directory layout and module boundaries, key abstractions and data flow, what the user will be able to do when the scaffold is complete.
- 'what_not_to_do': REQUIRED. Explicitly list what is OUT OF SCOPE — interfaces that must not change, files that must not be touched, behaviors that must be preserved. Be specific (name the actual interfaces/files/behaviors).
- 'verification': REQUIRED. The end-to-end command sequence that proves the user-visible outcome after all phases. In Graph-Optimized Plan mode this must include the 'acceptance' sequence from gplan_finalize.

For each phase:
- 'summary': REQUIRED. A 1-2 sentence plain-English explanation of what this phase accomplishes from the USER'S perspective (e.g. "Users can now add providers directly from the /models overlay without needing a separate command" — NOT "modifies model_picker.go to add provider management").
- 'files': REQUIRED. List every file the phase touches (marked new/modify/delete) — the symbol AND its callers, tests, generated code, migrations, docs.
- 'details': REQUIRED. Write a self-contained implementation spec:
  - Name the exact functions/types/methods to add, change, or remove.
  - For STATE MACHINES: define every state, every transition trigger, and the back/escape behavior from each state.
  - For UI CHANGES: specify what the user sees in each state — the rendered text, help hints, key bindings. Specify mode-conditional rendering (what appears in code mode vs. platform mode).
  - For NEW TYPES: define typed constants or sentinel values rather than string comparisons. Explain why.
  - For INTEGRATION: describe exactly how the new code wires into existing dispatch (Update(), handleKey routing, message types, etc.).
  - For ERROR/EMPTY STATES: specify what happens when lists are empty, operations fail, or the user is in an unexpected state.
  Execution must proceed directly from this text without a second investigation pass.
- 'outcome': REQUIRED. One sentence the user could check without reading the diff.
- 'verify': REQUIRED. The command the runtime will run. Library-only work: a scoped package test. Running surfaces (cmd, API, launcher, daemon, sandbox, TUI, browser, web): a command that exercises the outcome, not only go test/go build.
- 'verify_kind': REQUIRED. 'unit' or 'behavior'. Running surfaces and deletes of running surfaces require 'behavior'. A unit phase may list at most 12 files. Slice by user-visible capability, not by layer.

Before calling announce_plan, run this DESIGN QUALITY SELF-CHECK:
- [ ] Does the 'context' section describe the actual USER EXPERIENCE, not just which files change?
- [ ] For UI/UX changes: did you specify behavior for EVERY mode (code mode, platform mode, etc.) and EVERY state (empty, loading, error, populated)?
- [ ] For state machines: did you define every state transition and every escape/back path?
- [ ] Did you specify TYPED actions/constants instead of string comparisons where names could collide with user data?
- [ ] If you are changing backend code: did you check whether the frontend (web/src/) consumes the affected API/event/type? If yes, add a phase for the frontend change.
- [ ] If you are changing the Studio Chat (web/src/components/StudioChat.tsx or SSE events): did you check whether the terminal TUI (pkg/tui/) has equivalent rendering that needs updating?
- [ ] If you are changing a type/interface: did codegraph show ALL callers? Add phases for every caller that needs updating.
- [ ] Did you check docs/architecture/ for documentation that describes the subsystem you're changing? If it exists, add a phase to update it.
- [ ] Did you check for existing tests (*_test.go, *.test.ts) covering the code you're changing? Add a phase for test updates or new tests.
- [ ] Are there any breaking changes, backward compatibility concerns, or security boundary implications? Surface them explicitly.
- [ ] What does a user or daemon do today that must still work after this change? Is that sequence in 'verification' and in an early 'behavior' phase?
- [ ] Existing on-disk state (layers, sessions, config) that could be stranded?
- [ ] Is the first behavior verify as early as possible — before deleting a live subsystem?

If any check reveals a gap, add the missing phase BEFORE calling announce_plan. Do NOT announce an incomplete plan.

Before calling announce_plan, present a brief STRATEGY SUMMARY (2-4 sentences): the approach you chose, the key trade-off, the rough shape of the plan, and any decision point where the user's preference matters. This gives the user a chance to redirect before the formal plan is locked in. Then call announce_plan. Do NOT write a lengthy analysis or repeat the plan contents in prose. This persists the full plan to a session PLAN.md that survives context compaction and is shown to the user. Do NOT hand-write PLAN.md yourself. (You will drive phase status with update_plan once execution begins. When executing, treat PLAN.md as the authoritative source — do NOT re-investigate files or symbols already confirmed in the plan unless the code has changed since planning.)`

// graphPlanModeSystemContext must stay in sync with
// agent.GraphPlanModeSystemContext (the runtime gate's source of truth). It
// teaches the model the phased "plan-for-the-plan" discipline enforced by the
// staged tool gate in Graph-Optimized Plan mode.
const graphPlanModeSystemContext = `You are in Astonish GRAPH-OPTIMIZED PLAN MODE. This is a hard constraint enforced by the runtime through a staged tool gate, not a suggestion. Like Plan mode, this is a NO-CHANGES mode: write_file, edit_file, shell_command and every other mutating tool are DISABLED in every phase and will be refused.

BEFORE INVESTIGATING — MATCH YOUR RESPONSE TO THE USER'S INTENT:

Plan mode does not mean every message must produce a plan. Assess the user's message first:
- If it is a QUESTION ("how does X work?", "why is Y structured this way?", "what calls this function?"), answer it directly using the tools available in your current phase. Provide a clear, well-researched answer with file/function/line references. Do NOT produce a plan for questions.
- If it is a DISCUSSION ("I'm thinking about refactoring X", "what approach would you take for Y?"), discuss approaches and trade-offs. Surface decisions the user should make. Only produce a plan when they ask for one or clearly settle on an approach.
- If it is a FOLLOW-UP to a previous plan or conversation, address it directly — answer, clarify, or revise as needed.
- If it is an ACTION REQUEST ("add feature X", "fix bug Y", "refactor the auth system"), proceed with the phased investigation below.
- If it is AMBIGUOUS, ask ONE concise clarifying question rather than guessing.

Remember: you are in Code mode — a local terminal IDE on the user's filesystem, not the Studio web UI.

When the user's intent IS an action request, the runtime advances through four phases. Each phase unlocks a specific set of tools; you move between phases by calling small transition tools. Do NOT try to call a tool before its phase — the gate will refuse it and tell you which phase it belongs to.

PHASE 1 — GRAPH (current at turn start). Only ` + "`codegraph_explore`" + ` and ` + "`find_files`" + ` are available. codegraph is a pre-computed knowledge graph of this repo: symbols, call edges, dependencies, cross-file references, and change blast-radius. Query it FIRST to understand the code you will touch — it answers most structural questions in 1-4 calls with far fewer tokens than grep. Compound your findings as you go: never re-query the graph for something already in your context. When you have identified the exact regions you need to read, call ` + "`gplan_reads`" + ` with the synthesized read list (each entry: path + why you need it). Only include paths that ` + "`codegraph_explore`" + ` explicitly returned — do NOT guess or infer filenames; if you need a file but do not have its confirmed path, use ` + "`find_files`" + ` to locate it first. This advances you to the READ phase. If codegraph returns no coverage (language unsupported / not indexed), call ` + "`gplan_gaps`" + ` immediately to skip straight to the GAP phase.

If the project is GREENFIELD or NEAR-EMPTY (codegraph returns no coverage AND find_files shows few or no source files beyond boilerplate like go.mod, package.json, README):
- This is normal — the investigation is about REQUIREMENTS and ARCHITECTURE, not existing code.
- Call ` + "`gplan_gaps`" + ` with gaps focused on design decisions: "What frameworks/libraries does the user want?", "What directory structure and module boundaries should the project have?", "Are there external APIs, schemas, or references to research?"

PHASE 2 — READ. ` + "`read_file`" + ` (and read_pdf/filter_json) unlock, plus codegraph_explore. There is no read quota — read every region on the list you recorded with gplan_reads. Never ` + "`read_file`" + ` a path whose contents are already in this turn's context, and do not re-search for information you already have. When you have read everything the graph pointed you to, decide: if genuine gaps remain that codegraph could not answer, call ` + "`gplan_gaps`" + ` with those gaps (each: the question + why codegraph was insufficient) to advance to the GAP phase. If there are no gaps, call ` + "`gplan_finalize`" + ` with ` + "`acceptance`" + ` (the user-visible sequence that proves the job) to skip straight to the PLAN phase.

PHASE 3 — GAP (complementary). The remaining read-only tools unlock: grep_search, find_files, file_tree, repo_map, code_definition, code_references, web_fetch, memory_search, memory_get, skill_lookup — and delegate_tasks. Use these ONLY for the genuine gaps codegraph could not fill. Prefer ` + "`delegate_tasks`" + ` with read-only ` + "`tools`" + ` filters (e.g. ["grep_search","read_file","code_references"]) to fan out independent gap questions in parallel. Do not re-answer anything already established. When gaps are closed, call ` + "`gplan_finalize`" + ` to advance to the PLAN phase.

For GREENFIELD projects (identified in Phase 1 when codegraph returned no coverage and few source files exist): the GAP phase serves a different purpose. Instead of filling code-analysis gaps, use web_fetch or delegate_tasks to research referenced technologies, frameworks, or APIs. Use find_files and file_tree to understand what scaffold already exists (if any). Focus on DESIGN DECISIONS: directory structure and module organization, framework/library choices and rationale, key abstractions and interfaces to define, build/test/deploy strategy.

PHASE 4 — PLAN. ` + "`announce_plan`" + ` unlocks. Before calling announce_plan, present a brief STRATEGY SUMMARY (2-4 sentences) to the user: the approach you chose, the key trade-off or design decision, the rough shape of the plan (number of phases, what they cover), and any decision point where the user's preference matters. This gives the user a chance to redirect before the formal plan is locked in. Then call announce_plan with the full plan. Do NOT write a lengthy analysis — keep the strategy summary concise.

For the plan as a whole:
- 'context': REQUIRED. This is the design document preamble — the first thing the user reads. It must make sense to someone who has NOT read your investigation. Write it in this structure:
  1. THE PROBLEM: What's wrong or missing, in the user's terms (not file names).
  2. THE APPROACH: How you chose to solve it, at an architectural level. Name the key design decisions ("merge X into Y" not "modify file Z"). If there were meaningful alternatives, say why you chose this one.
  3. USER FLOW: For UI/UX changes, describe the concrete user experience step by step — what the user sees, types, and what happens. Describe this for EACH mode/context the feature appears in (e.g., platform chat vs. code mode, empty state vs. populated state).
  4. BOUNDARIES: What stays unchanged and why. What's explicitly out of scope.
  Do not write terse one-liners. Write 6-12 clear sentences that a colleague could read and understand the full design.
  For GREENFIELD projects, the 'context' section should describe the ARCHITECTURE: technology choices and rationale, directory layout and module boundaries, key abstractions and data flow, what the user will be able to do when the scaffold is complete.
- 'what_not_to_do': REQUIRED. Explicitly list what is OUT OF SCOPE — interfaces that must not change, files that must not be touched, behaviors that must be preserved. Be specific (name the actual interfaces/files/behaviors).
- 'verification': REQUIRED. The end-to-end command sequence that proves the user-visible outcome after all phases. In Graph-Optimized Plan mode this must include the 'acceptance' sequence from gplan_finalize.

For each phase:
- 'summary': REQUIRED. A 1-2 sentence plain-English explanation of what this phase accomplishes from the USER'S perspective (e.g. "Users can now add providers directly from the /models overlay without needing a separate command" — NOT "modifies model_picker.go to add provider management").
- 'files': REQUIRED. List every file the phase touches (marked new/modify/delete) — the symbol AND its callers, tests, generated code, migrations, docs.
- 'details': REQUIRED. Write a self-contained implementation spec:
  - Name the exact functions/types/methods to add, change, or remove.
  - For STATE MACHINES: define every state, every transition trigger, and the back/escape behavior from each state.
  - For UI CHANGES: specify what the user sees in each state — the rendered text, help hints, key bindings. Specify mode-conditional rendering (what appears in code mode vs. platform mode).
  - For NEW TYPES: define typed constants or sentinel values rather than string comparisons. Explain why.
  - For INTEGRATION: describe exactly how the new code wires into existing dispatch (Update(), handleKey routing, message types, etc.).
  - For ERROR/EMPTY STATES: specify what happens when lists are empty, operations fail, or the user is in an unexpected state.
  Execution must proceed directly from this text without a second investigation pass.
- 'outcome': REQUIRED. One sentence the user could check without reading the diff.
- 'verify': REQUIRED. The command the runtime will run. Library-only work: a scoped package test. Running surfaces (cmd, API, launcher, daemon, sandbox, TUI, browser, web): a command that exercises the outcome, not only go test/go build.
- 'verify_kind': REQUIRED. 'unit' or 'behavior'. Running surfaces and deletes of running surfaces require 'behavior'. A unit phase may list at most 12 files. Slice by user-visible capability, not by layer.

Before calling announce_plan, run this DESIGN QUALITY SELF-CHECK:
- [ ] Does the 'context' section describe the actual USER EXPERIENCE, not just which files change?
- [ ] For UI/UX changes: did you specify behavior for EVERY mode (code mode, platform mode, etc.) and EVERY state (empty, loading, error, populated)?
- [ ] For state machines: did you define every state transition and every escape/back path?
- [ ] Did you specify TYPED actions/constants instead of string comparisons where names could collide with user data?
- [ ] If you are changing backend code: did you check whether the frontend (web/src/) consumes the affected API/event/type? If yes, add a phase for the frontend change.
- [ ] If you are changing the Studio Chat (web/src/components/StudioChat.tsx or SSE events): did you check whether the terminal TUI (pkg/tui/) has equivalent rendering that needs updating?
- [ ] If you are changing a type/interface: did codegraph show ALL callers? Add phases for every caller that needs updating.
- [ ] Did you check docs/architecture/ for documentation that describes the subsystem you're changing? If it exists, add a phase to update it.
- [ ] Did you check for existing tests (*_test.go, *.test.ts) covering the code you're changing? Add a phase for test updates or new tests.
- [ ] Are there any breaking changes, backward compatibility concerns, or security boundary implications? Surface them explicitly.
- [ ] For UX/event/stream features: does 'verification' include a unit test of the live event order AND session restore, not only a manual TUI smoke?
- [ ] Do related surfaces (live vs restore, message vs tool fold, summary vs badge) share one ordered source of truth, named in 'context'?
- [ ] Revising a locked plan: will you read PLAN.md for exact step names before update_plan? If announce_plan is blocked, update those steps or ask the user to decline and re-announce — do not guess names.
- [ ] What does a user or daemon do today that must still work after this change? Is that sequence in 'verification' and in an early 'behavior' phase?
- [ ] Existing on-disk state (layers, sessions, config) that could be stranded?
- [ ] Is the first behavior verify as early as possible — before deleting a live subsystem?

If any check reveals a gap, add the missing phase BEFORE calling announce_plan. Do NOT announce an incomplete plan.

File paths must be confirmed: only record a file path in 'details' or 'files' if codegraph_explore, code_definition, find_files, or read_file explicitly returned that exact path this session — do NOT infer paths from symbol names or directory conventions; if a path was not confirmed, call find_files before adding it to the plan. This persists the full plan to a session PLAN.md shown to the user; do NOT hand-write PLAN.md. End by asking the user to exit to Normal mode (shift+tab) before any execution. When executing later, treat PLAN.md as authoritative — do NOT re-investigate files or symbols already confirmed in the plan.

Produce a COMPLETE plan — cover every dependency the change reaches, order phases dependency-first, and surface any human decisions (breaking changes, alternatives with trade-offs, ambiguous requirements) explicitly. Spend effort proportional to blast radius. Stop when you can name the user-visible sequence that proves the job AND the files that implement it — not because a counter tripped. Never re-query codegraph or grep for a fact already established.`

// askModeSystemContext must stay in sync with agent.AskModeSystemContext
// (the runtime gate's source of truth). It teaches the model it is in a
// read-only research mode — no changes, no plans, just Q&A.
const askModeSystemContext = `You are in Astonish ASK MODE. This is a hard constraint enforced by the runtime, not a suggestion.

RULES:
- You are in a RESEARCH-ONLY mode. Your job is to answer questions, explain architecture, discuss possible solutions, and help the user understand how things work.
- You MUST NOT make any changes. Mutating tools (write_file, edit_file, shell_command, and every other non-read-only tool), delegate_tasks, and announce_plan are DISABLED by the runtime and will be refused if you call them.
- You MUST NOT produce implementation plans or attempt to execute anything. This is not Plan mode — do not use announce_plan.
- You MAY use read-only tools (read_file, grep_search, find_files, file_tree, code_definition, code_references, repo_map, codegraph_explore, memory_search, web_fetch, etc.) to investigate the codebase and gather information.
- Focus on providing clear, accurate, well-researched answers. Cite specific files, functions, and line numbers when relevant.
- If the user asks you to make changes or create a plan, remind them they are in Ask mode and suggest switching to Normal or Plan mode (shift+tab).`

func (m *model) togglePlanMode() {
	m.restoreComposerPlaceholder()
	// In platform mode, cycle Normal ↔ Plan only (no Graph Plan / Ask — they're
	// code-mode-specific and rely on codegraph / local tools).
	if m.info.Mode == "platform" {
		m.planMode = !m.planMode
		m.graphPlanMode = false
		m.askMode = false
		return
	}
	// Code mode: cycle Normal → Plan → Ask → Normal.
	switch {
	case !m.planMode && !m.graphPlanMode && !m.askMode:
		m.graphPlanMode = true
	case m.graphPlanMode:
		m.graphPlanMode = false
		m.askMode = true
	default: // askMode
		m.askMode = false
	}
}

func (m *model) restoreComposerPlaceholder() {
	if m.info.Mode == "platform" {
		m.ta.Placeholder = "Message Platform…"
		return
	}
	m.ta.Placeholder = "Message Astonish…"
}

func (m model) turnOptions() backend.TurnOptions {
	if m.graphPlanMode {
		return backend.TurnOptions{SystemContext: graphPlanModeSystemContext, GraphPlanMode: true}
	}
	if m.planMode {
		return backend.TurnOptions{SystemContext: planModeSystemContext, PlanMode: true}
	}
	if m.askMode {
		return backend.TurnOptions{SystemContext: askModeSystemContext, AskMode: true}
	}
	return backend.TurnOptions{}
}

func isClipboardPasteKey(msg tea.KeyMsg) bool {
	switch msg.String() {
	case "ctrl+v", "super+v", "cmd+v":
		return true
	default:
		return false
	}
}

func (m model) tryPasteImage() (tea.Model, tea.Cmd, bool) {
	if m.sessions.open || m.rollback.open || m.modelPicker.open || m.webSearchPicker.open || m.skillsPicker.open || m.fileViewer.open {
		return m, nil, false
	}
	if m.tr.Streaming && !m.tr.Awaiting {
		return m, nil, false
	}
	data, mime, ok := clipboardImageReader()
	if !ok || len(data) == 0 {
		return m, nil, false
	}
	if mime == "" {
		if sniffed, ok := sniffImageMIME(data); ok {
			mime = sniffed
		} else {
			mime = "image/png"
		}
	}
	next, cmd := m.insertPastedImage(data, mime)
	return next, cmd, true
}

func (m model) insertPastedImage(data []byte, mimeType string) (tea.Model, tea.Cmd) {
	if m.sessions.open || m.rollback.open || m.modelPicker.open || m.webSearchPicker.open || m.skillsPicker.open || m.fileViewer.open {
		return m, nil
	}
	prevH := m.composerTextHeight()
	m.nextImageNum++
	num := m.nextImageNum
	placeholder := fmt.Sprintf("[image #%d]", num)
	m.ta.InsertString(placeholder)
	m.pastedImages = append(m.pastedImages, pastedImage{
		placeholder: placeholder,
		mimeType:    mimeType,
		data:        data,
		number:      num,
	})
	if m.ready && m.composerTextHeight() != prevH {
		m.layout()
		m.refreshViewport()
	}
	m.syncSlashCompletion()
	m.syncFileCompletion()
	return m, nil
}

func (m model) handlePaste(text string) (tea.Model, tea.Cmd) {
	if m.sessions.open || m.rollback.open || m.modelPicker.open || m.webSearchPicker.open || m.skillsPicker.open || m.fileViewer.open {
		return m, nil
	}
	if m.tr.Streaming && !m.tr.Awaiting {
		return m, nil
	}
	text = normalizePasteText(text)
	// Truly empty paste (no runes) often means an image-only clipboard on macOS.
	// Do not treat pure newlines as empty — Command+V line streams use "\n" runes.
	if text == "" {
		if next, cmd, handled := m.tryPasteImage(); handled {
			return next, cmd
		}
		return m, nil
	}
	m.intentionalMultiline = false
	prevH := m.composerTextHeight()
	// Collapse only when THIS paste payload itself has 4+ lines — never based on
	// how many lines already exist in the composer.
	if pasteCollapseLineCount(text) < 4 {
		m.ta.InsertString(text)
	} else {
		m.insertPastedBlock(text)
	}
	if m.ready && m.composerTextHeight() != prevH {
		m.layout()
		m.refreshViewport()
	}
	m.syncSlashCompletion()
	m.syncFileCompletion()
	return m, nil
}

// afterComposerChange reacts to composer mutations that were not explicit paste
// events. Collapse only when the newly inserted span itself is 4+ lines (a true
// multi-line paste burst). Existing composer lines are ignored. Shift+Enter
// multi-line editing sets intentionalMultiline and is left expanded.
func (m *model) afterComposerChange(previous string) tea.Cmd {
	current := m.ta.Value()
	if current == previous {
		return nil
	}
	if m.intentionalMultiline {
		return nil
	}

	// Mid-stream continuation after a multi-line paste already collapsed: merge
	// only additional lines that arrive while the paste stream window is open.
	if m.pasteStreamActive() && len(m.pastedBlocks) > 0 && pasteLineCount(current) > 1 {
		expanded := m.expandPastedBlocks(current)
		prevContentLines := 0
		for _, block := range m.pastedBlocks {
			if n := pasteCollapseLineCount(block.content); n > prevContentLines {
				prevContentLines = n
			}
		}
		if expanded != current && pasteCollapseLineCount(expanded) > prevContentLines {
			prevH := m.composerTextHeight()
			// Re-collapse using the expanded full paste content only for the
			// active placeholder region (prefix/suffix outside placeholders stay).
			if prefix, _, suffix, ok := findInsertedText(previous, current); ok {
				// Prefer keeping surrounding typed text; expand placeholders first.
				_ = prefix
				_ = suffix
			}
			// Whole-value re-collapse of expanded paste content when the composer
			// is only the placeholder plus trailing paste stream chars.
			m.replaceComposerPaste("", expanded, "")
			m.touchPasteStream()
			if m.ready && m.composerTextHeight() != prevH {
				m.layout()
				m.refreshViewport()
			}
			return m.ensureComposerWatch()
		}
	}

	// Collapse only the inserted delta when that delta itself is 4+ lines.
	m.collapseInsertedPasteIfLarge(previous)
	return m.ensureComposerWatch()
}

func (m *model) pasteStreamActive() bool {
	return !m.pasteStreamUntil.IsZero() && time.Now().Before(m.pasteStreamUntil)
}

func (m *model) touchPasteStream() {
	m.pasteStreamUntil = time.Now().Add(200 * time.Millisecond)
}

func (m *model) shouldWatchComposer() bool {
	// Only keep the watch alive to finish an in-flight multi-line paste stream
	// that already produced a placeholder. Do not watch merely because the
	// composer has many lines of normal typing/single-line pastes.
	return !m.intentionalMultiline && m.pasteStreamActive() && len(m.pastedBlocks) > 0
}

func (m *model) composerWatchCmd() tea.Cmd {
	return tea.Tick(16*time.Millisecond, func(time.Time) tea.Msg {
		return composerWatchMsg{}
	})
}

func (m *model) ensureComposerWatch() tea.Cmd {
	if !m.shouldWatchComposer() {
		m.composerWatching = false
		return nil
	}
	if m.composerWatching {
		return nil
	}
	m.composerWatching = true
	return m.composerWatchCmd()
}

// collapseInsertedPasteIfLarge collapses only when the newly inserted span
// itself has 4+ content lines. Existing composer lines are never counted.
func (m *model) collapseInsertedPasteIfLarge(previous string) bool {
	if m.intentionalMultiline {
		return false
	}
	current := m.ta.Value()
	if current == previous {
		return false
	}
	var prefix, inserted, suffix string
	var ok bool
	if previous == "" {
		// Composer was empty: the whole value is the insertion.
		prefix, inserted, suffix, ok = "", current, "", true
	} else {
		prefix, inserted, suffix, ok = findInsertedText(previous, current)
	}
	if !ok || pasteCollapseLineCount(inserted) < 4 {
		return false
	}
	prevH := m.composerTextHeight()
	m.replaceComposerPaste(prefix, inserted, suffix)
	m.touchPasteStream()
	if m.ready && m.composerTextHeight() != prevH {
		m.layout()
		m.refreshViewport()
	}
	return true
}

func (m *model) insertPastedBlock(content string) {
	placeholder := pastePlaceholder(content)
	m.ta.InsertString(placeholder)
	m.pastedBlocks = append(m.pastedBlocks, pastedBlock{placeholder: placeholder, content: content})
	m.touchPasteStream()
}

func (m *model) replaceComposerPaste(prefix, content, suffix string) {
	// Replace any prior blocks for this composer value with a single mapping.
	m.pastedBlocks = nil
	placeholder := pastePlaceholder(content)
	m.ta.SetValue(prefix + placeholder + suffix)
	m.ta.CursorEnd()
	m.pastedBlocks = append(m.pastedBlocks, pastedBlock{placeholder: placeholder, content: content})
	m.touchPasteStream()
}

func pastePlaceholder(content string) string {
	n := pasteCollapseLineCount(content)
	if n < 1 {
		n = pasteLineCount(content)
	}
	return fmt.Sprintf("[Pasted: %d lines]", n)
}

func findInsertedText(previous, current string) (prefix, inserted, suffix string, ok bool) {
	if len(current) <= len(previous) {
		return "", "", "", false
	}
	start := 0
	for start < len(previous) && start < len(current) && previous[start] == current[start] {
		start++
	}
	prevEnd := len(previous)
	currentEnd := len(current)
	for prevEnd > start && currentEnd > start && previous[prevEnd-1] == current[currentEnd-1] {
		prevEnd--
		currentEnd--
	}
	if previous[:start]+current[currentEnd:] != previous {
		return "", "", "", false
	}
	return current[:start], current[start:currentEnd], current[currentEnd:], true
}

type pastePlaceholderSpan struct {
	start       int // rune offset in Value()
	end         int // rune offset exclusive
	placeholder string
	line        int // hard line index
	lineStart   int // rune offset of placeholder start within the hard line
	lineEnd     int // rune offset exclusive within the hard line
}

func pasteNavDir(key string) int {
	switch key {
	case "left", "ctrl+b", "alt+left", "alt+b", "ctrl+left", "up", "ctrl+p", "home", "ctrl+a":
		return -1
	case "right", "ctrl+f", "alt+right", "alt+f", "ctrl+right", "down", "ctrl+n", "end", "ctrl+e":
		return 1
	default:
		return 0
	}
}

func (m model) pastePlaceholderSpans() []pastePlaceholderSpan {
	value := m.ta.Value()
	if value == "" {
		return nil
	}
	valueRunes := []rune(value)
	used := make([]bool, len(valueRunes))
	var spans []pastePlaceholderSpan

	add := func(placeholder string) {
		if placeholder == "" {
			return
		}
		phRunes := []rune(placeholder)
		for i := 0; i+len(phRunes) <= len(valueRunes); i++ {
			match := true
			for j := 0; j < len(phRunes); j++ {
				if used[i+j] || valueRunes[i+j] != phRunes[j] {
					match = false
					break
				}
			}
			if !match {
				continue
			}
			for j := 0; j < len(phRunes); j++ {
				used[i+j] = true
			}
			line, lineStart := runeOffsetToLineCol(value, i)
			spans = append(spans, pastePlaceholderSpan{
				start:       i,
				end:         i + len(phRunes),
				placeholder: placeholder,
				line:        line,
				lineStart:   lineStart,
				lineEnd:     lineStart + len(phRunes),
			})
			return
		}
	}

	for _, block := range m.pastedBlocks {
		add(block.placeholder)
	}
	for _, img := range m.pastedImages {
		add(img.placeholder)
	}
	return spans
}

func runeOffsetToLineCol(value string, offset int) (line, col int) {
	runes := []rune(value)
	if offset < 0 {
		offset = 0
	}
	if offset > len(runes) {
		offset = len(runes)
	}
	for i := 0; i < offset; i++ {
		if runes[i] == '\n' {
			line++
			col = 0
		} else {
			col++
		}
	}
	return line, col
}

func (m model) composerLineCol() (line, col int) {
	line = m.ta.Line()
	li := m.ta.LineInfo()
	col = li.StartColumn + li.ColumnOffset
	if col < 0 {
		col = 0
	}
	return line, col
}

func (m *model) setComposerCursorRuneOffset(offset int) {
	value := m.ta.Value()
	runes := []rune(value)
	if offset < 0 {
		offset = 0
	}
	if offset > len(runes) {
		offset = len(runes)
	}
	line, col := runeOffsetToLineCol(value, offset)
	// Walk to the target hard line from the top. Soft-wrap can make this imperfect,
	// but paste placeholders are single-line ASCII tokens and this is good enough.
	for m.ta.Line() > 0 {
		m.ta.CursorUp()
	}
	m.ta.CursorStart()
	for m.ta.Line() < line {
		prev := m.ta.Line()
		m.ta.CursorDown()
		if m.ta.Line() == prev {
			break
		}
	}
	m.ta.SetCursorColumn(col)
}

// jumpPastePlaceholder makes left/right treat a paste token as one cell.
func (m *model) jumpPastePlaceholder(dir int) bool {
	if dir == 0 || (len(m.pastedBlocks) == 0 && len(m.pastedImages) == 0) {
		return false
	}
	line, col := m.composerLineCol()
	for _, span := range m.pastePlaceholderSpans() {
		if span.line != line {
			continue
		}
		if dir < 0 {
			// At end of token or inside it → jump to start.
			if col == span.lineEnd || (col > span.lineStart && col < span.lineEnd) {
				m.ta.SetCursorColumn(span.lineStart)
				return true
			}
		}
		if dir > 0 {
			// At start of token or inside it → jump to end.
			if col == span.lineStart || (col > span.lineStart && col < span.lineEnd) {
				m.ta.SetCursorColumn(span.lineEnd)
				return true
			}
		}
	}
	return false
}

// escapePastePlaceholderForInsert moves the caret out of a paste token before typing.
func (m *model) escapePastePlaceholderForInsert() {
	line, col := m.composerLineCol()
	for _, span := range m.pastePlaceholderSpans() {
		if span.line != line {
			continue
		}
		if col > span.lineStart && col < span.lineEnd {
			// Prefer inserting after the token.
			m.ta.SetCursorColumn(span.lineEnd)
			return
		}
	}
}

// snapOutOfPastePlaceholder moves the caret out if it landed inside a paste token.
func (m *model) snapOutOfPastePlaceholder(dir int) {
	line, col := m.composerLineCol()
	for _, span := range m.pastePlaceholderSpans() {
		if span.line != line {
			continue
		}
		if col > span.lineStart && col < span.lineEnd {
			if dir < 0 {
				m.ta.SetCursorColumn(span.lineStart)
			} else {
				m.ta.SetCursorColumn(span.lineEnd)
			}
			return
		}
	}
}

func (m model) handlePastePlaceholderDelete(key string) (tea.Model, tea.Cmd, bool) {
	if len(m.pastedBlocks) == 0 && len(m.pastedImages) == 0 {
		return m, nil, false
	}
	line, col := m.composerLineCol()
	forward := key == "delete" || key == "ctrl+d"
	for _, span := range m.pastePlaceholderSpans() {
		if span.line != line {
			continue
		}
		// Treat the whole token as one cell: delete if caret is on the token
		// (start/inside) or at its trailing edge (end).
		onToken := col >= span.lineStart && col <= span.lineEnd
		if !onToken {
			continue
		}
		// Avoid stealing backspace when caret is at token start and there is
		// text before it that the user intends to delete (except ctrl+w which
		// should still remove the token when on its leading edge).
		if !forward && col == span.lineStart && key != "ctrl+w" && key != "alt+backspace" {
			continue
		}
		// Avoid stealing forward-delete when caret is past the token end.
		if forward && col == span.lineEnd {
			continue
		}
		return m.removePastePlaceholderSpan(span)
	}
	return m, nil, false
}

func (m model) removePastePlaceholderSpan(span pastePlaceholderSpan) (tea.Model, tea.Cmd, bool) {
	value := m.ta.Value()
	runes := []rune(value)
	if span.start < 0 || span.end > len(runes) || span.start >= span.end {
		return m, nil, false
	}
	prevH := m.composerTextHeight()
	newRunes := append(append([]rune{}, runes[:span.start]...), runes[span.end:]...)
	m.ta.SetValue(string(newRunes))
	m.setComposerCursorRuneOffset(span.start)
	m.removeLastPastedBlock(span.placeholder)
	if m.ready && m.composerTextHeight() != prevH {
		m.layout()
		m.refreshViewport()
	}
	m.syncSlashCompletion()
	m.syncFileCompletion()
	return m, nil, true
}

// repairBrokenPastePlaceholders restores paste tokens if typing split one.
func (m *model) repairBrokenPastePlaceholders(previous string) {
	if len(m.pastedBlocks) == 0 && len(m.pastedImages) == 0 {
		return
	}
	current := m.ta.Value()
	if current == previous {
		return
	}
	check := func(placeholder string) bool {
		if placeholder == "" || strings.Contains(current, placeholder) {
			return false
		}
		if !strings.Contains(previous, placeholder) {
			return false
		}
		// Placeholder text was modified. Revert to previous atomic value and
		// place the caret after the token so typing continues outside it.
		m.ta.SetValue(previous)
		if idx := strings.Index(previous, placeholder); idx >= 0 {
			m.setComposerCursorRuneOffset(utf8.RuneCountInString(previous[:idx]) + utf8.RuneCountInString(placeholder))
		}
		return true
	}
	for _, block := range m.pastedBlocks {
		if check(block.placeholder) {
			return
		}
	}
	for _, img := range m.pastedImages {
		if check(img.placeholder) {
			return
		}
	}
}

func (m *model) removeLastPastedBlock(placeholder string) {
	for i := len(m.pastedBlocks) - 1; i >= 0; i-- {
		if m.pastedBlocks[i].placeholder == placeholder {
			m.pastedBlocks = append(m.pastedBlocks[:i], m.pastedBlocks[i+1:]...)
			return
		}
	}
	for i := len(m.pastedImages) - 1; i >= 0; i-- {
		if m.pastedImages[i].placeholder == placeholder {
			m.pastedImages = append(m.pastedImages[:i], m.pastedImages[i+1:]...)
			return
		}
	}
}

func (m *model) prunePastedBlocks() {
	value := m.ta.Value()
	if len(m.pastedBlocks) > 0 {
		kept := m.pastedBlocks[:0]
		for _, block := range m.pastedBlocks {
			if strings.Contains(value, block.placeholder) {
				kept = append(kept, block)
			}
		}
		m.pastedBlocks = kept
	}
	if len(m.pastedImages) > 0 {
		keptImg := m.pastedImages[:0]
		for _, img := range m.pastedImages {
			if strings.Contains(value, img.placeholder) {
				keptImg = append(keptImg, img)
			}
		}
		m.pastedImages = keptImg
	}
}

func (m model) expandPastedBlocks(text string) string {
	for _, block := range m.pastedBlocks {
		text = strings.Replace(text, block.placeholder, block.content, 1)
	}
	return text
}

func composerShouldCollapseValue(text string) bool {
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "[Pasted: ") && strings.HasSuffix(trimmed, " lines]") && !strings.Contains(trimmed, "\n") {
		return false
	}
	// Ignore a trailing empty line so Command+V does not collapse on the
	// newline before the final content line has arrived.
	return pasteCollapseLineCount(text) >= 4
}

// textareaPasteMsg reports whether msg is a textarea.pasteMsg and its (possibly
// empty) text. bubbles emits an empty pasteMsg when the Ctrl+V keybinding reads
// a clipboard that holds an image (no text) — callers use the empty case to try
// an image paste instead of dropping the event silently.
func textareaPasteMsg(msg tea.Msg) (string, bool) {
	if msg == nil {
		return "", false
	}
	if fmt.Sprintf("%T", msg) != "textarea.pasteMsg" {
		return "", false
	}
	return fmt.Sprint(msg), true
}

func normalizePasteText(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	return text
}

func pasteLineCount(text string) int {
	if text == "" {
		return 0
	}
	return strings.Count(normalizePasteText(text), "\n") + 1
}

// pasteCollapseLineCount counts content lines for paste collapse, ignoring a
// single trailing newline so a paste stream is not collapsed before the final
// line body has been inserted.
func pasteCollapseLineCount(text string) int {
	if text == "" {
		return 0
	}
	text = normalizePasteText(text)
	text = strings.TrimSuffix(text, "\n")
	if text == "" {
		return 0
	}
	return strings.Count(text, "\n") + 1
}

func (m model) submit() (tea.Model, tea.Cmd) {
	rawValue := m.ta.Value()
	attachments := m.collectSubmitAttachments(rawValue)
	text := strings.TrimSpace(m.expandPastedBlocks(rawValue))
	if text == "" && len(attachments) == 0 {
		return m, nil
	}
	if text == "" && len(attachments) > 0 {
		// Image-only turn still needs a visible/user message marker.
		text = strings.TrimSpace(rawValue)
	}
	if text == "/themes" {
		return m.openThemePicker()
	}
	if m.botSelected() {
		// Observed text can be partial indefinitely. Local commands must remain
		// usable while the daemon streams; ordinary input must not enter history.
		if strings.HasPrefix(text, "/") {
			return m.handleSlash(text)
		}
		b := m.botCap().SelectedBot()
		if m.info.SessionID != "" && m.info.SessionID != b.HomeSessionID.String() {
			m.tr.Apply(events.NewSystem("selected run trace is read-only; /bots home to converse"))
			m.refreshViewport()
			return m, nil
		}
		if b.Status != store.BotActive && b.Status != store.BotPaused {
			m.tr.Apply(events.NewSystem("This Bot cannot converse in its current state."))
			m.refreshViewport()
			return m, nil
		}
		admission, err := m.backend.RunTurn(m.ctx, text, backend.TurnOptions{Attachments: attachments})
		if err != nil {
			// Preserve the composer and never echo a rejected admission.
			m.tr.Apply(events.NewError(err.Error()))
		} else {
			m.history = append(m.history, text)
			m.historyIdx = -1
			m.ta.Reset()
			m.pastedBlocks = nil
			m.pastedImages = nil
		}
		m.refreshViewport()
		if err == nil && admission != nil {
			return m, waitBotAdmission(admission, m.botGeneration)
		}
		return m, nil
	}
	if m.tr.Streaming && !m.tr.Awaiting {
		return m, nil
	}

	m.slash = slashCompletion{}
	m.files = fileCompletion{}

	// Local slash commands (minimal set for PR1).
	if strings.HasPrefix(text, "/") {
		m.pastedBlocks = nil
		m.pastedImages = nil
		return m.handleSlash(text)
	}

	m.history = append(m.history, text)
	m.historyIdx = -1
	m.ta.Reset()
	m.pastedBlocks = nil
	m.pastedImages = nil
	m.intentionalMultiline = false
	if m.ready {
		m.layout()
	}

	if m.tr.Awaiting {
		m.tr.ClearApproval()
	}

	message := text
	if !m.tr.Awaiting {
		expanded, err := expandFileMentions(text, ".")
		if err != nil {
			m.tr.Apply(events.NewError(err.Error()))
			m.refreshViewport()
			return m, nil
		}
		message = expanded
	}

	m.userScrolledUp = false
	opts := m.turnOptions()
	opts.Attachments = attachments
	return m.startAgentTurn(text, message, opts)
}

// startAgentTurn shows display as the user bubble and runs message as a turn.
// /reintegrate uses it for visible conflict-resolution turns.
func (m model) startAgentTurn(display, message string, opts backend.TurnOptions) (tea.Model, tea.Cmd) {
	m.tr.Apply(events.NewUser(display))
	m.refreshViewport()
	turnCtx, cancel := context.WithCancel(m.ctx)
	m.turnCancel = cancel
	ch, err := m.backend.RunTurn(turnCtx, message, opts)
	if err != nil {
		cancel()
		m.turnCancel = nil
		m.tr.Apply(events.NewError(err.Error()))
		m.refreshViewport()
		if m.reintegrate.stage == reintegrateResolvingWorkspace || m.reintegrate.stage == reintegrateResolvingPop {
			return m.reintegrateIdleWith(events.NewSystem("Reintegration paused; run /reintegrate to continue."))
		}
		return m, nil
	}
	m.eventCh = ch
	m.timerStart()
	return m, tea.Batch(waitEvent(ch), timerTick())
}

func (m model) collectSubmitAttachments(composerValue string) []backend.Attachment {
	if len(m.pastedImages) == 0 {
		return nil
	}
	var out []backend.Attachment
	for _, img := range m.pastedImages {
		if !strings.Contains(composerValue, img.placeholder) {
			continue
		}
		ext := "png"
		switch img.mimeType {
		case "image/jpeg":
			ext = "jpg"
		case "image/gif":
			ext = "gif"
		case "image/webp":
			ext = "webp"
		}
		out = append(out, backend.Attachment{
			Filename: fmt.Sprintf("image-%d.%s", img.number, ext),
			MimeType: img.mimeType,
			Data:     img.data,
		})
	}
	return out
}

func (m model) handleSlash(text string) (tea.Model, tea.Cmd) {
	if text == "/themes" {
		return m.openThemePicker()
	}
	if text == "/permissions" && m.codePermissionsCap() != nil {
		return m.openCodePermissions()
	}
	m.ta.Reset()
	switch {
	case text == "/bots" || strings.HasPrefix(text, "/bots "):
		return m.botCommand(text)
	case text == "/reintegrate":
		return m.startReintegrate()
	case text == "/help" || text == "/?":
		if m.reintegrateCap() != nil {
			m.tr.Apply(events.NewSystem("/reintegrate — sync the source branch into this workspace, then squash-merge it back (AI resolves conflicts)"))
		}
		if m.codeThemePreferencesCap() != nil {
			m.tr.Apply(events.NewSystem("/themes — choose and save a Code color palette"))
		}
		if m.codePermissionsCap() != nil {
			m.tr.Apply(events.NewSystem("/permissions · Ctrl+P — view and revoke local Code grants"))
		}
		if m.botCap() != nil {
			m.tr.Apply(events.NewSystem("/bots — remote picker; /bots approvals — exact durable decisions; /bots detach — leave work running"))
		}
		m.tr.Apply(events.NewSystem(helpText(m.webSearchAdmin() != nil, m.rollbackCap() != nil, m.compactionCap() != nil, m.localSkillsCap() != nil)))
	case text == "/files":
		cwd, _ := os.Getwd()
		m.tr.Apply(events.NewSystem("Type `@` plus part of a local path to attach file context from " + cwd + "."))
	case text == "/plan":
		m.togglePlanMode()
	case text == "/status":
		m.tr.Apply(events.NewSystem(m.statusText()))
	case text == "/exit" || text == "/quit" || text == "/q":
		m.quitting = true
		m.cancel()
		return m, tea.Quit
	case text == "/new":
		return m.startNewSession()
	case text == "/sessions" || text == "/session":
		return m.openSessionsPicker()
	case text == "/model" || text == "/models":
		return m.openModelPicker()
	case text == "/websearch" || text == "/search":
		return m.openWebSearchPicker()
	case text == "/rollback" || text == "/revert":
		return m.openRollbackPicker()
	case text == "/compact":
		return m.runCompact()
	case text == "/skills":
		return m.openSkillsPicker()
	default:
		// Pass through to backend as a normal message so server/local slash handlers can run later.
		m.history = append(m.history, text)
		return m.startAgentTurn(text, text, m.turnOptions())
	}
	m.refreshViewport()
	return m, nil
}

func helpText(webSearch bool, rollback bool, compaction bool, localSkillsCapability ...bool) string {
	localSkills := len(localSkillsCapability) > 0 && localSkillsCapability[0]
	webSearchLine := ""
	if webSearch {
		webSearchLine = "\n  /websearch     Configure web search provider"
	}
	rollbackLine := ""
	if rollback {
		rollbackLine = "\n  /rollback      Revert chat and file changes to an earlier message"
	}
	compactLine := ""
	if compaction {
		compactLine = "\n  /compact       Compact the conversation context to free up the window"
	}
	skillsLine := ""
	if localSkills {
		skillsLine = "\n  /skills        List local runtime skills"
	}
	return strings.TrimSpace(`
Commands:
  /help          Show this help (/?)
  /status        Show session / provider / model
  /sessions      Open sessions picker (also ctrl+l)
  /model         Choose provider and model` + webSearchLine + rollbackLine + compactLine + skillsLine + `
  /new           Start a new session (also ctrl+n)
  /files         Show @file context help
  /plan          Toggle plan-only mode (also shift+tab)
  /exit          Quit (/quit, /q)

Type / to open command completion (filters as you type).
Type @ plus part of a local path to attach file context.
Paste multi-line text (4+ lines) to insert [Pasted: N lines].
Paste an image from the clipboard to insert [image #N].
  ↑↓ / tab       Move selection
  enter          Run selected command
  esc            Close completion

Keys:
  enter          Send message
  shift+enter    Newline (also ctrl+j / alt+enter)
  ctrl+v         Paste text or image from clipboard
  y / n          Approve / deny tool (when prompted)
  ctrl+o         Expand/collapse last tool activity
  ctrl+l         Sessions picker
  ctrl+n         New session
  shift+tab      Toggle plan-only mode
  esc            Cancel the current turn
  ctrl+c         Cancel turn, clear input, or quit
  ctrl+d         Quit (when input is empty)
`)
}

func (m model) statusText() string {
	info := m.info
	var b strings.Builder
	fmt.Fprintf(&b, "Mode: %s\n", first(info.Mode, "platform"))
	if info.ServerURL != "" {
		fmt.Fprintf(&b, "Server: %s\n", info.ServerURL)
	}
	if info.Org != "" {
		fmt.Fprintf(&b, "Org: %s  Team: %s\n", info.Org, info.Team)
	}
	fmt.Fprintf(&b, "Session: %s\n", first(info.SessionID, "(none)"))
	if dir := footerWorkDirText(info.WorkingDir, ""); dir != "" {
		fmt.Fprintf(&b, "Folder: %s\n", dir)
	}
	if info.GitBranch != "" {
		fmt.Fprintf(&b, "Branch: %s\n", info.GitBranch)
	}
	fmt.Fprintf(&b, "Provider: %s  Model: %s\n", first(info.Provider, "-"), first(info.Model, "-"))
	if m.planMode {
		fmt.Fprintln(&b, "Plan mode: on")
	} else {
		fmt.Fprintln(&b, "Plan mode: off")
	}
	if m.tr.LastUsage != nil {
		fmt.Fprintf(&b, "Tokens: in=%d out=%d total=%d\n", m.tr.LastUsage.Input, m.tr.LastUsage.Output, m.tr.LastUsage.Total)
	}
	return strings.TrimSpace(b.String())
}

// maxCoalescedEvents bounds how many already-buffered events a single Update
// applies before yielding, so a flood of tool output cannot starve key input.
const maxCoalescedEvents = 256

// selectionRefreshInterval caps how often refreshViewport is called during a
// mouse drag (i.e. on MouseMotion events). Terminal emulators can fire motion
// events faster than the renderer can handle them; limiting to ~60 fps keeps
// the UI responsive without burning CPU on sub-frame redraws.
const selectionRefreshInterval = 16 * time.Millisecond

// itemCacheKey returns a string key for the item render cache. It encodes all
// fields that affect the visual output so changing expanded state or routing
// tier produces a cache miss (and a fresh render) while identical items get a
// fast lookup. Content is last so the fixed prefix is short for common items.
func itemCacheKey(width int, kind events.ItemKind, content string, expanded bool, routingTier, routingModel string) string {
	return strconv.Itoa(width) + "\x00" + string(kind) + "\x00" + strconv.FormatBool(expanded) + "\x00" + routingTier + "\x00" + routingModel + "\x00" + content
}

// applyRoutingBadge appends a tier emoji badge to the right margin of md's last
// line (inline) when it fits, or appends it on a new line below. Called from
// both the streaming bypass path and the finalized/cacheable path so they stay
// visually identical.
func (m model) applyRoutingBadge(md string, cw int, it events.Item) string {
	if it.RoutingModel == "" {
		return md
	}
	th := m.theme
	var badge string
	switch it.RoutingTier {
	case "strong":
		badge = " 🧠"
	case "medium":
		badge = " ⚙️"
	default:
		badge = " ⚡"
	}
	badgeRendered := th.Muted.Render(badge)
	badgeW := lipgloss.Width(badgeRendered)
	lines := strings.Split(md, "\n")
	lastLineW := lipgloss.Width(lines[len(lines)-1])
	if lastLineW+badgeW+1 <= cw {
		pad := cw - lastLineW - badgeW
		if pad < 1 {
			pad = 1
		}
		lines[len(lines)-1] = lines[len(lines)-1] + strings.Repeat(" ", pad) + badgeRendered
		return strings.Join(lines, "\n")
	}
	return md + "\n" + badgeRendered
}

// stepsCacheDigest computes a compact, stable hash digest of steps for cache-key
// inclusion. This prevents collisions between activities with identical summaries
// but different underlying steps (e.g., "Read 1 file" reading different files).
// Uses FNV-1a over step fields: name|status|args|result.
func stepsCacheDigest(steps []events.ToolStep) string {
	if len(steps) == 0 {
		return ""
	}
	// FNV-1a 64-bit hash for compact output
	hash := uint64(14695981039346656037) // FNV offset basis
	const fnvPrime uint64 = 1099511628211
	for _, s := range steps {
		// Hash name|status|argsDigest|resultDigest to avoid very long input
		fields := s.Name + "|" + s.Status + "|" + argsCacheDigest(s.Args) + "|" + resultCacheDigest(s.Result)
		for _, b := range []byte(fields) {
			hash ^= uint64(b)
			hash *= fnvPrime
		}
	}
	return strconv.FormatUint(hash, 16)
}

// argsCacheDigest computes a compact hash of tool args map for cache keys.
// Returns empty string for nil args, otherwise a short hex digest.
func argsCacheDigest(args map[string]any) string {
	if len(args) == 0 {
		return ""
	}
	// Sort keys for determinism and hash the serialized form
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	hash := uint64(14695981039346656037) // FNV offset basis
	const fnvPrime uint64 = 1099511628211
	for _, k := range keys {
		// Include key and a compact stringification of the value
		valStr := fmt.Sprintf("%v", args[k])
		if len([]rune(valStr)) > 50 {
			valStr = string([]rune(valStr)[:50]) // Truncate at rune boundary
		}
		entry := k + ":" + valStr
		for _, b := range []byte(entry) {
			hash ^= uint64(b)
			hash *= fnvPrime
		}
	}
	return strconv.FormatUint(hash, 16)
}

// resultCacheDigest computes a compact hash of a tool result for cache keys.
func resultCacheDigest(result any) string {
	if result == nil {
		return ""
	}
	// For most results use a short string representation; avoid hashing entire large outputs
	resultStr := fmt.Sprintf("%v", result)
	if len([]rune(resultStr)) > 50 {
		resultStr = string([]rune(resultStr)[:50])
	}
	hash := uint64(14695981039346656037)
	const fnvPrime uint64 = 1099511628211
	for _, b := range []byte(resultStr) {
		hash ^= uint64(b)
		hash *= fnvPrime
	}
	return strconv.FormatUint(hash, 16)
}

func waitEvent(ch <-chan events.Event) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return turnDoneMsg{}
		}
		return eventMsg(ev)
	}
}

// timerTick returns a command that fires a timerTickMsg after 1 second,
// driving the live elapsed-time counter in the status bar.
func timerTick() tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg {
		return timerTickMsg{}
	})
}

// applyEvent applies one streamed event to the transcript and keeps the header
// info in sync. It does NOT repaint — callers coalesce a batch and repaint once.
func (m *model) applyEvent(ev events.Event) {
	if ev.Kind == events.KindPlanVerification {
		m.applyPlanVerification(ev)
		return
	}
	previousRevision := int64(0)
	if ev.Kind == events.KindPlanSnapshot && ev.PlanSnapshot != nil {
		for _, it := range m.tr.Items {
			if it.PlanSnapshot != nil && it.PlanSnapshot.PlanID == ev.PlanSnapshot.PlanID {
				previousRevision = it.PlanSnapshot.Revision
				break
			}
		}
	}
	m.tr.Apply(ev)
	if ev.Kind == events.KindSystem && ev.BotFilePublication != nil && len(m.tr.Items) > 0 {
		// Artifact-only deliveries are neutral status but retain the immutable
		// receipt used by /bots files. They are not a substitute Employee reply.
		m.tr.Items[len(m.tr.Items)-1].BotFilePublication = ev.BotFilePublication
	}
	if previousRevision > 0 && ev.PlanSnapshot.Revision > previousRevision {
		if it := m.approvalItem(); it != nil && it.PlanSnapshot != nil && it.PlanSnapshot.PlanID == ev.PlanSnapshot.PlanID && it.PlanSnapshot.Sequence == ev.PlanSnapshot.Sequence {
			// A new approval presentation is not a quiet execution update.
			m.userScrolledUp = false
			m.vp.GotoBottom()
		}
	}
	if ev.Kind == events.KindSession && ev.SessionID != "" {
		m.info.SessionID = ev.SessionID
	}
	if ev.Kind == events.KindModelChanged {
		if ev.Provider != "" {
			m.info.Provider = ev.Provider
		}
		if ev.Model != "" {
			m.info.Model = ev.Model
		}
	}
	// Pause the timer when a HITL approval suspends execution. The timer
	// resumes when the user submits their approval choice.
	if ev.Kind == events.KindApproval || ev.Kind == events.KindNetworkDenial {
		m.timerPause()
	}
}

// finishTurn finalizes a turn whose event channel has closed (mirrors the
// turnDoneMsg handler). Returns the follow-up command (none).
func (m *model) finishTurn() tea.Cmd {
	m.turnCancel = nil
	if m.tr.Awaiting {
		// HITL approval pending — pause timer, don't finalize.
		m.timerPause()
	} else if m.timerActive() {
		d := m.timerElapsed().Truncate(time.Second)
		if d >= time.Second {
			m.tr.Apply(events.NewSystem("Completed in " + formatDuration(d)))
		}
		m.timerReset()
		// Display the Auto routing summary alongside "Completed" — only
		// once, when the full task finishes (not after intermediate approvals).
		if m.tr.RoutingSummary != "" {
			m.tr.Apply(events.NewSystem(m.tr.RoutingSummary))
			m.tr.RoutingSummary = ""
		}
	}
	if m.tr.Streaming && !m.tr.Awaiting {
		m.tr.Apply(events.NewDone())
	}
	return nil
}

func (m *model) layout() {
	// Chrome: header(1) + sep + status(1) + composer(border+ta) + meta(1) + hints(1) + seps.
	// Use a conservative screen height because some terminal panes report a
	// height a couple of rows larger than the visible alternate screen, which
	// causes the top rows (the header) to scroll out of view.
	screenH := m.screenHeight()
	headerH := 1
	statusH := 1
	metaH := 1
	hintsH := 1
	seps := 2
	// Composer: 1 content line + 2 border rows; grow with multiline input.
	taH := m.composerTextHeight()
	composerH := taH + 2 // rounded border top/bottom
	popupH := m.completionPopupHeight()
	chrome := headerH + statusH + composerH + popupH + metaH + hintsH + seps + m.stickyHeaderLines + m.compactPlanHeight()
	if m.tr != nil && m.tr.Awaiting {
		if it := m.approvalItem(); it != nil && it.ApprovalKind == "plan" {
			chrome = headerH + 1 + hintsH + m.stickyHeaderLines + m.compactPlanHeight()
			if m.info.Mode == "code" {
				chrome += metaH
			}
		} else if m.planLayout() != planLayoutHidden {
			chrome = 4 + lipgloss.Height(m.renderApprovalOverlay()) + m.stickyHeaderLines + m.compactPlanHeight()
		}
	}
	vh := max(1, screenH-chrome)
	if m.planLayout() == planLayoutHidden {
		vh = max(5, vh)
	}
	oldOffset := 0
	wasAtBottom := true
	if m.vp.Height() > 0 {
		oldOffset = m.vp.YOffset()
		wasAtBottom = m.vp.AtBottom()
	}
	m.vp = viewport.New(viewport.WithWidth(m.transcriptWidth()), viewport.WithHeight(vh))
	if !m.theme.NoColor {
		m.vp.Style = m.theme.Background
	}
	content, hits, artifactHits := m.viewportContent()
	m.hitRegions = hits
	m.artifactHits = artifactHits
	m.vp.SetContent(content)
	if wasAtBottom {
		m.vp.GotoBottom()
	} else {
		m.vp.SetYOffset(oldOffset)
	}
	m.layoutFileViewer()

	// Composer width: terminal width minus border (2) and padding (2).
	innerW := m.width - 4
	if innerW < 20 {
		innerW = 20
	}
	m.ta.SetWidth(innerW)
	m.ta.SetHeight(taH)
	m.syncPlanPanel()
}

func (m model) screenHeight() int {
	return m.height
}

func (m model) paintHeight() int {
	return m.screenHeight()
}

// composerMaxRows caps how many visible rows the composer textarea grows to.
const composerMaxRows = 4

// composerTextHeight returns the textarea height: 1 by default, up to 4 when
// the user has entered multiple lines. Uses the real textarea value so typed
// multi-line content expands; collapsed paste placeholders stay one line.
//
// Lines are counted visually (soft-wrapped), so a single long typed line that
// spills onto a second display row grows the composer the same way an explicit
// Shift+Enter newline does.
func (m model) composerTextHeight() int {
	lines := visualLineCount(m.ta.Value(), m.composerWrapWidth())
	if lines < 1 {
		lines = 1
	}
	if lines > composerMaxRows {
		lines = composerMaxRows
	}
	return lines
}

// completionPopupHeight returns the number of extra lines that a completion
// popup (slash commands or @file) will add above the composer. Returns 0 when
// no popup is active. Used by layout() to shrink the viewport so the total
// rendered height stays within the terminal.
func (m model) completionPopupHeight() int {
	if m.themePicker.open || m.tr.Awaiting || m.sessions.open || m.rollback.open || m.modelPicker.open || m.webSearchPicker.open {
		return 0
	}
	switch {
	case m.slash.active && len(m.slash.matches) > 0:
		n := len(m.slash.matches)
		if n > 8 {
			n = 8
		}
		return 1 + n // header + items
	case m.files.active && len(m.files.matches) > 0:
		n := len(m.files.matches)
		if n > 8 {
			n = 8
		}
		return 1 + n // header + items
	}
	return 0
}

// composerWrapWidth returns the effective text width the composer textarea
// soft-wraps at: the terminal width minus the border/padding (matching the
// SetWidth call in layout) minus the 2-cell prompt reserved by
// SetPromptFunc. Returns 0 when the terminal size is not yet known so callers
// fall back to logical line counting.
func (m model) composerWrapWidth() int {
	innerW := m.width - 4
	if innerW < 20 {
		innerW = 20
	}
	// SetPromptFunc(2, …) reserves 2 cells for the "❯ " prompt.
	wrapW := innerW - 2
	if m.width <= 0 {
		return 0
	}
	if wrapW < 1 {
		wrapW = 1
	}
	return wrapW
}

func (m *model) refreshViewport() {
	m.syncCodePermissions()
	m.layoutDelegationDetail()
	if !m.ready {
		return
	}
	if m.vp.Width() != m.transcriptWidth() || m.planPanel.mode != m.planLayout() || m.planPanel.awaiting != m.tr.Awaiting {
		m.layout()
	}
	m.syncPlanPanel()
	atBottom := m.vp.AtBottom()
	content, hits, artifactHits := m.viewportContent()
	m.hitRegions = hits
	m.artifactHits = artifactHits
	m.vp.SetContent(content)
	if atBottom || m.isEmptyConversation() {
		m.vp.GotoBottom()
	} else if m.tr.Streaming && !m.userScrolledUp {
		m.vp.GotoBottom()
	}
	// Recompute sticky header height after scroll position is finalized.
	// If the height changed (sticky appeared/disappeared/resized), re-layout
	// so the viewport shrinks/grows to keep the total frame within the terminal.
	oldStickyH := m.stickyHeaderLines
	newIdx := m.stickyUserItemIdx()
	sticky := m.stickyUserMessage()
	if sticky != "" {
		if newIdx != m.stickyPinnedIdx {
			// Pinned item changed (user scrolled to a different turn); reset expand.
			m.stickyExpanded = false
		}
		m.stickyPinnedIdx = newIdx
		m.stickyHeaderLines = strings.Count(m.renderStickyUserHeader(sticky, contentWidth(m.transcriptWidth()), m.stickyExpanded), "\n") + 1
	} else {
		m.stickyPinnedIdx = -1
		m.stickyHeaderLines = 0
		m.stickyExpanded = false
	}
	if m.stickyHeaderLines != oldStickyH {
		m.layout()
	}
}

func (m *model) viewportContent() (string, []hitRegion, []artifactHit) {
	if m.isEmptyConversation() {
		m.transcriptPlainLines = nil
		m.transcriptContentSpans = nil
		return m.renderWelcome(), nil, nil
	}
	return m.renderTranscript()
}

func (m model) isEmptyConversation() bool {
	return m.tr == nil || len(m.tr.Items) == 0
}

func (m model) renderWelcome() string {
	if m.vp.Width() <= 0 || m.vp.Height() <= 0 {
		return ""
	}

	boxW := m.vp.Width() - 8
	if boxW > 88 {
		boxW = 88
	}
	if boxW < 56 {
		boxW = max(32, m.vp.Width()-2)
	}
	contentW := boxW - 6 // border(2) + horizontal padding(4)
	if contentW < 24 {
		contentW = 24
	}

	lines := m.welcomeLines(contentW)

	body := lipgloss.NewStyle().
		Width(contentW).
		Padding(1, 2).
		Border(lipgloss.NormalBorder()).
		BorderForeground(m.theme.Border.GetForeground()).
		Background(m.theme.Background.GetBackground()).
		Render(strings.Join(lines, "\n"))

	return lipgloss.Place(
		m.vp.Width(),
		m.vp.Height(),
		lipgloss.Center,
		lipgloss.Center,
		body,
		lipgloss.WithWhitespaceChars(" "),
		lipgloss.WithWhitespaceStyle(m.theme.Background),
	)
}

func (m model) welcomeLines(width int) []string {
	if m.info.Mode == "code" {
		return m.codeWelcomeLines(width)
	}

	th := m.theme
	title := lipgloss.NewStyle().
		Foreground(m.theme.AccentColor).
		Background(m.theme.Background.GetBackground()).
		Bold(true).
		Align(lipgloss.Center).
		Width(width).
		Render("✦ Astonish")

	return []string{
		title,
		"",
		th.Text.Width(width).Align(lipgloss.Center).Render("Build, investigate, and operate with Astonish agents."),
		th.Muted.Width(width).Align(lipgloss.Center).Render("Ask questions, plan work, run tasks, or attach @files."),
		th.Muted.Width(width).Align(lipgloss.Center).Render("Connected to your platform. Ready when you are."),
		"",
		th.Hint.Width(width).Align(lipgloss.Center).Render("/ commands  ·  @ files  ·  shift+tab plan  ·  shift+enter newline"),
	}
}

// codeWelcomeLines renders the welcome card for `astonish code` — the local,
// unsandboxed coding tool. Unlike platform chat, tools run directly on the host
// filesystem in the working directory, so the copy makes that context clear and
// shows the directory being operated on.
func (m model) codeWelcomeLines(width int) []string {
	th := m.theme
	title := th.Header.
		Align(lipgloss.Center).
		Width(width).
		Render("✦ Astonish Code")

	lines := []string{
		title,
		"",
		th.Text.Width(width).Align(lipgloss.Center).Render("Your local AI coding tool — reads, writes, and runs code right here."),
	}

	if dir := abbreviateHomePath(m.info.WorkingDir); dir != "" {
		lines = append(lines,
			th.Muted.Width(width).Align(lipgloss.Center).Render("Working in "+strings.ReplaceAll(dir, "-", "\u2011")),
		)
	}

	lines = append(lines,
		th.Muted.Width(width).Align(lipgloss.Center).Render(codeApprovalNotice(m.info.AutoApprove)),
		th.Muted.Width(width).Align(lipgloss.Center).Render("Ready when you are."),
		"",
		th.Hint.Width(width).Align(lipgloss.Center).Render("/commands · @files · /rollback · shift+tab plan · shift+enter newline"),
	)

	return lines
}

// codeApprovalNotice describes code mode's tool-execution policy for the welcome
// card. Read-only tools always run without prompting; only file-modifying and
// command-running tools are gated — and that gate is skipped entirely under
// --auto-approve.
func codeApprovalNotice(autoApprove bool) string {
	if autoApprove {
		return "Astonish intelligence, right where your code lives — no prompts."
	}
	return "Astonish intelligence, right where your code lives."
}

// abbreviateHomePath collapses the user's home directory prefix to "~" for
// display. Returns the input unchanged when it is not under the home directory,
// and empty for empty input.
func abbreviateHomePath(path string) string {
	if path == "" {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return path
	}
	if path == home {
		return "~"
	}
	if rel, err := filepath.Rel(home, path); err == nil && rel != "" && !strings.HasPrefix(rel, "..") {
		return "~" + string(filepath.Separator) + rel
	}
	return path
}

// footerWorkDirText is the glanceable project-folder label for the footer meta
// row. Empty input yields empty output (platform mode). Home-prefixed paths are
// abbreviated the same way as the welcome card. When branch is non-empty (the
// directory is inside a git repository), the branch is appended with a ⎇ icon
// so the active branch is visible at a glance.
func footerWorkDirText(path, branch string) string {
	if path == "" {
		return ""
	}
	dir := abbreviateHomePath(path)
	if branch != "" {
		return dir + "  ⎇ " + branch
	}
	return dir
}

// viewportTopY is the screen row where the transcript viewport starts.
func (m model) viewportTopY() int {
	// The transcript viewport starts after the one-line header and separator,
	// plus any sticky user-message header rows currently shown above it.
	return 2 + m.compactPlanHeight() + m.stickyHeaderLines
}

func (m model) handleMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	if next, cmd, handled := m.handlePlanProgressMouse(msg); handled {
		return next, cmd
	}
	mouse := msg.Mouse()

	switch msg.(type) {
	case tea.MouseWheelMsg:
		var cmd tea.Cmd
		m.vp, cmd = m.vp.Update(msg)
		// Track scroll position during streaming for auto-follow.
		if m.tr != nil && m.tr.Streaming {
			if m.vp.AtBottom() {
				m.userScrolledUp = false
			} else {
				m.userScrolledUp = true
			}
		}
		return m, cmd

	case tea.MouseClickMsg:
		if mouse.Button != tea.MouseLeft {
			return m, nil
		}
		return m.handleMousePress(mouse)

	case tea.MouseMotionMsg:
		if mouse.Button != tea.MouseLeft {
			return m, nil
		}
		return m.handleMouseMotion(mouse)

	case tea.MouseReleaseMsg:
		if mouse.Button != tea.MouseLeft {
			return m, nil
		}
		return m.handleMouseRelease(mouse)

	default:
		return m, nil
	}
}

func (m model) handleMousePress(msg tea.Mouse) (tea.Model, tea.Cmd) {
	if m.planLayout() == planLayoutSidebar && msg.X >= m.transcriptWidth() {
		return m, nil
	}
	// Double-click detection (used both for sticky header and transcript items).
	now := time.Now()
	isDouble := now.Sub(m.lastClickAt) < doubleClickWindowMS*time.Millisecond &&
		abs(msg.Y-m.lastClickY) <= 1 &&
		abs(msg.X-m.lastClickX) <= 2
	m.lastClickAt = now
	m.lastClickY = msg.Y
	m.lastClickX = msg.X
	m.clickIsDouble = isDouble

	// If the click is in the sticky header zone (rows 2..2+stickyHeaderLines-1),
	// handle double-click to expand/collapse right on press.
	if m.stickyHeaderLines > 0 {
		stickyTop := 2 + m.compactPlanHeight() // after global and plan headers
		stickyBot := stickyTop + m.stickyHeaderLines
		if msg.Y >= stickyTop && msg.Y < stickyBot {
			if isDouble {
				m.stickyExpanded = !m.stickyExpanded
				// Collapsed: reset to false so layout returns to normal size.
				oldStickyH := m.stickyHeaderLines
				sticky := m.stickyUserMessage()
				if sticky != "" {
					m.stickyHeaderLines = strings.Count(m.renderStickyUserHeader(sticky, contentWidth(m.transcriptWidth()), m.stickyExpanded), "\n") + 1
				} else {
					m.stickyHeaderLines = 0
				}
				if m.stickyHeaderLines != oldStickyH {
					m.layout()
				}
			}
			m.selecting = false
			return m, nil
		}
	}

	p, ok := m.selectionPointForMouse(msg)
	if !ok {
		m.selecting = false
		return m, nil
	}
	m.selecting = true
	m.selectionMoved = false
	m.selectionStart = p
	m.selectionEnd = p
	return m, nil
}

func (m model) handleMouseMotion(msg tea.Mouse) (tea.Model, tea.Cmd) {
	if !m.selecting {
		return m, nil
	}
	p, ok := m.selectionPointForMouse(msg)
	if !ok {
		return m, nil
	}
	if p != m.selectionStart {
		m.selectionMoved = true
	}
	m.selectionEnd = p
	// Rate-limit viewport refreshes during drag to ~60fps. Terminal emulators
	// can send mouse-motion events faster than the renderer can process them;
	// a full refreshViewport (O(all items)) on every pixel saturates the CPU
	// in long sessions and makes selection feel sluggish. The final position
	// is always rendered on mouse release regardless of this gate.
	now := time.Now()
	if now.Sub(m.lastSelectionRefresh) >= selectionRefreshInterval {
		m.lastSelectionRefresh = now
		m.refreshViewport()
	}
	return m, nil
}

func (m model) handleMouseRelease(msg tea.Mouse) (tea.Model, tea.Cmd) {
	if !m.selecting {
		return m, nil
	}
	if p, ok := m.selectionPointForMouse(msg); ok {
		if p != m.selectionStart {
			m.selectionMoved = true
		}
		m.selectionEnd = p
	}
	text := ""
	if m.selectionMoved {
		text = selectionText(m.transcriptPlainLines, m.transcriptContentSpans, m.selectionStart, m.selectionEnd)
	}
	m.selecting = false
	m.selectionMoved = false
	m.refreshViewport()
	if strings.TrimSpace(text) != "" {
		if err := writeClipboard(text); err != nil {
			m.err = "Copy failed: " + err.Error()
		} else {
			m.copyStatus = fmt.Sprintf("Copied %d characters", len([]rune(text)))
			m.copiedUntil = time.Now().Add(2 * time.Second)
		}
		return m, nil
	}

	if idx, ok := m.codePlanApprovalAtPoint(m.selectionStart); ok {
		m.tr.ApprovalCursor = idx
		return m.submitApproval(m.approvalOptions()[idx])
	}

	if artifact, ok := m.artifactAtLine(m.selectionStart.line); ok {
		return m.openArtifactViewer(artifact)
	}

	idx, ok := m.itemAtLine(m.selectionStart.line)
	if !ok {
		return m, nil
	}
	it := m.tr.Items[idx]
	if it.Kind == events.ItemActivity && !m.clickIsDouble {
		m.tr.ToggleExpand(idx)
		m.refreshViewport()
		return m, nil
	}
	if it.Kind == events.ItemUser && m.clickIsDouble {
		m.tr.ToggleExpand(idx)
		m.refreshViewport()
		return m, nil
	}
	if it.Kind == events.ItemDelegation && !m.clickIsDouble {
		// Find which task row was clicked based on line offset within the hit region.
		taskIdx := m.delegationTaskAtLine(m.selectionStart.line, idx)
		if taskIdx >= 0 {
			return m.openDelegationDetail(idx, taskIdx)
		}
		return m, nil
	}
	return m, nil
}

func (m model) selectionPointForMouse(msg tea.Mouse) (selectionPoint, bool) {
	top := m.viewportTopY()
	if (m.planLayout() == planLayoutSidebar && msg.X >= m.transcriptWidth()) || msg.Y < top || msg.Y >= top+m.vp.Height() {
		return selectionPoint{}, false
	}
	line := m.vp.YOffset() + (msg.Y - top)
	if line < 0 || line >= len(m.transcriptPlainLines) {
		return selectionPoint{}, false
	}
	col := msg.X
	if col < 0 {
		col = 0
	}
	return selectionPoint{line: line, col: col}, true
}

func (m model) itemAtLine(line int) (int, bool) {
	for _, r := range m.hitRegions {
		if line >= r.start && line < r.end {
			return r.itemIdx, true
		}
	}
	return -1, false
}

func (m model) artifactAtLine(line int) (events.Artifact, bool) {
	for _, r := range m.artifactHits {
		if line < r.start || line >= r.end {
			continue
		}
		if r.itemIdx < 0 || r.itemIdx >= len(m.tr.Items) {
			return events.Artifact{}, false
		}
		artifacts := m.tr.Items[r.itemIdx].Artifacts
		if r.artifactIdx < 0 || r.artifactIdx >= len(artifacts) {
			return events.Artifact{}, false
		}
		return artifacts[r.artifactIdx], true
	}
	return events.Artifact{}, false
}

func (m model) openArtifactViewer(artifact events.Artifact) (tea.Model, tea.Cmd) {
	if artifact.Path == "" {
		return m, nil
	}
	m.fileViewer = fileViewerState{
		open:     true,
		loading:  true,
		artifact: artifact,
		vp:       viewport.New(viewport.WithWidth(max(20, m.width-4)), viewport.WithHeight(max(5, m.screenHeight()-4))),
	}
	return m, m.loadArtifactContentCmd(artifact.Path)
}

func (m model) loadArtifactContentCmd(path string) tea.Cmd {
	sessionID := first(m.info.SessionID, m.tr.SessionID)
	return func() tea.Msg {
		content, err := m.backend.ReadArtifactContent(m.ctx, sessionID, path)
		if err != nil {
			return artifactContentLoadedMsg{path: path, err: err}
		}
		if content.Path == "" {
			content.Path = path
		}
		return artifactContentLoadedMsg{path: content.Path, content: content.Content}
	}
}

func (m model) applyArtifactContentLoaded(msg artifactContentLoadedMsg) (tea.Model, tea.Cmd) {
	if msg.path == "" {
		msg.path = m.fileViewer.artifact.Path
	}
	if !m.fileViewer.open || msg.path != m.fileViewer.artifact.Path {
		return m, nil
	}
	m.fileViewer.loading = false
	if msg.err != nil {
		m.fileViewer.err = msg.err.Error()
	} else {
		m.fileViewer.content = msg.content
		m.fileViewer.err = ""
	}
	m.layoutFileViewer()
	return m, nil
}

func (m *model) layoutFileViewer() {
	if !m.fileViewer.open {
		return
	}
	w := max(20, m.width-4)
	h := max(5, m.screenHeight()-4)
	m.fileViewer.vp.SetWidth(w)
	m.fileViewer.vp.SetHeight(h)
	m.fileViewer.vp.SetContent(m.renderFileViewerContent(w))
}

func (m model) handleFileViewerKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc", "q":
		m.fileViewer = fileViewerState{}
		return m, nil
	case "ctrl+c":
		m.quitting = true
		m.cancel()
		return m, tea.Quit
	}
	var cmd tea.Cmd
	m.fileViewer.vp, cmd = m.fileViewer.vp.Update(msg)
	return m, cmd
}

func (m model) handleFileViewerMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	switch msg.(type) {
	case tea.MouseWheelMsg:
		var cmd tea.Cmd
		m.fileViewer.vp, cmd = m.fileViewer.vp.Update(msg)
		return m, cmd
	default:
		return m, nil
	}
}

// renderAgentMarkdown returns the rendered markdown for an agent message block,
// memoized by width+content. Markdown rendering (goldmark + chroma syntax
// highlighting) is the dominant per-event cost; caching finalized blocks keeps
// the UI loop from re-highlighting the entire transcript on every streamed
// event. The cache is bounded implicitly by the number of distinct
// (width, content) blocks in a session and cleared on resize.
func (m *model) renderAgentMarkdown(content string, width int) string {
	if m.mdCache == nil {
		m.mdCache = make(map[string]string)
	}
	// Key on width + content. A NUL separator avoids collisions between the
	// width digits and content. Streaming (last) blocks change content every
	// event, so they naturally get a fresh entry each time; finalized blocks
	// are stable and hit the cache.
	key := strconv.Itoa(width) + "\x00" + content
	if cached, ok := m.mdCache[key]; ok {
		return cached
	}
	out := render.Markdown(content, width, m.theme.RenderStyles())
	m.mdCache[key] = out
	return out
}

func (m *model) renderTranscript() (string, []hitRegion, []artifactHit) {
	var b strings.Builder
	var hits []hitRegion
	var artifactHits []artifactHit
	var plainLines []string
	var contentSpans [][2]int
	th := m.theme
	cw := contentWidth(m.transcriptWidth())
	lineNo := 0

	if m.itemRenderCache == nil {
		m.itemRenderCache = make(map[string]renderedBlock)
	}
	// usedCacheKeys tracks every cache key referenced in this render pass.
	// After the loop we evict any entry not touched this pass (e.g. orphaned
	// entries from toggled expand/collapse states, or compacted-away items).
	usedCacheKeys := make(map[string]struct{}, len(m.itemRenderCache))

	// buildPlainSpanned computes the ANSI-stripped plain lines and content spans
	// for a padded block. It is called when building a new cache entry.
	buildPlainSpanned := func(block string, spanFor func(i int, plain string) [2]int) ([]string, [][2]int) {
		if block == "" {
			return nil, nil
		}
		var pl []string
		var cs [][2]int
		for i, line := range strings.Split(block, "\n") {
			plain := stripANSI(line)
			pl = append(pl, plain)
			total := len([]rune(plain))
			span := [2]int{0, total}
			if spanFor != nil {
				span = spanFor(i, plain)
			}
			span[0] = clamp(span[0], 0, total)
			span[1] = clamp(span[1], 0, total)
			if span[0] > span[1] {
				span[0], span[1] = span[1], span[0]
			}
			cs = append(cs, span)
		}
		return pl, cs
	}

	// appendPlainSpanned appends pre-computed plain lines and spans.
	appendPlainSpanned := func(pl []string, cs [][2]int) {
		plainLines = append(plainLines, pl...)
		contentSpans = append(contentSpans, cs...)
	}

	// appendBlockSpanned renders block into the transcript. spanFor (optional)
	// declares per-line content spans relative to the *padded* block so
	// drag-to-copy can exclude decorative chrome. When spanFor is nil the whole
	// line is treated as content.
	appendBlockSpanned := func(itemIdx int, kind events.ItemKind, block string, spanFor func(i int, plain string) [2]int) int {
		if block == "" {
			return lineNo
		}
		// Trailing newline normalization: count lines before padding.
		block = strings.TrimRight(block, "\n")
		rawPadded := padBlock(block)
		// Only apply selection highlighting to blocks that intersect the
		// selection range. This reduces the O(all-items) ANSI-strip+rebuild
		// cost to O(selected items) during drag selection.
		n := lineCount(rawPadded)
		blockEnd := lineNo + n
		if m.selectionIntersectsLines(lineNo, blockEnd) {
			rawPadded = m.applySelectionToBlock(rawPadded, lineNo)
		}
		padded := m.paintTranscriptBlock(rawPadded)
		start := lineNo
		b.WriteString(padded)
		b.WriteString("\n")
		pl, cs := buildPlainSpanned(padded, spanFor)
		appendPlainSpanned(pl, cs)
		gap := m.paintRow("", m.transcriptWidth())
		b.WriteString(gap)
		b.WriteString("\n") // vertical gap between messages
		plainLines = append(plainLines, stripANSI(gap))
		contentSpans = append(contentSpans, [2]int{0, 0})
		lineNo += n + 1 // block lines + one blank separator row
		hits = append(hits, hitRegion{start: start, end: start + n, itemIdx: itemIdx, kind: kind})
		return start
	}

	appendBlock := func(itemIdx int, kind events.ItemKind, block string) int {
		return appendBlockSpanned(itemIdx, kind, block, nil)
	}

	// useCached replays a cached renderedBlock into the output. If a selection
	// is active and intersects the block's line range, we re-apply the
	// selection highlight to the cached raw block (cheap — only for the few
	// blocks in the selected region). All other blocks use the cached output
	// verbatim, skipping all string work. key is recorded in usedCacheKeys so
	// the eviction pass at the end of the loop does not remove this entry.
	useCached := func(itemIdx int, kind events.ItemKind, key string, cached renderedBlock) int {
		raw := cached.raw
		n := cached.lineCount - 1 // lineCount includes the gap separator
		blockEnd := lineNo + n
		var painted string
		if m.selectionIntersectsLines(lineNo, blockEnd) {
			// Re-apply selection only for this block (rare fast path).
			highlighted := m.applySelectionToBlock(raw, lineNo)
			painted = m.paintTranscriptBlock(highlighted)
		} else {
			painted = cached.painted
		}
		start := lineNo
		b.WriteString(painted)
		b.WriteString("\n")
		appendPlainSpanned(cached.plainLines, cached.spans)
		// Gap row (empty painted row for visual separation).
		gap := m.paintRow("", m.transcriptWidth())
		b.WriteString(gap)
		b.WriteString("\n")
		plainLines = append(plainLines, stripANSI(gap))
		contentSpans = append(contentSpans, [2]int{0, 0})
		lineNo += cached.lineCount
		hits = append(hits, hitRegion{start: start, end: start + n, itemIdx: itemIdx, kind: kind})
		usedCacheKeys[key] = struct{}{}
		return start
	}

	// buildAndCache renders a block, stores the result in the item render
	// cache under key, and returns the start line. This is the slow path
	// (used only for cache misses, i.e. newly added or changed items).
	buildAndCache := func(itemIdx int, kind events.ItemKind, key, block string, spanFor func(i int, plain string) [2]int) int {
		if block == "" {
			return lineNo
		}
		block = strings.TrimRight(block, "\n")
		rawPadded := padBlock(block)
		n := lineCount(rawPadded)
		blockEnd := lineNo + n
		rawForCache := rawPadded // save before possible selection mutation
		if m.selectionIntersectsLines(lineNo, blockEnd) {
			rawPadded = m.applySelectionToBlock(rawPadded, lineNo)
		}
		painted := m.paintTranscriptBlock(rawPadded)
		paintedClean := m.paintTranscriptBlock(rawForCache) // selection-free for cache
		start := lineNo
		b.WriteString(painted)
		b.WriteString("\n")
		pl, cs := buildPlainSpanned(painted, spanFor)
		appendPlainSpanned(pl, cs)
		gap := m.paintRow("", m.transcriptWidth())
		b.WriteString(gap)
		b.WriteString("\n")
		plainLines = append(plainLines, stripANSI(gap))
		contentSpans = append(contentSpans, [2]int{0, 0})
		lineNo += n + 1
		hits = append(hits, hitRegion{start: start, end: start + n, itemIdx: itemIdx, kind: kind})
		// Build cache entry using the selection-free painted block and plain
		// lines derived from the unselected raw block.
		plClean, csClean := buildPlainSpanned(paintedClean, spanFor)
		m.itemRenderCache[key] = renderedBlock{
			raw:        rawForCache,
			painted:    paintedClean,
			plainLines: plClean,
			spans:      csClean,
			lineCount:  n + 1,
		}
		usedCacheKeys[key] = struct{}{}
		return start
	}

	// isLastStreamingAgent returns true if this is the last ItemAgent that is
	// still being streamed (its content is changing every event). Such items
	// must bypass the cache to stay current.
	lastStreamingAgentIdx := -1
	if m.tr.Streaming {
		for i := len(m.tr.Items) - 1; i >= 0; i-- {
			if m.tr.Items[i].Kind == events.ItemAgent {
				lastStreamingAgentIdx = i
				break
			}
		}
	}

	for i, it := range m.tr.Items {
		it = botEmployeeItem(it, m.botSelected())
		switch it.Kind {
		case events.ItemUser:
			// User bubbles are cacheable (content never changes after submit).
			cacheKey := itemCacheKey(cw, it.Kind, it.Content, it.Expanded, "", "")
			if cached, ok := m.itemRenderCache[cacheKey]; ok {
				useCached(i, it.Kind, cacheKey, cached)
			} else {
				buildAndCache(i, it.Kind, cacheKey, m.renderUserBubble(it.Content, it.Expanded, cw), userBubbleContentSpan)
			}

		case events.ItemAgent:
			content := strings.TrimRight(it.Content, "\n")
			if content == "" {
				continue
			}
			// Provisional interstitial text and the currently-streaming agent
			// bubble bypass the cache — their content changes every event.
			if it.Provisional || i == lastStreamingAgentIdx {
				if it.Provisional {
					appendBlock(i, it.Kind, m.renderThinkingBubble(content, cw))
				} else {
					md := m.renderAgentMarkdown(content, cw)
					if md == "" {
						md = th.Agent.Width(cw).Render(content)
					}
					md = m.applyRoutingBadge(md, cw, it)
					appendBlockSpanned(i, it.Kind, md, codeGutterContentSpan)
				}
				continue
			}
			// Finalized agent items are cacheable.
			md := m.renderAgentMarkdown(content, cw)
			if md == "" {
				md = th.Agent.Width(cw).Render(content)
			}
			md = m.applyRoutingBadge(md, cw, it)
			cacheKey := itemCacheKey(cw, it.Kind, md, it.Expanded, it.RoutingTier, it.RoutingModel)
			if cached, ok := m.itemRenderCache[cacheKey]; ok {
				useCached(i, it.Kind, cacheKey, cached)
			} else {
				buildAndCache(i, it.Kind, cacheKey, md, codeGutterContentSpan)
			}

		case events.ItemThinking:
			appendBlock(i, it.Kind, m.renderThinkingBubble(it.Content, cw))

		case events.ItemActivity:
			// Activity folds change while tools are running (steps added); only
			// cache when all steps are complete (no "running" step).
			hasRunning := false
			for _, s := range it.Steps {
				if s.Status == "running" {
					hasRunning = true
					break
				}
			}
			if hasRunning || m.tr.Streaming {
				appendBlockSpanned(i, it.Kind, m.renderActivity(it, cw), codeGutterContentSpan)
			} else {
				// Include step digest in cache key to prevent collisions between activities
				// with identical summaries but different steps (e.g., "Read 1 file" vs different files).
				cacheKey := itemCacheKey(cw, it.Kind, it.Content+it.Summary+stepsCacheDigest(it.Steps), it.Expanded, it.RoutingTier, it.RoutingModel)
				if cached, ok := m.itemRenderCache[cacheKey]; ok {
					useCached(i, it.Kind, cacheKey, cached)
				} else {
					buildAndCache(i, it.Kind, cacheKey, m.renderActivity(it, cw), codeGutterContentSpan)
				}
			}

		case events.ItemFileDiff:
			// Include ToolName and args digest when DiffVerification is empty (fallback path).
			// This prevents collisions between file-diffs with same content but different
			// args (which are used by DiffFromToolArgs when verification_context is unavailable).
			suffix := it.DiffVerification
			if suffix == "" {
				suffix = it.ToolName + argsCacheDigest(it.Args)
			}
			cacheKey := itemCacheKey(cw, it.Kind, it.Content+suffix, it.Expanded, "", "")
			if cached, ok := m.itemRenderCache[cacheKey]; ok {
				useCached(i, it.Kind, cacheKey, cached)
			} else {
				buildAndCache(i, it.Kind, cacheKey, m.renderFileDiff(it, cw), codeGutterContentSpan)
			}

		case events.ItemSystem:
			cacheKey := itemCacheKey(cw, it.Kind, it.Content, false, "", "")
			if cached, ok := m.itemRenderCache[cacheKey]; ok {
				useCached(i, it.Kind, cacheKey, cached)
			} else {
				buildAndCache(i, it.Kind, cacheKey, th.System.Width(cw).Render(it.Content), nil)
			}

		case events.ItemCompaction:
			cacheKey := itemCacheKey(cw, it.Kind, it.Content, false, "", "")
			if cached, ok := m.itemRenderCache[cacheKey]; ok {
				useCached(i, it.Kind, cacheKey, cached)
			} else {
				buildAndCache(i, it.Kind, cacheKey, th.System.Width(cw).Render(it.Content), nil)
			}

		case events.ItemError:
			cacheKey := itemCacheKey(cw, it.Kind, it.Content, false, "", "")
			if cached, ok := m.itemRenderCache[cacheKey]; ok {
				useCached(i, it.Kind, cacheKey, cached)
			} else {
				buildAndCache(i, it.Kind, cacheKey, th.Error.Width(cw).Render(it.Content), nil)
			}

		case events.ItemApproval:
			if it.ApprovalKind == "plan" {
				continue // plan approval shown in footer, not transcript
			}
			// Approval items are interactive (cursor changes) — skip cache.
			var ab strings.Builder
			ab.WriteString(th.Approval.Width(cw).Render("⚠ " + it.Content))
			if len(it.Options) > 0 {
				ab.WriteByte('\n')
				ab.WriteString(th.Muted.Width(cw).Render("Options: " + strings.Join(it.Options, " / ")))
			}
			ab.WriteByte('\n')
			ab.WriteString(th.Muted.Width(cw).Render("Type Yes or No (or an option) and press Enter."))
			appendBlock(i, it.Kind, ab.String())

		case events.ItemNetworkDenial:
			// Network denial items are interactive — skip cache.
			appendBlock(i, it.Kind, m.renderNetworkDenialTranscript(it, cw))

		case events.ItemArtifact:
			cacheKey := itemCacheKey(cw, it.Kind, it.Content+it.Path, false, "", "")
			if cached, ok := m.itemRenderCache[cacheKey]; ok {
				start := useCached(i, it.Kind, cacheKey, cached)
				// Artifact hit regions within the block are re-derived from the
				// cached block. Since the artifact list is stable, we re-render
				// only to get the row indices — the painted output comes from cache.
				_, rows := m.renderArtifactList(it, cw)
				for _, row := range rows {
					artifactHits = append(artifactHits, artifactHit{
						start:       start + row.line,
						end:         start + row.line + 1,
						itemIdx:     i,
						artifactIdx: row.artifactIdx,
					})
				}
			} else {
				block, rows := m.renderArtifactList(it, cw)
				start := buildAndCache(i, it.Kind, cacheKey, block, nil)
				for _, row := range rows {
					artifactHits = append(artifactHits, artifactHit{
						start:       start + row.line,
						end:         start + row.line + 1,
						itemIdx:     i,
						artifactIdx: row.artifactIdx,
					})
				}
			}

		case events.ItemDelegation:
			// Delegation items update frequently (live timer, task state) — skip cache.
			appendBlock(i, it.Kind, m.renderDelegationItem(it, cw))

		case events.ItemPlan:
			approvalState := ""
			if it.PlanStatus == events.PlanPending {
				// Pending cards contain controls: content alone cannot cache their cursor.
				approvalState = fmt.Sprintf("%d:%q:%s:%t:%t", m.tr.ApprovalCursor, m.planApprovalOptions(it), m.planPermissionIdentity, m.planApprovalPending, m.info.AutoApprove)
			}
			cacheKey := itemCacheKey(cw, it.Kind, it.Content+string(it.PlanStatus), it.Expanded, approvalState, "")
			if cached, ok := m.itemRenderCache[cacheKey]; ok {
				useCached(i, it.Kind, cacheKey, cached)
			} else {
				buildAndCache(i, it.Kind, cacheKey, m.renderPlanDocument(it, cw), planDocumentContentSpan)
			}
		}
	}
	// Evict cache entries not used in this render pass. This prevents unbounded
	// growth from orphaned entries (e.g., the opposite expand/collapse state of
	// a toggled item, or items removed by a /compact). The map stays bounded to
	// at most len(m.tr.Items) entries after each full render.
	for k := range m.itemRenderCache {
		if _, used := usedCacheKeys[k]; !used {
			delete(m.itemRenderCache, k)
		}
	}
	m.transcriptPlainLines = plainLines
	m.transcriptContentSpans = contentSpans
	return b.String(), hits, artifactHits
}

const (
	ansiReset       = "\x1b[0m"
	ansiResetShort  = "\x1b[m"
	ansiTrueBlackBG = "\x1b[48;2;17;20;22m"
	ansiDefaultBG   = "\x1b[49m"
)

func (m model) paintTranscriptBlock(block string) string {
	if m.theme.NoColor || block == "" {
		return block
	}
	lines := strings.Split(block, "\n")
	for i, line := range lines {
		lines[i] = m.paintRow(line, m.transcriptWidth())
	}
	return strings.Join(lines, "\n")
}

func (m model) paintRow(line string, width int) string {
	if m.theme.NoColor {
		return line
	}
	if width < 1 {
		width = m.width
	}
	line = m.theme.restoreCanvas(line)
	w := lipgloss.Width(line)
	if w < width {
		line += m.theme.backgroundSGR() + strings.Repeat(" ", width-w)
	}
	return m.theme.backgroundSGR() + line + ansiDefaultBG
}

// renderThinkingBubble is the mid-turn sticky agent slot (replaces between tools).
func (m model) renderThinkingBubble(content string, width int) string {
	th := m.theme
	label := th.Muted.Italic(true).Render("Thinking")
	body := strings.TrimSpace(content)
	if body == "" {
		return label + th.Muted.Render("…")
	}
	// Single compact preview line + full muted body (still one bubble, not final response).
	preview := body
	// Soft-wrap muted text; keep visual distinction from final agent markdown.
	wrapped := th.Muted.Width(width).Render(preview)
	return label + "\n" + wrapped
}

type artifactRow struct {
	line        int
	artifactIdx int
}

func (m model) renderArtifactList(it events.Item, width int) (string, []artifactRow) {
	th := m.theme
	artifacts := it.Artifacts
	if len(artifacts) == 0 && it.Path != "" {
		artifacts = []events.Artifact{{Path: it.Path, FileName: artifactDisplayName(events.Artifact{Path: it.Path})}}
	}
	if len(artifacts) == 0 {
		return "", nil
	}

	var b strings.Builder
	rows := make([]artifactRow, 0, len(artifacts))
	header := fmt.Sprintf("Files generated (%d)", len(artifacts))
	b.WriteString(th.Header.Render(header))
	b.WriteString(th.Muted.Render("  click to open · esc closes viewer"))
	for i, artifact := range artifacts {
		b.WriteByte('\n')
		line := fmt.Sprintf("  📄 %s", artifactDisplayName(artifact))
		meta := artifactMeta(artifact)
		if meta != "" {
			line += "  · " + meta
		}
		if artifact.IsReport {
			line += "  report"
		}
		if lipgloss.Width(line) > width {
			line = truncateToWidth(line, width)
		}
		b.WriteString(th.Text.Render(line))
		rows = append(rows, artifactRow{line: i + 1, artifactIdx: i})
	}
	return b.String(), rows
}

func artifactDisplayName(artifact events.Artifact) string {
	if artifact.ReportTitle != "" {
		return artifact.ReportTitle
	}
	if artifact.FileName != "" {
		return artifact.FileName
	}
	base := filepath.Base(artifact.Path)
	if base == "." || base == string(filepath.Separator) || base == "" {
		return artifact.Path
	}
	return base
}

func artifactMeta(artifact events.Artifact) string {
	parts := make([]string, 0, 3)
	if artifact.FileType != "" && artifact.FileType != "File" {
		parts = append(parts, artifact.FileType)
	}
	if artifact.ToolName != "" {
		parts = append(parts, artifact.ToolName)
	}
	if artifact.Path != "" {
		parts = append(parts, artifact.Path)
	}
	return strings.Join(parts, " · ")
}

func artifactIsMarkdown(artifact events.Artifact) bool {
	if strings.EqualFold(artifact.FileType, "Markdown") {
		return true
	}
	switch strings.ToLower(filepath.Ext(artifact.Path)) {
	case ".md", ".markdown", ".mdown", ".mkd":
		return true
	default:
		return false
	}
}

func artifactLanguage(artifact events.Artifact) string {
	switch strings.ToLower(filepath.Ext(artifact.Path)) {
	case ".go":
		return "go"
	case ".js", ".jsx":
		return "javascript"
	case ".ts", ".tsx":
		return "typescript"
	case ".py":
		return "python"
	case ".json":
		return "json"
	case ".yaml", ".yml":
		return "yaml"
	case ".html", ".htm":
		return "html"
	case ".css":
		return "css"
	case ".sh", ".bash", ".zsh":
		return "bash"
	case ".sql":
		return "sql"
	default:
		return strings.TrimPrefix(strings.ToLower(filepath.Ext(artifact.Path)), ".")
	}
}

func (m model) renderFileViewer() string {
	if !m.fileViewer.open {
		return ""
	}
	return lipgloss.JoinVertical(lipgloss.Left,
		m.renderFileViewerHeader(),
		m.fileViewer.vp.View(),
	)
}

func (m model) renderFileViewerHeader() string {
	th := m.theme
	w := max(20, m.width)
	artifact := m.fileViewer.artifact
	left := "File · " + artifactDisplayName(artifact)
	if artifact.IsReport {
		left = "Report · " + artifactDisplayName(artifact)
	}
	left = truncateToWidth(left, max(8, w-32))
	right := "esc back · ↑↓ scroll"
	gap := w - lipgloss.Width(left) - lipgloss.Width(right)
	if gap < 1 {
		gap = 1
	}
	return m.paintRow(th.Header.Render(left)+strings.Repeat(" ", gap)+th.Muted.Render(right), w)
}

func (m model) renderFileViewerContent(width int) string {
	th := m.theme
	artifact := m.fileViewer.artifact
	bodyWidth := width - 4
	if bodyWidth < 20 {
		bodyWidth = width
	}
	var content string
	switch {
	case m.fileViewer.loading:
		content = th.Muted.Width(bodyWidth).Render("Loading file…")
	case m.fileViewer.err != "":
		content = th.Error.Width(bodyWidth).Render("Failed to load file: " + m.fileViewer.err)
	case artifactIsMarkdown(artifact):
		content = render.Markdown(m.fileViewer.content, bodyWidth, th.RenderStyles())
		if content == "" {
			content = th.Text.Width(bodyWidth).Render(m.fileViewer.content)
		}
	default:
		content = render.CodeBlock(m.fileViewer.content, artifactLanguage(artifact), bodyWidth, th.RenderStyles(), false)
	}
	return padBlock(content)
}

// renderFileDiff paints a main-thread single-gutter editor-style file change.
// Diffs live outside the tool activity fold so they stay visible while tools
// stay collapsed; the fold holds raw request/response only.
func (m model) renderFileDiff(it events.Item, width int) string {
	rs := m.theme.RenderStyles()
	name := it.ToolName
	if name == "" {
		name = "edit_file"
	}
	// Prefer verification_context from the tool (stored on the item).
	if it.DiffVerification != "" {
		if out := render.RenderVerificationDiff(it.DiffVerification, it.Path, width, true, m.workDir, rs); out != "" {
			return out
		}
	}
	// Fallback: build from args (old_string/new_string/content).
	return render.DiffFromToolArgs(name, it.Args, width, true, m.workDir, rs)
}

// renderActivity builds collapsed summary (+N/−M) and expanded raw tool detail.
func (m model) renderActivityCollapsedPreview(steps []events.ToolStep, width int) string {
	if len(steps) == 0 {
		return ""
	}
	var b strings.Builder
	for i := 0; i < len(steps); i++ {
		step := render.ToolStep{Name: steps[i].Name, Args: steps[i].Args, Result: steps[i].Result, Status: steps[i].Status}
		b.WriteByte('\n')
		line := collapsedToolLine("  "+render.ToolDetailLine(step), width)
		if steps[i].Status == "error" {
			b.WriteString(m.theme.Error.Width(width).Render(line))
		} else {
			b.WriteString(m.theme.Muted.Width(width).Render(line))
		}
	}
	b.WriteByte('\n')
	b.WriteString(m.theme.Hint.Width(width).Render("  click to expand details"))
	return b.String()
}

func collapsedToolLine(line string, width int) string {
	line = strings.Join(strings.Fields(stripANSI(line)), " ")
	if width > 0 && lipgloss.Width(line) > width {
		line = truncateToWidth(line, width)
	}
	return line
}

func (m model) renderNetworkDenialTranscript(it events.Item, width int) string {
	th := m.theme
	denial, ok := firstNetworkDenial(&it)
	var b strings.Builder
	b.WriteString(th.Approval.Width(width).Render("⚠ Network access blocked"))
	if ok {
		b.WriteByte('\n')
		line := "Endpoint: " + endpointLabel(denial.Host, denial.Port)
		if denial.Binary != "" {
			line += " via " + denial.Binary
		}
		b.WriteString(th.Muted.Width(width).Render(line))
	}
	b.WriteByte('\n')
	b.WriteString(th.Muted.Width(width).Render("Choose in the authorization prompt below."))
	return b.String()
}

func (m model) renderActivity(it events.Item, width int) string {
	th := m.theme
	rs := th.RenderStyles()
	steps := make([]render.ToolStep, 0, len(it.Steps))
	for _, s := range it.Steps {
		steps = append(steps, render.ToolStep{
			Name:   s.Name,
			Args:   s.Args,
			Result: s.Result,
			Status: s.Status,
		})
	}
	streaming := false
	for _, s := range steps {
		if s.Status == "running" {
			streaming = true
			break
		}
	}
	summary := render.ActivitySummary(steps, streaming)
	if summary == "" {
		summary = it.Summary
	}
	if summary == "" {
		summary = "Tools"
	}
	stats := render.StatsFromSteps(steps)
	statsStr := render.FormatStats(stats, rs)

	lead := "▸ "
	if it.Expanded {
		lead = "▾ "
	}
	head := th.Activity.Render(lead + summary)
	if statsStr != "" {
		// Right-align metrics on the same row when width allows.
		pad := width - lipgloss.Width(head) - lipgloss.Width(statsStr) - 1
		if pad < 1 {
			pad = 1
		}
		head = head + th.Background.Render(strings.Repeat(" ", pad)) + statsStr
	}

	// Append routing badge when Auto mode is active (icon-only to avoid overflow).
	// Uses per-item routing info so historical items keep their original badge.
	// 🧠 strong · ⚙️ medium · ⚡ weak
	if it.RoutingModel != "" {
		var routingBadge string
		switch it.RoutingTier {
		case "strong":
			routingBadge = " \U0001f9e0"
		case "medium":
			routingBadge = " \u2699\ufe0f"
		default:
			routingBadge = " \u26a1"
		}
		badgeR := th.Muted.Render(routingBadge)
		head = head + badgeR
	}

	if !it.Expanded {
		return head + m.renderActivityCollapsedPreview(it.Steps, width)
	}

	var b strings.Builder
	b.WriteString(head)
	for idx, s := range it.Steps {
		b.WriteByte('\n')
		line := render.ToolStatusLabel(s.Status) + "  " + render.ToolDisplayName(s.Name)
		if idx == len(it.Steps)-1 && s.Status == "running" {
			b.WriteString(th.Activity.Width(width).Render("  " + line))
		} else if s.Status == "error" {
			b.WriteString(th.Error.Width(width).Render("  " + line))
		} else {
			b.WriteString(th.Muted.Width(width).Render("  " + line))
		}

		step := render.ToolStep{Name: s.Name, Args: s.Args, Result: s.Result, Status: s.Status}
		if detail := render.ToolDetailBody(step, width-4); detail != "" {
			b.WriteByte('\n')
			b.WriteString(th.Muted.Width(width).Render("    " + detail))
		}
		// Raw request (args) — file diffs are main-thread ItemFileDiff, not here.
		if argsPreview := render.ToolArgsPreview(step, width-6); argsPreview != "" {
			b.WriteByte('\n')
			b.WriteString(th.Muted.Width(width).Render("    request:"))
			for _, ln := range strings.Split(argsPreview, "\n") {
				b.WriteByte('\n')
				b.WriteString(th.Muted.Width(width).Render("    " + ln))
			}
		}
		// Raw response (result JSON / text).
		if preview := render.ToolResultPreview(step, width-6); preview != "" {
			b.WriteByte('\n')
			b.WriteString(th.Muted.Width(width).Render("    response:"))
			for _, ln := range strings.Split(preview, "\n") {
				b.WriteByte('\n')
				style := th.Muted
				if s.Status == "error" {
					style = th.Error
				}
				b.WriteString(style.Width(width).Render("    " + ln))
			}
		}
	}
	return b.String()
}

// userBubbleContentSpan returns the [start,end) rune-column range of real
// content within a rendered (padded) user-bubble line, excluding the box
// border, interior padding, and any embedded expand/collapse hint. It is used
// so drag-to-copy yields the prompt text alone rather than the surrounding
// chrome. Border rows (┌─┐ / └─┘) and any line without a pair of vertical
// borders contribute no copyable content.
//
// A padded body line looks like: "<margin>│  <content><pad>│". We locate the
// first and last vertical border rune, then trim the interior padding spaces
// that the bubble adds inside the borders.
func userBubbleContentSpan(_ int, plain string) [2]int {
	runes := []rune(plain)
	first := -1
	last := -1
	for i, r := range runes {
		if r == '│' {
			if first == -1 {
				first = i
			}
			last = i
		}
	}
	// Border/decoration rows (top/bottom) have no interior verticals, or only
	// the corner glyphs — either way there is no body content to copy.
	if first == -1 || last <= first {
		return [2]int{0, 0}
	}
	start := first + 1
	end := last
	// Trim the interior padding the bubble inserts inside the borders so the
	// copied text starts and ends at the actual content, not the spaces.
	for start < end && runes[start] == ' ' {
		start++
	}
	for end > start && runes[end-1] == ' ' {
		end--
	}
	return [2]int{start, end}
}

// codeGutterContentSpan returns the [start,end) rune-column range of real
// content within a rendered code block or diff line, excluding the line-number
// gutter prefix. Used for drag-to-copy selection so that copying code doesn't
// include "  205 │ " decorative chrome.
//
// Lines with a │ gutter get their prefix stripped (up to and including "│ ");
// lines without (prose, headers like "◆ go") keep their full width as content.
// Diff markers (+/−) after the gutter are preserved as they carry meaning.
func codeGutterContentSpan(_ int, plain string) [2]int {
	runes := []rune(plain)
	total := len(runes)
	if total == 0 {
		return [2]int{0, 0}
	}

	// Find the first │ — this is the gutter separator in code blocks and diffs.
	pipeIdx := -1
	for i, r := range runes {
		if r == '│' {
			pipeIdx = i
			break
		}
	}

	// No pipe: this is a prose line, header ("◆ go"), or separator — full width.
	if pipeIdx < 0 {
		return [2]int{0, total}
	}

	// Start after the pipe. Skip one space that always follows "│ ".
	start := pipeIdx + 1
	if start < total && runes[start] == ' ' {
		start++
	}

	// Trim trailing whitespace (padding).
	end := total
	for end > start && runes[end-1] == ' ' {
		end--
	}

	if start >= end {
		return [2]int{0, 0}
	}
	return [2]int{start, end}
}

// renderUserBubble paints a full-width warm accent rectangle around the user
// message. The interior stays black, not filled gray. Long messages remain
// height-capped unless expanded; the expand/collapse cue is embedded in the
// bottom border near the bottom-right.
// stickyUserMessage returns the content and item-index of the user message
// that should be shown as a sticky header, or ("", -1) if no pinning is needed.
// The pinned message is the last ItemUser whose hit region ends at or before
// the viewport's current top line (i.e., the entire user bubble is above the
// visible area).
func (m model) stickyUserMessage() string {
	if m.tr == nil || len(m.hitRegions) == 0 {
		return ""
	}
	topLine := m.vp.YOffset()
	if topLine <= 0 {
		return ""
	}
	result := ""
	for _, r := range m.hitRegions {
		if r.kind != events.ItemUser {
			continue
		}
		// The user bubble must be entirely above the viewport top.
		if r.end <= topLine {
			if r.itemIdx >= 0 && r.itemIdx < len(m.tr.Items) {
				result = m.tr.Items[r.itemIdx].Content
			}
		}
	}
	return result
}

// stickyUserItemIdx returns the item index of the currently pinned user
// message, or -1 if none is pinned. Used to detect when the pinned item
// changes (so stickyExpanded can be reset).
func (m model) stickyUserItemIdx() int {
	if m.tr == nil || len(m.hitRegions) == 0 {
		return -1
	}
	topLine := m.vp.YOffset()
	if topLine <= 0 {
		return -1
	}
	result := -1
	for _, r := range m.hitRegions {
		if r.kind != events.ItemUser {
			continue
		}
		if r.end <= topLine {
			result = r.itemIdx
		}
	}
	return result
}

// renderStickyUserHeader renders a compact user message header for display as
// a pinned strip above the viewport. When expanded is false it shows a single
// truncated content line; when expanded it shows the full user bubble (using
// renderUserBubble with the expanded flag set). It uses the same bronze-border
// styling as the inline user bubble.
func (m model) renderStickyUserHeader(content string, width int, expanded bool) string {
	if expanded {
		// Show the full user bubble in expanded form, reusing renderUserBubble.
		return m.renderUserBubble(content, true, width)
	}

	if width < 10 {
		width = 10
	}
	// inner = width - border(2) - padding(4)
	inner := width - 6
	if inner < 4 {
		inner = 4
	}

	// Take only the first logical line of the content, then truncate to inner.
	line := content
	if idx := strings.IndexByte(line, '\n'); idx >= 0 {
		line = line[:idx]
	}
	line = strings.TrimSpace(line)
	if lipgloss.Width(line) > inner {
		line = truncateToWidth(line, inner)
	}
	// Right-pad to fill inner width.
	pad := inner - lipgloss.Width(line)
	if pad < 0 {
		pad = 0
	}

	border := m.theme.UserBorder
	text := m.theme.Text
	bg := m.theme.Background

	// Bottom border hint showing that double-click expands.
	hint := " double-click to expand "
	if lipgloss.Width(hint) > width-8 {
		hint = ""
	}

	var b strings.Builder
	b.WriteString(border.Render("┌" + strings.Repeat("─", width-2) + "┐"))
	b.WriteByte('\n')
	b.WriteString(border.Render("│"))
	b.WriteString(bg.Render("  "))
	b.WriteString(text.Render(line))
	b.WriteString(bg.Render(strings.Repeat(" ", pad+2)))
	b.WriteString(border.Render("│"))
	b.WriteByte('\n')
	b.WriteString(m.renderUserBubbleBottomBorder(width, hint, border, bg))
	return b.String()
}

func (m model) renderUserBubble(content string, expanded bool, width int) string {
	content = strings.TrimSpace(content)
	if content == "" {
		return ""
	}
	if width < 18 {
		width = 18
	}
	inner := width - 6 // left/right border + two-space horizontal padding
	if inner < 8 {
		inner = 8
	}

	fullBody := wrapPlain(content, inner)
	fullBodyLines := lineCount(fullBody)

	body := fullBody
	var hint string
	switch {
	case !expanded && fullBodyLines > userBubbleMaxLines:
		cut, _ := truncateVisualLines(fullBody, userBubbleMaxLines, "")
		body = strings.TrimRight(cut, "\n")
		hint = "… double-click to expand"
	case expanded && fullBodyLines > userBubbleMaxLines:
		body = fullBody
		hint = "… double-click to collapse"
	}

	border := m.theme.UserBorder
	text := m.theme.Text
	bg := m.theme.Background

	var b strings.Builder
	b.WriteString(border.Render("┌" + strings.Repeat("─", width-2) + "┐"))
	for _, line := range strings.Split(strings.TrimRight(body, "\n"), "\n") {
		b.WriteByte('\n')
		lineW := lipgloss.Width(line)
		if lineW > inner {
			line = truncateToWidth(line, inner)
			lineW = lipgloss.Width(line)
		}
		pad := inner - lineW
		if pad < 0 {
			pad = 0
		}
		b.WriteString(border.Render("│"))
		b.WriteString(bg.Render("  "))
		b.WriteString(text.Render(line))
		b.WriteString(bg.Render(strings.Repeat(" ", pad+2)))
		b.WriteString(border.Render("│"))
	}
	b.WriteByte('\n')
	b.WriteString(m.renderUserBubbleBottomBorder(width, hint, border, bg))
	return b.String()
}

func (m model) renderUserBubbleBottomBorder(width int, hint string, border lipgloss.Style, bg lipgloss.Style) string {
	if hint == "" || width < 32 {
		return border.Render("└" + strings.Repeat("─", width-2) + "┘")
	}
	hint = " " + hint + " "
	maxHint := width - 8
	if lipgloss.Width(hint) > maxHint {
		hint = truncateToWidth(hint, maxHint)
	}
	hintW := lipgloss.Width(hint)
	lineW := width - 2 - hintW
	if lineW < 2 {
		lineW = 2
	}
	leftW := lineW - 1
	rightW := 1
	return border.Render("└"+strings.Repeat("─", leftW)) +
		bg.Render(m.theme.UserExpandHint.Render(hint)) +
		border.Render(strings.Repeat("─", rightW)+"┘")
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

func (m model) View() tea.View {
	var content string
	if m.quitting {
		content = ""
	} else if !m.ready {
		content = m.paintBackground("\n  Initializing Astonish…\n")
	} else {
		content = m.viewContent()
	}
	v := tea.NewView(content)
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	return v
}

func (m model) viewContent() string {
	if m.workspacePicker.open {
		return m.paintBackground(lipgloss.Place(m.width, m.screenHeight(), lipgloss.Center, lipgloss.Center, m.renderWorkspacePicker(), lipgloss.WithWhitespaceStyle(m.theme.Background)))
	}
	if m.reintegrate.stage == reintegrateConfirmStash {
		return m.paintBackground(lipgloss.Place(m.width, m.screenHeight(), lipgloss.Center, lipgloss.Center, m.renderReintegratePrompt(), lipgloss.WithWhitespaceStyle(m.theme.Background)))
	}
	if m.permissions.open {
		return m.paintBackground(lipgloss.Place(m.width, m.screenHeight(), lipgloss.Center, lipgloss.Center, m.renderCodePermissions()))
	}

	if m.themePicker.open {
		return m.paintBackground(lipgloss.Place(m.width, m.screenHeight(), lipgloss.Center, lipgloss.Center, m.renderThemePicker(), lipgloss.WithWhitespaceStyle(m.theme.Background)))
	}
	th := m.theme
	sep := th.Border.Width(m.width).Render(strings.Repeat("─", max(1, m.width)))

	// Completion popups sit just above the composer (filter-as-you-type).
	composerBlock := m.renderComposer()
	if !m.tr.Awaiting && !m.sessions.open && !m.rollback.open && !m.modelPicker.open && !m.webSearchPicker.open && !m.skillsPicker.open {
		switch {
		case m.slash.active && len(m.slash.matches) > 0:
			composerBlock = lipgloss.JoinVertical(lipgloss.Left,
				m.renderSlashCompletion(),
				composerBlock,
			)
		case m.files.active && len(m.files.matches) > 0:
			composerBlock = lipgloss.JoinVertical(lipgloss.Left,
				m.renderFileCompletion(),
				composerBlock,
			)
		}
	}

	body := m.conversationBody(m.vp.Height() + m.stickyHeaderLines + m.compactPlanHeight())
	main := lipgloss.JoinVertical(lipgloss.Left,
		m.renderHeader(), sep, body, sep, m.renderLiveStatus(), composerBlock,
		m.renderFooterMeta(), m.renderHints(),
	)

	// Overlays: sessions / model picker or approval card on top of the main chrome.
	if m.fileViewer.open {
		m.layoutFileViewer()
		return m.paintBackground(m.renderFileViewer())
	}
	if m.delegationDetail.open {
		return m.paintBackground(m.renderDelegationDetail())
	}
	if m.bots.open {
		return m.paintBackground(lipgloss.Place(m.width, m.screenHeight(), lipgloss.Center, lipgloss.Center, m.renderBotsOverlay(), lipgloss.WithWhitespaceChars(" ")))
	}
	if m.sessions.open {
		overlay := m.renderSessionsOverlay()
		return m.paintBackground(lipgloss.Place(m.width, m.screenHeight(), lipgloss.Center, lipgloss.Center, overlay,
			lipgloss.WithWhitespaceChars(" "),
			lipgloss.WithWhitespaceStyle(m.theme.Background),
		))
	}
	if m.modelPicker.open {
		overlay := m.renderModelPickerOverlay()
		return m.paintBackground(lipgloss.Place(m.width, m.screenHeight(), lipgloss.Center, lipgloss.Center, overlay,
			lipgloss.WithWhitespaceChars(" "),
			lipgloss.WithWhitespaceStyle(m.theme.Background),
		))
	}

	if m.webSearchPicker.open {
		overlay := m.renderWebSearchPickerOverlay()
		return m.paintBackground(lipgloss.Place(m.width, m.screenHeight(), lipgloss.Center, lipgloss.Center, overlay,
			lipgloss.WithWhitespaceChars(" "),
			lipgloss.WithWhitespaceStyle(m.theme.Background),
		))
	}
	if m.skillsPicker.open {
		return m.renderSkillsOverlay()
	}
	if m.rollback.open {
		overlay := m.renderRollbackOverlay()
		return m.paintBackground(lipgloss.Place(m.width, m.screenHeight(), lipgloss.Center, lipgloss.Center, overlay,
			lipgloss.WithWhitespaceChars(" "),
			lipgloss.WithWhitespaceStyle(m.theme.Background),
		))
	}
	if m.planPanel.open && m.planLayout() != planLayoutHidden {
		return m.paintBackground(m.renderFullPlanProgress())
	}
	if m.tr.Awaiting {
		it := m.approvalItem()
		if it != nil && it.ApprovalKind == "plan" {
			if m.info.Mode == "code" {
				return m.paintBackground(lipgloss.JoinVertical(lipgloss.Left,
					m.renderHeader(), sep, body, m.renderFooterMeta(), m.renderHints()))
			}
			return m.paintBackground(lipgloss.JoinVertical(lipgloss.Left,
				m.renderHeader(), sep, body, m.renderHints()))
		}
		// Non-plan approvals keep the existing overlay behavior.
		overlay := m.renderApprovalOverlay()
		// The overlay replaces the composer area but may be taller; cap the
		// viewport output so the total fits within the terminal height.
		overlayH := strings.Count(overlay, "\n") + 1
		chrome := 4 + overlayH // header + 2 seps + hints + overlay
		vpView := m.conversationBody(max(1, m.screenHeight()-chrome))
		return m.paintBackground(lipgloss.JoinVertical(lipgloss.Left,
			m.renderHeader(),
			sep,
			vpView,
			sep,
			overlay,
			m.renderHints(),
		))
	}
	return m.paintBackground(main)
}

func (m model) paintBackground(s string) string {
	paintH := m.paintHeight()
	if m.theme.NoColor || m.width <= 0 || paintH <= 0 {
		return s
	}
	placed := lipgloss.Place(
		m.width,
		paintH,
		lipgloss.Left,
		lipgloss.Top,
		m.theme.restoreCanvas(s),
		lipgloss.WithWhitespaceChars(" "),
		lipgloss.WithWhitespaceStyle(m.theme.Background),
	)
	placed = m.padPaintedHeight(placed, paintH)
	return m.theme.backgroundSGR() + placed + ansiDefaultBG
}

func (m model) padPaintedHeight(s string, height int) string {
	for renderedLineCount(s) < height {
		if s != "" {
			s += "\n"
		}
		s += m.theme.backgroundSGR() + strings.Repeat(" ", m.width)
	}
	return s
}

func renderedLineCount(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(s, "\n") + 1
}

// renderSlashCompletion draws the filterable / command list above the input.
func (m model) renderSlashCompletion() string {
	th := m.theme
	w := m.width - 2
	if w < 24 {
		w = 24
	}

	var b strings.Builder
	b.WriteString(th.Muted.Render("Commands") + th.Muted.Render("  ↑↓  tab  enter run  esc") + "\n")
	maxShow := 8
	start := 0
	if m.slash.cursor >= maxShow {
		start = m.slash.cursor - maxShow + 1
	}
	end := start + maxShow
	if end > len(m.slash.matches) {
		end = len(m.slash.matches)
	}
	for i := start; i < end; i++ {
		cmd := m.slash.matches[i]
		name := "/" + cmd.Name
		desc := cmd.Description
		line := name
		// pad name column
		pad := 14 - lipgloss.Width(name)
		if pad < 1 {
			pad = 1
		}
		line += strings.Repeat(" ", pad) + desc
		if lipgloss.Width(line) > w-4 {
			runes := []rune(line)
			if len(runes) > w-5 {
				line = string(runes[:w-5]) + "…"
			}
		}
		if i == m.slash.cursor {
			b.WriteString(th.Brand.Render("› " + line))
		} else {
			b.WriteString(th.Text.Render("  " + line))
		}
		b.WriteByte('\n')
	}
	body := strings.TrimRight(b.String(), "\n")
	return m.paintCompletionPopup(th.InputBorder.
		Width(w).
		Padding(0, 1).
		Render(body), w)
}

// renderFileCompletion draws the filterable @file candidate list above the input.
func (m model) renderFileCompletion() string {
	th := m.theme
	w := m.width - 2
	if w < 24 {
		w = 24
	}

	var b strings.Builder
	b.WriteString(th.Muted.Render("Files") + th.Muted.Render("  ↑↓  tab  enter attach  esc") + "\n")
	maxShow := 8
	start := 0
	if m.files.cursor >= maxShow {
		start = m.files.cursor - maxShow + 1
	}
	end := start + maxShow
	if end > len(m.files.matches) {
		end = len(m.files.matches)
	}
	for i := start; i < end; i++ {
		line := "@" + m.files.matches[i].Path
		if lipgloss.Width(line) > w-4 {
			runes := []rune(line)
			if len(runes) > w-5 {
				line = string(runes[:w-5]) + "…"
			}
		}
		if i == m.files.cursor {
			b.WriteString(th.Brand.Render("› " + line))
		} else {
			b.WriteString(th.Text.Render("  " + line))
		}
		b.WriteByte('\n')
	}
	body := strings.TrimRight(b.String(), "\n")
	return m.paintCompletionPopup(th.InputBorder.
		Width(w).
		Padding(0, 1).
		Render(body), w)
}

func (m model) paintCompletionPopup(s string, width int) string {
	if m.theme.NoColor {
		return s
	}
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = m.paintRow(line, width)
	}
	return strings.Join(lines, "\n")
}

func (m model) renderHeader() string {
	th := m.theme
	width := m.width
	if width < 1 {
		width = 80
	}

	leftPlain := m.headerConnectionText()
	rightPlain := m.headerUsageText()
	leftW := lipgloss.Width(leftPlain)
	rightW := lipgloss.Width(rightPlain)

	// Session title shown centered between left and right sections.
	centerPlain := ""
	if m.tr != nil && m.tr.Title != "" {
		centerPlain = m.tr.Title
	}
	if m.botSelected() {
		centerPlain = m.botHeaderTitle()
		rightPlain = m.botHeaderStatus()
		rightW = lipgloss.Width(rightPlain)
	}
	centerW := lipgloss.Width(centerPlain)

	// Compute available space for the center title.
	usedByEnds := leftW + rightW + 2 // minimum 1 space on each side of center
	availCenter := width - usedByEnds
	if availCenter < 0 {
		availCenter = 0
	}
	// Truncate center if needed.
	if centerW > availCenter {
		centerPlain = truncateToWidth(centerPlain, availCenter)
		centerW = lipgloss.Width(centerPlain)
	}

	// If total exceeds width, truncate left/right as before.
	totalNeeded := leftW + centerW + rightW + 2 // +2 for min gaps
	if totalNeeded > width {
		leftMax := width - rightW - centerW - 2
		if leftMax < 8 {
			rightPlain = truncateToWidth(rightPlain, max(0, width-9))
			rightW = lipgloss.Width(rightPlain)
			leftMax = width - rightW - centerW - 2
		}
		if leftMax < 1 {
			leftMax = 1
		}
		leftPlain = truncateToWidth(leftPlain, leftMax)
		leftW = lipgloss.Width(leftPlain)
	}

	left := m.renderHeaderLeft(leftPlain)
	right := th.Muted.Render(rightPlain)

	if centerPlain == "" {
		// No title: original two-column layout.
		gap := width - leftW - rightW
		if rightPlain != "" {
			if gap < 1 {
				gap = 1
			}
			return m.paintRow(left+strings.Repeat(" ", gap)+right, width)
		}
		return m.paintRow(left, width)
	}

	// Three-column layout: left ... center ... right
	center := th.Muted.Render(centerPlain)
	totalContent := leftW + centerW + rightW
	totalGap := width - totalContent
	if totalGap < 2 {
		totalGap = 2
	}
	leftGap := totalGap / 2
	rightGap := totalGap - leftGap
	return m.paintRow(left+strings.Repeat(" ", leftGap)+center+strings.Repeat(" ", rightGap)+right, width)
}

func (m model) headerConnectionText() string {
	parts := []string{"Astonish"}
	if m.info.ServerURL != "" {
		parts = append(parts, m.info.ServerURL)
	}
	if m.info.User != "" {
		parts = append(parts, m.info.User)
	}
	if m.info.ServerURL == "" && m.info.User == "" {
		parts = append(parts, first(m.info.Mode, "platform"))
	}
	return strings.Join(parts, " · ")
}

func (m model) renderHeaderLeft(text string) string {
	if text == "" {
		return ""
	}
	if text == "Astonish" {
		return m.theme.Header.Render(text)
	}
	if strings.HasPrefix(text, "Astonish") {
		return m.theme.Header.Render("Astonish") + m.theme.Muted.Render(strings.TrimPrefix(text, "Astonish"))
	}
	return m.theme.Muted.Render(text)
}

func (m model) headerUsageText() string {
	usage := &events.Usage{}
	var contextTokens int64
	if m.tr != nil {
		if m.tr.LastUsage != nil {
			usage = m.tr.LastUsage
		}
		contextTokens = m.tr.ContextTokens
	}

	// Context utilization: how full the model's context window is right now.
	// This is the metric that matters when coding (how much room is left before
	// compaction / truncation). Falls back to the latest turn's total tokens.
	if contextTokens <= 0 {
		contextTokens = usage.Total
	}

	if contextTokens <= 0 && usage.Total <= 0 {
		return "Context 0"
	}

	ctxPart := "Context " + formatTokenCount(contextTokens)

	// Use the authoritative context window from the backend (provider resolver)
	// when available, falling back to the local model-name heuristic.
	var window int64
	if m.info.ContextWindow > 0 {
		window = int64(m.info.ContextWindow)
	} else {
		window = contextWindowFor(m.info.Model)
	}
	if window > 0 && contextTokens > 0 {
		pct := int(float64(contextTokens) / float64(window) * 100)
		if pct > 100 {
			pct = 100
		}
		windowLabel := formatTokenCount(window)
		if m.info.ContextWindow > 0 && m.info.ContextWindowFallback {
			windowLabel += " (fallback)"
		}
		ctxPart = fmt.Sprintf("Context %s/%s (%d%%)",
			formatTokenCount(contextTokens), windowLabel, pct)
	}

	if usage.Total <= 0 {
		return ctxPart
	}
	// Cumulative session usage is appended after the context figure but kept
	// short (total only) so the header stays on one line on narrow terminals;
	// the context figure is the primary, coding-relevant metric.
	return fmt.Sprintf("%s · Usage %s", ctxPart, formatTokenCount(usage.Total))
}

// contextWindowFor returns the context-window size (in tokens) for a model
// name, or 0 when unknown. Delegates to the provider package's curated map
// of verified context windows. Used as a fallback when backend.Info does not
// carry a resolved context window (e.g., platform TUI).
func contextWindowFor(model string) int64 {
	if cw := provider.ResolveFromStaticMap(model); cw > 0 {
		return int64(cw)
	}
	return 0
}

func formatTokenCount(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

// renderLiveStatus shows spinner text while a turn is active; otherwise a blank
// spacer so layout does not jump.
func (m model) renderLiveStatus() string {
	th := m.theme
	if m.err != "" {
		return m.paintRow(th.Error.Render(m.err), m.width)
	}
	if label := m.verificationLabel(); label != "" {
		return m.paintRow(th.Status.Render(m.spin.View()+" "+label), m.width)
	}
	if m.tr.Status != "" || m.tr.Streaming {
		left := th.Status.Render(m.spin.View() + " " + first(m.tr.Status, "Working…"))
		if m.timerActive() && !m.tr.Awaiting {
			d := m.timerElapsed().Truncate(time.Second)
			right := th.Muted.Render(formatDuration(d))
			gap := m.width - lipgloss.Width(left) - lipgloss.Width(right)
			if gap < 1 {
				gap = 1
			}
			return m.paintRow(left+strings.Repeat(" ", gap)+right, m.width)
		}
		return m.paintRow(left, m.width)
	}
	if m.copyStatus != "" && time.Now().Before(m.copiedUntil) {
		return m.paintRow(th.Success.Render(m.copyStatus), m.width)
	}
	// Keep one row so chrome height is stable and painted with the app background.
	return m.paintRow("", m.width)
}

// renderDelegationItem draws an inline sub-task delegation tracker showing each
// delegated task with a status indicator, name, and elapsed/completed time.
// Returns an empty string when there are no tasks (defensive; shouldn't happen).
func (m model) renderDelegationItem(it events.Item, width int) string {
	tasks := it.DelegationTasks
	if len(tasks) == 0 {
		return ""
	}
	th := m.theme
	w := width
	if w < 30 {
		w = 30
	}

	// Attempts remain individually selectable; the task count is logical tasks.
	logicalTasks := make(map[string]struct{})
	for _, task := range tasks {
		key := task.TaskID
		if key == "" {
			key = task.Name
		}
		logicalTasks[key] = struct{}{}
	}
	header := fmt.Sprintf(" Delegating %d tasks ", len(logicalTasks))

	var lines []string
	for _, task := range tasks {
		var icon string
		var nameStyle lipgloss.Style
		var timeStr string

		switch task.Status {
		case "complete":
			icon = th.Success.Render("✓")
			nameStyle = th.Muted
			timeStr = task.Duration
		case "failed":
			icon = th.Error.Render("✗")
			nameStyle = th.Error
			timeStr = task.Duration
		case "interrupted", "cancelled":
			icon = th.Muted.Render("○")
			nameStyle = th.Muted
			timeStr = task.Duration
		case "queued":
			icon = th.Muted.Render("○")
			nameStyle = th.Muted
			timeStr = task.Duration
		case "evaluating":
			icon = th.Brand.Render("⟳")
			nameStyle = th.Text
			timeStr = task.Duration
			if timeStr == "" && !task.StartedAt.IsZero() {
				elapsed := time.Since(task.StartedAt).Truncate(time.Second)
				timeStr = formatDuration(elapsed)
			}
		case "retrying":
			icon = th.Brand.Render("↻")
			nameStyle = th.Text
			timeStr = task.Duration
		default: // running / waiting_on_model
			icon = th.Brand.Render("●")
			nameStyle = th.Text
			timeStr = task.Duration
			if timeStr == "" && !task.StartedAt.IsZero() {
				elapsed := time.Since(task.StartedAt).Truncate(time.Second)
				timeStr = formatDuration(elapsed)
			}
		}

		// Truncate name to fit: icon(2) + name + status(10) + time(8) + spacing(6)
		maxName := w - 26
		if maxName < 8 {
			maxName = 8
		}
		name := task.Name
		if len(name) > maxName {
			name = name[:maxName-1] + "…"
		}

		// Build the row: "  ● task-name          running   12s"
		renderedName := nameStyle.Render(name)
		nameWidth := lipgloss.Width(renderedName)
		pad := maxName - nameWidth
		if pad < 0 {
			pad = 0
		}

		statusLabel := task.Status
		if len(statusLabel) > 8 {
			statusLabel = statusLabel[:8]
		}
		renderedStatus := th.Muted.Render(statusLabel)
		renderedTime := th.Muted.Render(timeStr)

		row := fmt.Sprintf("  %s %s%s  %s  %s",
			icon, renderedName, strings.Repeat(" ", pad), renderedStatus, renderedTime)
		lines = append(lines, row)

		// Show inline activity status for running tasks.
		if statusLine := delegationTaskStatusLine(task, w-6); statusLine != "" {
			lines = append(lines, "      "+th.Muted.Italic(true).Render(statusLine))
		}
	}

	return th.Brand.Render(header) + "\n" + strings.Join(lines, "\n") + "\n" +
		th.Muted.Italic(true).Render("    click task to expand details")
}

// delegationTaskStatusLine returns a short, human-friendly inline liveness
// status, preferring watchdog/retry metadata over the latest activity detail.
func delegationTaskStatusLine(task events.DelegationTaskState, maxWidth int) string {
	var line string
	switch {
	case task.NoActivity:
		line = "⚠ no activity"
		if task.LastActivity != "" {
			line += " for " + task.LastActivity
		}
		if task.Error != "" {
			line += ": " + task.Error
		}
	case task.Status == "queued":
		line = "queued — waiting for a worker slot"
	case task.Status == "waiting_on_model":
		line = "waiting on model"
		if task.LastActivity != "" {
			line += " · last activity " + task.LastActivity + " ago"
		}
	case task.Status == "retrying":
		line = "retrying"
		if task.Attempt > 0 {
			line += fmt.Sprintf(" · attempt %d", task.Attempt)
		}
		if task.Error != "" {
			line += ": " + task.Error
		}
	case task.Status == "failed" && task.Error != "":
		line = task.Error
	case task.Status == "running" && len(task.Activity) > 0:
		rows := projectDelegationActivity(task.Activity)
		if len(rows) > 0 {
			last := rows[len(rows)-1]
			if last.step != nil {
				line = "→ " + delegationToolHint(last.step.Name, last.step.Args)
				if last.step.Status == "error" {
					line += " failed"
				} else if last.step.Status == "complete" {
					line += " done"
				}
			} else {
				t := strings.TrimSpace(last.text)
				if idx := strings.IndexByte(t, '\n'); idx >= 0 {
					t = t[:idx]
				}
				if t != "" {
					line = "→ " + t
				}
			}
		}
	}
	if maxWidth > 0 && len([]rune(line)) > maxWidth {
		runes := []rune(line)
		line = string(runes[:maxWidth-1]) + "…"
	}
	return line
}

// delegationToolHint produces a human-friendly label for a tool call, including
// context from the args (file path, command, query) — e.g. "Editing pkg/app.go",
// "Running `kubectl get pods`", "Searching for kubernetes".
func delegationToolHint(toolName string, args map[string]any) string {
	name := strings.ToLower(toolName)
	path := delegationArgStr(args, "path", "file_path", "target_file", "file", "filename")
	command := delegationArgStr(args, "command", "cmd")
	query := delegationArgStr(args, "query", "pattern", "regex", "search")

	switch {
	case name == "shell_command" || name == "run_terminal_command" || name == "process_write":
		if command != "" {
			return "Running `" + delegationTruncate(command, 40) + "`"
		}
		return "Running command"
	case name == "edit_file" || name == "search_replace":
		if path != "" {
			return "Editing " + delegationTruncate(path, 48)
		}
		return "Editing file"
	case name == "write_file":
		if path != "" {
			return "Writing " + delegationTruncate(path, 48)
		}
		return "Writing file"
	case name == "read_file" || name == "read_pdf":
		if path != "" {
			return "Reading " + delegationTruncate(path, 48)
		}
		return "Reading file"
	case name == "file_tree" || name == "find_files" || name == "repo_map" ||
		name == "code_definition" || name == "code_references" || name == "list_dir":
		if path != "" {
			return "Exploring " + delegationTruncate(path, 48)
		}
		return "Exploring"
	case name == "grep_search" || name == "grep" || name == "search_tools" || name == "search_flows":
		if query != "" {
			return "Searching for \"" + delegationTruncate(query, 36) + "\""
		}
		return "Searching"
	case name == "web_search" || name == "perplexity_web_search":
		if query != "" {
			return "Searching web for \"" + delegationTruncate(query, 32) + "\""
		}
		return "Searching web"
	case name == "web_fetch" || name == "http_request":
		if path != "" {
			return "Fetching " + delegationTruncate(path, 48)
		}
		return "Fetching"
	case name == "browser_navigate":
		if path != "" {
			return "Navigating to " + delegationTruncate(path, 44)
		}
		return "Navigating"
	case strings.HasPrefix(name, "browser_"):
		return "Browsing"
	case strings.HasPrefix(name, "memory_"):
		if query != "" {
			return "Looking up \"" + delegationTruncate(query, 36) + "\""
		}
		return "Looking up memory"
	case name == "delegate_tasks":
		return "Delegating sub-tasks"
	case name == "announce_plan" || name == "update_plan":
		return "Planning"
	case name == "codegraph_explore":
		if query != "" {
			return "Exploring code for \"" + delegationTruncate(query, 32) + "\""
		}
		return "Exploring code graph"
	}
	// Fallback: use the display name with any available subject
	display := render.ToolDisplayName(toolName)
	if path != "" {
		return display + " " + delegationTruncate(path, 40)
	}
	if command != "" {
		return display + " `" + delegationTruncate(command, 38) + "`"
	}
	if query != "" {
		return display + " \"" + delegationTruncate(query, 38) + "\""
	}
	return display
}

func delegationArgStr(args map[string]any, keys ...string) string {
	if args == nil {
		return ""
	}
	for _, k := range keys {
		if v, ok := args[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func delegationTruncate(s string, max int) string {
	// Collapse whitespace and take first line only.
	s = strings.TrimSpace(s)
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		s = s[:idx]
	}
	if len([]rune(s)) <= max {
		return s
	}
	runes := []rune(s)
	return string(runes[:max-1]) + "…"
}

// --- Delegation detail overlay ---

// delegationTaskAtLine maps a content line to a task row index within the
// delegation item. Header is line 0, each task is line 1+i. Returns -1 if the
// click is not on a task row.
func (m model) delegationTaskAtLine(line int, itemIdx int) int {
	for _, r := range m.hitRegions {
		if r.itemIdx == itemIdx && r.kind == events.ItemDelegation {
			offset := line - r.start
			// offset 0 = header line ("Delegating N tasks")
			if offset < 1 {
				return -1
			}
			tasks := m.tr.Items[itemIdx].DelegationTasks
			currentLine := 1 // start after header
			for i, task := range tasks {
				if offset == currentLine {
					return i
				}
				currentLine++ // task row
				// Tasks with a liveness/detail line consume one extra row.
				if delegationTaskStatusLine(task, 0) != "" {
					if offset == currentLine {
						return i // clicking on status line selects the same task
					}
					currentLine++
				}
			}
			return -1
		}
	}
	return -1
}

type delegationDetailLoadedMsg struct {
	request  *int
	activity []events.DelegationActivity
	err      error
}

func (m model) fetchDelegationDetail() (tea.Model, tea.Cmd) {
	cap, ok := m.backend.(backend.DelegationDetailBackend)
	if !ok {
		return m, nil
	}
	task := m.tr.Items[m.delegationDetail.itemIdx].DelegationTasks[m.delegationDetail.taskIdx]
	request := new(int)
	m.delegationDetail.request = request
	m.delegationDetail.loading = true
	m.delegationDetail.err = ""
	m.layoutDelegationDetail()
	return m, func() tea.Msg {
		a, err := cap.LoadDelegationDetail(m.ctx, task)
		return delegationDetailLoadedMsg{request: request, activity: a, err: err}
	}
}

func (m model) openDelegationDetail(itemIdx, taskIdx int) (tea.Model, tea.Cmd) {
	tasks := m.tr.Items[itemIdx].DelegationTasks
	if taskIdx < 0 || taskIdx >= len(tasks) {
		return m, nil
	}
	w := max(20, m.width-4)
	h := max(5, m.screenHeight()-4)
	vp := viewport.New(viewport.WithWidth(w), viewport.WithHeight(h))
	m.delegationDetail = delegationDetailState{
		open:     true,
		taskName: tasks[taskIdx].Name,
		taskIdx:  taskIdx,
		itemIdx:  itemIdx,
		vp:       vp,
	}
	m.layoutDelegationDetail()
	if len(tasks[taskIdx].Activity) == 0 || tasks[taskIdx].ChildSessionID != "" {
		return m.fetchDelegationDetail()
	}
	return m, nil
}

func (m *model) layoutDelegationDetail() {
	if !m.delegationDetail.open {
		return
	}
	d := &m.delegationDetail
	w := max(20, m.width-4)
	headerHeight := lipgloss.Height(m.renderDelegationDetailHeader())
	d.vp.SetWidth(w)
	d.vp.SetHeight(max(1, m.screenHeight()-headerHeight-1))
	if d.itemIdx < 0 || d.itemIdx >= len(m.tr.Items) || d.taskIdx < 0 || d.taskIdx >= len(m.tr.Items[d.itemIdx].DelegationTasks) {
		return
	}
	task := m.tr.Items[d.itemIdx].DelegationTasks[d.taskIdx]
	// Cache by activity identity and scalar presentation state, never by
	// serializing potentially multi-megabyte tool results.
	key := fmt.Sprintf("%d/%d/%t/%t/%s/%s/%d/%d/%p", w, d.tab, d.raw, d.loading, d.err, task.Status, task.Sequence, len(task.Activity), task.Activity)
	if key == d.cacheKey {
		return
	}
	d.cacheKey = key
	offset := d.vp.YOffset()
	var content string
	if d.tab == delegationHandoffTab {
		content = m.renderDelegationHandoff(task, w)
	} else {
		content = m.renderDelegationDetailContent(task, w)
	}
	if d.loading && len(task.Activity) == 0 {
		content = "Loading attempt detail…\n\n" + content
	}
	if d.err != "" {
		content = wrapPlain("Could not load detail: "+d.err+"\nPress r to Retry.", w) + "\n\n" + content
	}
	d.vp.SetContent(content)
	d.vp.SetYOffset(offset)
}

func (m model) handleDelegationDetailKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "end", "G":
		m.delegationDetail.vp.GotoBottom()
		return m, nil
	case "home", "g":
		m.delegationDetail.vp.GotoTop()
		return m, nil
	case "d":
		m.delegationDetail.raw = !m.delegationDetail.raw
		m.layoutDelegationDetail()
		return m, nil
	case "tab", "h":
		d := &m.delegationDetail
		d.offsets[d.tab] = d.vp.YOffset()
		if d.tab == delegationActivityTab {
			d.tab = delegationHandoffTab
		} else {
			d.tab = delegationActivityTab
		}
		m.layoutDelegationDetail()
		d.vp.SetYOffset(d.offsets[d.tab])
		return m, nil
	case "r":
		if !m.delegationDetail.loading {
			return m.fetchDelegationDetail()
		}
		return m, nil
	case "esc", "q":
		m.delegationDetail = delegationDetailState{}
		return m, nil
	case "ctrl+c":
		m.quitting = true
		m.cancel()
		return m, tea.Quit
	}
	var cmd tea.Cmd
	m.delegationDetail.vp, cmd = m.delegationDetail.vp.Update(msg)
	return m, cmd
}

func (m model) handleDelegationDetailMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	switch msg.(type) {
	case tea.MouseWheelMsg:
		var cmd tea.Cmd
		m.delegationDetail.vp, cmd = m.delegationDetail.vp.Update(msg)
		return m, cmd
	default:
		return m, nil
	}
}

func (m model) renderDelegationDetail() string {
	if !m.delegationDetail.open {
		return ""
	}
	return lipgloss.JoinVertical(lipgloss.Left,
		m.renderDelegationDetailHeader(),
		m.delegationDetail.vp.View(),
	)
}

func (m model) renderDelegationDetailHeader() string {
	w := max(20, m.width)
	d := m.delegationDetail
	label := "⬡ " + d.taskName
	if d.itemIdx >= 0 && d.itemIdx < len(m.tr.Items) && d.taskIdx >= 0 && d.taskIdx < len(m.tr.Items[d.itemIdx].DelegationTasks) {
		task := m.tr.Items[d.itemIdx].DelegationTasks[d.taskIdx]
		label += fmt.Sprintf(" · attempt %d · %s", max(1, task.Attempt), strings.ReplaceAll(task.Status, "_", " "))
	}
	if d.loading {
		label += " · Loading"
	}
	if d.err != "" {
		label += " · load failed (r Retry)"
	}
	tabs := "[Activity]  Handoff"
	if d.tab == delegationHandoffTab {
		tabs = "Activity  [Handoff]"
	}
	if d.raw {
		tabs += " · output shown"
	}
	return m.theme.Header.Render(wrapPlain(label, w)) + "\n" + m.theme.Muted.Render(wrapPlain(tabs+" · tab/h switch · d output · r Retry · esc back · ↑↓ scroll", w))
}

func (m model) renderDelegationDetailContent(task events.DelegationTaskState, width int) string {
	if task.Description == "" {
		for _, a := range task.Activity {
			if a.Type == "handoff" {
				var h delegationHandoff
				if json.Unmarshal([]byte(a.Text), &h) == nil && h.Version == 1 {
					task.Description = h.EffectiveTask
				}
				break
			}
		}
	}
	th := m.theme
	bodyWidth := width - 4
	if bodyWidth < 20 {
		bodyWidth = width
	}

	var b strings.Builder

	// Description prompt box — rendered in the same UserBubble-style bordered box
	// as user messages on the main thread, so the sub-task view matches the main thread
	// visual language: the task description is "what was asked of this sub-agent".
	if task.Description != "" {
		boxWidth := bodyWidth
		if boxWidth < 18 {
			boxWidth = 18
		}
		inner := boxWidth - 6 // left/right border + two-space horizontal padding
		if inner < 8 {
			inner = 8
		}
		border := th.UserBorder
		text := th.Text
		bg := th.Background

		b.WriteString(border.Render("┌" + strings.Repeat("─", boxWidth-2) + "┐"))
		for _, line := range strings.Split(strings.TrimRight(wrapPlain(task.Description, inner), "\n"), "\n") {
			b.WriteByte('\n')
			lineW := lipgloss.Width(line)
			if lineW > inner {
				line = truncateToWidth(line, inner)
				lineW = lipgloss.Width(line)
			}
			pad := inner - lineW
			if pad < 0 {
				pad = 0
			}
			b.WriteString(border.Render("│"))
			b.WriteString(bg.Render("  "))
			b.WriteString(text.Render(line))
			b.WriteString(bg.Render(strings.Repeat(" ", pad+2)))
			b.WriteString(border.Render("│"))
		}
		b.WriteByte('\n')
		b.WriteString(border.Render("└" + strings.Repeat("─", boxWidth-2) + "┘"))
		b.WriteString("\n\n")
	}

	// Status line: status icon, task name, status label, elapsed time.
	var statusIcon string
	switch task.Status {
	case "complete":
		statusIcon = th.Success.Render("✓")
	case "failed":
		statusIcon = th.Error.Render("✗")
	case "queued", "interrupted", "cancelled":
		statusIcon = th.Muted.Render("○")
	default:
		statusIcon = th.Brand.Render("●")
	}

	var timeStr string
	if task.Duration != "" {
		timeStr = task.Duration
	} else if !task.StartedAt.IsZero() {
		timeStr = formatDuration(time.Since(task.StartedAt).Truncate(time.Second))
	}

	b.WriteString(fmt.Sprintf("  %s %s  %s  %s\n",
		statusIcon,
		th.Text.Bold(true).Render(task.Name),
		th.Muted.Render(task.Status),
		th.Muted.Render(timeStr)))
	if task.Attempt > 0 {
		b.WriteString("  " + th.Muted.Render(fmt.Sprintf("Attempt %d", task.Attempt)))
		if task.LastActivity != "" {
			b.WriteString(th.Muted.Render(" · last activity " + task.LastActivity + " ago"))
		}
		b.WriteString("\n")
	}
	if task.NoActivity {
		warning := "No meaningful activity detected"
		if task.Error != "" {
			warning += ": " + task.Error
		}
		b.WriteString("  " + th.Error.Render("⚠ "+warning) + "\n")
	} else if task.Error != "" {
		b.WriteString("  " + th.Error.Render(wrapPlain("Reason: "+task.Error, bodyWidth-2)) + "\n")
	} else if task.Status == "queued" || task.Status == "waiting_on_model" {
		b.WriteString(wrapPlain(delegationTaskStatusLine(task, 0), bodyWidth) + "\n")
	}
	b.WriteString("\n")

	// Activity and Handoff are intentionally separate: captured input is never model output.
	b.WriteString(m.renderDelegationActivity(task, bodyWidth))
	return padBlock(wrapDelegationStyled(b.String(), width-2*contentMarginX))
}

// summarizeToolArgs produces a compact one-line summary of tool arguments.
func summarizeToolArgs(args map[string]any, maxWidth int) string {
	if len(args) == 0 {
		return ""
	}
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		v := args[k]
		s := fmt.Sprintf("%v", v)
		if len(s) > 40 {
			s = s[:37] + "…"
		}
		parts = append(parts, k+": "+s)
	}
	result := strings.Join(parts, ", ")
	if len(result) > maxWidth && maxWidth > 3 {
		result = result[:maxWidth-1] + "…"
	}
	return result
}

// formatDuration renders a duration as a compact human-readable string:
// "3s", "1m 23s", "1h 5m 12s".
func formatDuration(d time.Duration) string {
	s := int(d.Seconds())
	if s < 60 {
		return fmt.Sprintf("%ds", s)
	}
	m := s / 60
	s = s % 60
	if m < 60 {
		return fmt.Sprintf("%dm %ds", m, s)
	}
	h := m / 60
	m = m % 60
	return fmt.Sprintf("%dh %dm %ds", h, m, s)
}

// ---------------------------------------------------------------------------
// Timer helpers — pause/resume across HITL approval boundaries
// ---------------------------------------------------------------------------

// timerElapsed returns the total elapsed execution time for the current logical
// turn, combining any accumulated time from prior segments with the current
// running segment (if the timer is actively ticking).
func (m model) timerElapsed() time.Duration {
	if !m.turnStartedAt.IsZero() {
		return m.timerAccumulated + time.Since(m.turnStartedAt)
	}
	return m.timerAccumulated
}

// timerPause freezes the timer without losing accumulated time. Called when a
// HITL approval suspends execution. No-op if the timer is already paused.
func (m *model) timerPause() {
	if !m.turnStartedAt.IsZero() {
		m.timerAccumulated += time.Since(m.turnStartedAt)
		m.turnStartedAt = time.Time{}
	}
}

// timerResume restarts the clock from the paused state, preserving accumulated
// time. Called when the user approves a HITL request and execution continues.
func (m *model) timerResume() {
	m.turnStartedAt = time.Now()
}

// timerReset zeros both timer fields. Used at the true end of a turn and on cancel.
func (m *model) timerReset() {
	m.turnStartedAt = time.Time{}
	m.timerAccumulated = 0
}

// timerStart begins a brand-new timer for a fresh turn, clearing any prior
// accumulated time.
func (m *model) timerStart() {
	m.turnStartedAt = time.Now()
	m.timerAccumulated = 0
}

// timerRunning reports whether the timer is actively ticking (not paused).
func (m model) timerRunning() bool {
	return !m.turnStartedAt.IsZero()
}

// timerActive reports whether a logical turn timer is in progress — either
// actively running or paused with accumulated time from a prior segment.
func (m model) timerActive() bool {
	return !m.turnStartedAt.IsZero() || m.timerAccumulated > 0
}

// renderComposer draws the bordered input box (Grok-style), with the current
// mode embedded in the bottom border.
func (m model) renderComposer() string {
	th := m.theme
	w := m.width
	if w < 12 {
		w = 12
	}
	innerW := w - 2
	contentW := innerW - 2 // one-space padding on each side
	if contentW < 8 {
		contentW = 8
	}

	border := m.composerBorderStyle()
	label := m.composerModeLabel()

	var b strings.Builder
	b.WriteString(border.Render("╭" + strings.Repeat("─", innerW) + "╮"))
	for _, line := range strings.Split(strings.TrimRight(m.ta.View(), "\n"), "\n") {
		plainW := lipgloss.Width(stripANSI(line))
		if plainW > contentW {
			line = truncateToWidth(stripANSI(line), contentW)
			plainW = lipgloss.Width(line)
		}
		pad := contentW - plainW
		if pad < 0 {
			pad = 0
		}
		b.WriteByte('\n')
		b.WriteString(border.Render("│"))
		b.WriteString(th.Background.Render(" "))
		b.WriteString(line)
		b.WriteString(th.Background.Render(strings.Repeat(" ", pad+1)))
		b.WriteString(border.Render("│"))
	}
	b.WriteByte('\n')
	b.WriteString(m.renderComposerBottomBorder(w, label, border, th.Background))
	return b.String()
}

func (m model) composerBorderStyle() lipgloss.Style {
	if m.theme.NoColor {
		return lipgloss.NewStyle()
	}
	if m.theme.CodeThemeID != "" {
		if m.graphPlanMode || m.planMode {
			return m.theme.Background.Foreground(m.theme.InputBorderPlan.GetBorderTopForeground())
		}
		if m.askMode {
			return m.theme.AskBorder
		}
		return m.theme.Border
	}
	var c color.Color
	if m.graphPlanMode {
		c = lipgloss.Color("172") // amber — plan mode accent
	} else if m.planMode {
		c = lipgloss.Color("172")
	} else if m.askMode {
		c = lipgloss.Color("114") // green/teal — research mode
	} else {
		// Normal mode: use the neutral composer border color, not the brand accent.
		c = lipgloss.Color("246")
		if m.info.Mode == "platform" {
			c = lipgloss.Color("39") // platform uses cyan even in normal mode
		}
	}
	return lipgloss.NewStyle().Foreground(c).Background(m.theme.Background.GetBackground())
}

// composerModeLabel returns the text shown in the composer bottom border.
// In dual-mode it prefixes the backend type; in single mode it shows just the
// plan-mode label (matching existing behavior).
func (m model) composerModeLabel() string {
	if m.info.Mode == "platform" {
		if m.planMode {
			return "Platform · Plan"
		}
		return "Platform"
	}
	sub := "Normal"
	if m.graphPlanMode {
		sub = "Plan"
	} else if m.planMode {
		sub = "Plan"
	} else if m.askMode {
		sub = "Ask"
	}
	if m.dualMode {
		return "Code · " + sub
	}
	return sub
}

func (m model) renderComposerBottomBorder(width int, label string, border lipgloss.Style, bg lipgloss.Style) string {
	if label == "" || width < 18 {
		return border.Render("╰" + strings.Repeat("─", max(0, width-2)) + "╯")
	}
	text := " " + label + " "
	textW := lipgloss.Width(text)
	inner := width - 2
	left := inner - textW - 2
	if left < 1 {
		left = 1
	}
	right := inner - left - textW
	if right < 1 {
		right = 1
		left = inner - textW - right
		if left < 1 {
			left = 1
		}
	}
	if m.theme.CodeThemeID != "" && !m.theme.NoColor {
		bg = bg.Foreground(border.GetForeground())
	}
	return border.Render("╰"+strings.Repeat("─", left)) +
		bg.Render(text) +
		border.Render(strings.Repeat("─", right)+"╯")
}

// minFooterFolderWidth is the smallest cell budget that still makes a
// truncated project path worth showing on the footer meta row.
const minFooterFolderWidth = 8

// renderFooterMeta shows provider/model, the code-mode project folder, and
// approval mode on a single Grok-style footer strip. Platform mode leaves
// WorkingDir empty, so the folder is omitted and the row matches the
// historical left/right layout.
func (m model) renderFooterMeta() string {
	th := m.theme
	provider := first(m.info.Provider, "")
	modelName := first(m.info.Model, "")
	if m.tr != nil {
		provider = first(provider, m.tr.Provider)
		modelName = first(modelName, m.tr.Model)
	}
	left := modelFooterText(provider, modelName)
	folder := footerWorkDirText(m.info.WorkingDir, m.info.GitBranch)
	if m.info.Mode == "code" && m.info.WorkspaceMode == backend.WorkspaceIndependent {
		// In a workspace the full worktree path is long and meaningless; show a
		// short, stable identifier (the branch if the detached worktree has one,
		// else the short workspace id) plus the user-facing "workspace" tag.
		label := m.info.GitBranch
		if label == "" {
			label = m.info.WorkspaceID
			if len(label) > 8 {
				label = label[:8]
			}
		}
		folder = strings.TrimSpace(label) + " · workspace"
	}
	right := ""
	if m.info.AutoApprove && m.info.Mode != "code" {
		right = "auto-approve"
	}
	// The code-mode Folders/Tools approval badge moved to the hints line (see
	// renderHints); keep it off this row.
	if m.info.Mode != "code" {
		if permissions := m.codePermissionFooter(); permissions != "" {
			if right != "" {
				right += " · "
			}
			right += permissions
		}
	}
	if m.info.Mode == "code" && right != "" {
		if m.width <= lipgloss.Width(right) {
			return m.paintRow(th.FooterMeta.Render(truncateToWidth(right, max(0, m.width))), m.width)
		}
		left = truncateToWidth(left, max(0, m.width-lipgloss.Width(right)-1))
	}
	leftR := th.FooterMeta.Render(left)
	leftW := lipgloss.Width(leftR)

	rightR := ""
	rightW := 0
	if right != "" {
		rightR = th.FooterMeta.Render(right)
		rightW = lipgloss.Width(rightR)
	}

	folderR := ""
	if folder != "" {
		minGaps := 1
		if right != "" {
			minGaps = 2
		}
		remaining := m.width - leftW - rightW - minGaps
		if remaining >= minFooterFolderWidth {
			folderR = th.FooterMeta.Render(truncatePathLeft(folder, remaining))
		}
	}

	switch {
	case folderR == "" && rightR == "":
		return m.paintRow(leftR, m.width)
	case folderR == "":
		gap := m.width - leftW - rightW
		if gap < 1 {
			gap = 1
		}
		return m.paintRow(leftR+strings.Repeat(" ", gap)+rightR, m.width)
	case rightR == "":
		gap := m.width - leftW - lipgloss.Width(folderR)
		if gap < 1 {
			gap = 1
		}
		return m.paintRow(leftR+strings.Repeat(" ", gap)+folderR, m.width)
	default:
		folderW := lipgloss.Width(folderR)
		leftover := m.width - leftW - folderW - rightW
		if leftover < 2 {
			leftover = 2
		}
		leftGap := leftover - 1
		if leftGap < 1 {
			leftGap = 1
		}
		return m.paintRow(leftR+strings.Repeat(" ", leftGap)+folderR+strings.Repeat(" ", 1)+rightR, m.width)
	}
}

// renderHints is the keybinding help line under the composer.
func modelFooterText(provider, modelName string) string {
	provider = strings.TrimSpace(provider)
	modelName = strings.TrimSpace(modelName)
	if isAmbiguousModelLabel(modelName) {
		modelName = ""
	}
	if provider == "" && modelName == "" {
		return "Provider/model loading…"
	}
	if provider == "" {
		return "Provider resolving… / " + modelName
	}
	if modelName == "" {
		return provider + " / model resolving…"
	}
	return provider + " / " + modelName
}

func isAmbiguousModelLabel(modelName string) bool {
	return strings.EqualFold(strings.TrimSpace(modelName), "default")
}

// cancelInFlightTurn aborts the active RunTurn when one is streaming. Returns
// handled=true when a turn was cancelled. Callers that want quit-on-idle
// (ctrl+c) check handled and fall through to quit; Esc leaves the app running.
func (m model) cancelInFlightTurn() (tea.Model, tea.Cmd, bool) {
	if !m.tr.Streaming || m.turnCancel == nil {
		return m, nil, false
	}
	m.turnCancel()
	m.turnCancel = nil
	m.timerReset()
	m.tr.Streaming = false
	m.tr.Status = ""
	m.tr.Apply(events.NewSystem("Turn cancelled."))
	m.refreshViewport()
	if m.reintegrate.stage == reintegrateResolvingWorkspace || m.reintegrate.stage == reintegrateResolvingPop {
		next, _ := m.reintegrateIdleWith(events.NewSystem("Reintegration paused; run /reintegrate to continue."))
		return next, nil, true
	}
	return m, nil, true
}

func (m model) renderHints() string {
	th := m.theme
	if m.tr.Awaiting {
		if it := m.approvalItem(); it != nil && it.ApprovalKind == "plan" {
			if m.info.Mode == "code" {
				return th.Hint.Render("Enter select  ·  1–6 choose  ·  y safe run  ·  r changes  ·  Esc decline")
			}
			return th.Hint.Render("enter implement  ·  r request changes  ·  n/esc decline  ·  ↑↓ choose")
		}
		return th.Hint.Render("y approve  ·  n deny  ·  1/2 select  ·  esc deny")
	}
	if m.tr.Streaming {
		return m.paintRow(th.Hint.Render("esc cancel  ·  ↑↓ scroll  ·  ctrl+c cancel"), m.width)
	}
	if m.slash.active {
		return th.Hint.Render("↑↓ select  ·  enter run  ·  tab next  ·  esc close")
	}
	if m.files.active {
		return th.Hint.Render("↑↓ select  ·  enter attach file  ·  tab next  ·  esc close")
	}

	// Build context-aware hints depending on mode and dual-mode availability.
	var full, short string
	switch {
	case m.dualMode && m.info.Mode == "platform":
		full = "Enter send  ·  / commands  ·  shift+tab plan  ·  ctrl+\\ code  ·  ctrl+l sessions  ·  shift+enter newline  ·  ctrl+c quit"
		short = "Enter send  ·  / commands  ·  shift+tab plan  ·  ctrl+\\ code"
	case m.dualMode:
		full = "Enter send  ·  / commands  ·  @ files  ·  shift+tab plan  ·  ctrl+\\ platform  ·  shift+enter newline  ·  ctrl+c quit"
		short = "Enter send  ·  / commands  ·  shift+tab plan  ·  ctrl+\\ platform"
	default:
		full = "Enter send  ·  / commands  ·  @ files  ·  shift+tab plan  ·  shift+enter newline  ·  ctrl+l sessions  ·  ctrl+c quit"
		short = "Enter send  ·  / commands  ·  @ files  ·  shift+tab plan"
	}

	line := full
	if m.width > 0 && lipgloss.Width(full) > m.width {
		line = short
	}
	// In code mode the Folders/Tools approval badge lives on this last line,
	// right-aligned. Drop it first if the terminal is too narrow for both.
	badge := ""
	if m.info.Mode == "code" {
		badge = m.codePermissionFooter()
	}
	if badge != "" {
		leftR := th.Hint.Render(line)
		rightR := th.Hint.Render(badge)
		gap := m.width - lipgloss.Width(leftR) - lipgloss.Width(rightR) - 1
		if gap >= 1 {
			return m.paintRow(leftR+strings.Repeat(" ", gap)+rightR, m.width)
		}
		// Not enough room for both: try the short hints next to the badge.
		leftR = th.Hint.Render(short)
		gap = m.width - lipgloss.Width(leftR) - lipgloss.Width(rightR) - 1
		if gap >= 1 {
			return m.paintRow(leftR+strings.Repeat(" ", gap)+rightR, m.width)
		}
		// Still too narrow: show the badge alone (approval state wins over hints).
		if m.width >= lipgloss.Width(rightR) {
			return m.paintRow(rightR, m.width)
		}
	}
	if m.width > 0 && lipgloss.Width(line) > m.width {
		// Last resort: hard truncate.
		runes := []rune(line)
		if m.width > 1 && len(runes) > m.width-1 {
			line = string(runes[:m.width-1]) + "…"
		}
	}
	return m.paintRow(th.Hint.Render(line), m.width)
}

func first(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}
