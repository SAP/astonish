package launcher

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/desktop/sessionhost"
	"github.com/SAP/astonish/pkg/gitutil"
	persistentsession "github.com/SAP/astonish/pkg/session"
	"github.com/SAP/astonish/pkg/tui"
	"github.com/SAP/astonish/pkg/tui/backend"
	"github.com/SAP/astonish/pkg/tui/events"
	"google.golang.org/adk/session"
	"google.golang.org/genai"
)

// desktopNoModelMessage is shown when a desktop turn runs without a model.
// It points at the composer's model chip and Settings.
const desktopNoModelMessage = "No AI model is configured. Choose a model with the model button below the message box, or set one up in Settings."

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
		return desktopTurnPlan{message: req.Message, opts: backend.TurnOptions{SystemContext: tui.GraphPlanModeSystemContext(), GraphPlanMode: true, ModelMode: backend.ModelModePlan}}
	}
	return desktopTurnPlan{message: req.Message, opts: backend.TurnOptions{ModelMode: backend.ModelModeNormal}}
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
	// The TUI's ANSI approval box is not forwarded (the app shows a card).
	skip := newApprovalBoxFilter()
	b.SetRawEventTap(func(eventType string, data map[string]any) {
		if skip(eventType, data) {
			return
		}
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

	atts, err := desktopAttachments(req.Attachments)
	if err != nil {
		emit(desktopEvent("error", map[string]any{"error": err.Error()}))
		emit(desktopEvent("done", map[string]any{"done": true}))
		return nil
	}
	plan.opts.Attachments = append(plan.opts.Attachments, atts...)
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

// newApprovalBoxFilter returns a per-turn filter that drops the text of an
// approval prompt event: RunTurn emits the approval (or auto_approved) event
// from the state delta and then that same event's text, which is the TUI's
// pre-rendered ANSI tool box (formatToolApprovalRequest). The app shows an
// approval card instead.
func newApprovalBoxFilter() func(eventType string, data map[string]any) bool {
	afterApproval := false
	return func(eventType string, data map[string]any) bool {
		switch eventType {
		case "approval", "auto_approved":
			afterApproval = true
			return false
		case "text":
			drop := afterApproval && (isTerminalToolBox(data["text"]) || isAuthorizationPromptText(data["text"]))
			if !drop {
				afterApproval = false
			}
			return drop
		}
		afterApproval = false
		return false
	}
}

// isAuthorizationPromptText reports whether v is the plain-text prompt of a
// folder-access (or web-mode tool) authorization request, which the card
// already shows; forwarded after the card it would read as a second prompt.
func isAuthorizationPromptText(v any) bool {
	t, _ := v.(string)
	return strings.Contains(t, "wants to access files outside the project directory:") ||
		strings.HasPrefix(strings.TrimSpace(t), "**Requesting approval to execute tool:")
}

// isTerminalToolBox reports whether v is the terminal's ANSI tool approval
// box (it carries escape sequences; agent prose never does).
func isTerminalToolBox(v any) bool {
	t, _ := v.(string)
	return strings.Contains(t, "\x1b[")
}

// desktopAttachments decodes the base64 images of a turn request.
func desktopAttachments(in []sessionhost.Attachment) ([]backend.Attachment, error) {
	out := make([]backend.Attachment, 0, len(in))
	for i, a := range in {
		data, err := base64.StdEncoding.DecodeString(a.Data)
		if err != nil || len(data) == 0 {
			return nil, fmt.Errorf("attachment %d is not valid base64 image data", i+1)
		}
		name := a.Filename
		if name == "" {
			name = fmt.Sprintf("image-%d", i+1)
		}
		out = append(out, backend.Attachment{Filename: name, MimeType: a.MimeType, Data: data})
	}
	return out, nil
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
	var sess session.Session
	if b.fileStore != nil {
		id = b.fileStore.LatestDescendant(id)
		s, err := codeLineageSession(ctx, b.fileStore, b.effectiveUserID(), id)
		if err != nil {
			return nil, fmt.Errorf("load session: %w", err)
		}
		sess = s
	} else {
		resp, err := b.sessionSvc.Get(ctx, &session.GetRequest{AppName: codeAppName, UserID: b.effectiveUserID(), SessionID: id})
		if err != nil {
			return nil, fmt.Errorf("load session: %w", err)
		}
		if resp != nil {
			sess = resp.Session
		}
	}
	if sess == nil {
		return json.RawMessage("[]"), nil
	}
	var redactor *credentials.Redactor
	if b.result != nil && b.result.ChatAgent != nil {
		redactor = b.result.ChatAgent.Redactor
	}
	msgs := api.SessionHistoryMessages(sess, redactor)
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
	sid, fs := b.sessionID, b.fileStore
	b.mu.Unlock()
	var modes map[string]sessionhost.ModelPinInfo
	if fs != nil && sid != "" {
		for k, v := range chainModelPins(fs, sid) {
			if v.Provider == "" || v.Model == "" {
				continue
			}
			if modes == nil {
				modes = map[string]sessionhost.ModelPinInfo{}
			}
			modes[k] = sessionhost.ModelPinInfo{Provider: v.Provider, Model: v.Model}
		}
	}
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
		Mode:       string(b.activeModeLocked()),
		Modes:      modes,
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

// SetModel switches the session's model for mode (sessionhost.ModelSetter).
// It reloads the shared config and stored secrets first, so providers added
// in Settings after the child started are usable, makes mode active and runs
// the TUI's /model path, which pins the choice on this session for that mode
// only. The configured default model is never changed.
func (a *desktopAgent) SetModel(ctx context.Context, mode, providerName, modelName string) (sessionhost.Info, error) {
	b := a.b
	if b.result == nil || b.result.SwappableLLM == nil {
		return sessionhost.Info{}, fmt.Errorf("%w: model switching is not available in this session", sessionhost.ErrModelUnavailable)
	}
	cfg, err := config.LoadAppConfig()
	if err != nil {
		return sessionhost.Info{}, fmt.Errorf("load config: %w", err)
	}
	if cfg.Providers == nil {
		cfg.Providers = map[string]config.ProviderConfig{}
	}
	if cs := b.result.CredentialStore; cs != nil {
		config.InjectProviderSecretsToConfig(cfg, cs.GetSecret)
	}
	b.mu.Lock()
	if b.appConfig != nil {
		cfg.ProviderTokenRefresh = b.appConfig.ProviderTokenRefresh
	}
	b.originalSandboxEnabled = cfg.Sandbox.Enabled
	forceHostExecution(cfg)
	b.appConfig = cfg
	b.mu.Unlock()
	// Select the mode without rebuilding its current model: the stored pin
	// may name a provider that no longer works, and this pick replaces it.
	b.setActiveModelMode(desktopModelMode(mode))
	if _, _, err := b.SetModelPin(ctx, providerName, modelName); err != nil {
		if strings.Contains(err.Error(), "not available") {
			return sessionhost.Info{}, fmt.Errorf("%w: %v", sessionhost.ErrModelUnavailable, err)
		}
		return sessionhost.Info{}, err
	}
	return a.Info(), nil
}

// SelectMode makes mode active and switches to this session's model for it
// (sessionhost.ModeSelector).
func (a *desktopAgent) SelectMode(ctx context.Context, mode string) (sessionhost.Info, error) {
	if _, _, err := a.b.SetModelMode(ctx, desktopModelMode(mode)); err != nil {
		return sessionhost.Info{}, err
	}
	return a.Info(), nil
}

// desktopModelMode maps a wire mode to a backend.ModelMode (normal when empty).
func desktopModelMode(mode string) backend.ModelMode {
	if mode == "" {
		return backend.ModelModeNormal
	}
	return backend.ModelMode(mode)
}

// RestoredApproval restores the authorization request a resumed session was
// waiting on: its events end with an awaiting_approval prompt and no user
// message after it (the app was closed, or the session child stopped, before
// the user answered). The request is set pending on the session's policy, so
// the answer resumes the tool call, and returned so the host routes the next
// message as that answer and the card stays actionable. Desktop only: the
// TUI does not show a restored card, so it does not restore the request.
func (a *desktopAgent) RestoredApproval() *sessionhost.Approval {
	b := a.b
	b.mu.Lock()
	id := b.sessionID
	b.mu.Unlock()
	if id == "" || b.fileStore == nil || b.result == nil || b.result.ChatAgent == nil {
		return nil
	}
	evs, err := b.fileStore.ReadTranscriptEvents(codeAppName, b.effectiveUserID(), id)
	if err != nil {
		return nil
	}
	req := unansweredAuthorization(evs)
	if req == nil {
		return nil
	}
	p := b.result.ChatAgent.GetOrCreateAuthPolicy(id)
	if cur := p.Pending(); cur != nil {
		req = cur
	} else if !p.TrySetPending(req) {
		return nil
	}
	return &sessionhost.Approval{Kind: req.Kind, Tool: req.Tool, Paths: append([]string(nil), req.Paths...), Options: append([]string(nil), req.Options...)}
}

var _ sessionhost.PendingRestorer = (*desktopAgent)(nil)

var _ sessionhost.ModelSetter = (*desktopAgent)(nil)
var _ sessionhost.ModeSelector = (*desktopAgent)(nil)

// desktopHandoffTimeout bounds the model call of a handoff summary.
const desktopHandoffTimeout = 120 * time.Second

// HandoffSummary asks the session's own model for a handoff summary of the
// session (the compaction tip's events, as /compact sees them) for an agent
// continuing on branch. The output passes through the session redactor;
// without one the summary is refused.
func (a *desktopAgent) HandoffSummary(ctx context.Context, branch string) (string, error) {
	b := a.b
	b.mu.Lock()
	configured := b.configured
	id := b.sessionID
	title := b.title
	workingDir := b.workingDir
	var llm persistentsession.LLMFunc
	var redactor *credentials.Redactor
	if b.result != nil {
		if b.result.LLM != nil {
			llm = MakeLLMFunc(b.result.LLM)
		}
		if b.result.ChatAgent != nil {
			redactor = b.result.ChatAgent.Redactor
		}
	}
	b.mu.Unlock()
	if !configured || llm == nil {
		return "", fmt.Errorf("%w: %w", sessionhost.ErrNoModel, persistentsession.ErrNoModel)
	}
	contents, err := b.handoffContents(ctx, id)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, desktopHandoffTimeout)
	defer cancel()
	repo := ""
	if workingDir != "" {
		repo = filepath.Base(workingDir)
	}
	out, err := persistentsession.SummarizeForHandoff(ctx, llm, contents, persistentsession.HandoffInput{Title: title, Branch: branch, Repo: repo})
	switch {
	case errors.Is(err, persistentsession.ErrNothingToSummarize):
		return "", fmt.Errorf("%w: %w", sessionhost.ErrNothingToSummarize, err)
	case errors.Is(err, persistentsession.ErrNoModel):
		return "", fmt.Errorf("%w: %w", sessionhost.ErrNoModel, err)
	case err != nil:
		return "", err
	}
	// The summary leaves this machine if the user sends it: without the
	// session's redactor it is refused rather than returned unredacted.
	if redactor == nil {
		return "", errHandoffNoRedactor
	}
	return redactor.Redact(out), nil
}

// errHandoffNoRedactor is returned when a handoff summary cannot be passed
// through the session's credential redactor.
var errHandoffNoRedactor = errors.New("handoff summary: the session has no credential redactor")

// handoffContents collects the contents of the session's lineage tip, the
// same way compactToChild does.
func (b *localAgentBackend) handoffContents(ctx context.Context, id string) ([]*genai.Content, error) {
	if id == "" || b.sessionSvc == nil {
		return nil, nil
	}
	if b.fileStore != nil {
		id = b.fileStore.LatestDescendant(id)
	}
	resp, err := b.sessionSvc.Get(ctx, &session.GetRequest{AppName: codeAppName, UserID: b.effectiveUserID(), SessionID: id})
	if err != nil {
		return nil, fmt.Errorf("load session: %w", err)
	}
	if resp == nil || resp.Session == nil {
		return nil, nil
	}
	var contents []*genai.Content
	for ev := range resp.Session.Events().All() {
		if ev != nil && ev.LLMResponse.Content != nil {
			contents = append(contents, ev.LLMResponse.Content)
		}
	}
	return contents, nil
}

var _ sessionhost.HandoffSummarizer = (*desktopAgent)(nil)

func desktopPermissions(s backend.CodePermissionsSnapshot) sessionhost.Permissions {
	return sessionhost.Permissions{
		AllFolders: s.SessionAllFolders, AllTools: s.AllToolsSession,
		PlanFullAccess: s.PlanFullAccess, CLIOverride: s.CLIOverride, Source: string(s.Source),
	}
}

// Permissions reports the session's grants (sessionhost.PermissionsController).
func (a *desktopAgent) Permissions(ctx context.Context) (sessionhost.Permissions, error) {
	snap, err := a.b.CodePermissions(ctx)
	if err != nil {
		return sessionhost.Permissions{}, err
	}
	return desktopPermissions(snap), nil
}

// SetPermission grants or revokes one session grant, through the same backend
// methods as the TUI's permissions overlay.
func (a *desktopAgent) SetPermission(ctx context.Context, scope sessionhost.PermissionScope, allow bool) (sessionhost.Permissions, error) {
	b := a.b
	snap, err := b.CodePermissions(ctx)
	if err != nil {
		return sessionhost.Permissions{}, err
	}
	if snap.CLIOverride {
		return sessionhost.Permissions{}, fmt.Errorf("%w: auto-approve is on", sessionhost.ErrPermissionLocked)
	}
	switch scope {
	case sessionhost.PermissionAllFolders:
		_, err = b.SetCodeSessionPermission(ctx, snap.SessionID, backend.CodePermissionSessionAllFolders, allow)
	case sessionhost.PermissionAllTools:
		_, err = b.SetCodeSessionPermission(ctx, snap.SessionID, backend.CodePermissionSessionAllTools, allow)
	case sessionhost.PermissionPlanFullAccess:
		if allow {
			return sessionhost.Permissions{}, errors.New("plan full access can only be revoked")
		}
		err = b.RevokeCodePermission(ctx, backend.CodePermissionPlanFullAccess)
	default:
		return sessionhost.Permissions{}, fmt.Errorf("unknown permission scope %q", scope)
	}
	if err != nil {
		return sessionhost.Permissions{}, err
	}
	return a.Permissions(ctx)
}

var _ sessionhost.PermissionsController = (*desktopAgent)(nil)
