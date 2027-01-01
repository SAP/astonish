package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"google.golang.org/adk/session"

	"github.com/SAP/astonish/pkg/agentteam"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/process"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// Bots: agent teams on the shared engine (docs/architecture/bots.md).
//
// A Bot is an Orchestrator (the Lead) in the Bot's main chat session plus
// a team pack stored per Bot. The main session (app BotAppName) is bound to
// a retained sandbox container exactly like a Code Cloud session, without git.
// Specialists are hidden role sessions aliased to that container. The team run
// is an AgentRun keyed by the main session id; it lives in the Bot's own
// scope (personal or team) and is driven by pkg/agentteam.

// BotAppName is the session app namespace of Bot sessions.
const BotAppName = "astonish_bot"

// IsBotApp reports whether app is the Bot namespace.
func IsBotApp(app string) bool { return app == BotAppName }

// scopedTurnScopes returns the scopes, beyond chat, that a chat turn for app
// and sessionID needs: the scope of the app the request names (appScope),
// else that of the stored session's app. When the lookup is inconclusive (no
// store, a lookup error, no record) for an OAuth principal, every scoped app
// scope is returned: the gate fails closed. Other principals get nil then.
func scopedTurnScopes(r *http.Request, app, sessionID string) []execution.Capability {
	if scope := appScope(app); scope != "" {
		return []execution.Capability{scope}
	}
	if sessionID == "" {
		return nil
	}
	var inconclusive []execution.Capability
	if p, ok := execution.PrincipalFromContext(r.Context()); ok && p.Authentication == execution.AuthMethodOAuth {
		inconclusive = scopedAppScopes
	}
	svc := store.FromRequest(r)
	if svc == nil {
		return inconclusive
	}
	ss := resolveSessionStore(svc, sessionID, r)
	if ss == nil {
		return inconclusive
	}
	meta, err := ss.GetSessionMeta(r.Context(), sessionID)
	if err != nil || meta == nil {
		return inconclusive
	}
	if scope := appScope(meta.AppName); scope != "" {
		return []execution.Capability{scope}
	}
	return nil
}

// missingTurnScope returns the first scope of scopedTurnScopes that an OAuth
// principal lacks, or "" when the turn may run. Non-OAuth principals are
// never refused here.
func missingTurnScope(r *http.Request, app, sessionID string) execution.Capability {
	p, ok := execution.PrincipalFromContext(r.Context())
	if !ok || p.Authentication != execution.AuthMethodOAuth {
		return ""
	}
	for _, scope := range scopedTurnScopes(r, app, sessionID) {
		if !p.HasScope(string(scope)) {
			return scope
		}
	}
	return ""
}

// isBotChatTurn reports whether a chat turn for app and sessionID runs a
// Bot: the request names the Bot app, or the stored session belongs to it.
// For an OAuth principal without the bots scope an inconclusive lookup (no
// store, a lookup error, no record) counts as a Bot turn: the gate fails
// closed. Other principals are unaffected.
func isBotChatTurn(r *http.Request, app, sessionID string) bool {
	if IsBotApp(app) {
		return true
	}
	if !oauthLacksBots(r) {
		// Only the fail-closed answer depends on the principal.
		return botSessionKnown(r, sessionID)
	}
	for _, scope := range scopedTurnScopes(r, app, sessionID) {
		if scope == execution.CapabilityBots {
			return true
		}
	}
	return false
}

// botSessionKnown reports whether sessionID is a stored Bot session.
func botSessionKnown(r *http.Request, sessionID string) bool {
	if sessionID == "" {
		return false
	}
	svc := store.FromRequest(r)
	if svc == nil {
		return false
	}
	ss := resolveSessionStore(svc, sessionID, r)
	if ss == nil {
		return false
	}
	meta, err := ss.GetSessionMeta(r.Context(), sessionID)
	return err == nil && meta != nil && IsBotApp(meta.AppName)
}

// respondBotsScopeRequired answers an OAuth request that lacks the bots scope.
func respondBotsScopeRequired(w http.ResponseWriter) {
	respondScopeRequired(w, execution.CapabilityBots)
}

// IsAgentWorkspaceApp reports whether app's sessions run in a retained
// session container (Code Cloud and Bots).
func IsAgentWorkspaceApp(app string) bool { return IsCodeCloudApp(app) || IsBotApp(app) }

const (
	botNameMax    = 80
	botMessageMax = 8 << 10
	botPackID     = "assistant"
	// botIdentityMax and botMemoryMax bound what the Lead's context
	// loads from IDENTITY.md and MEMORY.md.
	botIdentityMax = 16 << 10
	botMemoryMax   = 12 << 10
)

// botPackScope is the AgentPack scope key of a Bot.
func botPackScope(botID string) string { return "bot:" + botID }

// botTeam is a Bot with the stores of its scope.
type botTeam struct {
	bot    *store.BotRecord
	stores *store.AgentTeamStores
}

func (t *botTeam) runStore() botRunStore { return botRunStore{runs: t.stores.Runs} }

// botScopeOf parses a scope value (default personal).
func botScopeOf(raw string) (store.BotScope, error) {
	switch strings.TrimSpace(raw) {
	case "", string(store.BotScopePersonal):
		return store.BotScopePersonal, nil
	case string(store.BotScopeTeam):
		return store.BotScopeTeam, nil
	}
	return "", fmt.Errorf("scope must be personal or team")
}

// botStoresFor returns the request's stores of one scope (nil when the scope
// is unavailable). There is no fallback from one scope to the other.
func botStoresFor(r *http.Request, scope store.BotScope) *store.AgentTeamStores {
	return botStoresCtx(r.Context(), scope)
}

func botStoresCtx(ctx context.Context, scope store.BotScope) *store.AgentTeamStores {
	svc := store.FromContext(ctx)
	if svc == nil {
		return nil
	}
	return svc.AgentTeams(scope)
}

// botResolve finds an owned Bot by id in the personal, then the team scope.
// A team Bot resolves only for its owner.
func botResolve(r *http.Request, id string) (*botTeam, error) {
	uid := effectiveUserID(r)
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		st := botStoresFor(r, scope)
		if st == nil {
			continue
		}
		b, err := st.Bots.Get(r.Context(), id)
		if errors.Is(err, store.ErrBotNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if b.OwnerID != uid || b.Status == store.BotStatusDeleted {
			return nil, store.ErrBotNotFound
		}
		return &botTeam{bot: b, stores: st}, nil
	}
	return nil, store.ErrBotNotFound
}

// botTeamForSession resolves the owned Bot whose main session is sessionID.
// Without a user identity in ctx nothing resolves (fail closed).
func botTeamForSession(ctx context.Context, sessionID string) *botTeam {
	uid := store.UserIDFromContext(ctx)
	if pu := PlatformUserFromContext(ctx); pu != nil {
		uid = pu.ID
	}
	if uid == "" || sessionID == "" {
		return nil
	}
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		st := botStoresCtx(ctx, scope)
		if st == nil {
			continue
		}
		b, err := st.Bots.GetBySession(ctx, sessionID)
		if err != nil || b == nil {
			continue
		}
		if b.OwnerID != uid {
			return nil
		}
		return &botTeam{bot: b, stores: st}
	}
	return nil
}

// BotTeamSummary is the roster line of a Bot's team.
type BotTeamSummary struct {
	Status  string `json:"status"`
	Open    int    `json:"open"`
	Waiting int    `json:"waiting"`
	Working int    `json:"working"`
	Reason  string `json:"reason,omitempty"`
}

// BotView is a Bot in API responses.
type BotView struct {
	store.BotRecord
	Scope   store.BotScope       `json:"scope"`
	Session *CodeSessionResponse `json:"session,omitempty"`
	Team    *BotTeamSummary      `json:"team,omitempty"`
	Roles   []string             `json:"roles,omitempty"`
}

func botTeamSummary(ctx context.Context, t *botTeam) *BotTeamSummary {
	rec, err := t.stores.Runs.Get(ctx, t.bot.SessionID)
	if err != nil || rec == nil {
		return nil
	}
	run, err := botDecodeRun(rec)
	if err != nil || run == nil {
		return nil
	}
	sum := &BotTeamSummary{Status: string(botEffectiveStatus(run, rec, time.Now()))}
	if run.Status == process.RunInterrupted {
		sum.Reason = run.Error
	}
	for _, it := range run.Items {
		switch {
		case it.Status == process.ItemBlocked:
			sum.Waiting++
		case !it.Status.Closed():
			sum.Open++
		}
	}
	for _, h := range run.Handoffs {
		if h.Status == process.HandoffRunning {
			sum.Working++
		}
	}
	if run.PendingProposal() != nil || run.Status == process.RunWaitingUser && sum.Open > 0 {
		sum.Waiting++
	}
	return sum
}

func botView(ctx context.Context, r *http.Request, pool sandbox.ToolNodePool, t *botTeam) BotView {
	v := BotView{BotRecord: *t.bot, Scope: t.stores.Scope, Team: botTeamSummary(ctx, t)}
	if t.bot.SessionID != "" {
		m := codeSessionMeta{ID: t.bot.SessionID, Title: t.bot.Name, UserID: t.bot.OwnerID, CreatedAt: t.bot.CreatedAt, UpdatedAt: t.bot.UpdatedAt}
		s := codeSessionView(ctx, r, pool, m)
		v.Session = &s
	}
	if rec, _ := t.stores.Runs.Get(ctx, t.bot.SessionID); rec != nil {
		if run, _ := botDecodeRun(rec); run != nil {
			for _, rs := range run.Pack.Roles {
				v.Roles = append(v.Roles, rs.Name)
			}
		}
	}
	return v
}

// --- create -----------------------------------------------------------------

type botCreateRequest struct {
	Name    string `json:"name"`
	Message string `json:"message"`
	Scope   string `json:"scope,omitempty"`
	// Scripted and Script are test-only (test routes).
	Scripted bool            `json:"scripted,omitempty"`
	Script   json.RawMessage `json:"script,omitempty"`
}

// BotCreateHandler handles POST /api/studio/bots.
func BotCreateHandler(w http.ResponseWriter, r *http.Request) {
	var req botCreateRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, botMessageMax+64<<10)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	req.Name, req.Message = strings.TrimSpace(req.Name), strings.TrimSpace(req.Message)
	if req.Name == "" || len([]rune(req.Name)) > botNameMax {
		respondError(w, http.StatusBadRequest, fmt.Sprintf("name is required (at most %d characters)", botNameMax))
		return
	}
	if req.Message == "" || len(req.Message) > botMessageMax {
		respondError(w, http.StatusBadRequest, "say what the Bot should do")
		return
	}
	scope, err := botScopeOf(req.Scope)
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	scripted, err := codeProcessScripted(req.Scripted)
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !scripted && len(req.Script) > 0 {
		respondError(w, http.StatusBadRequest, "script is only accepted for scripted Bots")
		return
	}
	st := botStoresFor(r, scope)
	if st == nil {
		respondError(w, http.StatusServiceUnavailable, "Bots are not available in this scope")
		return
	}
	pool, err := codeSandboxPool(r)
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, "Bots require the sandbox to be enabled")
		return
	}
	pack, err := process.Builtin(botPackID)
	if err != nil {
		botInternalError(w, "bot request", err)
		return
	}
	var script json.RawMessage
	if scripted {
		script = req.Script
		if len(script) == 0 {
			script, _ = process.BuiltinScript(botPackID)
		}
		if _, err := codeParseScript(script); err != nil {
			respondError(w, http.StatusBadRequest, "script: "+err.Error())
			return
		}
	}
	uid := effectiveUserID(r)
	svc, titles := codeSessionServices(r)
	if svc == nil {
		respondError(w, http.StatusServiceUnavailable, errCodeSessionStore.Error())
		return
	}
	bot, err := st.Bots.Create(r.Context(), &store.BotRecord{OwnerID: uid, Name: req.Name, Description: botClip(req.Message, 500), PackID: botPackID})
	if errors.Is(err, store.ErrBotConflict) {
		respondError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		botInternalError(w, "bot request", err)
		return
	}
	created, err := svc.Create(r.Context(), &session.CreateRequest{AppName: BotAppName, UserID: uid})
	if err != nil {
		_ = st.Bots.Delete(context.WithoutCancel(r.Context()), bot.ID)
		botInternalError(w, "create session", err)
		return
	}
	sid := created.Session.ID()
	if titles != nil {
		_ = titles.SetSessionTitle(r.Context(), sid, req.Name)
	}
	bot, err = st.Bots.Update(r.Context(), bot.ID, time.Time{}, func(b *store.BotRecord) { b.SessionID = sid })
	if err != nil {
		botInternalError(w, "bot request", err)
		return
	}
	team := &botTeam{bot: bot, stores: st}
	if err := botInitTeam(r.Context(), team, pack, req.Message, botRunOwner(r), scripted, script); err != nil {
		botInternalError(w, "bot request", err)
		return
	}
	botStartAsync(r, pool, team, req.Message)
	respondJSON(w, http.StatusCreated, map[string]any{"bot": botView(r.Context(), r, pool, team), "session": sid})
}

// botRunOwner is who a Bot run continues as after a restart.
func botRunOwner(r *http.Request) *process.RunOwner {
	owner := &process.RunOwner{UserID: effectiveUserID(r)}
	if tc := store.TenantContextFrom(r.Context()); tc != nil {
		owner.OrgSlug, owner.TeamSlug = tc.OrgSlug, tc.TeamSlug
	}
	return owner
}

// botInitTeam stores the Bot's pack (a copy of base) and its team run with
// the first message queued for the Lead.
func botInitTeam(ctx context.Context, t *botTeam, base *process.Pack, message string, owner *process.RunOwner, scripted bool, script json.RawMessage) error {
	if err := process.SavePack(ctx, t.stores.Packs, botPackScope(t.bot.ID), base, ""); err != nil && !errors.Is(err, process.ErrPackConflict) {
		return fmt.Errorf("save team pack: %w", err)
	}
	pack, err := botPack(ctx, t)
	if err != nil {
		return err
	}
	run := botNewRun(pack, message, owner, scripted, script)
	raw, err := json.Marshal(run)
	if err != nil {
		return err
	}
	return t.stores.Runs.Create(ctx, &store.AgentRunRecord{ID: t.bot.SessionID, OwnerKind: store.AgentRunOwnerBot, OwnerID: t.bot.ID, UserID: t.bot.OwnerID, Run: raw})
}

// botNewRun is a fresh team run of a Bot.
func botNewRun(pack *process.Pack, message string, owner *process.RunOwner, scripted bool, script json.RawMessage) *process.Run {
	run := process.NewRun(pack, uuid.NewString(), message, pack.Tracks[0].ID, nil, "bot", time.Now())
	run.FeatureDir = pack.ArtifactsDir()
	run.Scripted, run.Script = scripted, script
	run.OrchPending = true
	run.Owner = owner
	// Every Bot task belongs to a work: its own tasks, specialist
	// conversations and outputs folder, deletable as one.
	run.WorksRequired = true
	return run
}

// botPack is the Bot's current pack (its stored copy, else the built-in).
func botPack(ctx context.Context, t *botTeam) (*process.Pack, error) {
	src := process.ChainSource{process.StoreSource{Store: t.stores.Packs, ScopeKey: botPackScope(t.bot.ID)}, process.BuiltinSource{}}
	id := t.bot.PackID
	if id == "" {
		id = botPackID
	}
	return src.Pack(ctx, id)
}

// botStartAsync starts the Bot's container in the background (startup is
// shown like a Code session's), seeds its workspace and starts the team.
func botStartAsync(r *http.Request, pool sandbox.ToolNodePool, t *botTeam, message string) {
	id := t.bot.SessionID
	if !codeStartup.begin(id, []CodeStartupStep{
		{ID: CodeStartupContainer, Label: "Starting the Bot's computer", Status: CodeStartupPending},
		{ID: CodeStartupReady, Label: "Ready", Status: CodeStartupPending},
	}) {
		return
	}
	r2 := r.Clone(context.WithoutCancel(r.Context()))
	bot := *t.bot
	// The run's lease is held while the computer starts, so a recovery
	// sweep never takes the brand-new run over meanwhile.
	rs := t.runStore()
	_ = rs.AcquireLease(r2.Context(), id, codeProcessOwner, time.Now().Add(codeProcessLeaseTTL))
	go func() {
		_, stopHold := agentteam.HoldLease(r2.Context(), rs, id, codeProcessOwner, codeProcessLeaseTTL, codeProcessLeaseRenew, codeShutdownCtx)
		defer stopHold()
		ctx, cancel := context.WithTimeout(r2.Context(), codeProvisionTimeout+codeShortStepTimeout)
		defer cancel()
		codeStartup.step(id, CodeStartupContainer, CodeStartupRunning)
		if err := codeProvisionContainer(ctx, r2, pool, id); err != nil {
			slog.Warn("bot startup failed", "bot", bot.ID, "error", err)
			codeStartup.fail(id, CodeStartupContainer, err, "")
			stopHold()
			_ = agentteam.MarkInterrupted(context.WithoutCancel(ctx), rs, id, "the Bot's computer did not start: "+err.Error())
			_ = rs.ReleaseLease(context.WithoutCancel(ctx), id, codeProcessOwner)
			return
		}
		codeStartup.step(id, CodeStartupContainer, CodeStartupDone)
		if err := botSeedWorkspace(ctx, pool.GetBackend(), codeWorkspace(pool), id, &bot, message); err != nil {
			slog.Warn("bot workspace seed", "bot", bot.ID, "error", err)
		}
		codeStartup.step(id, CodeStartupReady, CodeStartupDone)
		codeStartup.finish(id)
		stopHold()
		if !botStartDriver(r2, &botTeam{bot: &bot, stores: t.stores}) {
			_ = rs.ReleaseLease(context.WithoutCancel(ctx), id, codeProcessOwner)
		}
	}()
}

// botSeedWorkspace writes IDENTITY.md and MEMORY.md (when missing) and the
// outputs folder.
func botSeedWorkspace(ctx context.Context, backend sandbox.Backend, ws, sessionID string, b *store.BotRecord, message string) error {
	identity := fmt.Sprintf("# %s\n\nI am %s, a Bot. My job, in the words of the person who created me:\n\n> %s\n",
		b.Name, b.Name, strings.ReplaceAll(strings.TrimSpace(message), "\n", "\n> "))
	memory := "# Memory\n\nLasting facts and preferences I learned (newest last).\n"
	script := "cd " + shellQuote(ws) + " && mkdir -p outputs && " +
		"( [ -e IDENTITY.md ] || printf '%s' " + shellQuote(identity) + " > IDENTITY.md ) && " +
		"( [ -e MEMORY.md ] || printf '%s' " + shellQuote(memory) + " > MEMORY.md )"
	out, code, err := codeExecScript(ctx, backend, sessionID, script)
	if err == nil && code != 0 {
		err = fmt.Errorf("seed workspace: %s", strings.TrimSpace(out))
	}
	return err
}

func botClip(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// --- read / list -----------------------------------------------------------

// BotListHandler handles GET /api/studio/bots: the caller's personal Bots
// and the team's Bots.
func BotListHandler(w http.ResponseWriter, r *http.Request) {
	pool, _ := codeSandboxPool(r)
	uid := effectiveUserID(r)
	out := []BotView{}
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		st := botStoresFor(r, scope)
		if st == nil {
			continue
		}
		// A Bot is its owner's (team Bots too: they live in the team's store
		// and act with the team's resources, but only the owner opens them).
		bots, err := st.Bots.List(r.Context(), uid)
		if err != nil {
			botInternalError(w, "bot request", err)
			return
		}
		for _, b := range bots {
			out = append(out, botView(r.Context(), r, pool, &botTeam{bot: b, stores: st}))
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Pinned != out[j].Pinned {
			return out[i].Pinned
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	respondJSON(w, http.StatusOK, out)
}

// botInternalError logs an unexpected failure and answers 500 without the
// internal cause (store and driver errors can carry paths and SQL).
func botInternalError(w http.ResponseWriter, op string, err error) {
	slog.Warn("bot: "+op+" failed", "error", err)
	respondError(w, http.StatusInternalServerError, "The Bot request failed; try again")
}

// botFromRequest resolves {id} or writes 404.
func botFromRequest(w http.ResponseWriter, r *http.Request) (*botTeam, bool) {
	t, err := botResolve(r, mux.Vars(r)["id"])
	if errors.Is(err, store.ErrBotNotFound) {
		respondError(w, http.StatusNotFound, "Bot not found")
		return nil, false
	}
	if err != nil {
		botInternalError(w, "bot request", err)
		return nil, false
	}
	if pool, err := codeSandboxPool(r); err == nil && t.bot.SessionID != "" {
		codeBindScope(r, pool, t.bot.SessionID)
	}
	return t, true
}

// BotGetHandler handles GET /api/studio/bots/{id}.
func BotGetHandler(w http.ResponseWriter, r *http.Request) {
	t, ok := botFromRequest(w, r)
	if !ok {
		return
	}
	pool, _ := codeSandboxPool(r)
	respondJSON(w, http.StatusOK, botView(r.Context(), r, pool, t))
}

// BotPatchHandler handles PATCH /api/studio/bots/{id}.
func BotPatchHandler(w http.ResponseWriter, r *http.Request) {
	t, ok := botFromRequest(w, r)
	if !ok {
		return
	}
	var body struct {
		Name        *string `json:"name"`
		Description *string `json:"description"`
		Avatar      *string `json:"avatar"`
		Pinned      *bool   `json:"pinned"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&body); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if body.Name != nil && (strings.TrimSpace(*body.Name) == "" || len([]rune(*body.Name)) > botNameMax) {
		respondError(w, http.StatusBadRequest, "invalid name")
		return
	}
	b, err := t.stores.Bots.Update(r.Context(), t.bot.ID, time.Time{}, func(b *store.BotRecord) {
		if body.Name != nil {
			b.Name = strings.TrimSpace(*body.Name)
		}
		if body.Description != nil {
			b.Description = botClip(*body.Description, 500)
		}
		if body.Avatar != nil {
			b.Avatar = botClip(*body.Avatar, 64)
		}
		if body.Pinned != nil {
			b.Pinned = *body.Pinned
		}
	})
	if errors.Is(err, store.ErrBotConflict) {
		respondError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		botInternalError(w, "bot request", err)
		return
	}
	t.bot = b
	pool, _ := codeSandboxPool(r)
	respondJSON(w, http.StatusOK, botView(r.Context(), r, pool, t))
}

// --- pause / resume / delete ----------------------------------------------

// BotPauseHandler handles POST /api/studio/bots/{id}/pause: the team run and
// the container pause.
func BotPauseHandler(w http.ResponseWriter, r *http.Request) {
	t, ok := botFromRequest(w, r)
	if !ok {
		return
	}
	if _, err := botPauseRun(r.Context(), t); err != nil {
		slog.Warn("bot pause: run", "bot", t.bot.ID, "error", err)
	}
	if pool, err := codeSandboxPool(r); err == nil {
		ctx, cancel := context.WithTimeout(r.Context(), codeProvisionTimeout)
		if err := codePauseSession(ctx, pool, nil, t.bot.SessionID, codeContainerName(r, t.bot.SessionID), ""); err != nil {
			slog.Warn("bot pause: container", "bot", t.bot.ID, "error", err)
		}
		cancel()
	}
	b, err := t.stores.Bots.Update(r.Context(), t.bot.ID, time.Time{}, func(b *store.BotRecord) { b.Status = store.BotStatusPaused })
	if err == nil {
		t.bot = b
	}
	pool, _ := codeSandboxPool(r)
	respondJSON(w, http.StatusOK, botView(r.Context(), r, pool, t))
}

// BotResumeHandler handles POST /api/studio/bots/{id}/resume.
func BotResumeHandler(w http.ResponseWriter, r *http.Request) {
	t, ok := botFromRequest(w, r)
	if !ok {
		return
	}
	pool, err := codeSandboxPool(r)
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	if err := botEnsureContainer(r, pool, t.bot.SessionID); err != nil {
		respondError(w, http.StatusBadGateway, "resume: "+err.Error())
		return
	}
	if b, err := t.stores.Bots.Update(r.Context(), t.bot.ID, time.Time{}, func(b *store.BotRecord) { b.Status = store.BotStatusActive }); err == nil {
		t.bot = b
	}
	if _, err := botResumeRun(r, t); err != nil {
		slog.Warn("bot resume: run", "bot", t.bot.ID, "error", err)
	}
	respondJSON(w, http.StatusOK, botView(r.Context(), r, pool, t))
}

// botEnsureContainer starts (or resumes) the Bot's container when it is not
// running. An idle-paused Bot resumes on its next message.
func botEnsureContainer(r *http.Request, pool sandbox.ToolNodePool, sessionID string) error {
	codeBindScope(r, pool, sessionID)
	if state, err := pool.GetBackend().SessionState(r.Context(), sessionID); err == nil && state == sandbox.SessionStateRunning {
		return nil
	}
	codeResuming.Store(sessionID, true)
	defer codeResuming.Delete(sessionID)
	codeClearIdlePause(r, sessionID)
	codeActivity.Delete(sessionID)
	codeTouchActivity(r, sessionID)
	if err := codeProvision(r.Context(), r, pool, sessionID); err != nil {
		return err
	}
	codeClearIdlePause(r, sessionID)
	codeTouchActivity(r, sessionID)
	return nil
}

// BotDeleteHandler handles DELETE /api/studio/bots/{id}: the run is
// cancelled, every turn stopped, the role and main sessions, the container,
// the routines and the Bot deleted.
func BotDeleteHandler(w http.ResponseWriter, r *http.Request) {
	t, ok := botFromRequest(w, r)
	if !ok {
		return
	}
	if err := botDelete(r, t); err != nil {
		botInternalError(w, "bot request", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func botDelete(r *http.Request, t *botTeam) error {
	ctx := r.Context()
	main := t.bot.SessionID
	run, _ := agentteamUpdate(ctx, t.runStore(), main, func(run *process.Run) (bool, error) {
		return run.Cancel(time.Now()) == nil, nil
	})
	codeStopRunners(main, run)
	codeWaitStopped(main, run, 15*time.Second)
	svc, _ := codeSessionServices(r)
	uid := effectiveUserID(r)
	if run != nil && svc != nil {
		for _, rs := range run.Roles {
			if rs == nil {
				continue
			}
			// Every session of the role: the no-work one and one per work.
			for _, sid := range rs.AllSessions() {
				if err := svc.Delete(ctx, &session.DeleteRequest{AppName: BotAppName, UserID: uid, SessionID: sid}); err != nil &&
					!strings.Contains(strings.ToLower(err.Error()), "not found") {
					return fmt.Errorf("delete agent session: %w", err)
				}
			}
		}
	}
	botDeleteRoutines(ctx, t)
	if pool, err := codeSandboxPool(r); err == nil && main != "" {
		dctx, cancel := context.WithTimeout(ctx, codeProvisionTimeout)
		if err := pool.GetBackend().DestroySession(dctx, main); err != nil {
			slog.Warn("bot delete: container", "bot", t.bot.ID, "error", err)
		}
		cancel()
		pool.Remove(main)
	}
	if svc != nil && main != "" {
		if err := svc.Delete(ctx, &session.DeleteRequest{AppName: BotAppName, UserID: uid, SessionID: main}); err != nil &&
			!strings.Contains(strings.ToLower(err.Error()), "not found") {
			slog.Warn("bot delete: session", "bot", t.bot.ID, "error", err)
		}
	}
	codeStartup.forget(main)
	codeForgetActivity(main)
	if main != "" {
		_ = t.stores.Runs.Delete(ctx, main)
	}
	// The Bot's own team pack (scope bot:<id>) goes with it.
	if d, ok := t.stores.Packs.(store.AgentPackDeleter); ok {
		if err := d.DeletePacks(ctx, botPackScope(t.bot.ID)); err != nil {
			slog.Warn("bot delete: team pack", "bot", t.bot.ID, "error", err)
		}
	}
	return t.stores.Bots.Delete(ctx, t.bot.ID)
}

// registerBotRoutes wires /api/studio/bots/*.
func registerBotRoutes(router *mux.Router) {
	router.HandleFunc("/api/studio/bots", BotListHandler).Methods(http.MethodGet)
	router.HandleFunc("/api/studio/bots", BotCreateHandler).Methods(http.MethodPost)
	router.HandleFunc("/api/studio/bots/{id}", BotGetHandler).Methods(http.MethodGet)
	router.HandleFunc("/api/studio/bots/{id}", BotPatchHandler).Methods(http.MethodPatch)
	router.HandleFunc("/api/studio/bots/{id}", BotDeleteHandler).Methods(http.MethodDelete)
	router.HandleFunc("/api/studio/bots/{id}/pause", BotPauseHandler).Methods(http.MethodPost)
	router.HandleFunc("/api/studio/bots/{id}/resume", BotResumeHandler).Methods(http.MethodPost)
	router.HandleFunc("/api/studio/bots/{id}/files", BotFilesHandler).Methods(http.MethodGet)
	router.HandleFunc("/api/studio/bots/{id}/files/{action:content|download}", BotFilesHandler).Methods(http.MethodGet)
	router.HandleFunc("/api/studio/bots/{id}/files/upload", BotFileUploadHandler).Methods(http.MethodPost)
	router.HandleFunc("/api/studio/bots/{id}/browser", BotBrowserStartHandler).Methods(http.MethodPost)
	router.HandleFunc("/api/studio/bots/{id}/browser", BotBrowserStatusHandler).Methods(http.MethodGet)
	router.HandleFunc("/api/studio/bots/{id}/handoffs", BotHandoffsHandler).Methods(http.MethodGet)
	router.HandleFunc("/api/studio/bots/{id}/handoffs/done", BotHandoffDoneHandler).Methods(http.MethodPost)
	registerBotTeamRoutes(router)
	registerBotRoutineRoutes(router)
}

// BotBrowserStartHandler handles POST /api/studio/bots/{id}/browser: the
// Computer view starts (or reuses) the Bot computer's browser, the same one
// the Lead's and the specialists' browser tools drive. It shares Code
// Cloud's implementation; status is GET /api/studio/bots/{id}/browser.
func BotBrowserStartHandler(w http.ResponseWriter, r *http.Request) {
	t, ok := botFromRequest(w, r)
	if !ok {
		return
	}
	if t.bot.SessionID == "" {
		respondError(w, http.StatusConflict, "the Bot has no computer yet")
		return
	}
	startSessionComputeBrowser(w, r, t.bot.SessionID)
}

// BotBrowserStatusHandler handles GET /api/studio/bots/{id}/browser: the
// Computer pane's browser status for the caller's own Bot. It answers what
// GET /api/sessions/{sessionId}/browser answers for the Bot's session, so
// Bot clients (the web and the desktop app) never leave /api/studio/bots.
func BotBrowserStatusHandler(w http.ResponseWriter, r *http.Request) {
	t, ok := botFromRequest(w, r)
	if !ok {
		return
	}
	if t.bot.SessionID == "" {
		respondError(w, http.StatusConflict, "the Bot has no computer yet")
		return
	}
	resp, status, err := sessionBrowserStatus(r, t.bot.SessionID)
	if err != nil {
		respondError(w, status, err.Error())
		return
	}
	respondJSON(w, status, resp)
}

// botSessionSet is the Bot's main session and every role session (all works).
func botSessionSet(r *http.Request, t *botTeam) map[string]bool {
	set := map[string]bool{t.bot.SessionID: true}
	if rec, _ := t.stores.Runs.Get(r.Context(), t.bot.SessionID); rec != nil {
		if run, _ := botDecodeRun(rec); run != nil {
			for _, rs := range run.Roles {
				if rs != nil {
					for _, sid := range rs.AllSessions() {
						set[sid] = true
					}
				}
			}
		}
	}
	return set
}

// BotHandoffsHandler handles GET /api/studio/bots/{id}/handoffs: the live
// browser handoffs (browser_request_human) of this Bot's agents, newest
// first, as the Computer view shows them. Only the caller's own handoffs on
// this Bot's sessions are listed.
func BotHandoffsHandler(w http.ResponseWriter, r *http.Request) {
	t, ok := botFromRequest(w, r)
	if !ok {
		return
	}
	owner, ok := execution.PrincipalFromContext(r.Context())
	if !ok {
		respondJSON(w, http.StatusOK, map[string]any{"handoffs": []ScopedHandoffView{}})
		return
	}
	list := activeScopedHandoffs(owner, botSessionSet(r, t))
	if list == nil {
		list = []ScopedHandoffView{}
	}
	respondJSON(w, http.StatusOK, map[string]any{"handoffs": list, "processLocal": botHandoffsProcessLocal()})
}

// botHandoffsProcessLocal reports whether browser handoffs may be invisible
// to this request: the registry is per API process, and several API
// replicas serve requests (ASTONISH_API_REPLICAS, set by the Helm chart).
// The Computer view then tells the user that a human step may not show.
func botHandoffsProcessLocal() bool {
	n, err := strconv.Atoi(strings.TrimSpace(os.Getenv("ASTONISH_API_REPLICAS")))
	return err == nil && n > 1
}

// BotHandoffDoneHandler handles POST /api/studio/bots/{id}/handoffs/done
// ?session_id=&handoff_id=: the user finished the step of the exact handoff
// the card showed. The session must belong to this Bot, and handoff_id must
// name the live registration: a stale click after the agent replaced its
// handoff is a 404 and leaves the new one open.
func BotHandoffDoneHandler(w http.ResponseWriter, r *http.Request) {
	t, ok := botFromRequest(w, r)
	if !ok {
		return
	}
	sid := r.URL.Query().Get("session_id")
	if sid == "" || r.URL.Query().Get("handoff_id") == "" || !botSessionSet(r, t)[sid] {
		respondError(w, http.StatusNotFound, "browser handoff not found")
		return
	}
	BrowserHandoffDoneHandler(w, r)
}

// BotFilesHandler handles GET /api/studio/bots/{id}/files?path=,
// .../files/content?path= and .../files/download?path= (the Bot's workspace).
func BotFilesHandler(w http.ResponseWriter, r *http.Request) {
	t, ok := botFromRequest(w, r)
	if !ok {
		return
	}
	serveSessionWorkspaceFiles(w, r, t.bot.SessionID, mux.Vars(r)["action"])
}
