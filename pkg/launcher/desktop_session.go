package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/desktop/sessionhost"
	"github.com/SAP/astonish/pkg/gitutil"
	"github.com/SAP/astonish/pkg/tui"
	"github.com/SAP/astonish/pkg/tui/backend"
	"github.com/SAP/astonish/pkg/tui/events"
	"google.golang.org/adk/session"
)

// desktopNoModelMessage is shown when a desktop turn runs without a model.
// The desktop app has no /model picker, so it points at `astonish setup`.
const desktopNoModelMessage = "No AI model is configured. Run `astonish setup` in a terminal, then try again."

// DesktopSessionOptions configures RunDesktopSession.
type DesktopSessionOptions struct {
	Stdin      io.Reader
	Stdout     io.Writer
	WorkingDir string
	// SessionID resumes an existing session; "" creates a new one.
	SessionID string
	Socket    string
	// Workspace, WorkspaceCopy and WorkspaceBase start a new session in a
	// managed workspace (an isolated checkout on its own astonish/ws-*
	// branch), exactly like `astonish code --workspace independent`.
	Workspace     backend.WorkspaceMode
	WorkspaceCopy backend.WorkspaceCopyMode
	WorkspaceBase string
}

// RunDesktopSession hosts one local Code session for the desktop app on a
// private Unix socket (see pkg/desktop/sessionhost). The backend is built
// exactly like `astonish code`, so tools, config and session files are shared.
func RunDesktopSession(ctx context.Context, opts DesktopSessionOptions) error {
	if err := ValidateCodeWorkspaceOptions(opts.Workspace, opts.WorkspaceBase, opts.WorkspaceCopy); err != nil {
		return err
	}
	if opts.Workspace == backend.WorkspaceAsk {
		return errors.New("desktop-session: --workspace must be current or independent")
	}
	if opts.SessionID != "" && opts.Workspace == backend.WorkspaceIndependent {
		return errors.New("desktop-session: --workspace independent starts a new session; resume without it")
	}
	built, err := buildCodeBackend(ctx, &CodeConfig{
		WorkingDir: opts.WorkingDir, SessionID: opts.SessionID,
		Workspace: opts.Workspace, WorkspaceCopy: opts.WorkspaceCopy, WorkspaceBase: opts.WorkspaceBase,
	})
	if err != nil {
		var handoff *backend.WorkspaceHandoffError
		if errors.As(err, &handoff) {
			return errors.New("this session belongs to a managed workspace; open it with astonish code")
		}
		return err
	}
	b, ok := built.(*localAgentBackend)
	if !ok {
		_ = built.Close()
		return fmt.Errorf("desktop-session: unexpected backend %T", built)
	}
	da := newDesktopAgent(b)
	if opts.SessionID == "" {
		if _, _, err := b.ensureSession(ctx); err != nil {
			_ = da.Close()
			return err
		}
		da.created = true
	}
	return sessionhost.Serve(ctx, sessionhost.ServeOptions{Stdin: opts.Stdin, Stdout: opts.Stdout, Socket: opts.Socket, Agent: da})
}

// desktopPlanApprovalMessage mirrors the TUI's codePlanApprovalMessage
// (pkg/tui/approval.go): it describes the chosen cadence; authority stays in
// TurnOptions.
func desktopPlanApprovalMessage(mode agent.CodePlanExecutionMode) string {
	switch mode {
	case agent.CodePlanRunToCompletion:
		return "I approve this plan. Please run it to completion, continuing through verified phases."
	case agent.CodePlanReviewEachPhase:
		return "I approve this plan. Please start implementing it now, pausing for review after each verified phase."
	default:
		return "I approve this plan. Please start implementing it now, phase by phase."
	}
}

// desktopAgent adapts localAgentBackend to sessionhost.Agent.
type desktopAgent struct {
	b *localAgentBackend
	// created is true when this child created the session; only then may an
	// empty session be deleted on Close.
	created bool

	mu           sync.Mutex
	planID       string
	planRevision int64
	closeOnce    sync.Once
	closeErr     error
}

func newDesktopAgent(b *localAgentBackend) *desktopAgent { return &desktopAgent{b: b} }

// desktopTurnPlan is the TurnOptions mapping for one request.
type desktopTurnPlan struct {
	message string
	opts    backend.TurnOptions
	// prepareFolder is set when the reply is the "all folders" folder option,
	// which needs PrepareCodeFolderApproval before the turn.
	prepareFolder *sessionhost.Approval
}

// turnPlan maps a host TurnRequest onto RunTurn's message and TurnOptions,
// mirroring the TUI: approval replies carry no options, plan approval runs to
// completion with current approvals, graph plan uses the TUI's plan prompt.
func (a *desktopAgent) turnPlan(req sessionhost.TurnRequest, sessionID string) desktopTurnPlan {
	if p := req.PendingApproval; p != nil {
		for _, o := range p.Options {
			if o == req.Message {
				plan := desktopTurnPlan{message: req.Message}
				if p.Kind == "folder" && len(p.Options) == 4 && req.Message == p.Options[2] {
					cp := *p
					plan.prepareFolder = &cp
				}
				return plan
			}
		}
	}
	if req.ApprovedPlanExecution {
		a.mu.Lock()
		id, rev := a.planID, a.planRevision
		a.mu.Unlock()
		return desktopTurnPlan{
			message: desktopPlanApprovalMessage(agent.CodePlanRunToCompletion),
			opts: backend.TurnOptions{
				SystemContext:            agent.BuildPlanExecutionSystemContext(a.b.planFilePath(sessionID)),
				ApprovedPlanExecution:    true,
				CodePlanExecutionMode:    agent.CodePlanRunToCompletion,
				CodePlanPermissionMode:   agent.CodePlanCurrentApprovals,
				CodePlanApprovalID:       id,
				CodePlanApprovalRevision: rev,
			},
		}
	}
	if req.GraphPlanMode {
		return desktopTurnPlan{message: req.Message, opts: backend.TurnOptions{SystemContext: tui.GraphPlanModeSystemContext(), GraphPlanMode: true}}
	}
	return desktopTurnPlan{message: req.Message}
}

// observePlan records the last plan snapshot identity seen in a payload.
func (a *desktopAgent) observePlan(raw []byte) {
	var p struct {
		Snapshot *struct {
			PlanID   string `json:"plan_id"`
			Revision int64  `json:"revision"`
		} `json:"snapshot"`
	}
	if json.Unmarshal(raw, &p) != nil || p.Snapshot == nil || p.Snapshot.PlanID == "" {
		return
	}
	a.mu.Lock()
	a.planID, a.planRevision = p.Snapshot.PlanID, p.Snapshot.Revision
	a.mu.Unlock()
}

func desktopEvent(eventType string, data map[string]any) sessionhost.Event {
	raw, err := json.Marshal(data)
	if err != nil {
		raw = []byte("{}")
	}
	return sessionhost.Event{Type: eventType, Data: raw}
}

func (a *desktopAgent) Turn(ctx context.Context, req sessionhost.TurnRequest, emit func(sessionhost.Event)) error {
	b := a.b
	b.mu.Lock()
	configured := b.configured
	b.mu.Unlock()
	if !configured {
		emit(desktopEvent("system", map[string]any{"content": desktopNoModelMessage}))
		emit(desktopEvent("done", map[string]any{"done": true}))
		return nil
	}
	sessionID, _, err := b.ensureSession(ctx)
	if err != nil {
		return err
	}
	plan := a.turnPlan(req, sessionID)
	if p := plan.prepareFolder; p != nil {
		if err := b.PrepareCodeFolderApproval(ctx, sessionID, p.Tool, append([]string(nil), p.Paths...), req.Message); err != nil {
			emit(desktopEvent("error", map[string]any{"error": err.Error() + ". Retry or deny this folder request."}))
			emit(desktopEvent("done", map[string]any{"done": true}))
			return nil
		}
	}

	// errorSeen records whether the tap forwarded an error event, so a
	// KindError that RunTurn sends straight to its channel (bypassing emit)
	// is surfaced exactly once.
	var tapMu sync.Mutex
	errorSeen := false
	markError := func() bool {
		tapMu.Lock()
		defer tapMu.Unlock()
		seen := errorSeen
		errorSeen = true
		return seen
	}
	b.SetRawEventTap(func(eventType string, data map[string]any) {
		ev := desktopEvent(eventType, data)
		a.observePlan(ev.Data)
		if eventType == "error" {
			markError()
		}
		emit(ev)
	})
	defer b.SetRawEventTap(nil)

	// Sticky, like the TUI's auto-approve toggle: each turn request carries
	// the composer's current value, and it stays in effect for approvals that
	// happen later in this turn (and until the next request changes it).
	b.mu.Lock()
	b.autoApprove = req.AutoApprove
	b.mu.Unlock()

	ch, err := b.RunTurn(ctx, plan.message, plan.opts)
	if err != nil {
		return err
	}
	for e := range ch {
		if e.Kind == events.KindError && !markError() {
			emit(desktopEvent("error", map[string]any{"error": e.Text}))
		}
	}
	return nil
}

func (a *desktopAgent) RespondSubAgent(choice string) bool { return a.b.RespondSubAgentAuth(choice) }

func (a *desktopAgent) History(ctx context.Context) (json.RawMessage, error) {
	b := a.b
	b.mu.Lock()
	id := b.sessionID
	b.mu.Unlock()
	if id == "" || b.sessionSvc == nil {
		return json.RawMessage("[]"), nil
	}
	if b.fileStore != nil {
		id = b.fileStore.LatestDescendant(id)
	}
	resp, err := b.sessionSvc.Get(ctx, &session.GetRequest{AppName: codeAppName, UserID: b.effectiveUserID(), SessionID: id})
	if err != nil {
		return nil, fmt.Errorf("load session: %w", err)
	}
	if resp == nil || resp.Session == nil {
		return json.RawMessage("[]"), nil
	}
	var redactor *credentials.Redactor
	if b.result != nil && b.result.ChatAgent != nil {
		redactor = b.result.ChatAgent.Redactor
	}
	msgs := api.SessionHistoryMessages(resp.Session, redactor)
	if msgs == nil {
		msgs = []api.StudioMessage{}
	}
	return json.Marshal(msgs)
}

// publicSessionID is the session's stable id for the desktop engine: the root
// id, which is also the session lock key. b.sessionID moves to the compaction
// tip on resume and after auto-compaction; the engine, the session list and
// the UI keep addressing the root. Callers hold b.mu.
func (b *localAgentBackend) publicSessionID() string {
	if b.sessionLockID != "" {
		return b.sessionLockID
	}
	return b.sessionID
}

func (a *desktopAgent) Info() sessionhost.Info {
	b := a.b
	b.mu.Lock()
	defer b.mu.Unlock()
	info := sessionhost.Info{
		SessionID:  b.publicSessionID(),
		WorkingDir: b.workingDir,
		Branch:     b.gitBranch,
		Title:      b.title,
		Provider:   b.provider,
		Model:      b.model,
		Configured: b.configured,
	}
	if w := b.workspace; w != nil && w.record != nil {
		info.Workspace = &sessionhost.WorkspaceInfo{
			ID:           w.record.ID,
			Path:         w.record.InvocationDir,
			Branch:       w.record.WorkspaceBranch,
			SourceBranch: w.record.SourceBranch,
		}
	}
	return info
}

// Close deletes the session when this child created it and it provably has no
// events (and, in a workspace, the checkout is untouched), then closes the
// backend. Sessions with events, unreadable sessions and edited workspaces
// are never deleted.
func (a *desktopAgent) Close() error {
	a.closeOnce.Do(func() {
		b := a.b
		b.mu.Lock()
		id := b.sessionID
		b.mu.Unlock()
		ctx := context.Background()
		// Only a session whose events were read successfully and are zero is
		// "empty"; a failed read never deletes anything.
		empty := false
		if a.created && id != "" {
			if n, err := b.sessionEventCountErr(ctx, id); err == nil && n == 0 {
				empty = true
			}
		}
		if empty && b.workspace != nil && b.workspace.record != nil {
			// The checkout may have been edited without the agent (Terminal
			// tab, Open in editor): only an untouched checkout is discarded.
			if untouched, err := gitutil.WorkspaceUntouched(ctx, *b.workspace.record); err != nil || !untouched {
				empty = false
			}
		}
		if empty && b.workspace != nil && b.workspace.record != nil {
			// The checkout keeps its writer lease until the backend closes,
			// so an empty workspace session is deleted (with its checkout and
			// astonish/ws-* branch) from the original checkout afterwards,
			// like the TUI's deletion handoff.
			orig := b.workspace.project.OriginalRoot
			if err := b.Close(); err != nil {
				a.closeErr = err
			}
			if err := finishCodeSessionDeletion(ctx, backend.WorkspaceLaunchRequest{WorkingDir: orig, DeleteSessionID: id}); err != nil && a.closeErr == nil {
				a.closeErr = fmt.Errorf("delete empty workspace session: %w", err)
			}
			return
		}
		if empty {
			if err := b.DeleteSession(ctx, id); err != nil {
				a.closeErr = fmt.Errorf("delete empty session: %w", err)
			} else {
				b.releaseDeletedSessionLock(id)
			}
		}
		// b.Close releases the session lock after a successful shutdown.
		if err := b.Close(); err != nil && a.closeErr == nil {
			a.closeErr = err
		}
	})
	return a.closeErr
}

// SetTitle renames the hosted session (sessionhost.TitleSetter). The manual
// title is never replaced by the automatic one afterwards.
func (a *desktopAgent) SetTitle(ctx context.Context, title string) error {
	if err := a.b.SetManualTitle(ctx, title); err != nil {
		if errors.Is(err, errInvalidTitle) {
			return fmt.Errorf("%w: %s", sessionhost.ErrInvalidTitle, err.Error())
		}
		return err
	}
	return nil
}

var _ sessionhost.TitleSetter = (*desktopAgent)(nil)

// Reintegrate runs one step of bringing the session's workspace back into
// its source branch, through the same backend methods as the TUI's
// /reintegrate (the child holds the workspace lease they need).
func (a *desktopAgent) Reintegrate(ctx context.Context, step sessionhost.ReintegrateStep, allowStash bool, expectedSourceTip string) (sessionhost.Reintegration, error) {
	var (
		st  backend.ReintegrationStatus
		err error
	)
	switch step {
	case sessionhost.ReintegratePrepare:
		st, err = a.b.PrepareReintegration(ctx)
	case sessionhost.ReintegrateFinish:
		st, err = a.b.FinishReintegration(ctx, allowStash, expectedSourceTip)
	case sessionhost.ReintegrateStashPop:
		st, err = a.b.CompleteReintegrationStashPop(ctx)
	default:
		return sessionhost.Reintegration{}, fmt.Errorf("unknown reintegrate step %q", step)
	}
	if errors.Is(err, backend.ErrReintegrateSourceMoved) {
		return sessionhost.Reintegration{}, fmt.Errorf("%w: %v", sessionhost.ErrReintegrateSourceMoved, err)
	}
	if err != nil {
		if reintegrateStateError(err) {
			return sessionhost.Reintegration{}, fmt.Errorf("%w: %v", sessionhost.ErrReintegrateConflict, err)
		}
		return sessionhost.Reintegration{}, err
	}
	return sessionhost.Reintegration{
		Phase:           sessionhost.ReintegratePhase(st.Phase),
		SourceBranch:    st.SourceBranch,
		WorkspaceBranch: st.WorkspaceBranch,
		SourceTip:       st.SourceTip,
		Conflicts:       st.Conflicts,
		TargetDirty:     st.TargetDirty,
		CommitSHA:       st.CommitSHA,
		Subject:         st.Subject,
		NeedsStash:      st.NeedsStash,
	}, nil
}

var _ sessionhost.Reintegrator = (*desktopAgent)(nil)

// reintegrateStateError reports whether err reflects the checkouts' state
// (the user can act on it) rather than a failure.
func reintegrateStateError(err error) bool {
	for _, e := range []error{gitutil.ErrReintegrateWrongBranch, gitutil.ErrWorkspaceBusy, gitutil.ErrWorkspaceConflict, gitutil.ErrWorkspaceStale, gitutil.ErrReintegrateNeedsStash} {
		if errors.Is(err, e) {
			return true
		}
	}
	return err.Error() == reintegrateUnavailable
}
