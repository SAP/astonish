package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"google.golang.org/adk/session"
	"google.golang.org/adk/tool"

	"github.com/SAP/astonish/pkg/agentteam"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/process"
	"github.com/SAP/astonish/pkg/sandbox"
	persistentsession "github.com/SAP/astonish/pkg/session"
	"github.com/SAP/astonish/pkg/store"
)

// Bot adapter of the agent-team engine (pkg/agentteam).
//
// The run lives in an AgentRun of the Bot's scope; role turns are
// server-started chat turns (app BotAppName) in hidden role sessions aliased
// to the Bot's container, with tools limited to the role's tool groups;
// delivery is a message from the Employee. The driver, leases, recovery and
// interrupts are the engine's, exactly as for Code Cloud.

// botRunStore is the RunStore over an AgentRunStore.
type botRunStore struct{ runs store.AgentRunStore }

var _ agentteam.RunStore = botRunStore{}

func botDecodeRun(rec *store.AgentRunRecord) (*process.Run, error) {
	if rec == nil || len(rec.Run) == 0 || string(rec.Run) == "null" {
		return nil, nil
	}
	return process.DecodeRun(rec.Run)
}

func (s botRunStore) Load(ctx context.Context, mainID string) (*process.Run, int64, error) {
	rec, err := s.runs.Get(ctx, mainID)
	if err != nil || rec == nil {
		return nil, 0, err
	}
	run, err := botDecodeRun(rec)
	return run, rec.Rev, err
}

func (s botRunStore) CAS(ctx context.Context, mainID string, rev int64, run *process.Run) (int64, error) {
	rec, err := s.runs.Get(ctx, mainID)
	if err != nil {
		return 0, err
	}
	if rec == nil {
		return 0, store.ErrAgentRunNotFound
	}
	raw, err := json.Marshal(run)
	if err != nil {
		return 0, err
	}
	next := *rec
	next.Run = raw
	nrev, err := s.runs.CAS(ctx, mainID, rev, next)
	if errors.Is(err, store.ErrAgentRunConflict) {
		return 0, fmt.Errorf("%w: %w", agentteam.ErrConflict, err)
	}
	return nrev, err
}

func (s botRunStore) AcquireLease(ctx context.Context, mainID, owner string, until time.Time) error {
	err := s.runs.AcquireLease(ctx, mainID, owner, until)
	if errors.Is(err, store.ErrAgentRunLeased) {
		return fmt.Errorf("%w: %w", agentteam.ErrLeased, err)
	}
	return err
}

func (s botRunStore) ReleaseLease(ctx context.Context, mainID, owner string) error {
	return s.runs.ReleaseLease(ctx, mainID, owner)
}

// botLeaseLive reports whether a run's driver still holds a lease.
func botLeaseLive(rec *store.AgentRunRecord, now time.Time) bool {
	return rec != nil && rec.LeaseOwner != "" && rec.LeaseUntil != nil && rec.LeaseUntil.After(now)
}

// botEffectiveStatus reports a running run whose driver lost its lease as
// interrupted (without writing it).
func botEffectiveStatus(run *process.Run, rec *store.AgentRunRecord, now time.Time) process.RunStatus {
	if run.Status == process.RunRunning && !botLeaseLive(rec, now) {
		return process.RunInterrupted
	}
	return run.Status
}

func agentteamUpdate(ctx context.Context, s agentteam.RunStore, mainID string, fn func(*process.Run) (bool, error)) (*process.Run, error) {
	return agentteam.Update(ctx, s, mainID, fn)
}

// --- role sessions ---------------------------------------------------------

// botTurnMarker marks a server-started Bot turn (never set from client input).
type botTurnMarkerKey struct{}

func withBotTurn(ctx context.Context) context.Context {
	return context.WithValue(ctx, botTurnMarkerKey{}, true)
}

func botServerTurn(ctx context.Context) bool {
	v, _ := ctx.Value(botTurnMarkerKey{}).(bool)
	return v
}

// botEnsureRoleSession returns the role's hidden session, creating it when
// existing is empty or gone. Role sessions are children of the main session
// (parent id), so session lists skip them.
func botEnsureRoleSession(r *http.Request, t *botTeam, role *process.RoleSpec, existing string) (string, error) {
	svc, titles := codeSessionServices(r)
	if svc == nil {
		return "", errCodeSessionStore
	}
	uid := effectiveUserID(r)
	if existing != "" {
		if resp, err := svc.Get(r.Context(), &session.GetRequest{AppName: BotAppName, UserID: uid, SessionID: existing}); err == nil && resp != nil && resp.Session != nil {
			return existing, nil
		}
	}
	resp, err := svc.Create(r.Context(), &session.CreateRequest{
		AppName: BotAppName, UserID: uid,
		State: map[string]any{persistentsession.StateKeyParentID: t.bot.SessionID},
	})
	if err != nil {
		return "", fmt.Errorf("create %s session: %w", role.Name, err)
	}
	id := resp.Session.ID()
	if titles != nil {
		_ = titles.SetSessionTitle(r.Context(), id, role.Name+" · "+t.bot.Name)
	}
	return id, nil
}

// botRoleMain reports whether sessionID is a role session of a Bot and the
// Bot's main session (from the session's parent id).
func botRoleMain(r *http.Request, sessionID string) (string, bool) {
	svc := store.FromRequest(r)
	if svc == nil {
		return "", false
	}
	ss := resolveSessionStore(svc, sessionID, r)
	if ss == nil {
		return "", false
	}
	meta, err := ss.GetSessionMeta(r.Context(), sessionID)
	if err != nil || meta == nil || meta.ParentID == "" || !IsBotApp(meta.AppName) {
		return "", false
	}
	return meta.ParentID, true
}

// --- environment --------------------------------------------------------------

// botEnvFor builds the driver env of a Bot's main session.
func botEnvFor(tc codeTurnContext, sessionID string) (*codeProcessEnv, error) {
	r := tc.request(http.MethodGet, "/api/studio/bots")
	t := botTeamForSession(r.Context(), sessionID)
	if t == nil {
		return nil, errors.New("the session is not a Bot's")
	}
	pool, err := codeSandboxPoolCtx(tc.ctx)
	if err != nil {
		return nil, err
	}
	codeBindScope(r, pool, sessionID)
	backend := pool.GetBackend()
	ws := codeWorkspace(pool)
	env := &codeProcessEnv{sessionID: sessionID, rs: t.runStore(), prompts: botPrompts{bot: t.bot}, appName: BotAppName,
		log: "bot team", orchWhileWorking: true}
	agentWorkspaceIO(env, backend, ws, sessionID)
	env.activity = func() { codeTouchActivity(r, sessionID) }
	env.turn = func(spec codeTurnSpec) codeTurnResult {
		spec.AppName = BotAppName
		res := codeRunTurn(codeTurnContext{ctx: withBotTurn(tc.ctx), set: tc.set}, spec)
		if spec.Role == "" && res.Err == nil {
			// An Employee turn that answered a routine without handing work
			// to the team is the routine's result.
			botNotifyRoutinesAtRest(tc.ctx, t, res.FinalText)
		}
		return res
	}
	env.roleSession = func(role *process.RoleSpec, existing string) (string, error) {
		return botEnsureRoleSession(r, t, role, existing)
	}
	env.persist = func(ctx context.Context, sid, role, text string) {
		svc, _ := codeSessionServices(r)
		persistSessionMessage(ctx, svc, effectiveUserID(r), sid, role, text, BotAppName)
	}
	env.stopRole = func(sid string) {
		if runner := getChatRunnerRegistry().Get(sid); runner != nil && !runner.IsDone() {
			runner.Stop()
		}
	}
	env.progress = func(ctx context.Context, run *process.Run, h *process.Handoff, sid string) process.HandoffProgress {
		p := process.HandoffProgress{UpdatedAt: time.Now()}
		if run.Scripted {
			p.Actions = []string{"scripted: working on " + strings.Join(h.Items, ", ")}
		} else if runner := getChatRunnerRegistry().Get(sid); runner != nil {
			p.Actions = codeRecentActions(runner.GetHistory(), 5)
		}
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		out, _, err := codeExecScript(cctx, backend, sessionID, "cd "+shellQuote(ws)+"/outputs 2>/dev/null || exit 0; "+
			"find . -type f -newermt '-30 minutes' 2>/dev/null | sed 's|^./||' | head -n 12")
		if err == nil && strings.TrimSpace(out) != "" {
			p.Changes = codeClipTail("outputs: "+strings.Join(strings.Fields(out), ", "), 1500)
		}
		return p
	}
	env.deliver = func(ctx context.Context, run *process.Run) (string, error) {
		botDeliver(ctx, env, t, run)
		return "", nil
	}
	env.propose = func(ctx context.Context, spec process.RoleSpec) error {
		_, err := botProposeRole(ctx, t, spec)
		return err
	}
	botBridgeHooks(env, t)
	return env, nil
}

// botDeliverMessage posts the delivery as the Employee's final message.
func botDeliverMessage(ctx context.Context, env *codeProcessEnv, run *process.Run) {
	if env.persist == nil {
		return
	}
	var b strings.Builder
	summary := strings.TrimSpace(run.DeliverSummary)
	if summary != "" {
		b.WriteString(summary)
	} else {
		b.WriteString("Done.")
	}
	if files := botDeliveredFiles(run, summary); len(files) > 0 {
		b.WriteString("\n\n" + botFileLinks(files))
	}
	env.persist(ctx, env.sessionID, "model", b.String())
}

// botDeliveredFiles lists the files the user receives with a delivery: the
// artifacts of the latest done report per item finished since the previous
// delivery (what a role produced for the user), as workspace paths, minus
// those the Employee's summary already links. Working documents (report docs: QC records, ledgers, notes) stay on
// disk and in the Files tab; they are not linked.
func botDeliveredFiles(run *process.Run, summary string) []string {
	latest := map[string]*process.Report{}
	for i := range run.Handoffs {
		h := &run.Handoffs[i]
		if h.Report == nil || h.Status == process.HandoffFailed {
			continue
		}
		for _, id := range h.Items {
			latest[id] = h.Report
		}
	}
	var files []string
	seen := map[string]bool{}
	for _, it := range run.Items {
		rep := latest[it.ID]
		if rep == nil || (it.DoneSeq > 0 && it.DoneSeq <= run.DeliveredSeq) {
			continue
		}
		for _, a := range rep.Artifacts {
			p := run.Pack.ArtifactsDir() + "/" + a.Name
			if seen[p] || strings.Contains(summary, "workspace:"+p) || strings.Contains(summary, "workspace:"+(&url.URL{Path: p}).EscapedPath()) {
				continue
			}
			seen[p] = true
			files = append(files, p)
		}
	}
	return files
}

// botFileLinks renders workspace files as markdown links with the
// workspace: scheme, which the Bot transcript shows as download cards.
func botFileLinks(files []string) string {
	var b strings.Builder
	b.WriteString("Files:")
	for _, f := range files {
		name := f[strings.LastIndex(f, "/")+1:]
		fmt.Fprintf(&b, "\n- [%s](%s%s)", botMarkdownLabel(name), BotWorkspaceLinkScheme, (&url.URL{Path: f}).EscapedPath())
	}
	return b.String()
}

// BotWorkspaceLinkScheme prefixes workspace-relative file links in Bot
// messages ([report.md](workspace:outputs/report.md)).
const BotWorkspaceLinkScheme = "workspace:"

// botMarkdownLabel escapes the characters that would end a link label.
func botMarkdownLabel(s string) string {
	return strings.NewReplacer(`\`, `\\`, "[", `\[`, "]", `\]`).Replace(s)
}

// botStartDriver takes the run's lease for this process and starts the
// driver with this request's context.
func botStartDriver(r *http.Request, t *botTeam) bool {
	if codeShuttingDown() || t == nil || t.bot.SessionID == "" {
		return false
	}
	if err := t.stores.Runs.AcquireLease(r.Context(), t.bot.SessionID, codeProcessOwner, time.Now().Add(codeProcessLeaseTTL)); err != nil {
		return false
	}
	go botDrive(newCodeTurnContext(r), t.bot.SessionID)
	return true
}

// botDrive drives a Bot's team run (tests swap it).
var botDrive func(tc codeTurnContext, sessionID string)

func init() {
	botDrive = func(tc codeTurnContext, sessionID string) { agentDriveWith(tc, sessionID, botEnvFor) }
}

// botPauseRun pauses a running or waiting run and stops its turns.
func botPauseRun(ctx context.Context, t *botTeam) (bool, error) {
	paused := false
	run, err := agentteam.Update(ctx, t.runStore(), t.bot.SessionID, func(run *process.Run) (bool, error) {
		paused = run.Pause() == nil
		return paused, nil
	})
	if paused {
		codeStopRunners(t.bot.SessionID, run)
		codeWaitStopped(t.bot.SessionID, run, 15*time.Second)
	}
	return paused, err
}

// botResumeRun continues a paused or interrupted run (or a running one
// whose driver died) with this request's context.
func botResumeRun(r *http.Request, t *botTeam) (*process.Run, error) {
	leased := botTakeStaleLease(r.Context(), t)
	resumed := false
	run, err := agentteam.Update(r.Context(), t.runStore(), t.bot.SessionID, func(run *process.Run) (bool, error) {
		resumed = false
		now := time.Now()
		if run.Status == process.RunRunning {
			if !leased {
				return false, nil
			}
			run.Recover(now)
			resumed = true
			return true, nil
		}
		if run.Resume() != nil {
			return false, nil
		}
		run.Recover(now)
		resumed = true
		return true, nil
	})
	if err == nil && resumed {
		botStartDriver(r, t)
	} else if leased {
		_ = t.stores.Runs.ReleaseLease(context.WithoutCancel(r.Context()), t.bot.SessionID, codeProcessOwner)
	}
	return run, err
}

// botTakeStaleLease takes a running run's lease when no driver holds it.
func botTakeStaleLease(ctx context.Context, t *botTeam) bool {
	rec, err := t.stores.Runs.Get(ctx, t.bot.SessionID)
	if err != nil || rec == nil || botLeaseLive(rec, time.Now()) {
		return false
	}
	return t.stores.Runs.AcquireLease(ctx, t.bot.SessionID, codeProcessOwner, time.Now().Add(codeProcessLeaseTTL)) == nil
}

// botInput queues text for the Employee and wakes the run (a delivered run
// reopens). It starts the driver when the run runs and none drives it.
func botInput(r *http.Request, t *botTeam, text string) error {
	return botInputWith(r, t, text, nil)
}

// botInputWith is botInput with extra changes to the run, applied in the
// same write as the queued text (a requester to tell, an item to close).
func botInputWith(r *http.Request, t *botTeam, text string, also func(*process.Run) bool) error {
	codeTouchActivity(r, t.bot.SessionID)
	if rec, _ := t.stores.Runs.Get(r.Context(), t.bot.SessionID); rec != nil {
		if run, _ := botDecodeRun(rec); run != nil && run.Status == process.RunRunning && !botLeaseLive(rec, time.Now()) {
			_, _ = botResumeRun(r, t)
		}
	}
	full := false
	run, err := agentteam.Update(r.Context(), t.runStore(), t.bot.SessionID, func(run *process.Run) (bool, error) {
		full = false
		if len(run.Inbox) >= codeProcessInboxMax {
			full = true
			return false, nil
		}
		if run.Status == process.RunPaused || run.Status == process.RunInterrupted {
			if run.Resume() != nil {
				return false, nil
			}
			run.Recover(time.Now())
		}
		if also != nil && !also(run) {
			return false, nil
		}
		if err := run.Input(text); err != nil {
			return false, err
		}
		return true, nil
	})
	if err != nil {
		return err
	}
	if full {
		return errors.New("too many queued messages")
	}
	if run != nil && run.Status == process.RunRunning {
		botStartDriver(r, t)
	}
	return nil
}

// --- prompts ------------------------------------------------------------------

// botPrompts renders the Employee's and the specialists' messages.
type botPrompts struct{ bot *store.BotRecord }

const botRedirectPrefix = "**Employee correction:** your previous attempt at this task was stopped: "

func botRedirectNote(reason string) string {
	return botRedirectPrefix + strings.TrimSpace(reason) + ". Continue from what is already in the workspace. End with role_report."
}

const botInterruptedNote = "**Note:** your previous attempt at this task was interrupted by a server restart. " +
	"Check the workspace (the outputs folder) and continue from there; do not redo finished work. End with role_report."

func (p botPrompts) OrchestratorMessage(run *process.Run) string {
	var b strings.Builder
	if run.OrchPending {
		fmt.Fprintf(&b, "**First message to %s**\n\n%s\n", p.bot.Name, strings.TrimSpace(run.Request))
		b.WriteString("\nReply to the user now. If the job needs specialists, propose them with team_propose_role.")
	} else {
		b.WriteString("**Team update**\n")
	}
	for _, h := range run.UnseenResults() {
		name := run.Pack.RoleName(h.Role)
		ids := strings.Join(h.Items, ", ")
		if h.Status == process.HandoffFailed {
			fmt.Fprintf(&b, "\n- %s · %s · %s: failed: %s", h.ID, name, ids, h.Error)
			continue
		}
		rep := h.Report
		fmt.Fprintf(&b, "\n- %s · %s · %s: %s — %s", h.ID, name, ids, rep.Status, codeClip(rep.Summary, 2000))
		for _, q := range rep.Questions {
			fmt.Fprintf(&b, "\n  question: %s", codeClip(q.Text, 600))
		}
		for _, u := range rep.Unmet {
			fmt.Fprintf(&b, "\n  unmet: %s", codeClip(u, 300))
		}
		for _, a := range rep.Artifacts {
			fmt.Fprintf(&b, "\n  file: %s/%s", run.Pack.ArtifactsDir(), a.Name)
		}
	}
	if len(run.Inbox) > 0 {
		b.WriteString("\n\nMessages:")
		for _, m := range run.Inbox {
			fmt.Fprintf(&b, "\n- %s", strings.TrimSpace(m))
		}
	}
	if len(run.Notices) > 0 {
		b.WriteString("\n\nNotices:")
		for _, n := range run.Notices {
			fmt.Fprintf(&b, "\n- %s", n)
		}
	}
	return strings.TrimSpace(b.String())
}

func (p botPrompts) HandoffMessage(run *process.Run, h *process.Handoff) string {
	return teamHandoffMessage(run, h, botRedirectNote, botInterruptedNote)
}

func (p botPrompts) RoleSystemContext(run *process.Run, role *process.RoleSpec) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are the %s on the team of the Bot %q. ", role.Name, p.bot.Name)
	b.WriteString("Work comes only from the Employee (the Bot's lead), as handoff messages in this conversation; you never talk to the user. ")
	b.WriteString("Do not ask questions in chat. If something essential is unclear, report status \"blocked\" with your questions.\n\n")
	b.WriteString(strings.TrimSpace(role.Instructions))
	fmt.Fprintf(&b, "\n\nSave your files in the %s folder of the workspace. In role_report, list as artifacts (paths relative to that folder, e.g. project/Report.md) only what the user should receive from this step; when the user's process stops for an approval or review, that is the single review document it describes (combine its parts into one file if needed). List working files (QC records, ledgers, notes, drafts) as docs: they stay in the workspace and are not sent to the user.", run.Pack.ArtifactsDir())
	b.WriteString(" When the handoff points to the user's process (a skill, workflow or rules file), read the parts that apply in full before you work, and follow them. Before you report done, check your output against those rules and list every rule or requirement you could not meet in role_report unmet — never report a broken rule as done silently.")
	b.WriteString(" End every turn by calling role_report exactly once: status done, blocked or findings, and a summary the Employee can act on.")
	return b.String()
}

// botOrchestratorSystemContext is the Employee's per-turn contract: its
// identity and memory, the team and the board.
func botOrchestratorSystemContext(ctx context.Context, t *botTeam, run *process.Run, identity, memory string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are %s, a Bot: the Employee who leads its team of agents.\n", t.bot.Name)
	if identity != "" {
		b.WriteString("\n## Who you are (IDENTITY.md)\n" + identity + "\n")
	}
	if memory != "" {
		b.WriteString("\n## What you remember (MEMORY.md)\n" + memory + "\n")
	}
	b.WriteString("\nKeep IDENTITY.md and MEMORY.md in the workspace current with the file tools when the user tells you who you are or something worth remembering.\n\n")
	b.WriteString(process.RenderPlaybook(&run.Pack))
	b.WriteString("\n\n## Board\n" + codeBoardText(run))
	if p := run.PendingProposal(); p != nil {
		fmt.Fprintf(&b, "\n\nA role proposal waits for the user's answer: %s (%s).", p.Role.Name, p.ID)
	}
	b.WriteString("\n\nUse process_create_items, process_assign, process_status, process_cancel_items, process_interrupt and process_deliver for the team's work, " +
		"team_propose_role / team_update_role / team_remove_role for the team, routine_create / routine_update / routine_pause for schedules, " +
		"bot_handoff to give a request to another of the user's Bots, and code_request (when available) to have Code Cloud build a change. " +
		"Answer the user yourself when that is enough. While agents work you keep talking to the user; you are woken with their reports.")
	return b.String()
}

// botReadIdentity reads IDENTITY.md and MEMORY.md (bounded) from the Bot's
// workspace.
func botReadIdentity(ctx context.Context, pool sandbox.ToolNodePool, sessionID string) (string, string) {
	if pool == nil || pool.GetBackend() == nil {
		return "", ""
	}
	ws := codeWorkspace(pool)
	read := func(name string, max int) string {
		out, code, err := codeExecScript(ctx, pool.GetBackend(), sessionID, fmt.Sprintf("head -c %d %s 2>/dev/null", max, shellQuote(ws+"/"+name)))
		if err != nil || code != 0 {
			return ""
		}
		return strings.TrimSpace(out)
	}
	return read("IDENTITY.md", botIdentityMax), read("MEMORY.md", botMemoryMax)
}

// --- user turns -------------------------------------------------------------

// botTurnContext is the Employee contract added to a Bot main session's turn
// ("" for other sessions and role turns).
func botTurnContext(r *http.Request, sessionID string, pool sandbox.ToolNodePool) string {
	if tr, ok := codeTurnRoleFrom(r.Context()); ok && tr.Role != "" {
		return ""
	}
	t := botTeamForSession(r.Context(), sessionID)
	if t == nil {
		return ""
	}
	run, _, err := t.runStore().Load(r.Context(), sessionID)
	if err != nil || run == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	identity, memory := botReadIdentity(ctx, pool, sessionID)
	return botOrchestratorSystemContext(r.Context(), t, run, identity, memory)
}

// botBeforeUserTurn prepares a user's own turn in a Bot's main session: the
// container is started when it was paused, and a delivered run reopens so
// the turn has the team tools.
func botBeforeUserTurn(r *http.Request, sessionID string) {
	if botServerTurn(r.Context()) {
		return
	}
	t := botTeamForSession(r.Context(), sessionID)
	if t == nil {
		return
	}
	if pool, err := codeSandboxPool(r); err == nil {
		if err := botEnsureContainer(r, pool, sessionID); err != nil {
			slog.Warn("bot turn: container", "bot", t.bot.ID, "error", err)
		}
	}
	if t.bot.Status == store.BotStatusPaused {
		if b, err := t.stores.Bots.Update(r.Context(), t.bot.ID, time.Time{}, func(b *store.BotRecord) { b.Status = store.BotStatusActive }); err == nil {
			t.bot = b
		}
		_, _ = botResumeRun(r, t)
	}
	_, _ = agentteam.Update(r.Context(), t.runStore(), sessionID, func(run *process.Run) (bool, error) {
		return run.Reopen() == nil, nil
	})
}

// botAfterUserTurn wakes the team once the user's own turn ends, with this
// request's context.
func botAfterUserTurn(r *http.Request, sessionID string, runner *ChatRunner) {
	if botServerTurn(r.Context()) || runner == nil {
		return
	}
	t := botTeamForSession(r.Context(), sessionID)
	if t == nil {
		return
	}
	r2 := r.Clone(context.WithoutCancel(r.Context()))
	go func() {
		for !runner.IsDone() {
			time.Sleep(100 * time.Millisecond)
		}
		run, err := agentteam.Update(r2.Context(), t.runStore(), sessionID, func(cur *process.Run) (bool, error) {
			return cur.Wake() == nil, nil
		})
		if err != nil || run == nil || run.Status != process.RunRunning {
			return
		}
		botStartDriver(r2, t)
	}()
}

// errBotRoleSessionForbidden is the 403 text for browser posts into a Bot
// role session.
const errBotRoleSessionForbidden = "This is an agent's session; talk to the Employee"

// botNativeTools are the Employee's team tools (or a role's role_report)
// for a Bot turn.
func botNativeTools(r *http.Request, botSession bool, sessionID string) []tool.Tool {
	if !botSession {
		return nil
	}
	return botTeamTools(r.Context(), sessionID)
}

// agentTurnToolGroups is the tool-group restriction of a server-started
// role turn (nil for every other turn, including Code Cloud roles).
func agentTurnToolGroups(r *http.Request, botSession bool) []string {
	if !botSession {
		return nil
	}
	tr, ok := codeTurnRoleFrom(r.Context())
	if !ok || tr.Role == "" {
		return nil
	}
	if len(tr.ToolGroups) == 0 {
		return []string{string(process.ToolGroupFiles), string(process.ToolGroupShell)}
	}
	return append([]string(nil), tr.ToolGroups...)
}

// BotSystemContext is the server-owned per-turn context of every Bot turn.
func BotSystemContext(workspace, searchTool string) string {
	research := "- Research the web with the configured search tool when one exists (find it with search_tools); use web_fetch only for URLs you already know, and the browser tools only for interactive pages, logins or media. Verify facts before you report them."
	if searchTool != "" {
		research = "- Research the web with `" + searchTool + "` first (if it is not directly callable, find it with search_tools); use web_fetch only for URLs you already know, and the browser tools only for interactive pages, logins or media. Verify facts before you report them."
	}
	return strings.Join([]string{
		"ASTONISH BOT — you run inside an isolated Linux computer (a container) that belongs to this Bot; it is not the user's machine.",
		"- The Bot's workspace is " + workspace + ". Files the user should get go in " + workspace + "/outputs.",
		"- When you tell the user about a file in the workspace, link it so they can download it from the chat: [report.pdf](workspace:outputs/report.pdf) (the path is relative to the workspace).",
		"- Files the user attaches in chat are saved in " + workspace + "/" + BotUploadsDir + " (a .zip is also extracted into a folder next to it); the message lists their paths. Read them from there, and hand an agent the paths it needs.",
		"- You may install tools with apt-get, npm or pip; the computer is the Bot's own and keeps its files between conversations. `sh` is dash: run bash scripts with `bash -lc`, and install pip packages in a virtual environment (python3 -m venv).",
		research,
		"- More tools exist than you see: search_tools finds them (search_tools(\"*\") lists all), describe_tools shows how to call one, and execute_tool runs it. Search before deciding a capability is missing.",
	}, "\n")
}

// botSearchToolName returns the model-visible name of the configured web
// search tool, or "" when none is configured.
func botSearchToolName(cfg *config.AppConfig) string {
	ok, server, name := IsWebSearchConfiguredWith(cfg)
	if !ok {
		return ""
	}
	if server == "perplexity" {
		return "perplexity_web_search"
	}
	return name
}

// --- recovery ------------------------------------------------------------------

// BotRecoveryOwner is the identity a recovered Bot run continues as.
type BotRecoveryOwner = CodeRecoveryOwner

// BotTeamRecoverCandidate reports whether a Bot run needs recovery (running,
// lease not live) and whom it continues as.
func BotTeamRecoverCandidate(rec *store.AgentRunRecord, org, team string, now time.Time) (BotRecoveryOwner, bool) {
	run, err := botDecodeRun(rec)
	if err != nil || run == nil || !agentteam.Recoverable(run) || botLeaseLive(rec, now) {
		return BotRecoveryOwner{}, false
	}
	o := BotRecoveryOwner{UserID: rec.UserID, OrgSlug: org, TeamSlug: team}
	if run.Owner != nil && run.Owner.UserID != "" {
		o.UserID = run.Owner.UserID
		if run.Owner.OrgSlug != "" {
			o.OrgSlug = run.Owner.OrgSlug
		}
		if run.Owner.TeamSlug != "" {
			o.TeamSlug = run.Owner.TeamSlug
		}
	}
	return o, o.UserID != ""
}

// BotTeamRecover continues a Bot's team run as its owner after its driver
// died. r must carry the owner-scoped recovery context (tenant middleware
// applied). The Bot is re-resolved in scope; its container is brought back,
// Recover is applied under the lease and the driver started.
func BotTeamRecover(r *http.Request, scope store.BotScope, mainID string) CodeRecoverOutcome {
	if codeShuttingDown() {
		return CodeRecoverSkipped
	}
	ctx := r.Context()
	st := botStoresFor(r, scope)
	if st == nil {
		return CodeRecoverSkipped
	}
	rec, err := st.Runs.Get(ctx, mainID)
	if err != nil || rec == nil {
		return CodeRecoverSkipped
	}
	tc := store.TenantContextFrom(ctx)
	org, team := "", ""
	if tc != nil {
		org, team = tc.OrgSlug, tc.TeamSlug
	}
	owner, ok := BotTeamRecoverCandidate(rec, org, team, time.Now())
	if !ok {
		return CodeRecoverSkipped
	}
	rs := botRunStore{runs: st.Runs}
	refuse := func(why string) CodeRecoverOutcome {
		return CodeRecoverOutcome(agentteam.RefuseRecovery(ctx, rs, mainID, codeProcessOwner, codeProcessLeaseTTL, "recovery refused: "+why))
	}
	if owner.UserID != effectiveUserID(r) {
		return refuse("the run belongs to another user")
	}
	b, err := st.Bots.GetBySession(ctx, mainID)
	if err != nil || b == nil || b.OwnerID != owner.UserID {
		return refuse("the Bot no longer exists or is not the owner's")
	}
	slots := codeRecoverSlots
	select {
	case slots <- struct{}{}:
	default:
		return CodeRecoverBusy
	}
	freeSlot := func() { <-slots }
	if err := st.Runs.AcquireLease(ctx, mainID, codeProcessOwner, time.Now().Add(codeProcessLeaseTTL)); err != nil {
		freeSlot()
		if errors.Is(err, store.ErrAgentRunLeased) {
			return CodeRecoverLeased
		}
		return CodeRecoverFailed
	}
	t := &botTeam{bot: b, stores: st}
	r2 := r.Clone(context.WithoutCancel(ctx))
	go func() {
		bg := r2.Context()
		lost, stopHold := agentteam.HoldLease(bg, rs, mainID, codeProcessOwner, codeProcessLeaseTTL, codeProcessLeaseRenew, codeShutdownCtx)
		defer func() {
			stopHold()
			freeSlot()
			if p := recover(); p != nil {
				slog.Error("bot recover: panic", "session", mainID, "panic", fmt.Sprint(p))
				_ = agentteam.MarkInterrupted(bg, rs, mainID, "recovery failed: internal error")
				_ = st.Runs.ReleaseLease(bg, mainID, codeProcessOwner)
			}
		}()
		var perr error
		if pool, err := codeSandboxPoolCtx(bg); err != nil {
			perr = err
		} else {
			perr = botEnsureContainer(r2, pool, mainID)
		}
		stopHold()
		if lost.Err() != nil {
			return
		}
		if err := st.Runs.AcquireLease(bg, mainID, codeProcessOwner, time.Now().Add(codeProcessLeaseTTL)); err != nil {
			return
		}
		if perr != nil {
			_ = agentteam.MarkInterrupted(bg, rs, mainID, "recovery failed: "+perr.Error())
			_ = st.Runs.ReleaseLease(bg, mainID, codeProcessOwner)
			return
		}
		report, err := agentteam.ApplyRecover(bg, rs, mainID)
		if err != nil {
			_ = st.Runs.ReleaseLease(bg, mainID, codeProcessOwner)
			return
		}
		slog.Info("bot recover: continuing run", "session", mainID, "bot", t.bot.ID, "applied", report.Applied, "restarted", report.Restarted)
		botDrive(newCodeTurnContext(r2), mainID)
	}()
	return CodeRecoverRecovered
}
