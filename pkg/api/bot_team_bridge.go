package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/mux"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"

	"github.com/SAP/astonish/pkg/agentteam"
	"github.com/SAP/astonish/pkg/process"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/scheduler"
	"github.com/SAP/astonish/pkg/store"
)

// Multi-Bot handoffs (bot_handoff) and the Bot → Code Cloud bridge
// (code_request). Both track the outside work as an external item on the
// requesting Bot's board; the other side records the requester on its run
// and tells it the result on delivery (docs/architecture/bots.md).

const (
	// botHandoffMaxHops bounds chains of Bot-to-Bot handoffs.
	botHandoffMaxHops = 3
	// botHandoffRepeatWindow refuses the same request to the same Bot again.
	botHandoffRepeatWindow = 10 * time.Minute
)

var (
	botHandoffRecentMu sync.Mutex
	botHandoffRecent   = map[string]time.Time{}
)

// botHandoffSeen records (source, target, request) and reports whether the
// same handoff was made within the repeat window.
func botHandoffSeen(source, target, request string, now time.Time) bool {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.Join(strings.Fields(request), " "))))
	key := source + "|" + target + "|" + hex.EncodeToString(sum[:])
	botHandoffRecentMu.Lock()
	defer botHandoffRecentMu.Unlock()
	for k, at := range botHandoffRecent {
		if now.Sub(at) > botHandoffRepeatWindow {
			delete(botHandoffRecent, k)
		}
	}
	if at, ok := botHandoffRecent[key]; ok && now.Sub(at) <= botHandoffRepeatWindow {
		return true
	}
	botHandoffRecent[key] = now
	return false
}

func botHandoffForget(source, target, request string) {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.Join(strings.Fields(request), " "))))
	botHandoffRecentMu.Lock()
	delete(botHandoffRecent, source+"|"+target+"|"+hex.EncodeToString(sum[:]))
	botHandoffRecentMu.Unlock()
}

// botRequestCtx is an internal request carrying ctx (the owner's scoped
// services), for helpers that take a request.
func botRequestCtx(ctx context.Context, path string) *http.Request {
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, path, nil)
	return req
}

// botTrackKind is the kind of external items on a Bot's board.
func botTrackKind(p *process.Pack) process.KindID {
	if p.FindingsKind != "" {
		return p.FindingsKind
	}
	for _, k := range p.Kinds {
		if k.Work {
			return k.ID
		}
	}
	if len(p.Kinds) > 0 {
		return p.Kinds[0].ID
	}
	return ""
}

// botTrackExternal adds an external item to t's open run.
func botTrackExternal(ctx context.Context, t *botTeam, title string, ext process.ExternalRef) (*process.Item, error) {
	return botTrackExternalIf(ctx, t, title, ext, nil)
}

// botTrackExternalIf is botTrackExternal with a check made in the same
// update that adds the item (so concurrent callers cannot both pass it).
func botTrackExternalIf(ctx context.Context, t *botTeam, title string, ext process.ExternalRef, check func(*process.Run) error) (*process.Item, error) {
	var created *process.Item
	_, err := agentteam.Update(ctx, t.runStore(), t.bot.SessionID, func(run *process.Run) (bool, error) {
		created = nil
		if !run.Status.Open() {
			return false, agentteam.ErrNoOpenRun
		}
		if check != nil {
			if err := check(run); err != nil {
				return false, err
			}
		}
		it, err := run.TrackExternal(botTrackKind(&run.Pack), botClip(title, 200), ext, time.Now())
		if err != nil {
			return false, err
		}
		cp := *it
		created = &cp
		return true, nil
	})
	if err == nil && created == nil {
		err = agentteam.ErrNoOpenRun
	}
	return created, err
}

// botCancelExternal cancels a tracked item whose outside work never started.
func botCancelExternal(ctx context.Context, t *botTeam, id, reason string) {
	_, _ = agentteam.Update(ctx, t.runStore(), t.bot.SessionID, func(run *process.Run) (bool, error) {
		return run.CancelItems([]string{id}, reason, time.Now()) == nil, nil
	})
}

// botFindTarget resolves a Bot of the same owner by id or name, in either
// scope (the owner may write to all of them; no other user's Bot).
func botFindTarget(ctx context.Context, source *botTeam, ref string) (*botTeam, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, errors.New("name the Bot to hand this to")
	}
	var matches []*botTeam
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		st := botStoresCtx(ctx, scope)
		if st == nil {
			continue
		}
		bots, err := st.Bots.List(ctx, source.bot.OwnerID)
		if err != nil {
			return nil, err
		}
		for _, b := range bots {
			if b.OwnerID != source.bot.OwnerID || b.Status == store.BotStatusDeleted || b.SessionID == "" {
				continue
			}
			if b.ID == ref || strings.EqualFold(b.Name, ref) {
				matches = append(matches, &botTeam{bot: b, stores: st})
			}
		}
	}
	switch {
	case len(matches) == 0:
		return nil, fmt.Errorf("you have no Bot named %q", ref)
	case len(matches) > 1:
		return nil, fmt.Errorf("more than one Bot is named %q; use its id", ref)
	}
	if matches[0].bot.ID == source.bot.ID {
		return nil, errors.New("a Bot cannot hand work to itself; use your own team")
	}
	return matches[0], nil
}

// botRequesterHop is the hop count of the handoff that led to run.
func botRequesterHop(run *process.Run) int {
	hop := 0
	if run == nil {
		return 0
	}
	for _, r := range run.Requesters {
		if r.Type == process.ExternalBot && r.Hop > hop {
			hop = r.Hop
		}
	}
	return hop
}

// botHandoff hands request to another of the owner's Bots. With
// replyExpected the source tracks it as an external item that closes when
// the target delivers.
func botHandoff(ctx context.Context, source *botTeam, target, request string, replyExpected bool) (*process.Item, *botTeam, error) {
	request = strings.TrimSpace(request)
	if request == "" {
		return nil, nil, errors.New("the request is empty")
	}
	if len(request) > botMessageMax {
		return nil, nil, fmt.Errorf("the request is longer than %d bytes", botMessageMax)
	}
	dst, err := botFindTarget(ctx, source, target)
	if err != nil {
		return nil, nil, err
	}
	run, _, err := source.runStore().Load(ctx, source.bot.SessionID)
	if err != nil {
		return nil, nil, err
	}
	hop := botRequesterHop(run) + 1
	if hop > botHandoffMaxHops {
		return nil, nil, fmt.Errorf("this request already went through %d Bots; answer it yourself", botHandoffMaxHops)
	}
	if botHandoffSeen(source.bot.ID, dst.bot.ID, request, time.Now()) {
		return nil, nil, fmt.Errorf("you gave this same request to %s less than %s ago; wait for its reply", dst.bot.Name, botHandoffRepeatWindow)
	}
	var item *process.Item
	if replyExpected {
		item, err = botTrackExternal(ctx, source, "With "+dst.bot.Name+": "+request,
			process.ExternalRef{Type: process.ExternalBot, BotID: dst.bot.ID, Scope: string(dst.stores.Scope), Name: dst.bot.Name, Hop: hop})
		if err != nil {
			botHandoffForget(source.bot.ID, dst.bot.ID, request)
			return nil, nil, err
		}
	}
	from := process.ExternalRef{Type: process.ExternalBot, BotID: source.bot.ID, Scope: string(source.stores.Scope), Name: source.bot.Name, Hop: hop}
	err = botInputWith(botRequestCtx(ctx, "/internal/bots/handoff"), dst, "**From "+source.bot.Name+"** "+request, func(run *process.Run) bool {
		if replyExpected {
			run.Requesters = append(run.Requesters, from)
		}
		return true
	})
	if err != nil {
		botHandoffForget(source.bot.ID, dst.bot.ID, request)
		if item != nil {
			botCancelExternal(ctx, source, item.ID, dst.bot.Name+" could not take it: "+err.Error())
		}
		return nil, nil, fmt.Errorf("%s could not take the request: %w", dst.bot.Name, err)
	}
	return item, dst, nil
}

// botDeliver posts the delivery as the Lead's final message and tells
// the Bots that handed work here the result.
func botDeliver(ctx context.Context, env *codeProcessEnv, t *botTeam, run *process.Run) {
	botDeliverMessage(ctx, env, run)
	botNotifyRoutines(ctx, t, run, botDeliverySummary(run)+botDeliveryFiles(run))
	botNotifyRequesters(ctx, t, run)
}

// botDeliverySummary is the reply text of a delivered run.
func botDeliverySummary(run *process.Run) string {
	if s := strings.TrimSpace(run.DeliverSummary); s != "" {
		return s
	}
	return "Done."
}

// botNotifyRequesters tells every Bot that handed work to t's run the
// result and closes its tracking item.
func botNotifyRequesters(ctx context.Context, t *botTeam, run *process.Run) {
	if run == nil {
		return
	}
	summary := botDeliverySummary(run)
	for _, req := range run.Requesters {
		if req.Type != process.ExternalBot || req.BotID == "" {
			continue
		}
		st := botStoresCtx(ctx, store.BotScope(req.Scope))
		if st == nil {
			continue
		}
		b, err := st.Bots.Get(ctx, req.BotID)
		if err != nil || b == nil || b.OwnerID != t.bot.OwnerID || b.Status == store.BotStatusDeleted {
			continue
		}
		src := &botTeam{bot: b, stores: st}
		targetID := t.bot.ID
		text := "**" + t.bot.Name + " replied** " + summary
		if err := botInputWith(botRequestCtx(ctx, "/internal/bots/reply"), src, text, func(r *process.Run) bool {
			r.CloseExternal(func(e process.ExternalRef) bool { return e.Type == process.ExternalBot && e.BotID == targetID }, summary, "", time.Now())
			return true
		}); err != nil {
			slog.Warn("bot handoff: reply", "from", t.bot.ID, "to", b.ID, "error", err)
		}
	}
	// Each requester is told once: a later delivery (a follow-up) does not
	// reply again, nor does a delivery repeated after a restart.
	_, _ = agentteam.Update(ctx, t.runStore(), t.bot.SessionID, func(r *process.Run) (bool, error) {
		if len(r.Requesters) == 0 {
			return false, nil
		}
		r.Requesters = nil
		return true, nil
	})
}

// --- routine channel notifications -------------------------------------------

// BotChannelNotifier sends a Bot routine's result to the owner's linked
// channels (installed by the daemon from the scheduler's channel delivery;
// nil: channels are not available). job carries the owner, the routine name
// and the channel filter; result is the text to send.
type BotChannelNotifier func(ctx context.Context, job *scheduler.Job, result string) error

var (
	botChannelNotifierMu sync.RWMutex
	botChannelNotifier   BotChannelNotifier
)

// SetBotChannelNotifier installs the channel notifier of Bot routines.
func SetBotChannelNotifier(fn BotChannelNotifier) {
	botChannelNotifierMu.Lock()
	botChannelNotifier = fn
	botChannelNotifierMu.Unlock()
}

func getBotChannelNotifier() BotChannelNotifier {
	botChannelNotifierMu.RLock()
	defer botChannelNotifierMu.RUnlock()
	return botChannelNotifier
}

// botDeliveryFiles lists the delivered files for a notification.
func botDeliveryFiles(run *process.Run) string {
	files := botDeliveredFiles(run, "")
	if len(files) == 0 {
		return ""
	}
	return "\n\nFiles (in the Bot's workspace): " + strings.Join(files, ", ")
}

// botNotifyRoutines sends result to the channels of every routine that
// asked for this run's result (Run.Requesters of type routine) and forgets
// them, so each routine run notifies once. The result itself is always in
// the Bot's session.
func botNotifyRoutines(ctx context.Context, t *botTeam, run *process.Run, result string) {
	if run == nil {
		return
	}
	var routines []process.ExternalRef
	for _, rq := range run.Requesters {
		if rq.Type == process.ExternalRoutine {
			routines = append(routines, rq)
		}
	}
	if len(routines) == 0 {
		return
	}
	_, _ = agentteam.Update(ctx, t.runStore(), t.bot.SessionID, func(r *process.Run) (bool, error) {
		kept := r.Requesters[:0:0]
		for _, rq := range r.Requesters {
			if rq.Type != process.ExternalRoutine {
				kept = append(kept, rq)
			}
		}
		if len(kept) == len(r.Requesters) {
			return false, nil
		}
		r.Requesters = kept
		return true, nil
	})
	notify := getBotChannelNotifier()
	result = strings.TrimSpace(result)
	for _, rq := range routines {
		status, reason := "notified", ""
		switch {
		case notify == nil:
			status, reason = "notify failed", "channels are not available"
		case result == "":
			status, reason = "notify failed", "the routine produced no result"
		default:
			job := &scheduler.Job{ID: rq.RoutineID, Name: t.bot.Name + " · " + rq.Name, Mode: scheduler.ModeRoutine, OwnerID: t.bot.OwnerID,
				Delivery: scheduler.JobDelivery{Mode: scheduler.DeliveryModeOwner, ChannelFilter: rq.Channels}}
			dctx := ctx
			if t.stores.Scope == store.BotScopeTeam {
				dctx = scheduler.WithDeliveryContext(ctx, &scheduler.DeliveryContext{OrgSlug: store.OrgSlugFromContext(ctx), TeamSlug: store.TeamSlugFromContext(ctx)})
			}
			if err := notify(dctx, job, result); err != nil {
				status, reason = "notify failed", err.Error()
				slog.Warn("bot routine: channel notification", "bot", t.bot.ID, "routine", rq.RoutineID, "error", err)
			}
		}
		botRecordRoutine(ctx, t, rq.RoutineID, status, reason)
	}
}

// botNotifyRoutinesAtRest notifies pending routines with the Lead's
// reply when the routine was answered without work for the team (nothing
// in flight, no delivery coming).
func botNotifyRoutinesAtRest(ctx context.Context, t *botTeam, reply string) {
	run, _, err := t.runStore().Load(ctx, t.bot.SessionID)
	if err != nil || run == nil || run.DeliverRequested || run.OrchPending {
		return
	}
	if len(run.PendingHandoffs()) > 0 || teamRunningHandoffs(run) > 0 {
		return
	}
	for _, it := range run.Items {
		if it.External != nil && !it.Status.Closed() {
			return // waiting for another Bot / Code Cloud
		}
	}
	botNotifyRoutines(ctx, t, run, reply)
}

// --- Code Cloud bridge -----------------------------------------------------

// codeRunRequesterKey carries the Bot that asks for a Code Cloud run (set
// only by code_request on an internal request, never from client input).
type codeRunRequesterKey struct{}

func withCodeRunRequester(ctx context.Context, ref process.ExternalRef) context.Context {
	return context.WithValue(ctx, codeRunRequesterKey{}, ref)
}

func codeRunRequesterFrom(ctx context.Context) (process.ExternalRef, bool) {
	ref, ok := ctx.Value(codeRunRequesterKey{}).(process.ExternalRef)
	return ref, ok && ref.Type == process.ExternalBot && ref.BotID != ""
}

// codeNotifyRequesters tells the Bots that asked for a Code Cloud run that
// it was delivered (with the pull request), closing their tracking items.
func codeNotifyRequesters(ctx context.Context, sessionID string, run *process.Run, prURL string) {
	if run == nil || len(run.Requesters) == 0 {
		return
	}
	owner := ""
	if run.Owner != nil {
		owner = run.Owner.UserID
	}
	status := "delivered in the sandbox"
	if prURL != "" {
		status = "delivered · PR " + prURL
	}
	summary := strings.TrimSpace(run.DeliverSummary)
	for _, req := range run.Requesters {
		if req.Type != process.ExternalBot || req.BotID == "" {
			continue
		}
		st := botStoresCtx(ctx, store.BotScope(req.Scope))
		if st == nil {
			continue
		}
		b, err := st.Bots.Get(ctx, req.BotID)
		if err != nil || b == nil || b.OwnerID != owner || b.Status == store.BotStatusDeleted {
			continue
		}
		text := "**Code Cloud** " + status + " · [Open in Code Cloud](" + botCodeLink(sessionID) + ")"
		if summary != "" {
			text += "\n\n" + summary
		}
		if err := botInputWith(botRequestCtx(ctx, "/internal/bots/code"), &botTeam{bot: b, stores: st}, text, func(r *process.Run) bool {
			r.CloseExternal(func(e process.ExternalRef) bool { return e.Type == process.ExternalCode && e.SessionID == sessionID }, status, prURL, time.Now())
			return true
		}); err != nil {
			slog.Warn("code request: notify bot", "session", sessionID, "bot", b.ID, "error", err)
		}
	}
	if ps := codeProjectStore(botRequestCtx(ctx, "/internal/code/deliver")); ps != nil {
		_, _, _ = codeUpdateRun(ctx, ps, sessionID, func(r *process.Run) (bool, error) {
			if len(r.Requesters) == 0 {
				return false, nil
			}
			r.Requesters = nil
			return true, nil
		})
	}
}

// botCodeProjects lists the Code Cloud projects the owner can use.
func botCodeProjects(ctx context.Context) []*store.CodeProject {
	if !CodeCloudEnabled() {
		return nil
	}
	ps := codeProjectStore(botRequestCtx(ctx, "/internal/bots/code"))
	if ps == nil {
		return nil
	}
	all, err := ps.ListProjects(ctx)
	if err != nil {
		return nil
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Name < all[j].Name })
	return all
}

// botFindProject resolves a project by id, slug, name or owner/repo.
func botFindProject(ctx context.Context, ref string) (*store.CodeProject, error) {
	ref = strings.TrimSpace(ref)
	projects := botCodeProjects(ctx)
	if len(projects) == 0 {
		return nil, errors.New("you have no Code Cloud project")
	}
	for _, p := range projects {
		if p.ID == ref || strings.EqualFold(p.Slug, ref) || strings.EqualFold(p.Name, ref) || strings.EqualFold(p.RepoOwner+"/"+p.RepoName, ref) {
			return p, nil
		}
	}
	var names []string
	for _, p := range projects {
		names = append(names, p.Name)
	}
	return nil, fmt.Errorf("no Code Cloud project %q (you have: %s)", ref, strings.Join(names, ", "))
}

// botCodeMissingSecrets lists the project's required secrets the owner has
// not provided.
func botCodeMissingSecrets(r *http.Request, p *store.CodeProject) []string {
	if p == nil || len(p.SecretRequirements) == 0 {
		return nil
	}
	personal, team := codeSecretStores(r)
	return codeMissingRequired(codeResolveSecrets(r.Context(), personal, team, p.SecretRequirements))
}

// botOpenCodeSession creates a Code Cloud session and starts its computer:
// a project session (as POST /api/code/projects/{id}/sessions does) or,
// with a nil project, a standalone session with no repository (as POST
// /api/code/sessions does).
var botOpenCodeSession func(r *http.Request, p *store.CodeProject, title string) (string, error)

func init() { botOpenCodeSession = botOpenCodeSessionDefault }

func botOpenCodeSessionDefault(r *http.Request, p *store.CodeProject, title string) (string, error) {
	if p == nil {
		pool, err := codeSandboxPool(r)
		if err != nil {
			return "", err
		}
		meta, err := codeCreateChatSession(r, title)
		if err != nil {
			return "", err
		}
		codeStartSessionAsync(r, pool, meta.ID, codeStartupPlan{})
		return meta.ID, nil
	}
	ps := codeProjectStore(r)
	if ps == nil {
		return "", errors.New(codeProjectStoreMissing)
	}
	if p.CurrentEnv <= 0 && p.CloneURL == "" {
		return "", errors.New("the project's repository is not created yet")
	}
	pool, err := codeSandboxPool(r)
	if err != nil {
		return "", err
	}
	meta, err := codeCreateChatSession(r, title)
	if err != nil {
		return "", err
	}
	if err := ps.BindSession(r.Context(), &store.CodeSessionBinding{SessionID: meta.ID, ProjectID: p.ID, EnvVersion: p.CurrentEnv, Role: store.CodeSessionProject, UserID: meta.UserID}); err != nil {
		return "", err
	}
	codeStartSessionAsync(r, pool, meta.ID, codeStartupPlan{project: p})
	return meta.ID, nil
}

// botCodeStart is what a Bot asks Code Cloud to start in a session.
type botCodeStart struct {
	SessionID string
	Request   string
	Track     string
	PackID    string
	Mode      process.ExternalCodeMode
	Scripted  bool
	// FollowUp is set for a request in a session the Bot opened earlier:
	// the session's computer is resumed first when it was paused.
	FollowUp  bool
	Requester process.ExternalRef
}

// botWaitCodeReady waits until the session's computer has started.
func botWaitCodeReady(ctx context.Context, sessionID string) error {
	deadline := time.Now().Add(3 * codeProvisionTimeout)
	for {
		v, running, ok := codeStartup.get(sessionID)
		if ok && !running {
			if v.Error != "" {
				return fmt.Errorf("the Code Cloud session did not start: %s", v.Error)
			}
			return nil
		}
		if !ok {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("the Code Cloud session did not start in time")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// botStartCodeRun waits for the session's computer and starts a Factory
// run in it (as POST /api/code/sessions/{id}/process does), with the Bot as
// requester.
var botStartCodeRun func(ctx context.Context, s botCodeStart) error

func init() { botStartCodeRun = botStartCodeRunDefault }

func botStartCodeRunDefault(ctx context.Context, s botCodeStart) error {
	if err := botWaitCodeReady(ctx, s.SessionID); err != nil {
		return err
	}
	sessionID := s.SessionID
	body, _ := json.Marshal(codeProcessStartRequest{Request: s.Request, Track: s.Track, PackID: s.PackID, Scripted: s.Scripted})
	req, err := http.NewRequestWithContext(withCodeRunRequester(ctx, s.Requester), http.MethodPost, "/api/code/sessions/"+sessionID+"/process", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req = mux.SetURLVars(req, map[string]string{"id": sessionID})
	rec := httptest.NewRecorder()
	CodeProcessStartHandler(rec, req)
	if rec.Code != http.StatusAccepted {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &e)
		if e.Error == "" {
			e.Error = strings.TrimSpace(rec.Body.String())
		}
		return fmt.Errorf("start the Factory run: HTTP %d: %s", rec.Code, e.Error)
	}
	return nil
}

// botCodeTargetNew is the code_request target of a new session with no
// repository.
const botCodeTargetNew = "new"

// botCodeReq is a Bot's request to Code Cloud.
type botCodeReq struct {
	Target  string
	Mode    string
	Process string
	Request string
	Track   string
}

// botCodeLink is the Studio link to a Code Cloud session.
func botCodeLink(sessionID string) string { return "#/code/s/" + sessionID }

// botCodeRequest opens a Code Cloud session (a new standalone one or a
// project session) and starts the request in the background: one coding
// agent turn (normal) or a Factory run (factory). It is tracked on t's
// board as an external item.
func botCodeRequest(ctx context.Context, t *botTeam, req botCodeReq) (*process.Item, string, error) {
	request := strings.TrimSpace(req.Request)
	if request == "" {
		return nil, "", errors.New("the request is empty")
	}
	if len(request) > codeProcessRequestMax {
		return nil, "", fmt.Errorf("the request is longer than %d bytes", codeProcessRequestMax)
	}
	if !CodeCloudEnabled() {
		return nil, "", errors.New("Code Cloud is not enabled")
	}
	mode := process.ExternalCodeMode(strings.ToLower(strings.TrimSpace(req.Mode)))
	switch mode {
	case "":
		mode = process.ExternalModeNormal
	case process.ExternalModeNormal, process.ExternalModeFactory:
	default:
		return nil, "", errors.New("mode must be normal or factory")
	}
	if mode == process.ExternalModeNormal && strings.TrimSpace(req.Process) != "" {
		return nil, "", errors.New("a process applies to factory runs only (mode \"factory\")")
	}
	target := strings.TrimSpace(req.Target)
	if target == "" {
		return nil, "", errors.New("target is required: \"new\" for a new session or a project name")
	}
	run, _, err := t.runStore().Load(ctx, t.bot.SessionID)
	if err != nil {
		return nil, "", err
	}
	var p *store.CodeProject
	// A follow-up in a session this Bot opened (by session id or item id).
	prior, err := botCodePriorSession(run, target)
	if err != nil {
		return nil, "", err
	}
	switch {
	case prior != nil:
		if prior.ProjectID != "" {
			found, err := botFindProject(ctx, prior.ProjectID)
			if err != nil {
				return nil, "", fmt.Errorf("the project of that Code Cloud session is gone: %w", err)
			}
			p = found
		}
	case !strings.EqualFold(target, botCodeTargetNew):
		found, err := botFindProject(ctx, target)
		if err != nil {
			return nil, "", fmt.Errorf("%w; or use target \"new\" for a new session, or the item or session id of a Code Cloud session you opened", err)
		}
		p = found
	}
	r := botRequestCtx(ctx, "/internal/bots/code")
	packID := ""
	if mode == process.ExternalModeFactory {
		pack, err := codeResolvePack(r, req.Process, p)
		if err != nil {
			return nil, "", err
		}
		packID = pack.ID
	}
	if missing := botCodeMissingSecrets(r, p); len(missing) > 0 {
		return nil, "", fmt.Errorf("the project needs secrets you have not provided: %s (add them in Project settings)", strings.Join(missing, ", "))
	}
	var sid string
	if prior != nil {
		if mode == process.ExternalModeFactory {
			if cur, _, err := codeLoadRun(ctx, codeProjectStore(r), prior.SessionID); err == nil && cur != nil && !cur.Status.Terminal() {
				return nil, "", errors.New("a Factory run is still open in that Code Cloud session; finish, approve or cancel it in Code Cloud first")
			}
		}
		sid = prior.SessionID
	} else {
		sid, err = botOpenCodeSession(r, p, botClip(request, 80))
		if err != nil {
			return nil, "", fmt.Errorf("open a Code Cloud session: %w", err)
		}
	}
	ext := process.ExternalRef{Type: process.ExternalCode, SessionID: sid, Name: "new session", Mode: mode, Process: packID, State: process.ExternalStarting}
	where := "new session"
	if p != nil {
		ext.ProjectID, ext.Name, where = p.ID, p.Name, p.Name
	}
	if prior != nil {
		ext.Name = prior.Name
		where = prior.Name + " (follow-up)"
	}
	// This process follows the request: the lease tells other replicas
	// (and a re-arm after a restart) that it is not cut off.
	until := time.Now().Add(botCodeFollowTTL)
	ext.Follower, ext.FollowUntil = codeProcessOwner, &until
	// One request at a time per session, checked in the update that adds
	// the item so concurrent requests cannot both pass.
	stale := ""
	item, err := botTrackExternalIf(ctx, t, "Code Cloud · "+where+": "+request, ext, func(run *process.Run) error {
		id, err := botCodeCheckFree(run, sid, time.Now())
		stale = id
		return err
	})
	if err != nil {
		return nil, "", err
	}
	if stale != "" {
		// The earlier request in this session was cut off (its follower is
		// gone); say so, as the re-arm would have.
		msg := "**Code Cloud** failed: " + stale + " was cut off by a server restart before it finished; the new request " + item.ID + " continues in the same session · [Open in Code Cloud](" + botCodeLink(sid) + ")"
		botCodeGo(func() {
			if err := botInput(botRequestCtx(botCodeWorkCtx(ctx), "/internal/bots/code"), t, msg); err != nil {
				slog.Warn("code request: report cut-off", "bot", t.bot.ID, "session", sid, "error", err)
			}
		})
	}
	if mode == process.ExternalModeNormal {
		// The running turn is followed by botStartCodeNormal, not by a
		// watcher; the entry tells a re-arm in this process that it runs.
		botCodeWatchers.Store(sid, item.ID)
	}
	start := botCodeStart{SessionID: sid, Request: request, Track: req.Track, PackID: packID, Mode: mode, FollowUp: prior != nil,
		Scripted:  run != nil && run.Scripted,
		Requester: process.ExternalRef{Type: process.ExternalBot, BotID: t.bot.ID, Scope: string(t.stores.Scope), Name: t.bot.Name}}
	bctx := botCodeWorkCtx(ctx)
	botCodeWork.Add(1)
	go func() {
		defer botCodeWork.Done()
		botStartCodeWork(bctx, t, item.ID, start)
	}()
	return item, sid, nil
}

// botCodePriorSession returns the Code Cloud session this Bot opened that
// target names (its session id or the id of one of its items), or nil when
// target names none. A session with an open request is refused: one request
// at a time per session.
func botCodePriorSession(run *process.Run, target string) (*process.ExternalRef, error) {
	if run == nil || target == "" || strings.EqualFold(target, botCodeTargetNew) {
		return nil, nil
	}
	var found *process.ExternalRef
	for i := len(run.Items) - 1; i >= 0; i-- {
		it := run.Items[i]
		e := it.External
		if e == nil || e.Type != process.ExternalCode || e.SessionID == "" {
			continue
		}
		if e.SessionID == target || strings.EqualFold(it.ID, target) {
			cp := *e
			found = &cp
			break
		}
	}
	if found == nil {
		return nil, nil
	}
	// Early refusal before any side effect; botCodeRequest checks again in
	// the update that adds the item.
	if _, err := botCodeCheckFree(run, found.SessionID, time.Now()); err != nil {
		return nil, err
	}
	return found, nil
}

// botCodeCheckFree refuses a request in sessionID while another request
// runs there. An open Normal request whose follower is gone (its lease ran
// out and its turn runs nowhere) was cut off: it is cancelled as failed in
// this update and the session is free again. It runs inside the update
// that adds the new item, so concurrent requests cannot both pass.
//
// It returns the id of the cut-off item it closed ("" when none), so the
// caller can tell the Bot why that earlier request shows as failed.
func botCodeCheckFree(run *process.Run, sessionID string, now time.Time) (string, error) {
	open := run.ExternalItem(botCodeMatch(sessionID))
	if open == nil {
		return "", nil
	}
	e := open.External
	_, local := botCodeWatchers.Load(sessionID)
	if e.Mode == process.ExternalModeNormal && !local && !codeRunnerActive(sessionID) &&
		(e.FollowUntil == nil || !e.FollowUntil.After(now)) {
		id := open.ID
		run.SetExternalState(botCodeMatch(sessionID), process.ExternalFailed, "cut off by a server restart", now)
		run.CancelExternal(botCodeMatch(sessionID), "Code Cloud failed: the turn was cut off by a server restart", now)
		return id, nil
	}
	return "", fmt.Errorf("Code Cloud is still working on %s in that session (%s); wait until it finishes, or approve it in Code Cloud", open.ID, botCodeLink(sessionID))
}

// botCodeSessions lists the Code Cloud sessions this Bot opened, newest
// first: the targets of follow-ups.
func botCodeSessions(run *process.Run) []map[string]any {
	out := []map[string]any{}
	if run == nil {
		return out
	}
	seen := map[string]bool{}
	for i := len(run.Items) - 1; i >= 0; i-- {
		it := run.Items[i]
		e := it.External
		if e == nil || e.Type != process.ExternalCode || e.SessionID == "" || seen[e.SessionID] {
			continue
		}
		seen[e.SessionID] = true
		out = append(out, map[string]any{"session": e.SessionID, "item": it.ID, "title": it.Title, "where": e.Name,
			"state": e.State, "busy": !it.Status.Closed(), "link": botCodeLink(e.SessionID)})
	}
	return out
}

// botEnsureCodeSession makes sure a Code Cloud session the Bot opened
// earlier exists and its computer runs (resuming it as POST
// /api/code/sessions/{id}/resume does). Tests swap it.
var botEnsureCodeSession func(ctx context.Context, sessionID string) error

func init() { botEnsureCodeSession = botEnsureCodeSessionDefault }

func botEnsureCodeSessionDefault(ctx context.Context, sessionID string) error {
	r := botRequestCtx(ctx, "/internal/bots/code")
	if pool, err := codeSandboxPool(r); err == nil {
		if state, err := pool.GetBackend().SessionState(ctx, sessionID); err == nil && state == sandbox.SessionStateRunning {
			return nil
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "/api/code/sessions/"+sessionID+"/resume", nil)
	if err != nil {
		return err
	}
	req = mux.SetURLVars(req, map[string]string{"id": sessionID})
	rec := httptest.NewRecorder()
	CodeSessionResumeHandler(rec, req)
	if rec.Code == http.StatusNotFound {
		return errors.New("the Code Cloud session no longer exists")
	}
	var v struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Sess   struct {
			Error string `json:"error"`
		} `json:"session"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &v)
	if rec.Code != http.StatusOK || v.Status == string(CodeSessionError) {
		msg := v.Error
		if msg == "" {
			msg = v.Sess.Error
		}
		if msg == "" {
			msg = strings.TrimSpace(rec.Body.String())
		}
		return fmt.Errorf("resume the Code Cloud session: HTTP %d: %s", rec.Code, msg)
	}
	return nil
}

// botStartCodeWork starts the request in its session and follows it.
func botStartCodeWork(ctx context.Context, t *botTeam, itemID string, s botCodeStart) {
	if s.FollowUp {
		if err := botEnsureCodeSession(ctx, s.SessionID); err != nil {
			botCodeWatchers.Delete(s.SessionID)
			slog.Warn("code request: follow-up session", "bot", t.bot.ID, "session", s.SessionID, "error", err)
			botCodeReport(ctx, t, s.SessionID, process.ExternalFailed, err.Error())
			return
		}
	}
	if s.Mode == process.ExternalModeNormal {
		botStartCodeNormal(ctx, t, s)
		return
	}
	if err := botStartCodeRun(ctx, s); err != nil {
		slog.Warn("code request: start run", "bot", t.bot.ID, "session", s.SessionID, "error", err)
		botCodeReportMsg(ctx, t, s.SessionID, process.ExternalFailed, "**Code Cloud** could not start: "+err.Error()+" · [Open in Code Cloud]("+botCodeLink(s.SessionID)+")",
			botClip(err.Error(), 200), "the run did not start: "+err.Error())
		return
	}
	botCodeState(ctx, t, s.SessionID, process.ExternalWorking, "Factory run started")
	botWatchCodeRun(ctx, t, s.SessionID)
}

var (
	// botCodeWorkCtx detaches the background work of a request from the
	// tool call (tests make it cancellable); botCodeWork counts it.
	botCodeWorkCtx = context.WithoutCancel
	botCodeWork    sync.WaitGroup
	// botCodeWatchEvery is how often a Factory run is polled (tests lower it).
	botCodeWatchEvery = 5 * time.Second
	// botCodeWatchMax is how long a Factory run is followed.
	botCodeWatchMax = 7 * 24 * time.Hour
	// botCodeWatchFails is how many polls in a row may fail to read the
	// Factory run before the watcher gives up (and closes the item).
	botCodeWatchFails = 10
	// botCodeFollowTTL is the follow lease of a request (renewed every
	// third of it while this process follows the request). A request whose
	// lease ran out is no longer followed by any replica.
	botCodeFollowTTL = 2 * time.Minute
	// botCodeRearmEvery is how often a Bot's requests are checked for a
	// lost follower (per process and Bot).
	botCodeRearmEvery = time.Minute
	// botCodeWatchers holds the Code Cloud sessions followed in this
	// process: Factory watchers and running Normal turns.
	botCodeWatchers sync.Map
	// botCodeRearmed holds when each Bot session was last re-armed.
	botCodeRearmed sync.Map
	// botCodeBusyRetry and botCodeBusyMax pace the retries of a Normal turn
	// while the user's own turn runs in the session.
	botCodeBusyRetry = 2 * time.Second
	botCodeBusyMax   = 60 * time.Second
)

// botCodeClaimFollow takes (or renews) the follow lease of the open item of
// sessionID for this process. force takes it even from a live follower (the
// process that runs the Normal turn). It reports whether this process holds
// the lease; false also when no item is open any more.
func botCodeClaimFollow(ctx context.Context, t *botTeam, sessionID string, force bool) bool {
	held := false
	_, err := agentteam.Update(ctx, t.runStore(), t.bot.SessionID, func(run *process.Run) (bool, error) {
		held = false
		it := run.ExternalItem(botCodeMatch(sessionID))
		if it == nil {
			return false, nil
		}
		now := time.Now()
		if !force && it.External.FollowLive(codeProcessOwner, now) {
			return false, nil
		}
		held = true
		// Renew only when a third of the lease is used up (polls are more
		// frequent than that), to keep writes to the run low.
		if it.External.Follower == codeProcessOwner && it.External.FollowUntil != nil && it.External.FollowUntil.After(now.Add(botCodeFollowTTL*2/3)) {
			return false, nil
		}
		until := now.Add(botCodeFollowTTL)
		it.External.Follower, it.External.FollowUntil = codeProcessOwner, &until
		return true, nil
	})
	return err == nil && held
}

// botCodeHoldFollow renews the follow lease until stop is called or the
// lease is lost (lost is then cancelled). A Normal turn holds it with force.
func botCodeHoldFollow(ctx context.Context, t *botTeam, sessionID string, force bool) (lost context.Context, stop func()) {
	lostCtx, markLost := context.WithCancel(context.Background())
	done := make(chan struct{})
	var once sync.Once
	stop = func() { once.Do(func() { close(done) }) }
	go func() {
		tk := time.NewTicker(botCodeFollowTTL / 3)
		defer tk.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-tk.C:
				if !botCodeClaimFollow(ctx, t, sessionID, force) {
					markLost()
					return
				}
			}
		}
	}()
	return lostCtx, stop
}

// botRunCodeNormal runs the request as one coding agent turn in the Code
// Cloud session and returns its final text. A scripted Bot run appends a
// scripted reply instead of calling the model (tests).
func botRunCodeNormal(ctx context.Context, s botCodeStart) (string, error) {
	if s.Scripted {
		r := botRequestCtx(ctx, "/internal/bots/code")
		svc, _ := codeSessionServices(r)
		if svc == nil {
			return "", errors.New("no session store")
		}
		reply := "Scripted Code Cloud reply: " + s.Request
		if err := codeSeedMessage(r, svc, s.SessionID, "user", s.Request); err != nil {
			return "", err
		}
		if err := codeSeedMessage(r, svc, s.SessionID, "model", reply); err != nil {
			return "", err
		}
		return reply, nil
	}
	deadline := time.Now().Add(botCodeBusyMax)
	for {
		res := codeRunTurn(codeTurnContext{ctx: ctx, set: true}, codeTurnSpec{SessionID: s.SessionID, Message: s.Request, Kind: codeTurnNormal, AppName: CodeCloudAppName})
		if errors.Is(res.Err, errCodeTurnBusy) && time.Now().Before(deadline) {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(botCodeBusyRetry):
			}
			continue
		}
		if errors.Is(res.Err, errCodeTurnBusy) {
			return "", errors.New("the session stayed busy with another turn")
		}
		if res.Err != nil {
			return "", res.Err
		}
		return strings.TrimSpace(res.FinalText), nil
	}
}

// botStartCodeNormal runs the request as one coding agent turn and reports
// its result to the Bot. While the turn runs the session is registered in
// botCodeWatchers (by botCodeRequest) and this process holds the item's
// follow lease, so no replica reports it cut off.
func botStartCodeNormal(ctx context.Context, t *botTeam, s botCodeStart) {
	defer botCodeWatchers.Delete(s.SessionID)
	_, stopHold := botCodeHoldFollow(ctx, t, s.SessionID, true)
	defer stopHold()
	if err := botWaitCodeReady(ctx, s.SessionID); err != nil {
		botCodeReport(ctx, t, s.SessionID, process.ExternalFailed, err.Error())
		return
	}
	botCodeState(ctx, t, s.SessionID, process.ExternalWorking, "")
	text, err := botRunCodeNormal(ctx, s)
	if err != nil {
		slog.Warn("code request: normal turn", "bot", t.bot.ID, "session", s.SessionID, "error", err)
		botCodeReport(ctx, t, s.SessionID, process.ExternalFailed, err.Error())
		return
	}
	text = codeClip(text, 1500)
	if text == "" {
		text = "Finished."
	}
	botCodeReport(ctx, t, s.SessionID, process.ExternalDone, text)
}

// botCodeLine is the first line of text, clipped (an item note).
func botCodeLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return botClip(strings.TrimSpace(line), 200)
}

// botCodeReport tells the Bot about its Code Cloud request (with the link)
// and records the state on the tracked item: done closes it, failed
// cancels it so delivery does not wait for it.
func botCodeReport(ctx context.Context, t *botTeam, sessionID string, state process.ExternalCodeState, text string) {
	var msg string
	switch state {
	case process.ExternalDone:
		msg = "finished: " + text
	case process.ExternalFailed:
		msg = "failed: " + text
	default:
		msg = text
	}
	msg = "**Code Cloud** " + msg + " · [Open in Code Cloud](" + botCodeLink(sessionID) + ")"
	botCodeReportMsg(ctx, t, sessionID, state, msg, botCodeLine(text), text)
}

// botCodeReportMsg queues msg for the Bot and records state and note on the
// item of sessionID: done closes it with answer, failed cancels it with
// answer as the reason. When the message cannot be queued (the Bot's run
// takes no input) the item is still closed, so it never stays open.
func botCodeReportMsg(ctx context.Context, t *botTeam, sessionID string, state process.ExternalCodeState, msg, note, answer string) {
	match := botCodeMatch(sessionID)
	apply := func(r *process.Run) bool {
		now := time.Now()
		r.SetExternalState(match, state, note, now)
		switch state {
		case process.ExternalDone:
			r.CloseExternal(match, answer, "", now)
		case process.ExternalFailed:
			r.CancelExternal(match, "Code Cloud failed: "+botClip(answer, 200), now)
		}
		return true
	}
	err := botInputWith(botRequestCtx(ctx, "/internal/bots/code"), t, msg, apply)
	if err == nil {
		return
	}
	slog.Warn("code request: report", "bot", t.bot.ID, "session", sessionID, "state", state, "error", err)
	if state == process.ExternalDone || state == process.ExternalFailed {
		_, _ = agentteam.Update(ctx, t.runStore(), t.bot.SessionID, func(r *process.Run) (bool, error) {
			return r.ExternalItem(match) != nil && apply(r), nil
		})
	}
}

// botCodeReportGates tells the Bot that new gates wait for approval and
// records them on the item. The gates are checked against the item in the
// same update, so a gate is reported once even when two processes watch.
func botCodeReportGates(ctx context.Context, t *botTeam, sessionID string, labels, ids []string) {
	match := botCodeMatch(sessionID)
	msg := "**Code Cloud** needs your approval: " + strings.Join(labels, ", ") + " — review and approve in Code Cloud · [Open in Code Cloud](" + botCodeLink(sessionID) + ")"
	err := botInputWith(botRequestCtx(ctx, "/internal/bots/code"), t, msg, func(r *process.Run) bool {
		it := r.ExternalItem(match)
		if it == nil {
			return false
		}
		known := map[string]bool{}
		for _, id := range botItemGates(it.External) {
			known[id] = true
		}
		var fresh []string
		for _, id := range ids {
			if !known[id] {
				fresh = append(fresh, id)
			}
		}
		if len(fresh) == 0 {
			return false
		}
		now := time.Now()
		r.SetExternalState(match, process.ExternalNeedsApproval, strings.Join(labels, ", "), now)
		it.External.Gates = append(botItemGates(it.External), fresh...)
		return true
	})
	if err != nil {
		slog.Warn("code request: report gates", "bot", t.bot.ID, "session", sessionID, "error", err)
	}
}

// botCodeItem returns a copy of the open item tracking sessionID, or nil.
func botCodeItem(ctx context.Context, t *botTeam, sessionID string) *process.Item {
	run, _, err := t.runStore().Load(ctx, t.bot.SessionID)
	if err != nil || run == nil {
		return nil
	}
	it := run.ExternalItem(botCodeMatch(sessionID))
	if it == nil || it.External == nil {
		return nil
	}
	cp := *it
	ext := *it.External
	cp.External = &ext
	return &cp
}

// botItemGates returns the gate ids already reported for an item (the
// Gates field; items saved before it carry them in the note).
func botItemGates(e *process.ExternalRef) []string {
	if e == nil {
		return nil
	}
	if len(e.Gates) > 0 {
		return append([]string(nil), e.Gates...)
	}
	rest, ok := strings.CutPrefix(e.Note, "gates:")
	if !ok || rest == "" {
		return nil
	}
	return strings.Split(rest, ",")
}

// botWatchCodeRun follows a Factory run for the Bot that asked for it: a
// newly raised gate is reported as needing approval (once), a failed or
// cancelled run as failed. Delivery is reported by codeNotifyRequesters.
// One watcher runs per session and process, and only the process holding
// the item's follow lease reports (other replicas stand by and take over
// when the lease runs out). When it gives up (the run cannot be read, or
// botCodeWatchMax passed) the item is closed as failed so the session can
// be targeted again.
func botWatchCodeRun(ctx context.Context, t *botTeam, sessionID string) {
	if _, busy := botCodeWatchers.LoadOrStore(sessionID, "factory"); busy {
		return
	}
	defer botCodeWatchers.Delete(sessionID)
	ps := codeProjectStore(botRequestCtx(ctx, "/internal/bots/code"))
	deadline := time.Now().Add(botCodeWatchMax)
	fails := 0
	var lastErr error
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(botCodeWatchEvery):
		}
		// Only the follower reports; another replica that follows the
		// same run keeps it, and this one stands by.
		if !botCodeClaimFollow(ctx, t, sessionID, false) {
			if botCodeItem(ctx, t, sessionID) == nil || !time.Now().Before(deadline) {
				return
			}
			continue
		}
		if !time.Now().Before(deadline) {
			botCodeReport(ctx, t, sessionID, process.ExternalFailed, "stopped following the Factory run after "+botCodeWatchMax.String()+"; it may still be running — check it in Code Cloud")
			return
		}
		item := botCodeItem(ctx, t, sessionID)
		if item == nil {
			return
		}
		run, _, err := codeLoadRun(ctx, ps, sessionID)
		if err != nil || (run == nil && item.External.State != process.ExternalStarting) {
			if err == nil {
				err = errors.New("the Factory run is gone")
			}
			lastErr = err
			if fails++; fails >= botCodeWatchFails {
				slog.Warn("code request: stop watching", "bot", t.bot.ID, "session", sessionID, "error", err)
				botCodeReport(ctx, t, sessionID, process.ExternalFailed, "lost track of the Factory run ("+botClip(lastErr.Error(), 160)+"); check it in Code Cloud")
				return
			}
			continue
		}
		fails = 0
		if run == nil {
			continue
		}
		switch run.Status {
		case process.RunDelivered:
			return
		case process.RunFailed, process.RunCancelled:
			msg := strings.TrimSpace(run.Error)
			if msg == "" {
				msg = "the Factory run was " + string(run.Status)
			}
			botCodeReport(ctx, t, sessionID, process.ExternalFailed, msg)
			return
		}
		pending := run.PendingGates()
		seen := map[string]bool{}
		for _, id := range botItemGates(item.External) {
			seen[id] = true
		}
		var labels, ids []string
		for _, g := range pending {
			if seen[g.ID] {
				continue
			}
			ids = append(ids, g.ID)
			labels = append(labels, run.Pack.KindLabel(g.Kind))
		}
		switch {
		case len(ids) > 0:
			botCodeReportGates(ctx, t, sessionID, labels, ids)
		case len(pending) == 0 && item.External.State == process.ExternalNeedsApproval:
			botCodeState(ctx, t, sessionID, process.ExternalWorking, "approved, continuing")
		}
	}
}

// botRearmCodeWatchers resumes following a Bot's Code Cloud requests whose
// follower is gone (a restart, or another replica that stopped): Factory
// runs are watched again; a Normal turn whose follow lease ran out and that
// runs nowhere was cut off and is reported as failed. A live lease held by
// another replica is left alone. It runs at most every botCodeRearmEvery
// per process and Bot.
func botRearmCodeWatchers(ctx context.Context, t *botTeam) {
	if t == nil || t.bot.SessionID == "" || !CodeCloudEnabled() {
		return
	}
	now := time.Now()
	if v, ok := botCodeRearmed.Load(t.bot.SessionID); ok && now.Sub(v.(time.Time)) < botCodeRearmEvery {
		return
	}
	botCodeRearmed.Store(t.bot.SessionID, now)
	ctx = botCodeWorkCtx(ctx)
	run, _, err := t.runStore().Load(ctx, t.bot.SessionID)
	if err != nil || run == nil {
		return
	}
	for _, it := range run.Items {
		e := it.External
		if e == nil || e.Type != process.ExternalCode || e.SessionID == "" || it.Status.Closed() {
			continue
		}
		sid := e.SessionID
		if _, running := botCodeWatchers.Load(sid); running {
			continue
		}
		if e.FollowLive(codeProcessOwner, now) {
			continue
		}
		if e.Mode == process.ExternalModeNormal {
			if e.State != process.ExternalStarting && e.State != process.ExternalWorking {
				continue
			}
			if codeRunnerActive(sid) {
				continue
			}
			// Claim the lease first so only one replica reports it.
			if !botCodeClaimFollow(ctx, t, sid, false) {
				continue
			}
			botCodeGo(func() {
				botCodeReport(ctx, t, sid, process.ExternalFailed, "the Code Cloud turn was cut off by a server restart; open the session to see where it stopped")
			})
			continue
		}
		botCodeGo(func() { botWatchCodeRun(ctx, t, sid) })
	}
}

// BotCodeRearmCandidate reports whether a stored Bot run has an open Code
// Cloud request that no live process follows (its follow lease ran out),
// and whom the Bot runs as. The daemon's sweep (pkg/daemon) then calls
// BotCodeRearm as that owner, so a Factory run whose watching replica died
// is watched again (and a cut-off Normal turn reported) without waiting for
// the Bot to be woken.
func BotCodeRearmCandidate(rec *store.AgentRunRecord, org, team string, now time.Time) (BotRecoveryOwner, bool) {
	run, err := botDecodeRun(rec)
	if err != nil || run == nil {
		return BotRecoveryOwner{}, false
	}
	orphan := false
	for _, it := range run.Items {
		e := it.External
		if e == nil || e.Type != process.ExternalCode || e.SessionID == "" || it.Status.Closed() {
			continue
		}
		if e.FollowUntil == nil || !e.FollowUntil.After(now) {
			orphan = true
			break
		}
	}
	if !orphan {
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

// BotCodeRearm re-arms the Code Cloud followers of the Bot whose main
// session is mainID. r must carry the owner-scoped recovery context (tenant
// middleware applied); the Bot is re-resolved in scope and must belong to
// the caller.
func BotCodeRearm(r *http.Request, scope store.BotScope, mainID string) CodeRecoverOutcome {
	if codeShuttingDown() || !CodeCloudEnabled() {
		return CodeRecoverSkipped
	}
	st := botStoresFor(r, scope)
	if st == nil {
		return CodeRecoverSkipped
	}
	b, err := st.Bots.GetBySession(r.Context(), mainID)
	if err != nil || b == nil || b.OwnerID != effectiveUserID(r) || b.Status == store.BotStatusDeleted {
		return CodeRecoverSkipped
	}
	botRearmCodeWatchers(context.WithoutCancel(r.Context()), &botTeam{bot: b, stores: st})
	return CodeRecoverRecovered
}

// BotCodeRearmInterval is how often the daemon sweeps for Code Cloud
// requests that no process follows.
func BotCodeRearmInterval() time.Duration { return botCodeRearmEvery }

// botCodeGo runs fn in the background, counted in botCodeWork.
func botCodeGo(fn func()) {
	botCodeWork.Add(1)
	go func() {
		defer botCodeWork.Done()
		fn()
	}()
}

// botCodeMatch matches the external item of a Code Cloud session.
func botCodeMatch(sessionID string) func(process.ExternalRef) bool {
	return func(e process.ExternalRef) bool { return e.Type == process.ExternalCode && e.SessionID == sessionID }
}

// botCodeState updates the state of a tracked Code Cloud request (no chat
// message).
func botCodeState(ctx context.Context, t *botTeam, sessionID string, state process.ExternalCodeState, note string) {
	_, _ = agentteam.Update(ctx, t.runStore(), t.bot.SessionID, func(run *process.Run) (bool, error) {
		return run.SetExternalState(botCodeMatch(sessionID), state, note, time.Now()), nil
	})
}

// botCodeOptions lists where a Bot can send Code Cloud work: a new session
// and the owner's projects, with the processes each offers.
func botCodeOptions(ctx context.Context) map[string]any {
	return botCodeOptionsFor(ctx, nil)
}

// botCodeOptionsFor is botCodeOptions plus the sessions t opened.
func botCodeOptionsFor(ctx context.Context, t *botTeam) map[string]any {
	r := botRequestCtx(ctx, "/internal/bots/code")
	type proc struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	var all []proc
	if infos, err := codePackSourceFor(r).List(ctx); err == nil {
		for _, in := range infos {
			all = append(all, proc{ID: in.ID, Name: in.Name})
		}
	}
	offered := func(c store.CodeProcessConfig) []proc {
		out := []proc{}
		for _, p := range all {
			if c.Offers(p.ID) {
				out = append(out, p)
			}
		}
		return out
	}
	projects := []map[string]any{}
	for _, p := range botCodeProjects(ctx) {
		projects = append(projects, map[string]any{
			"name": p.Name, "repo": p.RepoOwner + "/" + p.RepoName,
			"processes": offered(p.Process), "defaultProcess": codeEffectivePackID(p.Process),
		})
	}
	if all == nil {
		all = []proc{}
	}
	sessions := []map[string]any{}
	if t != nil {
		if run, _, err := t.runStore().Load(ctx, t.bot.SessionID); err == nil {
			sessions = botCodeSessions(run)
		}
	}
	return map[string]any{
		"newSession": map[string]any{"processes": all, "defaultProcess": process.DefaultPackID},
		"projects":   projects,
		"sessions":   sessions,
		"note": "target \"new\" is a fresh Code Cloud session with no repository; a project target works in that project's repository; " +
			"a session you opened (its session or item id, from sessions) continues there: use it to change what Code Cloud built for that request. " +
			"mode \"normal\" is one coding agent; \"factory\" runs the team process (requirements, design, code, review) with approvals the user makes in Code Cloud.",
	}
}

// --- Lead tools ----------------------------------------------------------

// BotHandoffArgs hands a request to another Bot.
type BotHandoffArgs struct {
	Bot           string `json:"bot" jsonschema:"The other Bot's name (or id)."`
	Request       string `json:"request" jsonschema:"What the other Bot should do, with everything it needs to know."`
	ReplyExpected *bool  `json:"reply_expected,omitempty" jsonschema:"Wait for its reply (default true): the request stays on your board until it answers."`
}

// CodeRequestArgs asks Code Cloud for a development change.
type CodeRequestArgs struct {
	Target  string `json:"target,omitempty" jsonschema:"\"new\" for a new session with no repository (the default for a new request); the item id (e.g. TK-1) or session id of a Code Cloud session you opened, to change what it built; or the name of one of the user's projects (only when the user or your memory names it)."`
	Mode    string `json:"mode,omitempty" jsonschema:"\"normal\" (default: one coding agent) or \"factory\" (the team process with requirements and approvals; only when the user or your memory asks for it)."`
	Process string `json:"process,omitempty" jsonschema:"Factory only: the process to run (see code_options; default: the target's default)."`
	Request string `json:"request" jsonschema:"The change to build, as a precise development request."`
	Track   string `json:"track,omitempty" jsonschema:"Optional Factory track."`
	// Project is the former name of target (a project name).
	Project string `json:"project,omitempty" jsonschema:"Deprecated: use target."`
}

// CodeOptionsArgs lists the Code Cloud targets and processes.
type CodeOptionsArgs struct{}

// botBridgeTools are the Lead's bot_handoff and code_request tools.
func botBridgeTools(ctx context.Context, t *botTeam) []tool.Tool {
	// The turn's request context carries the owner's scoped stores; tool
	// calls use it (detached from the turn's cancellation).
	base := context.WithoutCancel(ctx)
	var out []tool.Tool
	add := func(tl tool.Tool, err error) {
		if err != nil {
			slog.Warn("bot bridge tool", "error", err)
			return
		}
		out = append(out, tl)
	}
	add(functiontool.New(functiontool.Config{
		Name: "bot_handoff",
		Description: "Hand a request to another of the user's Bots (by name) when its job fits better. " +
			"It works on it with its own team and replies to you; tell the user whom you gave it to.",
	}, func(_ tool.Context, args BotHandoffArgs) (map[string]any, error) {
		reply := args.ReplyExpected == nil || *args.ReplyExpected
		item, dst, err := botHandoff(base, t, args.Bot, args.Request, reply)
		if err != nil {
			return map[string]any{"ok": false, "refused": true, "reason": err.Error()}, nil
		}
		res := map[string]any{"ok": true, "bot": dst.bot.Name}
		if item != nil {
			res["item"] = item.ID
			res["next"] = "Tell the user you gave this to " + dst.bot.Name + "; its reply arrives as a message."
		}
		return res, nil
	}))
	if botCodeCloudAvailable(ctx) {
		add(functiontool.New(functiontool.Config{
			Name:        "code_options",
			Description: "List where you can send Code Cloud work: a new session, the user's projects with the Factory processes each offers and its default, and the Code Cloud sessions you opened (for follow-ups).",
		}, func(_ tool.Context, _ CodeOptionsArgs) (map[string]any, error) {
			return botCodeOptionsFor(base, t), nil
		}))
		add(functiontool.New(functiontool.Config{
			Name: "code_request",
			Description: "Send development work (code changes, bug fixes, new apps) to Code Cloud. " +
				"target: \"new\" for a new session with no repository (the default for a new request); the item id (e.g. TK-1) or session id of a Code Cloud session you opened, to change what Code Cloud already built there (a follow-up the user asked for); or the name of one of the user's projects only when the user or your memory names it. " +
				"mode: \"normal\" (default, one coding agent) or \"factory\" (the team process with requirements and approvals; only when the user or your memory asks for it); process: the factory process (see code_options). " +
				"You are told when it finishes, needs approval or fails; tell the user with the Code Cloud link.",
		}, func(_ tool.Context, args CodeRequestArgs) (map[string]any, error) {
			target := args.Target
			if strings.TrimSpace(target) == "" {
				target = args.Project
			}
			item, sid, err := botCodeRequest(base, t, botCodeReq{Target: target, Mode: args.Mode, Process: args.Process, Request: args.Request, Track: args.Track})
			if err != nil {
				return map[string]any{"ok": false, "refused": true, "reason": err.Error()}, nil
			}
			link := botCodeLink(sid)
			return map[string]any{"ok": true, "item": item.ID, "codeSession": sid, "link": link,
				"next": "Tell the user Code Cloud is on it with [Open in Code Cloud](" + link + "); you are told when it finishes, needs approval or fails."}, nil
		}))
	}
	return out
}

// botBridgeHooks wires the scripted bot_handoff / code_request steps.
func botBridgeHooks(env *codeProcessEnv, t *botTeam) {
	env.handoff = func(ctx context.Context, bot, request string) error {
		_, _, err := botHandoff(ctx, t, bot, request, true)
		return err
	}
	env.codeRequest = func(ctx context.Context, s codeScriptStep) error {
		target := s.Target
		if strings.TrimSpace(target) == "" {
			target = s.Project
		}
		_, _, err := botCodeRequest(ctx, t, botCodeReq{Target: target, Mode: s.Mode, Process: s.Process, Request: s.Text})
		return err
	}
}
