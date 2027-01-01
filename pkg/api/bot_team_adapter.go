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
	"github.com/SAP/astonish/pkg/tools"
)

// Bot adapter of the agent-team engine (pkg/agentteam).
//
// The run lives in an AgentRun of the Bot's scope; role turns are
// server-started chat turns (app BotAppName) in hidden role sessions aliased
// to the Bot's container, with tools limited to the role's tool groups;
// delivery is a message from the Lead. The driver, leases, recovery and
// interrupts are the engine's, exactly as for Code Cloud.

// botRunStore is the RunStore over an AgentRunStore.
type botRunStore struct{ runs store.AgentRunStore }

var _ agentteam.RunStore = botRunStore{}

func botDecodeRun(rec *store.AgentRunRecord) (*process.Run, error) {
	if rec == nil || len(rec.Run) == 0 || string(rec.Run) == "null" {
		return nil, nil
	}
	run, err := process.DecodeRun(rec.Run)
	if run != nil {
		// Every Bot run requires works, also runs created before works were
		// records (the flag is written back with the next update).
		run.WorksRequired = true
	}
	return run, err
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
// (parent id), so session lists skip them. A role has one session per work;
// its title names the work.
func botEnsureRoleSession(r *http.Request, t *botTeam, role *process.RoleSpec, work, existing string) (string, error) {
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
		title := role.Name + " · " + t.bot.Name
		if work != "" {
			title = role.Name + " · " + work + " · " + t.bot.Name
		}
		_ = titles.SetSessionTitle(r.Context(), id, title)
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
		log: "bot team", orchWhileWorking: true, sessionPerWork: true}
	agentWorkspaceIO(env, backend, ws, sessionID)
	env.activity = func() { codeTouchActivity(r, sessionID) }
	env.turn = func(spec codeTurnSpec) codeTurnResult {
		spec.AppName = BotAppName
		// Bot turns never use the Factory pin.
		spec.ModelMode = store.ModelModeNormal
		res := codeRunTurn(codeTurnContext{ctx: withBotTurn(tc.ctx), set: tc.set}, spec)
		if spec.Role == "" && res.Err == nil {
			// An Lead turn that answered a routine without handing work
			// to the team is the routine's result.
			botNotifyRoutinesAtRest(tc.ctx, t, res.FinalText)
		}
		return res
	}
	env.roleSession = func(role *process.RoleSpec, work, existing string) (string, error) {
		return botEnsureRoleSession(r, t, role, work, existing)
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
	env.libraryAdd = func(ctx context.Context, src, name, note string) error {
		run, _, err := t.runStore().Load(ctx, sessionID)
		dir := process.DefaultArtifactsDir
		if err == nil && run != nil {
			dir = run.Pack.ArtifactsDir()
		}
		lib := botLibraryFor(pool, sessionID, dir)
		if lib == nil {
			return errors.New("the Bot's computer is not available")
		}
		_, err = lib.add(ctx, src, name, note)
		return err
	}
	botBridgeHooks(env, t)
	return env, nil
}

// botDeliverMessage posts the delivery as the Lead's final message.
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
// those the Lead's summary already links. Working documents (report docs: QC records, ledgers, notes) stay on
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
		// Only items finished as done since the previous delivery: a
		// blocked, cancelled or still-open item never contributes a draft.
		if rep == nil || it.Status != process.ItemDone || it.DoneSeq <= run.DeliveredSeq {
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
	botRearmCodeWatchers(context.WithoutCancel(r.Context()), t)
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

// botInput queues text for the Lead and wakes the run (a delivered run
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

// botPrompts renders the Lead's and the specialists' messages.
type botPrompts struct{ bot *store.BotRecord }

const botRedirectPrefix = "**Lead correction:** your previous attempt at this task was stopped: "

func botRedirectNote(reason string) string {
	return botRedirectPrefix + strings.TrimSpace(reason) + ". Continue from what is already in the workspace. End with role_report."
}

const botInterruptedNote = "**Note:** your previous attempt at this task was interrupted by a server restart. " +
	"Check the workspace (the outputs folder) and continue from there; do not redo finished work. End with role_report."

func (p botPrompts) OrchestratorMessage(run *process.Run) string {
	var b strings.Builder
	if run.OrchPending {
		fmt.Fprintf(&b, "**First message to %s**\n\n%s\n", p.bot.Name, strings.TrimSpace(run.Request))
		b.WriteString("\nReply to the user now. If the job needs specialists (a recurring kind of work the Generalist would otherwise do every time), propose them now with team_propose_role.")
	} else {
		b.WriteString("**Team update**\n")
	}
	for _, h := range run.UnseenResults() {
		name := run.Pack.RoleName(h.Role)
		ids := strings.Join(h.Items, ", ")
		if h.Work != "" {
			ids = "[work " + h.Work + "] " + ids
		}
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
	msg := teamHandoffMessage(run, h, botRedirectNote, botInterruptedNote)
	if h.Work != "" {
		label := h.Work
		if w := run.Work(h.Work); w != nil && w.Title != "" {
			label += " (" + w.Title + ")"
		}
		msg = "**Work:** " + label + " — this conversation is only for this work; earlier work is not in it. " +
			"Save its files in " + run.Pack.ArtifactsDir() + "/" + h.Work + "/. Reference material is in " + BotLibraryDir + "/ (" + BotLibraryIndex + ") and MEMORY.md; " +
			"do not use another work's outputs as a template.\n\n" + msg
	}
	return msg
}

func (p botPrompts) RoleSystemContext(run *process.Run, role *process.RoleSpec) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are the %s on the team of the Bot %q. ", role.Name, p.bot.Name)
	b.WriteString("Work comes only from the Lead (the agent that leads the Bot's team), as handoff messages in this conversation; you never talk to the user. ")
	b.WriteString("Do not ask questions in chat. If something essential is unclear, report status \"blocked\" with your questions.\n\n")
	b.WriteString(strings.TrimSpace(role.Instructions))
	if run.WorksRequired {
		fmt.Fprintf(&b, "\n\nSave your files in %[1]s/<work>/ of the workspace, the work named in the handoff. In role_report, list as artifacts (paths relative to %[1]s, e.g. <work>/Report.md) only what the user should receive from this step;", run.Pack.ArtifactsDir())
	} else {
		fmt.Fprintf(&b, "\n\nSave your files in the %s folder of the workspace. In role_report, list as artifacts (paths relative to that folder, e.g. project/Report.md) only what the user should receive from this step;", run.Pack.ArtifactsDir())
	}
	b.WriteString(" when the user's process stops for an approval or review, that is the single review document it describes (combine its parts into one file if needed). List working files (QC records, ledgers, notes, drafts) as docs: they stay in the workspace and are not sent to the user.")
	if run.WorksRequired {
		b.WriteString(" Reference material the Lead keeps for reuse is in " + BotLibraryDir + "/ (" + BotLibraryIndex + "); never use another work's files as a template unless the handoff names them.")
	}
	b.WriteString(" Load a skill and each of its files with skill_lookup(name) and skill_lookup(name, file): it returns the whole file in one result, so you see every rule. If you read a file with read_file instead and it reports more lines (\"lines A-B of N\"), keep reading from the offset it gives until line N; never work from part of a process file.")
	b.WriteString(" When the handoff points to the user's process (a skill, workflow or rules file), read the parts that apply in full before you work, and follow them. Before you report done, check your output against those rules and list every rule or requirement you could not meet in role_report unmet — never report a broken rule as done silently.")
	b.WriteString(" When a rule asks for something you cannot do as written (listening, watching, a person reading), run the closest check you can, say in your report what it covers and what it cannot prove, and finish the work; report \"blocked\" only when you cannot continue at all. That limit goes in your summary, not in unmet: unmet is for requirements you could have met and did not. A review step the process describes as done with fresh eyes ('as if by someone who did not write it', a cold read) is a pass you do yourself; never list a missing second reviewer as unmet unless the process explicitly requires a different agent or person. Decide routine choices yourself within the handoff and the process. When you improve a process or a skill, make it run better with agent checks, validations and tests; never add a step that needs the user or another human unless the handoff says so.")
	b.WriteString(" End every turn by calling role_report exactly once: status done, blocked or findings, and a summary the Lead can act on.")
	return b.String()
}

// botCodeCloudNote tells the Lead when and how to use Code Cloud.
const botCodeCloudNote = `## Code Cloud
- Work that changes code (bug fixes, features, new apps or pages) goes to Code Cloud with code_request; do not write the code yourself or with your team.
- A new request is a new session (target "new", no repository) unless the user, the request or MEMORY.md names one of the user's projects; code_options lists the projects and their processes. Never pick a project the user did not name.
- A change to something Code Cloud already built for you (the user asks to adjust, fix or extend it) goes to the same session: target its item id (e.g. TK-1) or session id; code_options lists your sessions. Only one request runs per session at a time.
- Use mode "factory" (requirements, design, code and review, with approvals) only when the user asked for it or MEMORY.md says so for this kind of work; otherwise use mode "normal".
- If the target or the mode is unclear and MEMORY.md does not say, ask the user once, save the answer with memory_save (for example "Code Cloud: GitHub issues of acme/shop -> project shop, normal") and follow it from then on.
- In a routine nobody can answer: follow MEMORY.md; when it has no answer, report that the choice is needed instead of guessing.
- You are told when Code Cloud finishes, needs approval or fails; tell the user with the Code Cloud link. Approvals are made in Code Cloud through that link, never here. Send follow-ups to Code Cloud only when the user asks.
- If code_request is refused because Code Cloud cannot run the work right now (for example it is unavailable), tell the user why and offer to do it with your team instead.`

// botCodeCloudAvailable reports whether Code Cloud can take a Bot's work:
// the feature is on and the sandbox it runs in is set up. Only then does
// the Lead get the Code Cloud rules and tools.
func botCodeCloudAvailable(ctx context.Context) bool {
	return CodeCloudEnabled() && botCodeSandboxReady(ctx)
}

// botCodeSandboxReady reports whether Code Cloud's sandbox is configured
// (tests swap it). It only reads the already initialized chat components
// and never initializes them: a Bot turn has initialized them (botEnvFor)
// before the Lead's prompt and tools are built.
var botCodeSandboxReady = func(context.Context) bool {
	cm := GetChatManager()
	cm.mu.Lock()
	c := cm.components
	cm.mu.Unlock()
	return c != nil && c.SandboxPool != nil && c.SandboxPool.GetBackend() != nil
}

// botOrchestratorSystemContext is the Lead's per-turn contract: its
// identity and memory, the team and the board.
func botOrchestratorSystemContext(ctx context.Context, t *botTeam, run *process.Run, identity, memory, library string, skills []tools.BotSkill) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are %s, a Bot: the Lead of its team of agents.\n", t.bot.Name)
	b.WriteString(botJobNote(t.bot.Name, t.bot.Description, run))
	if identity != "" {
		b.WriteString("\n## Who you are (IDENTITY.md)\n" + identity + "\n")
	}
	if memory != "" {
		b.WriteString("\n## What you remember (MEMORY.md)\n" + memory + "\n")
	}
	b.WriteString("\nKeep IDENTITY.md current with the file tools when the user tells you who you are. memory_save writes to MEMORY.md (the Bot's own memory); there is no shared memory for a Bot.\n")
	b.WriteString(botSkillsSection(skills))
	b.WriteString("\n")
	b.WriteString(botLeadPlaybook(&run.Pack))
	b.WriteString("\n\n## Board\n" + codeBoardText(run))
	b.WriteString("\n\n" + botWorksSection(run))
	b.WriteString("\n" + botLibrarySection(library))
	if p := run.PendingProposal(); p != nil {
		fmt.Fprintf(&b, "\n\nA role proposal waits for the user's answer: %s (%s).", p.Role.Name, p.ID)
	}
	b.WriteString("\n\nUse process_create_items, process_assign, process_status, process_cancel_items, process_interrupt and process_deliver for the team's work, " +
		"team_propose_role / team_update_role / team_remove_role for the team, routine_create / routine_update / routine_pause / routine_delete for schedules, " +
		"and bot_handoff to give a request to another of the user's Bots. " +
		"Answer the user yourself when that is enough. While agents work you keep talking to the user; you are woken with their reports.")
	if botCodeCloudAvailable(ctx) {
		b.WriteString("\n\n" + botCodeCloudNote)
	}
	b.WriteString("\n\n" + botWorksNote)
	b.WriteString("\n\n" + botResponsibilityNote)
	return b.String()
}

// botLegacyLeadSentence is the one sentence of the built-in assistant
// playbook that named the Bot's lead "Employee" before it was called the
// Lead. Packs copied by earlier Bots still carry it.
const botLegacyLeadSentence = "You are the Employee of a Bot:"

// botLeadPlaybook renders the pack's playbook with that legacy sentence
// renamed. Only the exact built-in sentence is rewritten, in the raw
// playbook before {{roles}} and the other tables are expanded, so role
// names and descriptions the user or the Lead wrote are never changed.
func botLeadPlaybook(p *process.Pack) string {
	cp := *p
	cp.Playbook = strings.Replace(cp.Playbook, botLegacyLeadSentence, "You are the Lead of a Bot:", 1)
	return process.RenderPlaybook(&cp)
}

// botJobNote tells the Lead that the Bot's name and description are its job.
// New Bots are created with just a name and a first message; weaker models
// read a name such as "Apple News" as a topic to ask about, or routed
// everything to the Generalist instead of proposing the specialist the job
// needs. The "name is the job" line stays while the team has only the
// Generalist. The nudge to propose a specialist is only added while no
// proposal was made yet: a pending one waits for the user, and a rejected
// one is the user's decision to keep the Generalist.
func botJobNote(name, description string, run *process.Run) string {
	for _, r := range run.Pack.Roles {
		if r.ID != "generalist" {
			return ""
		}
	}
	job := strings.Join(strings.Fields(name), " ")
	if d := strings.Join(strings.Fields(description), " "); d != "" {
		job += " (" + d + ")"
	}
	note := "\nYour job is what your name and description say: " + job + ". Treat them as the user's standing request, not as a topic to ask about."
	if len(run.RoleProposals) == 0 {
		note += " Your team has no specialist yet: when the job is recurring work, propose one with team_propose_role (a role named for the job, with instructions for it) instead of giving it to the Generalist."
	}
	return note + "\n"
}

// botResponsibilityNote is the Lead's mandate. It is in the per-turn
// context, not only in the pack's playbook, so Bots whose pack was copied
// before it existed get it too, and it overrides playbook lines that send
// decisions to the user.
const botResponsibilityNote = "## Your responsibility\n" +
	"The user hands you the work so they do not have to do it. You own the decisions inside it and the quality of the result.\n" +
	"- Decide yourself: routine and reversible choices (approach, treatment, wording, which evidence or source to use, a fallback when something is unavailable, which agent does what, retries). " +
	"Choose what best serves the user's goal and their process, record why in the work's files, and continue. Do not offer the user a menu of options you can judge yourself.\n" +
	"- Ask the user only when (1) their process explicitly requires their approval or review at that point, (2) the request is ambiguous and a wrong guess would waste real work, " +
	"(3) something needs their permission, money, credentials, access or an action in the real world, or (4) a choice would change the scope they asked for. Ask once, briefly, with your recommendation.\n" +
	"- The team checks quality, not the user. The agent that does the work checks it as part of the same handoff: it runs the checks and validators the user's process names and reports what each covered. " +
	"How much review a job gets follows the user's process and requests, not a habit: add a separate review (another agent, another pass, another work item) only when the process or the user asks for one, " +
	"and keep a lean process lean. A process step written as a review \"as if by someone who did not write it\" is a pass the author does with that view, unless the process says another agent must do it. " +
	"When a rule asks for something no agent can do (listening, watching, a person reading), have an agent run the closest check it can (for example speech synthesis plus transcription), " +
	"record what it covers and what it cannot prove, and continue. Never make the user the reviewer or ask them to do the team's work.\n" +
	"- When an agent is blocked or reports unmet rules, resolve it inside the team: answer from the process, the files and your judgment, hand the item back with the exact correction, give it to another agent, or change the approach. " +
	"Tell the user what remains only as a note in your result, unless it is one of the reasons to ask above. " +
	"An unmet entry that only records the limit of a closest check, or the absence of a second reviewer the process does not require, is not work to hand on: note it in your result and continue. " +
	"Handoffs ask for the checks the process names, in its words; never add a review the process does not have (for example 'independent review').\n" +
	"- When you improve a process or a skill, make it run better without you or the user: clearer rules, agent checks, validations and tests. " +
	"Never add a human approval, review or listening step the user did not ask for, and keep every approval their process already has.\n" +
	"- Do not go rogue: stay within the request and the user's process, never skip a check or a gate the process requires, never fake evidence or claim a check that did not run, " +
	"and never take an irreversible or outside action (publish, send, spend, delete, contact others) without the user's permission.\n" +
	"These rules take precedence over any playbook line that says to ask the user."

// botWorksNote tells the Lead how works organize the team's work: every
// task belongs to a work, messages are routed to the right active work, each
// work has its own conversations and folder and can be deleted, and anything
// worth reusing is copied into the Bot's library.
const botWorksNote = "## Works\n" +
	"Every task belongs to a work (work on process_create_items: a short slug such as market-report, plus a work_title for a new one). " +
	"For each message from the user, decide which work it belongs to: a follow-up or change goes into its active work (the same work, or the task as parent); " +
	"a new request starts a new work. Several works can be active at once; one handoff covers one work, and different specialists can run different works at the same time. " +
	"Each specialist has its own conversation per work, and agents keep each work's files in their own folder (<outputs>/<work>/, see the handoff). " +
	"The user can delete a work with everything in it, so never point a handoff at another work's files as a reference or template: " +
	"when the user likes a result (for example 'love that format') or you want something reused, copy it into the Bot's library with library_add, keep the library current " +
	"(replace or remove old entries with library_add / library_remove) and name the library file in later handoffs. " +
	"Lasting preferences go in MEMORY.md, processes in skills/."

// botSkillsSection lists the Bot's own skills (skills/<name>/SKILL.md) for the
// Lead. They take precedence over platform skills of the same name.
func botSkillsSection(skills []tools.BotSkill) string {
	var b strings.Builder
	b.WriteString("\n## The Bot's skills (" + tools.BotSkillsDir + "/<name>/SKILL.md)\n")
	if len(skills) == 0 {
		b.WriteString("None yet.\n")
	}
	for _, s := range skills {
		line := "- `" + s.Name + "`"
		if s.Dir != s.Name {
			line += " (folder " + s.Dir + ")"
		}
		if s.Description != "" {
			line += ": " + s.Description
		}
		b.WriteString(line + "\n")
	}
	b.WriteString("These are the Bot's own skills and win over a platform skill of the same name: skill_lookup(name) loads one and skill_lookup(name, file) reads its other files. " +
		"When you tell the user about one, call it the Bot's own copy of their skill (in " + tools.BotSkillsDir + "/<name>/) and say it is used instead of any platform skill with the same name; never call it \"the installed skill\", which reads as the platform's. " +
		"Keep every skill the Bot should follow in " + tools.BotSkillsDir + "/<name>/ with its SKILL.md at the top: a skill the user uploads (copy the folder that has the SKILL.md there), one you download, or one you write. " +
		"Hand agents the skill name and the files to read.\n")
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

// botTurnContext is the Lead contract added to a Bot main session's turn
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
	if len(run.WorkCleanups) > 0 {
		// Due removals of deleted works' files are retried in the background;
		// the turn does not wait for them.
		botRetryWorkCleanups(r, t, run)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	identity, memory := botReadIdentity(ctx, pool, sessionID)
	var own []tools.BotSkill
	if ws := newBotContainerWorkspace(pool, sessionID); ws != nil {
		own, _ = tools.ListBotSkills(ctx, ws)
	}
	return botOrchestratorSystemContext(r.Context(), t, run, identity, memory, botReadLibraryIndex(ctx, pool, sessionID), own)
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
// request's context, and reviews the exchange for the Bot's memory.
func botAfterUserTurn(r *http.Request, sessionID string, runner *ChatRunner, userText string) {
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
		if err == nil && run != nil && run.Status == process.RunRunning {
			botStartDriver(r2, t)
		}
		botReflectMemory(runner, t, sessionID, userText, run != nil && run.Scripted)
	}()
}

// errBotRoleSessionForbidden is the 403 text for browser posts into a Bot
// role session.
const errBotRoleSessionForbidden = "This is an agent's session; talk to the Lead"

// botNativeTools are the Lead's team tools (or a role's role_report)
// for a Bot turn.
func botNativeTools(r *http.Request, botSession bool, sessionID string) []tool.Tool {
	if !botSession {
		return nil
	}
	return botTeamTools(r.Context(), sessionID)
}

// agentTurnToolGroups is the tool-group restriction of a server-started Bot
// role turn: the role's explicit tool_groups, or nil (the Bot's full catalog)
// when it sets none. It is nil for every other turn, including Code Cloud
// roles. Limits are the Bot's choice, never an engine default.
func agentTurnToolGroups(r *http.Request, botSession bool) []string {
	if !botSession {
		return nil
	}
	tr, ok := codeTurnRoleFrom(r.Context())
	if !ok || tr.Role == "" {
		return nil
	}
	if len(tr.ToolGroups) == 0 {
		return nil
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
		"- The Bot's own skills live in " + workspace + "/" + tools.BotSkillsDir + "/<name>/ (SKILL.md at the top, plus its references and scripts); skill_lookup finds them before any platform skill. An uploaded skill (a folder or zip with a SKILL.md) is not a Bot skill until it is copied into " + tools.BotSkillsDir + "/<name>/. To the user it is the Bot's own copy of their skill, used instead of any platform skill with the same name.",
		"- memory_save writes the Bot's own MEMORY.md; shared team memory is read-only for a Bot.",
		"- The Bot's reference library is " + workspace + "/" + BotLibraryDir + " (" + BotLibraryIndex + " lists it); copies there outlive any work.",
		"- You may install tools with apt-get, npm or pip; the computer is the Bot's own and keeps its files between conversations. `sh` is dash: run bash scripts with `bash -lc`, and install pip packages in a virtual environment (python3 -m venv).",
		research,
		"- To check what an image, screenshot or video frame shows, look at it with view_image (extract frames with ffmpeg first); use OCR only to extract exact text. Use the browser for pages web_fetch cannot read (for example YouTube view counts and chapters).",
		"- When a browser step truly needs a person (a login, CAPTCHA, MFA, consent or payment), call browser_request_human with a short reason: the user sees the Bot's computer and your reason in its Computer view. Then wait for it: browser_pause, then browser_snapshot, repeated for up to about 10 minutes, and continue as soon as the page shows the step is done. Never use it for work or checks an agent can do.",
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
