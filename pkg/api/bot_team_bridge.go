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
	var created *process.Item
	_, err := agentteam.Update(ctx, t.runStore(), t.bot.SessionID, func(run *process.Run) (bool, error) {
		created = nil
		if !run.Status.Open() {
			return false, agentteam.ErrNoOpenRun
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

// botDeliver posts the delivery as the Employee's final message and tells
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
	var files []string
	seen := map[string]bool{}
	for _, it := range run.Items {
		for _, d := range it.Docs {
			if !seen[d] {
				seen[d] = true
				files = append(files, run.Pack.ArtifactsDir()+"/"+d)
			}
		}
	}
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

// botNotifyRoutinesAtRest notifies pending routines with the Employee's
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
		text := "**Code Cloud** " + status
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

// botOpenCodeSession creates a project session (as POST
// /api/code/projects/{id}/sessions does) and starts its computer.
var botOpenCodeSession func(r *http.Request, p *store.CodeProject, title string) (string, error)

func init() { botOpenCodeSession = botOpenCodeSessionDefault }

func botOpenCodeSessionDefault(r *http.Request, p *store.CodeProject, title string) (string, error) {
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

// botStartCodeRun waits for the session's computer and starts a Factory
// run in it (as POST /api/code/sessions/{id}/process does), with the Bot as
// requester.
var botStartCodeRun func(ctx context.Context, sessionID, request, track string, scripted bool, requester process.ExternalRef) error

func init() { botStartCodeRun = botStartCodeRunDefault }

func botStartCodeRunDefault(ctx context.Context, sessionID, request, track string, scripted bool, requester process.ExternalRef) error {
	deadline := time.Now().Add(3 * codeProvisionTimeout)
	for {
		v, running, ok := codeStartup.get(sessionID)
		if ok && !running {
			if v.Error != "" {
				return fmt.Errorf("the Code Cloud session did not start: %s", v.Error)
			}
			break
		}
		if !ok {
			break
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
	body, _ := json.Marshal(codeProcessStartRequest{Request: request, Track: track, Scripted: scripted})
	req, err := http.NewRequestWithContext(withCodeRunRequester(ctx, requester), http.MethodPost, "/api/code/sessions/"+sessionID+"/process", bytes.NewReader(body))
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

// botCodeRequest opens a Code Cloud session on the project and starts a
// Factory run for request in the background, tracked on t's board.
func botCodeRequest(ctx context.Context, t *botTeam, project, request, track string) (*process.Item, string, error) {
	request = strings.TrimSpace(request)
	if request == "" {
		return nil, "", errors.New("the request is empty")
	}
	if len(request) > codeProcessRequestMax {
		return nil, "", fmt.Errorf("the request is longer than %d bytes", codeProcessRequestMax)
	}
	if !CodeCloudEnabled() {
		return nil, "", errors.New("Code Cloud is not enabled")
	}
	p, err := botFindProject(ctx, project)
	if err != nil {
		return nil, "", err
	}
	r := botRequestCtx(ctx, "/internal/bots/code")
	if missing := botCodeMissingSecrets(r, p); len(missing) > 0 {
		return nil, "", fmt.Errorf("the project needs secrets you have not provided: %s (add them in Project settings)", strings.Join(missing, ", "))
	}
	run, _, err := t.runStore().Load(ctx, t.bot.SessionID)
	if err != nil {
		return nil, "", err
	}
	sid, err := botOpenCodeSession(r, p, botClip(request, 80))
	if err != nil {
		return nil, "", fmt.Errorf("open a Code Cloud session: %w", err)
	}
	item, err := botTrackExternal(ctx, t, "Code Cloud · "+p.Name+": "+request,
		process.ExternalRef{Type: process.ExternalCode, SessionID: sid, ProjectID: p.ID, Name: p.Name})
	if err != nil {
		return nil, "", err
	}
	scripted := run != nil && run.Scripted
	requester := process.ExternalRef{Type: process.ExternalBot, BotID: t.bot.ID, Scope: string(t.stores.Scope), Name: t.bot.Name}
	bctx := context.WithoutCancel(ctx)
	go func() {
		if err := botStartCodeRun(bctx, sid, request, track, scripted, requester); err != nil {
			slog.Warn("code request: start run", "bot", t.bot.ID, "session", sid, "error", err)
			msg := "**Code Cloud** could not start the run: " + err.Error()
			_ = botInputWith(botRequestCtx(bctx, "/internal/bots/code"), t, msg, func(r *process.Run) bool {
				_ = r.CancelItems([]string{item.ID}, "the Code Cloud run did not start: "+err.Error(), time.Now())
				return true
			})
		}
	}()
	return item, sid, nil
}

// --- Employee tools ----------------------------------------------------------

// BotHandoffArgs hands a request to another Bot.
type BotHandoffArgs struct {
	Bot           string `json:"bot" jsonschema:"The other Bot's name (or id)."`
	Request       string `json:"request" jsonschema:"What the other Bot should do, with everything it needs to know."`
	ReplyExpected *bool  `json:"reply_expected,omitempty" jsonschema:"Wait for its reply (default true): the request stays on your board until it answers."`
}

// CodeRequestArgs asks Code Cloud for a development change.
type CodeRequestArgs struct {
	Project string `json:"project" jsonschema:"The Code Cloud project (its name)."`
	Request string `json:"request" jsonschema:"The change to build, as a precise development request."`
	Track   string `json:"track,omitempty" jsonschema:"Optional Factory track."`
}

// botBridgeTools are the Employee's bot_handoff and code_request tools.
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
	if projects := botCodeProjects(ctx); len(projects) > 0 {
		var names []string
		for _, p := range projects {
			names = append(names, p.Name)
		}
		add(functiontool.New(functiontool.Config{
			Name: "code_request",
			Description: "Ask Code Cloud to build a change in one of the user's projects (" + strings.Join(names, ", ") + "): " +
				"it opens a session and starts a Factory run (requirements, design, code, review, pull request). " +
				"Use it for bugs you investigated or features worth building; you get the pull request back as a message.",
		}, func(_ tool.Context, args CodeRequestArgs) (map[string]any, error) {
			item, sid, err := botCodeRequest(base, t, args.Project, args.Request, args.Track)
			if err != nil {
				return map[string]any{"ok": false, "refused": true, "reason": err.Error()}, nil
			}
			return map[string]any{"ok": true, "item": item.ID, "codeSession": sid,
				"next": "Tell the user Code Cloud is on it; the pull request arrives as a message."}, nil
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
	env.codeRequest = func(ctx context.Context, project, request string) error {
		_, _, err := botCodeRequest(ctx, t, project, request, "")
		return err
	}
}
