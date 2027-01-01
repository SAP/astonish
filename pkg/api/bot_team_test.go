package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"google.golang.org/adk/session"

	"github.com/SAP/astonish/pkg/agentteam"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/process"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/scheduler"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"github.com/SAP/astonish/pkg/tools"
)

// botFixture is a SQLite platform store with one org, team "general", a
// member user and a second user, and request contexts for both scopes.
type botFixture struct {
	t        *testing.T
	ctx      context.Context
	svc      *store.Services
	db       *entstore.Store
	org      store.OrgDataStore
	user     string
	other    string
	personal *store.AgentTeamStores
	team     *store.AgentTeamStores
	sched    store.SchedulerStore
}

func newBotFixture(t *testing.T) *botFixture {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	svc, db, err := entstore.NewPlatformServices(ctx, entstore.Config{DSN: "file:" + filepath.Join(dir, "platform.db"), DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	orgID := uuid.NewString()
	if err := db.Organizations().Create(ctx, &store.Organization{ID: orgID, Name: "Bots", Slug: "bots", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err := db.ProvisionOrg(ctx, orgID, "bots"); err != nil {
		t.Fatal(err)
	}
	orgStore, err := db.ForOrg("bots")
	if err != nil {
		t.Fatal(err)
	}
	if err := orgStore.ProvisionTeam(ctx, "general"); err != nil {
		t.Fatal(err)
	}
	team := &store.Team{ID: uuid.NewString(), Name: "General", Slug: "general", SchemaName: "team_general"}
	if err := orgStore.Teams().CreateTeam(ctx, team); err != nil {
		t.Fatal(err)
	}
	f := &botFixture{t: t, ctx: ctx, svc: svc, db: db, org: orgStore, user: uuid.NewString(), other: uuid.NewString()}
	for _, u := range []string{f.user, f.other} {
		if err := orgStore.Teams().AddMember(ctx, &store.TeamMembership{TeamID: team.ID, UserID: u, Role: "member"}); err != nil {
			t.Fatal(err)
		}
	}
	f.personal = store.AgentTeamStoresFor(orgStore.ForUser(f.user), store.BotScopePersonal)
	f.team = store.AgentTeamStoresFor(orgStore.ForTeam("general"), store.BotScopeTeam)
	f.sched = newTestSchedulerStore(t)
	return f
}

// request is an authenticated request of user with the scoped services.
func (f *botFixture) request(user string) *http.Request {
	ps := f.org.ForUser(user)
	ts := f.org.ForTeam("general")
	svc := *f.svc
	svc.PersonalSessions = ps.Sessions()
	svc.Sessions = ts.Sessions()
	if at := store.AgentTeamStoresFor(ps, store.BotScopePersonal); at != nil {
		svc.PersonalBots, svc.PersonalAgentRuns, svc.PersonalAgentPacks = at.Bots, at.Runs, at.Packs
	}
	if at := store.AgentTeamStoresFor(ts, store.BotScopeTeam); at != nil {
		svc.Bots, svc.AgentRuns, svc.AgentPacks = at.Bots, at.Runs, at.Packs
	}
	svc.PersonalScheduler, svc.Scheduler = f.sched, f.sched
	ctx := store.WithServices(context.Background(), &svc)
	ctx = store.WithTenantContext(ctx, &store.TenantContext{OrgSlug: "bots", TeamSlug: "general", UserID: user})
	ctx = WithPlatformUser(ctx, &PlatformUser{ID: user, OrgSlug: "bots", TeamSlug: "general", Role: "member"})
	return httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx)
}

// newBot stores a Bot with its session, pack and run (no container).
func (f *botFixture) newBot(scope store.BotScope, name string, scripted bool, script json.RawMessage) *botTeam {
	f.t.Helper()
	r := f.request(f.user)
	st := botStoresFor(r, scope)
	b, err := st.Bots.Create(f.ctx, &store.BotRecord{OwnerID: f.user, Name: name, PackID: botPackID})
	if err != nil {
		f.t.Fatal(err)
	}
	sid := "bot-" + b.ID[:8]
	b, err = st.Bots.Update(f.ctx, b.ID, time.Time{}, func(x *store.BotRecord) { x.SessionID = sid })
	if err != nil {
		f.t.Fatal(err)
	}
	t := &botTeam{bot: b, stores: st}
	pack, _ := process.Builtin(botPackID)
	if err := botInitTeam(f.ctx, t, pack, "Find me cheap flights to Lisbon", botRunOwner(r), scripted, script); err != nil {
		f.t.Fatal(err)
	}
	return t
}

func (f *botFixture) run(t *botTeam) *process.Run {
	f.t.Helper()
	run, _, err := t.runStore().Load(f.ctx, t.bot.SessionID)
	if err != nil || run == nil {
		f.t.Fatalf("load run: %v", err)
	}
	return run
}

// botTestEnv is a codeProcessEnv over the Bot's run store with in-memory
// workspace and transcripts (no model, no container).
type botTestEnv struct {
	env      *codeProcessEnv
	mu       sync.Mutex
	messages map[string][]string
	files    map[string]string
	onTurn   func(spec codeTurnSpec) codeTurnResult
}

func newBotTestEnv(t *botTeam) *botTestEnv {
	e := &botTestEnv{messages: map[string][]string{}, files: map[string]string{}}
	env := &codeProcessEnv{sessionID: t.bot.SessionID, rs: t.runStore(), prompts: botPrompts{bot: t.bot}, appName: BotAppName, log: "bot team", orchWhileWorking: true, sessionPerWork: true}
	env.read = func(_ context.Context, rel string) (string, bool) {
		e.mu.Lock()
		defer e.mu.Unlock()
		v, ok := e.files[rel]
		return v, ok
	}
	env.write = func(_ context.Context, rel, content string) error {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.files[rel] = content
		return nil
	}
	env.appendLine = func(_ context.Context, rel, line string) error {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.files[rel] += line + "\n"
		return nil
	}
	env.turn = func(spec codeTurnSpec) codeTurnResult {
		e.mu.Lock()
		cb := e.onTurn
		e.mu.Unlock()
		if cb != nil {
			return cb(spec)
		}
		return codeTurnResult{}
	}
	env.roleSession = func(role *process.RoleSpec, work, existing string) (string, error) {
		if existing != "" {
			return existing, nil
		}
		if work != "" {
			return t.bot.SessionID + "-" + string(role.ID) + "-" + work, nil
		}
		return t.bot.SessionID + "-" + string(role.ID), nil
	}
	env.persist = func(_ context.Context, sid, role, text string) {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.messages[sid] = append(e.messages[sid], role+": "+text)
	}
	env.deliver = func(ctx context.Context, run *process.Run) (string, error) {
		botDeliverMessage(ctx, env, run)
		return "", nil
	}
	env.propose = func(ctx context.Context, spec process.RoleSpec) error {
		_, err := botProposeRole(ctx, t, spec)
		return err
	}
	e.env = env
	return e
}

func (e *botTestEnv) transcript(sid string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return strings.Join(e.messages[sid], "\n")
}

func botFastTimers(t *testing.T) {
	t.Helper()
	oldDelay, oldPoll := codeScriptedStageDelay, codeProcessInterruptPoll
	codeScriptedStageDelay, codeProcessInterruptPoll = 0, 10*time.Millisecond
	t.Cleanup(func() { codeScriptedStageDelay, codeProcessInterruptPoll = oldDelay, oldPoll })
}

var researcherScript = json.RawMessage(`[
  {"op":"reply","text":"Hi! I will look for flights. I suggest adding a Researcher to the team."},
  {"op":"propose_role","roleSpec":{"id":"researcher","name":"Researcher","description":"Researches the web.","instructions":"Research carefully.","toolGroups":["browser","web","files"]}},
  {"op":"wait"},
  {"op":"create","label":"t","kind":"TASK","title":"Find flights","owner":"researcher"},
  {"op":"assign","role":"researcher","items":["t"],"text":"Find cheap flights to Lisbon.","delay":"300ms","report":{"status":"done","summary":"Three options under 200 EUR.","artifacts":[{"name":"flights.md"}]}},
  {"op":"wait"},
  {"op":"deliver","text":"Here are three flights under 200 EUR."}
]`)

func TestBotTeamCreateQueuesOrchestrator(t *testing.T) {
	f := newBotFixture(t)
	bt := f.newBot(store.BotScopePersonal, "Travel", false, nil)
	run := f.run(bt)
	if run.Status != process.RunRunning || !run.OrchPending || run.PackID != botPackID || run.Owner == nil || run.Owner.UserID != f.user {
		t.Fatalf("run %+v", run)
	}
	if data, err := bt.stores.Packs.GetPack(f.ctx, botPackScope(bt.bot.ID), botPackID); err != nil || len(data) == 0 {
		t.Fatalf("pack not stored: %v", err)
	}
	msg := botPrompts{bot: bt.bot}.OrchestratorMessage(run)
	if !strings.Contains(msg, "Find me cheap flights to Lisbon") || !strings.Contains(msg, "team_propose_role") {
		t.Fatalf("first Lead message %q", msg)
	}
	got := botTeamForSession(f.request(f.user).Context(), bt.bot.SessionID)
	if got == nil || got.bot.ID != bt.bot.ID {
		t.Fatal("the Bot does not resolve from its session")
	}
}

func TestBotTeamProposeRoleApproval(t *testing.T) {
	botFastTimers(t)
	f := newBotFixture(t)
	bt := f.newBot(store.BotScopePersonal, "Travel", true, researcherScript)
	e := newBotTestEnv(bt)
	ctx := f.request(f.user).Context()
	e.env.drive(ctx)
	run := f.run(bt)
	p := run.PendingProposal()
	if p == nil || p.Role.ID != "researcher" || run.Pack.Role("researcher") != nil {
		t.Fatalf("proposal %+v roles %+v", p, run.Pack.Roles)
	}
	if !strings.Contains(e.transcript(bt.bot.SessionID), "I suggest adding a Researcher") {
		t.Fatalf("Lead reply missing: %s", e.transcript(bt.bot.SessionID))
	}
	// The user approves the card; the next message wakes the Lead.
	if _, err := botDecideProposal(ctx, bt, p.ID, true); err != nil {
		t.Fatal(err)
	}
	run = f.run(bt)
	if run.Pack.Role("researcher") == nil || run.Roles["researcher"] == nil {
		t.Fatal("the run did not adopt the approved role")
	}
	stored, _ := botPack(ctx, bt)
	if stored.Role("researcher") == nil || len(stored.Role("researcher").ToolGroups) != 3 {
		t.Fatal("the Bot's pack does not hold the approved role")
	}
	if _, err := botDecideProposal(ctx, bt, p.ID, true); err == nil {
		t.Fatal("a decided proposal was decided again")
	}
	_, _ = agentteam.Update(ctx, bt.runStore(), bt.bot.SessionID, func(r *process.Run) (bool, error) { return true, r.Input("Approve") })
	e.env.drive(ctx)
	run = f.run(bt)
	if run.Status != process.RunDelivered {
		t.Fatalf("status %s err %q", run.Status, run.Error)
	}
	// A scripted task without a work runs in the default work's session.
	if run.Roles["researcher"].SessionFor(codeScriptDefaultWork) == "" || run.Roles["researcher"].Turns == 0 {
		t.Fatalf("researcher state %+v", run.Roles["researcher"])
	}
	final := e.transcript(bt.bot.SessionID)
	if !strings.Contains(final, "Here are three flights under 200 EUR.") || !strings.Contains(final, "outputs/flights.md") {
		t.Fatalf("delivery message missing: %s", final)
	}
}

func TestBotTeamUserMessageWhileRoleRunning(t *testing.T) {
	botFastTimers(t)
	f := newBotFixture(t)
	script := json.RawMessage(`[
	  {"op":"create","label":"t","kind":"TASK","title":"Research","owner":"generalist"},
	  {"op":"assign","role":"generalist","items":["t"],"text":"Research it.","delay":"1500ms","report":{"status":"done","summary":"Found it."}},
	  {"op":"wait"},
	  {"op":"deliver","text":"Found it."}
	]`)
	bt := f.newBot(store.BotScopePersonal, "Helper", true, script)
	e := newBotTestEnv(bt)
	ctx := f.request(f.user).Context()
	done := make(chan struct{})
	go func() { e.env.drive(ctx); close(done) }()
	// Wait until the role works, then write to the Lead.
	deadline := time.Now().Add(5 * time.Second)
	for {
		run := f.run(bt)
		if len(run.Handoffs) > 0 && run.Handoffs[0].Status == process.HandoffRunning {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the role never started")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := agentteam.Update(ctx, bt.runStore(), bt.bot.SessionID, func(r *process.Run) (bool, error) { return true, r.Input("how is it going?") }); err != nil {
		t.Fatal(err)
	}
	answered := false
	for time.Now().Before(deadline) {
		run := f.run(bt)
		if strings.Contains(e.transcript(bt.bot.SessionID), "The team is still working") && run.Handoffs[0].Status == process.HandoffRunning {
			answered = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	<-done
	if !answered {
		t.Fatalf("the Lead did not answer while the role worked: %s", e.transcript(bt.bot.SessionID))
	}
	if run := f.run(bt); run.Status != process.RunDelivered {
		t.Fatalf("status %s", run.Status)
	}
}

func TestBotTeamRoleToolGroupsFiltered(t *testing.T) {
	ctx := withCodeTurnRole(context.Background(), codeTurnRole{Main: "m", Role: "researcher", ToolGroups: []string{"browser", "web"}})
	r := httptest.NewRequest(http.MethodPost, "/", nil).WithContext(ctx)
	if got := agentTurnToolGroups(r, true); strings.Join(got, ",") != "browser,web" {
		t.Fatalf("groups %v", got)
	}
	if got := agentTurnToolGroups(r, false); got != nil {
		t.Fatalf("Code Cloud role turns must stay unrestricted: %v", got)
	}
	r0 := httptest.NewRequest(http.MethodPost, "/", nil).WithContext(withCodeTurnRole(context.Background(), codeTurnRole{Main: "m", Role: "x"}))
	// No tool_groups: no engine default limit, the role gets the Bot's
	// whole catalog. Limits are the Bot's choice.
	if got := agentTurnToolGroups(r0, true); got != nil {
		t.Fatalf("a role without tool_groups must not be restricted: %v", got)
	}
	if f, ok := reflect.TypeOf(BotRoleArgs{}).FieldByName("ToolGroups"); !ok || !strings.Contains(f.Tag.Get("jsonschema"), "Leave empty for all tools") {
		t.Fatalf("team_propose_role tool_groups schema must say empty means all tools: %q", f.Tag.Get("jsonschema"))
	}
	if got := agentTurnToolGroups(httptest.NewRequest(http.MethodPost, "/", nil), true); got != nil {
		t.Fatalf("the Lead's own turn must not be restricted: %v", got)
	}
	// The spec builder rejects unknown groups.
	if _, err := (BotRoleArgs{ID: "x1", Name: "X", Instructions: "i", ToolGroups: []string{"warp"}}).spec(); err == nil {
		t.Fatal("unknown tool group accepted")
	}
	// Role turns carry the role's groups into the chat request marker.
	spec := codeTurnSpec{SessionID: "r", MainSessionID: "m", Role: "researcher", ToolGroups: []string{"web"}, AppName: BotAppName}
	if req := codeTurnRequest(spec); req.AppName != BotAppName {
		t.Fatalf("role turn app %q", req.AppName)
	}
}

func TestBotTeamRecoverAfterCrash(t *testing.T) {
	botFastTimers(t)
	f := newBotFixture(t)
	script := json.RawMessage(`[
	  {"op":"create","label":"t","kind":"TASK","title":"Research","owner":"generalist"},
	  {"op":"assign","role":"generalist","items":["t"],"text":"Research it.","report":{"status":"done","summary":"Found it."}},
	  {"op":"wait"},
	  {"op":"deliver","text":"Found it."}
	]`)
	bt := f.newBot(store.BotScopePersonal, "Helper", true, script)
	ctx := f.request(f.user).Context()
	// A driver that died mid-handoff: the handoff is running and the lease
	// expired.
	if _, err := agentteam.CreateItems(ctx, bt.runStore(), bt.bot.SessionID, []agentteam.ItemArg{{Kind: "TASK", Title: "x", Owner: "generalist"}}); err != nil {
		t.Fatal(err)
	}
	_, _ = agentteam.Update(ctx, bt.runStore(), bt.bot.SessionID, func(r *process.Run) (bool, error) {
		r.OrchPending = false
		r.ScriptPos = 3
		r.ScriptLabels = map[string]string{"t": "TK-1"}
		if _, err := r.Assign("generalist", []string{"TK-1"}, "go", time.Now()); err != nil {
			return false, err
		}
		r.ScriptLabels["handoff:H-1"] = "1"
		return true, r.StartHandoff("H-1", time.Now())
	})
	if err := bt.stores.Runs.AcquireLease(ctx, bt.bot.SessionID, "dead-pod", time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	rec, _ := bt.stores.Runs.Get(ctx, bt.bot.SessionID)
	owner, ok := BotTeamRecoverCandidate(rec, "bots", "general", time.Now())
	if !ok || owner.UserID != f.user {
		t.Fatalf("candidate %+v %v", owner, ok)
	}
	report, err := agentteam.ApplyRecover(ctx, bt.runStore(), bt.bot.SessionID)
	if err != nil || len(report.Restarted) != 1 {
		t.Fatalf("recover %+v %v", report, err)
	}
	e := newBotTestEnv(bt)
	e.env.drive(ctx)
	run := f.run(bt)
	if run.Status != process.RunDelivered || run.Handoffs[0].Attempt < 2 || run.RecoveredAt == nil {
		t.Fatalf("status %s handoff %+v", run.Status, run.Handoffs[0])
	}
	if !strings.Contains(e.transcript(bt.bot.SessionID+"-generalist"), "interrupted by a server restart") {
		t.Fatalf("restart note missing: %s", e.transcript(bt.bot.SessionID+"-generalist"))
	}
}

func TestBotTeamRoleSessionForbidden(t *testing.T) {
	f := newBotFixture(t)
	bt := f.newBot(store.BotScopePersonal, "Travel", false, nil)
	r := f.request(f.user)
	svc := store.FromRequest(r)
	main, err := svc.PersonalSessions.Create(r.Context(), &session.CreateRequest{AppName: BotAppName, UserID: f.user})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = bt.stores.Bots.Update(f.ctx, bt.bot.ID, time.Time{}, func(b *store.BotRecord) { b.SessionID = main.Session.ID() })
	bt.bot.SessionID = main.Session.ID()
	role, err := botEnsureRoleSession(r, bt, &process.RoleSpec{ID: "researcher", Name: "Researcher"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if m, ok := botRoleMain(r, role); !ok || m != bt.bot.SessionID {
		t.Fatalf("role session not recognized: %q %v", m, ok)
	}
	if _, ok := botRoleMain(r, bt.bot.SessionID); ok {
		t.Fatal("the main session read as a role session")
	}
	metas, _ := svc.PersonalSessions.ListSessionMetas(r.Context(), BotAppName, f.user)
	for _, m := range metas {
		if m.ID == role {
			t.Fatal("the role session is listed")
		}
	}
	if errBotRoleSessionForbidden != "This is an agent's session; talk to the Lead" {
		t.Fatal("403 text changed")
	}
}

func TestBotTeamScopeIsolation(t *testing.T) {
	f := newBotFixture(t)
	mine := f.newBot(store.BotScopePersonal, "Mine", false, nil)
	teamBot := f.newBot(store.BotScopeTeam, "Team bot", false, nil)
	// The other user resolves neither Bot.
	other := f.request(f.other)
	if _, err := botResolve(other, mine.bot.ID); !errors.Is(err, store.ErrBotNotFound) {
		t.Fatalf("foreign personal Bot resolved: %v", err)
	}
	if _, err := botResolve(other, teamBot.bot.ID); !errors.Is(err, store.ErrBotNotFound) {
		t.Fatalf("someone else's team Bot resolved: %v", err)
	}
	if botTeamForSession(other.Context(), mine.bot.SessionID) != nil || botTeamForSession(other.Context(), teamBot.bot.SessionID) != nil {
		t.Fatal("a Bot resolved from another user's session lookup")
	}
	// Without a user identity nothing resolves.
	if botTeamForSession(context.Background(), mine.bot.SessionID) != nil {
		t.Fatal("a Bot resolved without a user")
	}
	// The owner resolves each in its own scope only.
	r := f.request(f.user)
	if got, err := botResolve(r, mine.bot.ID); err != nil || got.stores.Scope != store.BotScopePersonal {
		t.Fatalf("personal %v %v", got, err)
	}
	if got, err := botResolve(r, teamBot.bot.ID); err != nil || got.stores.Scope != store.BotScopeTeam {
		t.Fatalf("team %v %v", got, err)
	}
	if run, _ := f.personal.Runs.Get(f.ctx, teamBot.bot.SessionID); run != nil {
		t.Fatal("the team Bot's run is in the personal store")
	}
	// Listing shows only the caller's Bots.
	w := httptest.NewRecorder()
	BotListHandler(w, other)
	var list []BotView
	_ = json.Unmarshal(w.Body.Bytes(), &list)
	if len(list) != 0 {
		t.Fatalf("other user lists %d Bots", len(list))
	}
}

func TestBotRoutineWakesOrchestrator(t *testing.T) {
	f := newBotFixture(t)
	bt := f.newBot(store.BotScopePersonal, "Scout", false, nil)
	r := f.request(f.user)
	oldDrive := botDrive
	var driven []string
	var mu sync.Mutex
	botDrive = func(_ codeTurnContext, sid string) { mu.Lock(); driven = append(driven, sid); mu.Unlock() }
	t.Cleanup(func() { botDrive = oldDrive })
	// The first request is done: the run waits for the user.
	_, _ = agentteam.Update(f.ctx, bt.runStore(), bt.bot.SessionID, func(run *process.Run) (bool, error) {
		run.OrchPending = false
		return true, run.WaitUser()
	})
	j, err := botCreateRoutine(r.Context(), bt, "Weekly scan", "0 9 * * 1", "Europe/Berlin", "Scan competitors and report new features.")
	if err != nil {
		t.Fatal(err)
	}
	if j.Mode != string(scheduler.ModeBotRoutine) || j.Payload.BotID != bt.bot.ID || j.NextRun == nil {
		t.Fatalf("job %+v", j)
	}
	if w := botWhenText(j.Schedule.Cron, j.Schedule.Timezone); w != "Every Monday at 09:00 (Europe/Berlin)" {
		t.Fatalf("when %q", w)
	}
	job := storeJobToSchedulerJob(j)
	out, err := BotRoutineRun(r.Context(), job)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(out, "Scout") {
		t.Fatalf("result %q", out)
	}
	run := f.run(bt)
	if run.Status != process.RunRunning || len(run.Inbox) != 1 || !strings.Contains(run.Inbox[0], "**Routine** Weekly scan: Scan competitors") {
		t.Fatalf("run %s inbox %v", run.Status, run.Inbox)
	}
	// botStartDriver starts the driver in a goroutine.
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(driven) > 0 }, "the bot driver to start")
	mu.Lock()
	if len(driven) != 1 || driven[0] != bt.bot.SessionID {
		t.Fatalf("driver starts %v", driven)
	}
	mu.Unlock()
	views := []BotRoutineView{}
	for _, jj := range botRoutineJobs(r.Context(), bt) {
		views = append(views, botRoutineView(jj, run))
	}
	if len(views) != 1 || len(views[0].History) != 1 || views[0].History[0].Status != "succeeded" {
		t.Fatalf("history %+v", views)
	}
	// Another user's routine payload cannot reach the Bot.
	job.OwnerID = f.other
	if _, err := BotRoutineRun(r.Context(), job); err == nil {
		t.Fatal("a routine of another owner reached the Bot")
	}
	// A routine without a recorded owner fails closed.
	job.OwnerID = ""
	if _, err := BotRoutineRun(r.Context(), job); err == nil {
		t.Fatal("a routine without an owner reached the Bot")
	}
	if _, err := botSetRoutinePaused(r.Context(), bt, views[0].ID, true); err != nil {
		t.Fatal(err)
	}
	if botFindRoutine(r.Context(), bt, views[0].ID).Enabled {
		t.Fatal("routine not paused")
	}
}

func TestCodeSessionUnchangedBySharedHelper(t *testing.T) {
	// The shared workspace helper writes exactly the scripts Code Cloud
	// used before it was shared.
	var scripts []string
	backend := &scriptRecorder{fn: func(s string) { scripts = append(scripts, s) }}
	env := &codeProcessEnv{}
	agentWorkspaceIO(env, backend, "/root/workspace", "s1")
	_ = env.write(context.Background(), "docs/a/requirements.md", "hi")
	_ = env.appendLine(context.Background(), "SCRIPTED.md", "line")
	_, _ = env.read(context.Background(), "docs/a/requirements.md")
	want := []string{
		"mkdir -p '/root/workspace/docs/a' && printf '%s' 'hi' > '/root/workspace/docs/a/requirements.md'",
		"printf '%s\\n' 'line' >> '/root/workspace/SCRIPTED.md'",
		`f='/root/workspace/docs/a/requirements.md'; [ -f "$f" ] || exit 3; head -c 65536 "$f"`,
	}
	if strings.Join(scripts, "\n") != strings.Join(want, "\n") {
		t.Fatalf("scripts\n%s\nwant\n%s", strings.Join(scripts, "\n"), strings.Join(want, "\n"))
	}
	// Code envs keep their store and app namespace.
	ps := newMemCodeProjects()
	code := &codeProcessEnv{ps: ps, sessionID: "s1"}
	if _, ok := code.store().(codeRunStore); !ok || code.app() != codeTurnAppName || code.orchWhileWorking {
		t.Fatal("a Code env changed by the Bot adapter fields")
	}
	if team := code.team(); team.Config.OrchWhileWorking || team.Log != "code process" {
		t.Fatalf("code team %+v", team.Config)
	}
}

// scriptRecorder is a sandbox backend that records exec scripts.
type scriptRecorder struct {
	sandbox.Backend
	fn func(string)
}

func (b *scriptRecorder) Exec(_ context.Context, _ string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
	b.fn(spec.Command[len(spec.Command)-1])
	return &sandbox.ExecResult{}, nil
}

func TestBotSystemContextNamesSearchTool(t *testing.T) {
	ctx := BotSystemContext("/root", "perplexity_web_search")
	for _, want := range []string{"`perplexity_web_search` first", "web_fetch only for URLs you already know", "search_tools(\"*\")", "describe_tools", "execute_tool", "bash -lc", "python3 -m venv", "view_image", "OCR only", "/root/skills/<name>/", "memory_save writes the Bot's own MEMORY.md"} {
		if !strings.Contains(ctx, want) {
			t.Errorf("bot context missing %q:\n%s", want, ctx)
		}
	}
	if strings.Contains(BotSystemContext("/root", ""), "`perplexity_web_search`") {
		t.Error("no search tool configured: none must be named")
	}
	cfg := &config.AppConfig{}
	cfg.General.WebSearchTool = "perplexity:sonar"
	if got := botSearchToolName(cfg); got != "perplexity_web_search" {
		t.Errorf("perplexity search name = %q", got)
	}
	cfg.General.WebSearchTool = "tavily:tavily-search"
	if got := botSearchToolName(cfg); got != "tavily_search" {
		t.Errorf("tavily search name = %q", got)
	}
	if got := botSearchToolName(nil); got != "" {
		t.Errorf("nil config = %q", got)
	}
}

func TestBotOrchestratorMessageShowsUnmetAndFiles(t *testing.T) {
	p, err := process.Builtin("assistant")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	run := process.NewRun(p, "run-1", "make the video package", "bot", nil, "outputs", now)
	it, err := run.CreateItem("TASK", "Video package", "", "generalist", "", now)
	if err != nil {
		t.Fatal(err)
	}
	h, rerr := run.Assign("generalist", []string{it.ID}, "do it", now)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if err := run.StartHandoff(h.ID, now); err != nil {
		t.Fatal(err)
	}
	rep := process.Report{Status: process.ReportDone, Summary: "Package written.",
		Artifacts: []process.ArtifactRef{{Name: "gpt-ada/GPT-Ada.script.json"}},
		Unmet:     []string{"Hyperframes share 61% > 40%"}}
	attempt := run.Handoff(h.ID).Attempt
	if err := run.SubmitReport(h.ID, attempt, rep); err != nil {
		t.Fatal(err)
	}
	if _, err := run.FinishHandoff(h.ID, attempt, "", now); err != nil {
		t.Fatal(err)
	}
	msg := botPrompts{bot: &store.BotRecord{Name: "Mike"}}.OrchestratorMessage(run)
	for _, want := range []string{"unmet: Hyperframes share 61% > 40%", "file: outputs/gpt-ada/GPT-Ada.script.json"} {
		if !strings.Contains(msg, want) {
			t.Errorf("team update missing %q:\n%s", want, msg)
		}
	}
}

func TestBotProposeRoleHintMatchesAskUserSchema(t *testing.T) {
	src, err := os.ReadFile("bot_team_tools.go")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	i := strings.Index(s, "ask_user{")
	if i < 0 {
		t.Fatal("team_propose_role hint must show the exact ask_user call")
	}
	end := strings.Index(s[i:], "`")
	var call struct {
		Kind    string `json:"kind"`
		Prompt  string `json:"prompt"`
		Options []struct {
			ID    string `json:"id"`
			Label string `json:"label"`
		} `json:"options"`
	}
	if err := json.Unmarshal([]byte(s[i+len("ask_user"):i+end]), &call); err != nil {
		t.Fatalf("hint is not valid ask_user JSON: %v", err)
	}
	if call.Kind != "select" || call.Prompt == "" || len(call.Options) != 3 || call.Options[0].ID != "approve" || call.Options[0].Label != "Approve" {
		t.Fatalf("hint does not match the ask_user schema: %+v", call)
	}
}

// The GPT-Ada delivery: the role listed working docs as bare names and every
// file as an artifact, and the Lead's summary already linked one file.
// The delivery must add each remaining artifact once, at its real path, and
// never a bare-name doc or a file the summary already linked.
func TestBotDeliveredFilesOnlyUnlinkedArtifacts(t *testing.T) {
	p, err := process.Builtin("assistant")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	run := process.NewRun(p, "run-1", "video", "bot", nil, "outputs", now)
	it, _ := run.CreateItem("TASK", "Stage 1", "", "generalist", "", now)
	h, _ := run.Assign("generalist", []string{it.ID}, "do it", now)
	_ = run.StartHandoff(h.ID, now)
	attempt := run.Handoff(h.ID).Attempt
	if err := run.SubmitReport(h.ID, attempt, process.Report{Status: process.ReportDone, Summary: "ok",
		Docs:      []string{"gpt-ada.claim-ledger.md", "gpt-ada.research-notes.md"},
		Artifacts: []process.ArtifactRef{{Name: "gpt-ada/gpt-ada.review.md"}, {Name: "gpt-ada/gpt-ada.extra.md"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := run.FinishHandoff(h.ID, attempt, "", now); err != nil {
		t.Fatal(err)
	}
	summary := "Please review [gpt-ada.review.md](workspace:outputs/gpt-ada/gpt-ada.review.md)."
	got := botDeliveredFiles(run, summary)
	if len(got) != 1 || got[0] != "outputs/gpt-ada/gpt-ada.extra.md" {
		t.Fatalf("delivered files = %v", got)
	}
	if all := botDeliveredFiles(run, ""); len(all) != 2 {
		t.Fatalf("without links in the summary both artifacts are listed: %v", all)
	}
}

// A second delivery (Stage 2 after an approval gate) links only what was
// finished since the first delivery, never Stage 1's files again.
func TestBotDeliveredFilesSkipAlreadyDelivered(t *testing.T) {
	p, err := process.Builtin("assistant")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	run := process.NewRun(p, "run-1", "video", "bot", nil, "outputs", now)
	finish := func(title, artifact string) {
		it, _ := run.CreateItem("TASK", title, "", "generalist", "", now)
		h, _ := run.Assign("generalist", []string{it.ID}, "do it", now)
		_ = run.StartHandoff(h.ID, now)
		a := run.Handoff(h.ID).Attempt
		if err := run.SubmitReport(h.ID, a, process.Report{Status: process.ReportDone, Summary: "ok", Artifacts: []process.ArtifactRef{{Name: artifact}}}); err != nil {
			t.Fatal(err)
		}
		if _, err := run.FinishHandoff(h.ID, a, "", now); err != nil {
			t.Fatal(err)
		}
	}
	finish("Stage 1", "gpt-ada/gpt-ada.narration.txt")
	run.DeliverRequested = true
	if err := run.MarkDelivered("", now); err != nil {
		t.Fatal(err)
	}
	if err := run.Reopen(); err != nil {
		t.Fatal(err)
	}
	run.Status = process.RunRunning
	finish("Stage 2", "gpt-ada/gpt-ada.script.json")
	if got := botDeliveredFiles(run, ""); len(got) != 1 || got[0] != "outputs/gpt-ada/gpt-ada.script.json" {
		t.Fatalf("second delivery files = %v", got)
	}
}

func TestBotSkillsSectionListsOwnSkills(t *testing.T) {
	got := botSkillsSection([]tools.BotSkill{{Name: "cinematic-explainer", Dir: "cinematic-explainer", Description: "Rafael's workflow"}, {Name: "notes", Dir: "my-notes"}})
	for _, want := range []string{"`cinematic-explainer`: Rafael's workflow", "`notes` (folder my-notes)", "win over a platform skill", "skills/<name>/", "never call it \"the installed skill\""} {
		if !strings.Contains(got, want) {
			t.Errorf("skills section missing %q:\n%s", want, got)
		}
	}
	if !strings.Contains(botSkillsSection(nil), "None yet.") {
		t.Error("empty skills section must say none")
	}
}

// botWorkTurns makes role turns report done and records each role turn's
// session and message.
func botWorkTurns(ctx context.Context, bt *botTeam, e *botTestEnv) (*sync.Mutex, map[string][]string) {
	var mu sync.Mutex
	seen := map[string][]string{}
	e.onTurn = func(spec codeTurnSpec) codeTurnResult {
		if spec.Role == "" {
			return codeTurnResult{}
		}
		mu.Lock()
		seen[spec.SessionID] = append(seen[spec.SessionID], spec.Message)
		mu.Unlock()
		_ = agentteam.SubmitReport(ctx, bt.runStore(), bt.bot.SessionID, spec.Handoff, spec.Attempt, process.Report{Status: process.ReportDone, Summary: "ok"})
		return codeTurnResult{}
	}
	return &mu, seen
}

func TestBotTeamSessionPerWork(t *testing.T) {
	botFastTimers(t)
	f := newBotFixture(t)
	bt := f.newBot(store.BotScopePersonal, "Helper", false, nil)
	ctx := f.request(f.user).Context()
	_, _ = agentteam.Update(ctx, bt.runStore(), bt.bot.SessionID, func(r *process.Run) (bool, error) { r.OrchPending = false; return true, nil })
	e := newBotTestEnv(bt)
	mu, seen := botWorkTurns(ctx, bt, e)
	main := bt.bot.SessionID
	step := func(arg agentteam.ItemArg) string {
		t.Helper()
		items, err := agentteam.CreateItemsWithWork(ctx, bt.runStore(), main, []agentteam.ItemArg{arg}, true)
		if err != nil {
			t.Fatal(err)
		}
		if _, ref, err := agentteam.Assign(ctx, bt.runStore(), main, "generalist", []string{items[0].ID}, "Do "+items[0].ID+"."); err != nil || ref != nil {
			t.Fatalf("assign %s: %v %v", items[0].ID, err, ref)
		}
		// The run rested after the last handoff; the Lead's turn wakes it.
		_, _ = agentteam.Update(ctx, bt.runStore(), main, func(r *process.Run) (bool, error) { return r.Wake() == nil, nil })
		e.env.drive(ctx)
		return items[0].ID
	}
	tk1 := step(agentteam.ItemArg{Kind: "TASK", Title: "Market report", Owner: "generalist", Work: "report"})
	tk2 := step(agentteam.ItemArg{Kind: "TASK", Title: "Trip plan", Owner: "generalist", Work: "trip"})
	tk3 := step(agentteam.ItemArg{Kind: "TASK", Title: "Report follow-up", Owner: "generalist", Parent: tk1})
	run := f.run(bt)
	for _, h := range run.Handoffs {
		if h.Status != process.HandoffDone {
			t.Fatalf("handoff %s %s", h.ID, h.Status)
		}
	}
	if it := run.Item(tk3); it == nil || it.Work != "report" {
		t.Fatalf("follow-up did not inherit the work: %+v", it)
	}
	rs := run.Roles["generalist"]
	reportSID, tripSID := main+"-generalist-report", main+"-generalist-trip"
	if rs == nil || len(rs.Sessions) != 2 || rs.Sessions["report"] != reportSID || rs.Sessions["trip"] != tripSID || rs.Work != "report" {
		t.Fatalf("role state %+v", rs)
	}
	mu.Lock()
	defer mu.Unlock()
	report := seen[reportSID]
	if len(report) != 2 || !strings.Contains(report[0], tk1) || !strings.Contains(report[1], tk3) {
		t.Fatalf("report session turns %q", report)
	}
	for _, m := range report {
		if !strings.HasPrefix(m, "**Work:** report") {
			t.Fatalf("handoff message lacks the work note: %q", m)
		}
	}
	if trip := seen[tripSID]; len(trip) != 1 || !strings.Contains(trip[0], tk2) || strings.Contains(trip[0], tk1) {
		t.Fatalf("trip session turns %q", trip)
	}
	if len(seen[main+"-generalist"]) != 0 {
		t.Fatal("a work turn ran in the no-work session")
	}
}

func TestBotAssignMixedWorksRefused(t *testing.T) {
	f := newBotFixture(t)
	bt := f.newBot(store.BotScopePersonal, "Helper", false, nil)
	ctx := f.request(f.user).Context()
	main := bt.bot.SessionID
	items, err := agentteam.CreateItemsWithWork(ctx, bt.runStore(), main, []agentteam.ItemArg{
		{Kind: "TASK", Title: "a", Owner: "generalist", Work: "report"},
		{Kind: "TASK", Title: "b", Owner: "generalist", Work: "trip"},
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, ids := range [][]string{{items[0].ID, items[1].ID}} {
		h, ref, err := agentteam.Assign(ctx, bt.runStore(), main, "generalist", ids, "go")
		if err != nil || h != nil || ref == nil || ref.Rule != "work" {
			t.Fatalf("mixed handoff %v: h=%v ref=%+v err=%v", ids, h, ref, err)
		}
	}
	if len(f.run(bt).Handoffs) != 0 {
		t.Fatal("a mixed handoff was recorded")
	}
}

func TestBotDeleteRemovesWorkSessions(t *testing.T) {
	f := newBotFixture(t)
	bt := f.newBot(store.BotScopePersonal, "Travel", false, nil)
	r := f.request(f.user)
	svc := store.FromRequest(r)
	// The Bot's main session (role sessions are its children).
	if _, err := svc.PersonalSessions.Create(r.Context(), &session.CreateRequest{AppName: BotAppName, UserID: f.user, SessionID: bt.bot.SessionID}); err != nil {
		t.Fatal(err)
	}
	role := &process.RoleSpec{ID: "generalist", Name: "Generalist"}
	var sids []string
	for _, w := range []string{"", "report", "trip"} {
		sid, err := botEnsureRoleSession(r, bt, role, w, "")
		if err != nil {
			t.Fatal(err)
		}
		sids = append(sids, sid)
	}
	for _, sid := range sids {
		if resp, err := svc.PersonalSessions.Get(r.Context(), &session.GetRequest{AppName: BotAppName, UserID: f.user, SessionID: sid}); err != nil || resp == nil || resp.Session == nil {
			t.Fatalf("role session %s was not created: %v", sid, err)
		}
	}
	if sids[1] == sids[2] || sids[0] == sids[1] {
		t.Fatalf("works share a session: %v", sids)
	}
	if _, err := agentteam.Update(r.Context(), bt.runStore(), bt.bot.SessionID, func(run *process.Run) (bool, error) {
		rs := run.Role("generalist")
		rs.SetSession("", sids[0])
		rs.SetSession("report", sids[1])
		rs.SetSession("trip", sids[2])
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	other := f.newBot(store.BotScopePersonal, "Other", false, nil)
	if ids, err := bt.stores.Packs.ListPacks(r.Context(), botPackScope(bt.bot.ID)); err != nil || len(ids) == 0 {
		t.Fatalf("the Bot has no team pack before deletion: %v %v", ids, err)
	}
	if err := botDelete(r, bt); err != nil {
		t.Fatal(err)
	}
	for _, sid := range sids {
		if resp, err := svc.PersonalSessions.Get(r.Context(), &session.GetRequest{AppName: BotAppName, UserID: f.user, SessionID: sid}); err == nil && resp != nil && resp.Session != nil {
			t.Fatalf("role session %s survived the Bot's deletion", sid)
		}
	}
	// Nothing of the Bot stays behind: its team pack goes too, and only its.
	if ids, _ := bt.stores.Packs.ListPacks(r.Context(), botPackScope(bt.bot.ID)); len(ids) != 0 {
		t.Fatalf("the deleted Bot's team pack survived: %v", ids)
	}
	if ids, _ := other.stores.Packs.ListPacks(r.Context(), botPackScope(other.bot.ID)); len(ids) == 0 {
		t.Fatal("deleting one Bot removed another Bot's team pack")
	}
}

func TestBotOrchestratorContextExplainsWorks(t *testing.T) {
	f := newBotFixture(t)
	bt := f.newBot(store.BotScopePersonal, "Helper", false, nil)
	ctx := f.request(f.user).Context()
	if _, err := agentteam.CreateItemsWithWork(ctx, bt.runStore(), bt.bot.SessionID, []agentteam.ItemArg{{Kind: "TASK", Title: "a", Owner: "generalist", Work: "market-report"}}, true); err != nil {
		t.Fatal(err)
	}
	got := botOrchestratorSystemContext(ctx, bt, f.run(bt), "", "", "", nil)
	for _, want := range []string{"Every task belongs to a work", "own conversation per work", "one handoff covers one work", "MEMORY.md", "· work market-report"} {
		if !strings.Contains(got, want) {
			t.Fatalf("context lacks %q:\n%s", want, got)
		}
	}
}

// TestBotLeadOwnsDecisionsAndQuality: the Lead decides routine
// choices, keeps quality checks inside the team, asks the user only for
// the listed reasons, never adds human steps when improving a process, and
// still keeps the user's gates and safety limits.
func TestBotLeadOwnsDecisionsAndQuality(t *testing.T) {
	f := newBotFixture(t)
	bt := f.newBot(store.BotScopePersonal, "Helper", false, nil)
	ctx := f.request(f.user).Context()
	got := botOrchestratorSystemContext(ctx, bt, f.run(bt), "", "", "", nil)
	for _, want := range []string{
		"## Your responsibility",
		"Decide yourself",
		"Do not offer the user a menu of options",
		"their process explicitly requires their approval or review",
		"The team checks quality, not the user",
		"Never make the user the reviewer",
		"Never add a human approval, review or listening step the user did not ask for",
		"keep every approval their process already has",
		"never skip a check or a gate the process requires",
		"never fake evidence",
		"without the user's permission",
		"take precedence over any playbook line",
		// Review follows the Bot's own requirements: lean by default, extra
		// review only when the process or the user asks for it.
		"The agent that does the work checks it as part of the same handoff",
		"add a separate review (another agent, another pass, another work item) only when the process or the user asks for one",
		"keep a lean process lean",
		"the absence of a second reviewer the process does not require, is not work to hand on",
		"never add a review the process does not have",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("Lead context lacks %q", want)
		}
	}
	if strings.Contains(got, "an independent check is done by an agent other than the author") {
		t.Fatal("the Lead is still told to add a second-agent review to every check")
	}
	// The playbook no longer sends blocked or unmet work to the user by default.
	for _, gone := range []string{"otherwise ask the user, then hand the item back", "deliver only after they\n    accept it"} {
		if strings.Contains(got, gone) {
			t.Fatalf("Lead context still says %q", gone)
		}
	}
	role := botPrompts{bot: bt.bot}.RoleSystemContext(f.run(bt), f.run(bt).Pack.Role("generalist"))
	for _, want := range []string{"run the closest check you can", "report \"blocked\" only when you cannot continue at all", "never add a step that needs the user or another human",
		"That limit goes in your summary, not in unmet", "is a pass you do yourself; never list a missing second reviewer as unmet unless the process explicitly requires a different agent or person"} {
		if !strings.Contains(role, want) {
			t.Fatalf("specialist context lacks %q", want)
		}
	}
}

// TestCodeRunSessionIDsIncludesWorkSessions: pause and delete stop and wait
// for every runner of a run, including a specialist's per-work sessions.
func TestCodeRunSessionIDsIncludesWorkSessions(t *testing.T) {
	rs := &process.RoleState{}
	run := &process.Run{Roles: map[process.RoleID]*process.RoleState{"researcher": rs}}
	rs.SetSession("", "legacy")
	rs.SetSession("report", "work-report")
	rs.SetSession("trip", "work-trip")
	got := map[string]bool{}
	for _, id := range codeRunSessionIDs("main", run) {
		got[id] = true
	}
	for _, want := range []string{"main", "legacy", "work-report", "work-trip"} {
		if !got[want] {
			t.Fatalf("codeRunSessionIDs misses %s: %v", want, got)
		}
	}
}

// TestBotDeliveredFilesSkipsBlockedThenCancelled: a blocked report's draft
// is not delivered after its item is cancelled (or while it stays blocked).
func TestBotDeliveredFilesSkipsBlockedThenCancelled(t *testing.T) {
	p, err := process.Builtin("assistant")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	run := process.NewRun(p, "run-1", "video", "bot", nil, "outputs", now)
	it, _ := run.CreateItem("TASK", "Draft", "", "generalist", "", now)
	h, _ := run.Assign("generalist", []string{it.ID}, "draft it", now)
	_ = run.StartHandoff(h.ID, now)
	attempt := run.Handoff(h.ID).Attempt
	if err := run.SubmitReport(h.ID, attempt, process.Report{Status: process.ReportBlocked, Summary: "need a decision",
		Artifacts: []process.ArtifactRef{{Name: "draft/narration.md"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := run.FinishHandoff(h.ID, attempt, "", now); err != nil {
		t.Fatal(err)
	}
	if got := botDeliveredFiles(run, ""); len(got) != 0 {
		t.Fatalf("a blocked item delivered its draft: %v", got)
	}
	if err := run.CancelItems([]string{it.ID}, "not needed", now); err != nil {
		t.Fatal(err)
	}
	if got := botDeliveredFiles(run, ""); len(got) != 0 {
		t.Fatalf("a cancelled item delivered its draft: %v", got)
	}
}

// TestBotHandoffsProcessLocal: with several API replicas the handoff list
// says it is per process, so the Computer view can tell the user.
func TestBotHandoffsProcessLocal(t *testing.T) {
	for v, want := range map[string]bool{"": false, "1": false, "2": true, "x": false} {
		t.Setenv("ASTONISH_API_REPLICAS", v)
		if got := botHandoffsProcessLocal(); got != want {
			t.Fatalf("ASTONISH_API_REPLICAS=%q: %v, want %v", v, got, want)
		}
	}
}

// TestBotLeadNameInOldPacks: a pack copied when the lead was called the
// Employee is rendered with "Lead" in the built-in sentence only; role names
// and descriptions (expanded from {{roles}}) are never rewritten.
func TestBotLeadNameInOldPacks(t *testing.T) {
	p, err := process.Builtin("assistant")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(process.RenderPlaybook(p), "Employee") {
		t.Fatal("the built-in Bot pack still names the Employee")
	}
	old := *p
	old.Playbook = strings.Replace(old.Playbook, "You are the Lead of a Bot:", botLegacyLeadSentence, 1)
	if old.Playbook == p.Playbook {
		t.Fatal("fixture did not restore the legacy sentence")
	}
	old.Roles = append(append([]process.RoleSpec(nil), old.Roles...), process.RoleSpec{ID: "onboarding", Name: "Employee Onboarding", Description: "Welcomes each new Employee."})
	got := botLeadPlaybook(&old)
	if strings.Contains(got, botLegacyLeadSentence) || !strings.Contains(got, "You are the Lead of a Bot:") {
		t.Fatalf("legacy sentence not renamed:\n%s", got)
	}
	if !strings.Contains(got, "Employee Onboarding") || !strings.Contains(got, "Welcomes each new Employee.") {
		t.Fatalf("a role's own text was rewritten:\n%s", got)
	}
}

// TestBotLeadContextListsWorksAndLibrary: the Lead sees its active works and
// the library index, and is told to route each message to the right work and
// to copy reusable content into the library instead of pointing at a work.
func TestBotLeadContextListsWorksAndLibrary(t *testing.T) {
	f := newBotFixture(t)
	bt := f.newBot(store.BotScopePersonal, "Trips", false, nil)
	ctx := f.request(f.user).Context()
	if _, err := agentteam.CreateItemsWithWork(ctx, bt.runStore(), bt.bot.SessionID, []agentteam.ItemArg{
		{Kind: "TASK", Title: "a", Owner: "generalist", Work: "lisbon", WorkTitle: "Lisbon trip"},
	}, true); err != nil {
		t.Fatal(err)
	}
	index := "# Library\n\n- `examples/trip-plan.md` — format the user liked (from work lisbon, 2026-12-27)"
	got := botOrchestratorSystemContext(ctx, bt, f.run(bt), "", "", index, nil)
	for _, want := range []string{
		"## Works", "- lisbon — Lisbon trip · open 1, done 0",
		"## Reference library (library/INDEX.md)", "examples/trip-plan.md", "format the user liked",
		"decide which work it belongs to", "a new request starts a new work", "Several works can be active at once",
		"never point a handoff at another work's files", "library_add", "love that format",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("context lacks %q:\n%s", want, got)
		}
	}
	if empty := botOrchestratorSystemContext(ctx, bt, f.run(bt), "", "", "", nil); !strings.Contains(empty, "## Reference library (library/INDEX.md)\nEmpty.") {
		t.Fatalf("empty library: %s", empty)
	}
	if sys := BotSystemContext("/root/workspace", ""); !strings.Contains(sys, "/root/workspace/library") || !strings.Contains(sys, "outlive any work") {
		t.Fatalf("system context: %s", sys)
	}
}

// TestBotHandoffMessageNamesWorkFolder: a specialist is told the work's title,
// its folder and the library, and its system context saves into outputs/<work>/.
func TestBotHandoffMessageNamesWorkFolder(t *testing.T) {
	f := newBotFixture(t)
	bt := f.newBot(store.BotScopePersonal, "Trips", false, nil)
	ctx := f.request(f.user).Context()
	items, err := agentteam.CreateItemsWithWork(ctx, bt.runStore(), bt.bot.SessionID, []agentteam.ItemArg{
		{Kind: "TASK", Title: "a", Owner: "generalist", Work: "lisbon", WorkTitle: "Lisbon trip"},
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	h, ref, err := agentteam.Assign(ctx, bt.runStore(), bt.bot.SessionID, "generalist", []string{items[0].ID}, "Plan it.")
	if err != nil || ref != nil {
		t.Fatalf("assign %v %v", err, ref)
	}
	run := f.run(bt)
	msg := botPrompts{bot: bt.bot}.HandoffMessage(run, run.Handoff(h.ID))
	for _, want := range []string{"**Work:** lisbon (Lisbon trip)", "outputs/lisbon/", "library/", "do not use another work's outputs as a template"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("handoff lacks %q:\n%s", want, msg)
		}
	}
	sys := botPrompts{bot: bt.bot}.RoleSystemContext(run, run.Pack.Role("generalist"))
	if !strings.Contains(sys, "outputs/<work>/") || !strings.Contains(sys, "<work>/Report.md") || !strings.Contains(sys, "library/") {
		t.Fatalf("role context: %s", sys)
	}
}

// TestBotOrchestratorMessageTagsWork: each result line names its work.
func TestBotOrchestratorMessageTagsWork(t *testing.T) {
	f := newBotFixture(t)
	bt := f.newBot(store.BotScopePersonal, "Trips", false, nil)
	ctx := f.request(f.user).Context()
	items, err := agentteam.CreateItemsWithWork(ctx, bt.runStore(), bt.bot.SessionID, []agentteam.ItemArg{
		{Kind: "TASK", Title: "a", Owner: "generalist", Work: "porto"},
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agentteam.Update(ctx, bt.runStore(), bt.bot.SessionID, func(run *process.Run) (bool, error) {
		run.OrchPending = false
		h, err := run.Assign("generalist", []string{items[0].ID}, "go", time.Now())
		if err != nil {
			return false, err
		}
		if err := run.StartHandoff(h.ID, time.Now()); err != nil {
			return false, err
		}
		_, err = run.ApplyReport(h.ID, process.Report{Status: process.ReportDone, Summary: "Porto plan ready."}, time.Now())
		return true, err
	}); err != nil {
		t.Fatal(err)
	}
	msg := botPrompts{bot: bt.bot}.OrchestratorMessage(f.run(bt))
	if !strings.Contains(msg, "[work porto] "+items[0].ID) {
		t.Fatalf("result line lacks its work:\n%s", msg)
	}
}

func TestBotLeadContextCodeCloudRules(t *testing.T) {
	f := newBotFixture(t)
	bt := f.newBot(store.BotScopePersonal, "Dev", false, nil)
	ctx := f.request(f.user).Context()
	saved, savedSandbox := codeCloudEnabledFn, botCodeSandboxReady
	t.Cleanup(func() { codeCloudEnabledFn, botCodeSandboxReady = saved, savedSandbox })
	codeCloudEnabledFn = func() bool { return true }
	botCodeSandboxReady = func(context.Context) bool { return true }
	got := botOrchestratorSystemContext(ctx, bt, f.run(bt), "", "", "", nil)
	for _, want := range []string{"## Code Cloud", `target "new"`, `mode "factory"`, "memory_save", "Never pick a project", "approvals are made in Code Cloud", "offer to do it with your team"} {
		if !strings.Contains(strings.ToLower(got), strings.ToLower(want)) {
			t.Fatalf("context lacks %q:\n%s", want, got)
		}
	}
	names := func() string {
		var out []string
		for _, tl := range botBridgeTools(ctx, bt) {
			out = append(out, tl.Name())
		}
		return strings.Join(out, ",")
	}
	if got := names(); !strings.Contains(got, "code_request") || !strings.Contains(got, "code_options") {
		t.Fatalf("tools with Code Cloud: %s", got)
	}
	// Code Cloud on but no sandbox to run it: no rules and no tools, so
	// the Lead does not refuse work it could do itself.
	botCodeSandboxReady = func(context.Context) bool { return false }
	if got := botOrchestratorSystemContext(ctx, bt, f.run(bt), "", "", "", nil); strings.Contains(got, "## Code Cloud") || strings.Contains(got, "code_request") {
		t.Fatalf("Code Cloud rules without a sandbox:\n%s", got)
	}
	if got := names(); strings.Contains(got, "code_") {
		t.Fatalf("Code Cloud tools without a sandbox: %s", got)
	}
	botCodeSandboxReady = func(context.Context) bool { return true }
	codeCloudEnabledFn = func() bool { return false }
	if got := botOrchestratorSystemContext(ctx, bt, f.run(bt), "", "", "", nil); strings.Contains(got, "## Code Cloud") || strings.Contains(got, "code_request") {
		t.Fatalf("Code Cloud rules without Code Cloud:\n%s", got)
	}
}

// A new Bot's Lead is told its name is its job and to propose a specialist
// for it (the evaluation saw a Lead ask what "Apple News" meant and another
// route everything to the Generalist). Once the team has a specialist the
// note is gone.
func TestBotLeadJobNoteUntilSpecialist(t *testing.T) {
	f := newBotFixture(t)
	bt := f.newBot(store.BotScopePersonal, "Apple News", false, nil)
	ctx := f.request(f.user).Context()
	run := f.run(bt)
	got := botOrchestratorSystemContext(ctx, bt, run, "", "", "", nil)
	for _, want := range []string{"Your job is what your name and description say: Apple News.", "not as a topic to ask about", "propose one with team_propose_role"} {
		if !strings.Contains(got, want) {
			t.Fatalf("context lacks %q:\n%s", want, got)
		}
	}
	// A pending proposal waits for the user, a rejected one is their
	// decision: the "name is the job" line stays, the nudge to propose goes.
	for _, st := range []process.RoleProposalStatus{process.ProposalPending, process.ProposalRejected} {
		withProposal := *run
		withProposal.RoleProposals = []process.RoleProposal{{ID: "rp-1", Status: st, Role: process.RoleSpec{ID: "curator"}}}
		n := botJobNote("Apple News", "", &withProposal)
		if !strings.Contains(n, "Your job is what your name") || strings.Contains(n, "team_propose_role") {
			t.Fatalf("%s proposal: note %q", st, n)
		}
	}
	run.Pack.Roles = append(run.Pack.Roles, process.RoleSpec{ID: "apple-news-curator", Name: "Apple News Curator"})
	if got := botOrchestratorSystemContext(ctx, bt, run, "", "", "", nil); strings.Contains(got, "Your job is what your name") {
		t.Fatal("job note kept after a specialist joined")
	}
	if n := botJobNote("Competitor Watch", "Notion, Coda\n and   Obsidian releases", &process.Run{}); !strings.Contains(n, "Competitor Watch (Notion, Coda and Obsidian releases)") {
		t.Fatalf("description not in the note on one line: %q", n)
	}
}

// routine_create does not send the Lead to ask about a schedule the user
// already gave, nor about a missing time zone; process_create_items says up
// front that TASK items need an owner (every model hit that refusal once).
func TestBotLeadToolContracts(t *testing.T) {
	f := newBotFixture(t)
	bt := f.newBot(store.BotScopePersonal, "Helper", false, nil)
	var routine, create string
	for _, tl := range botRoutineTools(bt) {
		if tl.Name() == "routine_create" {
			routine = tl.Description()
		}
	}
	run := f.run(bt)
	for _, tl := range teamOrchestratorTools(bt.runStore(), bt.bot.SessionID, &run.Pack, true, "deliver", nil) {
		if tl.Name() == "process_create_items" {
			create = tl.Description()
		}
	}
	if !strings.Contains(routine, "create it right away") || !strings.Contains(routine, "else UTC") {
		t.Fatalf("routine_create description %q", routine)
	}
	if !strings.Contains(create, "TASK (Task, needs an owner)") {
		t.Fatalf("process_create_items description %q", create)
	}
}

// Every handoff points roles at library/INDEX.md, so a new Bot's workspace
// has it from the start (its absence failed the first step of every role),
// and an existing INDEX.md is never overwritten.
func TestBotSeedWorkspaceCreatesLibraryIndex(t *testing.T) {
	ws := t.TempDir()
	be := hostGitBackend{tmp: t.TempDir()}
	b := &store.BotRecord{Name: "Apple News"}
	if err := botSeedWorkspace(context.Background(), be, ws, "s1", b, "Daily Apple news"); err != nil {
		t.Fatal(err)
	}
	idx, err := os.ReadFile(filepath.Join(ws, BotLibraryIndex))
	if err != nil || string(idx) != botLibraryIndexHeader {
		t.Fatalf("INDEX.md = %q, %v", idx, err)
	}
	for _, f := range []string{"IDENTITY.md", "MEMORY.md", "outputs"} {
		if _, err := os.Stat(filepath.Join(ws, f)); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
	}
	if err := os.WriteFile(filepath.Join(ws, BotLibraryIndex), []byte("# Library\n- `a.md` — kept\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := botSeedWorkspace(context.Background(), be, ws, "s1", b, "x"); err != nil {
		t.Fatal(err)
	}
	if idx, _ := os.ReadFile(filepath.Join(ws, BotLibraryIndex)); !strings.Contains(string(idx), "kept") {
		t.Fatalf("existing INDEX.md overwritten: %q", idx)
	}
}

// Bots created before INDEX.md was seeded (or whose seeding failed) get it
// on the Lead's next turn, never over existing content; the header alone
// still reads as an empty library.
func TestBotLibraryIndexEnsuredForExistingBots(t *testing.T) {
	ws := &memBotWorkspace{files: map[string]string{}}
	if got := botEnsureLibraryIndex(context.Background(), ws, "s-old"); got != strings.TrimSpace(botLibraryIndexHeader) {
		t.Fatalf("ensure on a missing index = %q", got)
	}
	if ws.files[BotLibraryIndex] != botLibraryIndexHeader {
		t.Fatalf("index not written: %q", ws.files[BotLibraryIndex])
	}
	if sec := botLibrarySection(botLibraryIndexHeader); !strings.Contains(sec, "\nEmpty.") {
		t.Fatalf("header-only library section = %q", sec)
	}
	ws.files[BotLibraryIndex] = "# Library\n- `a.md` — kept\n"
	if got := botEnsureLibraryIndex(context.Background(), ws, "s-old"); !strings.Contains(got, "kept") || ws.files[BotLibraryIndex] != "# Library\n- `a.md` — kept\n" {
		t.Fatalf("existing index changed: %q", ws.files[BotLibraryIndex])
	}
}

// botModelPut calls a Bot model route as the owner.
func botModelPut(t *testing.T, f *botFixture, h http.HandlerFunc, vars map[string]string, body string) *httptest.ResponseRecorder {
	t.Helper()
	base := f.request(f.user)
	r := httptest.NewRequest(http.MethodPut, "/", strings.NewReader(body)).WithContext(base.Context())
	r = mux.SetURLVars(r, vars)
	w := httptest.NewRecorder()
	h(w, r)
	return w
}

// botModelProviders configures providers openai and anthropic.
func botModelProviders(t *testing.T, f *botFixture) {
	t.Helper()
	if err := f.svc.PlatformSettings.Save(f.ctx, &store.PlatformSettings{
		Providers:       map[string]store.ProviderConfig{"openai": {"type": "openai"}, "anthropic": {"type": "anthropic"}},
		DefaultProvider: "anthropic", DefaultModel: "claude-default",
	}); err != nil {
		t.Fatal(err)
	}
}

func TestBotRoleModelRoute(t *testing.T) {
	f := newBotFixture(t)
	botModelProviders(t, f)
	bt := f.newBot(store.BotScopePersonal, "Scout", false, nil)
	vars := map[string]string{"id": bt.bot.ID, "role": "generalist"}
	w := botModelPut(t, f, BotRoleModelHandler, vars, `{"provider":" openai ","model":" gpt-x "}`)
	if w.Code != http.StatusOK {
		t.Fatalf("HTTP %d %s", w.Code, w.Body)
	}
	stored, err := botPack(f.ctx, bt)
	if err != nil {
		t.Fatal(err)
	}
	if r := stored.Role("generalist"); r == nil || r.Provider != "openai" || r.Model != "gpt-x" {
		t.Fatalf("stored role %+v", r)
	}
	if r := f.run(bt).Pack.Role("generalist"); r == nil || r.Provider != "openai" || r.Model != "gpt-x" {
		t.Fatalf("open run role %+v", r)
	}
	var view BotTeamView
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil || view.Run == nil {
		t.Fatalf("view %v: %s", err, w.Body)
	}
	found := false
	for _, r := range view.Run.Pack.Roles {
		if r.ID == "generalist" {
			found = r.Provider == "openai" && r.Model == "gpt-x"
		}
	}
	if !found {
		t.Fatalf("view does not show the role model: %+v", view.Run.Pack.Roles)
	}
	// An unknown provider is refused; Default clears both.
	if w := botModelPut(t, f, BotRoleModelHandler, vars, `{"provider":"nope","model":"m"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown provider: HTTP %d", w.Code)
	}
	if w := botModelPut(t, f, BotRoleModelHandler, vars, `{"provider":"","model":""}`); w.Code != http.StatusOK {
		t.Fatalf("default: HTTP %d %s", w.Code, w.Body)
	}
	if r := f.run(bt).Pack.Role("generalist"); r.Provider != "" || r.Model != "" {
		t.Fatalf("cleared role %+v", r)
	}
}

func TestBotRoleModelUnknownRole404(t *testing.T) {
	f := newBotFixture(t)
	botModelProviders(t, f)
	bt := f.newBot(store.BotScopePersonal, "Scout", false, nil)
	w := botModelPut(t, f, BotRoleModelHandler, map[string]string{"id": bt.bot.ID, "role": "ghost"}, `{"provider":"openai","model":"gpt-x"}`)
	if w.Code != http.StatusNotFound {
		t.Fatalf("HTTP %d %s", w.Code, w.Body)
	}
}

func TestBotLeadModelRoute(t *testing.T) {
	f := newBotFixture(t)
	botModelProviders(t, f)
	a := f.newBot(store.BotScopePersonal, "A", false, nil)
	b := f.newBot(store.BotScopePersonal, "B", false, nil)
	r := f.request(f.user)
	svc := store.FromRequest(r)
	for _, bt := range []*botTeam{a, b} {
		if _, err := svc.PersonalSessions.Create(r.Context(), &session.CreateRequest{AppName: BotAppName, UserID: f.user, SessionID: bt.bot.SessionID}); err != nil {
			t.Fatal(err)
		}
	}
	w := botModelPut(t, f, BotLeadModelHandler, map[string]string{"id": a.bot.ID}, `{"provider":"openai","model":"gpt-lead"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("HTTP %d %s", w.Code, w.Body)
	}
	ps := f.org.ForUser(f.user)
	if pin, err := ps.SessionPin(f.ctx, a.bot.SessionID); err != nil || pin.Provider != "openai" || pin.Model != "gpt-lead" {
		t.Fatalf("Bot A pin %+v %v", pin, err)
	}
	if pin, err := ps.SessionPin(f.ctx, b.bot.SessionID); err != nil || pin.Provider != "" || pin.Model != "" {
		t.Fatalf("Bot B pin changed: %+v %v", pin, err)
	}
	var view BotTeamView
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.Lead.Provider != "openai" || view.Lead.Model != "gpt-lead" || view.Lead.EffectiveProvider != "openai" || view.Lead.EffectiveModel != "gpt-lead" {
		t.Fatalf("lead view %+v", view.Lead)
	}
	// Use default clears the pin; the view shows the default it resolves to.
	w = botModelPut(t, f, BotLeadModelHandler, map[string]string{"id": a.bot.ID}, `{"provider":"","model":""}`)
	if w.Code != http.StatusOK {
		t.Fatalf("HTTP %d %s", w.Code, w.Body)
	}
	_ = json.Unmarshal(w.Body.Bytes(), &view)
	if view.Lead.Provider != "" || view.Lead.Model != "" || view.Lead.EffectiveProvider != "anthropic" || view.Lead.EffectiveModel != "claude-default" {
		t.Fatalf("lead view after clear %+v", view.Lead)
	}
	if w := botModelPut(t, f, BotLeadModelHandler, map[string]string{"id": a.bot.ID}, `{"provider":"nope","model":"x"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown provider: HTTP %d", w.Code)
	}
}

// Role model changes need a complete pair or an explicit reset.
func TestBotRoleModelInvalid(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		p, m  string
		reset bool
		ok    bool
	}{
		{"openai", "gpt", false, true},
		{"", "", false, true},
		{"", "", true, true},
		{"openai", "", false, false},
		{"", "gpt", false, false},
		{"openai", "gpt", true, false},
	} {
		if got := botRoleModelInvalid(ctx, c.p, c.m, c.reset) == ""; got != c.ok {
			t.Errorf("%+v: valid=%v", c, got)
		}
	}
}

func TestBotRoleModelHalfPair400(t *testing.T) {
	f := newBotFixture(t)
	botModelProviders(t, f)
	bt := f.newBot(store.BotScopePersonal, "Scout", false, nil)
	for _, body := range []string{`{"provider":"openai","model":""}`, `{"provider":"","model":"gpt-x"}`} {
		w := botModelPut(t, f, BotLeadModelHandler, map[string]string{"id": bt.bot.ID}, body)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: HTTP %d", body, w.Code)
		}
	}
}
