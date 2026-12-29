package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/agentteam"
	"github.com/SAP/astonish/pkg/process"
	"github.com/SAP/astonish/pkg/store"
)

// botBridgeNoDrive keeps queued input from starting real drivers.
func botBridgeNoDrive(t *testing.T) {
	t.Helper()
	old := botDrive
	botDrive = func(codeTurnContext, string) {}
	t.Cleanup(func() { botDrive = old })
	botHandoffRecentMu.Lock()
	botHandoffRecent = map[string]time.Time{}
	botHandoffRecentMu.Unlock()
}

func TestBotHandoffScopeRefusal(t *testing.T) {
	botBridgeNoDrive(t)
	f := newBotFixture(t)
	src := f.newBot(store.BotScopePersonal, "Scout", false, nil)
	// Another user's team Bot named Expenses is not a target.
	other := f.request(f.other)
	ost := botStoresFor(other, store.BotScopeTeam)
	foreign, err := ost.Bots.Create(f.ctx, &store.BotRecord{OwnerID: f.other, Name: "Expenses", SessionID: "bot-foreign", PackID: botPackID})
	if err != nil {
		t.Fatal(err)
	}
	// Nor is another user's personal Bot.
	ops := botStoresFor(other, store.BotScopePersonal)
	foreignPersonal, err := ops.Bots.Create(f.ctx, &store.BotRecord{OwnerID: f.other, Name: "Diary", SessionID: "bot-foreign-p", PackID: botPackID})
	if err != nil {
		t.Fatal(err)
	}
	ctx := f.request(f.user).Context()
	for _, ref := range []string{"Expenses", foreign.ID, "Diary", foreignPersonal.ID} {
		if _, _, err := botHandoff(ctx, src, ref, "File my receipt", true); err == nil || !strings.Contains(err.Error(), "no Bot named") {
			t.Fatalf("foreign Bot %q accepted: %v", ref, err)
		}
	}
	// Even from the other user's request context, user A's Bot cannot
	// reach user B's Bots: targets are filtered by the source Bot's owner.
	if _, _, err := botHandoff(other.Context(), src, foreign.ID, "File my receipt", true); err == nil {
		t.Fatal("a Bot reached another owner's Bot through a foreign context")
	}
	if _, _, err := botHandoff(ctx, src, "Scout", "do it", true); err == nil || !strings.Contains(err.Error(), "itself") {
		t.Fatalf("self handoff accepted: %v", err)
	}
	if run := f.run(src); len(run.Items) != 0 {
		t.Fatalf("a refused handoff left items: %+v", run.Items)
	}
}

func TestBotHandoffRepliesClosesItem(t *testing.T) {
	botBridgeNoDrive(t)
	f := newBotFixture(t)
	src := f.newBot(store.BotScopePersonal, "Scout", false, nil)
	dst := f.newBot(store.BotScopeTeam, "Expenses", false, nil)
	ctx := f.request(f.user).Context()
	item, got, err := botHandoff(ctx, src, "expenses", "File the Lisbon hotel receipt", true)
	if err != nil {
		t.Fatal(err)
	}
	if got.bot.ID != dst.bot.ID || item == nil || item.External == nil || item.External.BotID != dst.bot.ID || item.Status != process.ItemActive {
		t.Fatalf("item %+v target %+v", item, got.bot)
	}
	drun := f.run(dst)
	if len(drun.Inbox) == 0 || !strings.Contains(drun.Inbox[len(drun.Inbox)-1], "**From Scout** File the Lisbon hotel receipt") {
		t.Fatalf("target inbox %v", drun.Inbox)
	}
	if len(drun.Requesters) != 1 || drun.Requesters[0].BotID != src.bot.ID || drun.Requesters[0].Hop != 1 {
		t.Fatalf("requesters %+v", drun.Requesters)
	}
	// The source cannot deliver while it waits for the reply.
	if rerr := process.CheckDeliver(f.run(src)); rerr == nil {
		t.Fatal("delivery allowed while waiting for another Bot")
	}
	// The target delivers: the source gets the reply and the item closes.
	drun.DeliverSummary = "Filed: 182 EUR, hotel Lisboa."
	botNotifyRequesters(ctx, dst, drun)
	srun := f.run(src)
	it := srun.Item(item.ID)
	if it.Status != process.ItemDone || !strings.Contains(it.Answer, "182 EUR") {
		t.Fatalf("source item %+v", it)
	}
	if last := srun.Inbox[len(srun.Inbox)-1]; !strings.Contains(last, "**Expenses replied** Filed: 182 EUR") {
		t.Fatalf("source inbox %v", srun.Inbox)
	}
	if r := f.run(dst); len(r.Requesters) != 0 {
		t.Fatalf("requesters not cleared: %+v", r.Requesters)
	}
}

func TestBotHandoffHopLimit(t *testing.T) {
	botBridgeNoDrive(t)
	f := newBotFixture(t)
	src := f.newBot(store.BotScopePersonal, "Scout", false, nil)
	f.newBot(store.BotScopePersonal, "Expenses", false, nil)
	ctx := f.request(f.user).Context()
	// The same request to the same Bot twice in a row is refused.
	if _, _, err := botHandoff(ctx, src, "Expenses", "File it", false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := botHandoff(ctx, src, "Expenses", "file   IT", false); err == nil || !strings.Contains(err.Error(), "same request") {
		t.Fatalf("repeat accepted: %v", err)
	}
	// A run reached through three handoffs cannot hand on again.
	if _, err := agentteam.Update(ctx, src.runStore(), src.bot.SessionID, func(r *process.Run) (bool, error) {
		r.Requesters = []process.ExternalRef{{Type: process.ExternalBot, BotID: "x", Hop: botHandoffMaxHops}}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := botHandoff(ctx, src, "Expenses", "Something else", true); err == nil || !strings.Contains(err.Error(), "went through") {
		t.Fatalf("hop limit not enforced: %v", err)
	}
}

// botCodeFixture enables Code Cloud with one project and fakes the
// session/run start.
type botCodeFixture struct {
	projects *memCodeProjects
	project  *store.CodeProject
	mu       sync.Mutex
	started  []process.ExternalRef
	starts   []botCodeStart
	requests []string
	// opened records the project of each opened session ("" = new).
	opened []string
	// resumed records the sessions a follow-up resumed.
	resumed []string
}

func newBotCodeFixture(t *testing.T) *botCodeFixture {
	t.Helper()
	cf := &botCodeFixture{projects: newMemCodeProjects()}
	cf.project = &store.CodeProject{Name: "shop", Slug: "tester-shop", RepoOwner: "tester", RepoName: "shop", CloneURL: "https://gh.example/tester/shop.git", CurrentEnv: 1, Status: store.CodeProjectReady}
	if err := cf.projects.CreateProject(context.Background(), cf.project); err != nil {
		t.Fatal(err)
	}
	oldEnabled, oldOpen, oldStart, oldTurn, oldWorkCtx, oldEnsure := codeCloudEnabledFn, botOpenCodeSession, botStartCodeRun, codeRunTurn, botCodeWorkCtx, botEnsureCodeSession
	botEnsureCodeSession = func(_ context.Context, sid string) error {
		cf.mu.Lock()
		defer cf.mu.Unlock()
		cf.resumed = append(cf.resumed, sid)
		return nil
	}
	// Background work stops with the test and is waited for.
	stop, cancel := context.WithCancel(context.Background())
	botCodeWorkCtx = func(ctx context.Context) context.Context {
		c, cc := context.WithCancel(context.WithoutCancel(ctx))
		context.AfterFunc(stop, cc)
		return c
	}
	codeRunTurn = func(codeTurnContext, codeTurnSpec) codeTurnResult { return codeTurnResult{FinalText: "Done."} }
	codeCloudEnabledFn = func() bool { return true }
	codeProjectStoreOverride = cf.projects
	botOpenCodeSession = func(_ *http.Request, p *store.CodeProject, _ string) (string, error) {
		cf.mu.Lock()
		defer cf.mu.Unlock()
		if p == nil {
			cf.opened = append(cf.opened, "")
			return fmt.Sprintf("code-new-%d", len(cf.opened)), nil
		}
		cf.opened = append(cf.opened, p.Name)
		return "code-" + p.ID[:8], nil
	}
	botStartCodeRun = func(_ context.Context, s botCodeStart) error {
		cf.mu.Lock()
		defer cf.mu.Unlock()
		cf.started = append(cf.started, s.Requester)
		cf.starts = append(cf.starts, s)
		cf.requests = append(cf.requests, s.SessionID+": "+s.Request)
		return nil
	}
	t.Cleanup(func() {
		cancel()
		botCodeWork.Wait()
		codeCloudEnabledFn, botOpenCodeSession, botStartCodeRun, codeRunTurn, botCodeWorkCtx, botEnsureCodeSession = oldEnabled, oldOpen, oldStart, oldTurn, oldWorkCtx, oldEnsure
		codeProjectStoreOverride = nil
	})
	return cf
}

func TestCodeRequestCreatesFactoryRun(t *testing.T) {
	botBridgeNoDrive(t)
	f := newBotFixture(t)
	cf := newBotCodeFixture(t)
	src := f.newBot(store.BotScopePersonal, "Scout", false, nil)
	ctx := f.request(f.user).Context()
	item, sid, err := botCodeRequest(ctx, src, botCodeReq{Target: "shop", Mode: "factory", Request: "Add a coupon field to checkout"})
	if err != nil {
		t.Fatal(err)
	}
	if item.External == nil || item.External.Type != process.ExternalCode || item.External.SessionID != sid || item.External.ProjectID != cf.project.ID ||
		item.External.Mode != process.ExternalModeFactory || item.External.Process != process.DefaultPackID || item.External.State != process.ExternalStarting {
		t.Fatalf("item %+v", item)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		cf.mu.Lock()
		n := len(cf.started)
		cf.mu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the Factory run was not started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if cf.started[0].BotID != src.bot.ID || cf.started[0].Scope != string(store.BotScopePersonal) || cf.requests[0] != sid+": Add a coupon field to checkout" {
		t.Fatalf("start %+v %v", cf.started, cf.requests)
	}
	// The requester reaches the run only through the internal context.
	if _, ok := codeRunRequesterFrom(context.Background()); ok {
		t.Fatal("a requester without code_request")
	}
	if ref, ok := codeRunRequesterFrom(withCodeRunRequester(ctx, cf.started[0])); !ok || ref.BotID != src.bot.ID {
		t.Fatal("requester lost")
	}
	if _, _, err := botCodeRequest(ctx, src, botCodeReq{Target: "nope", Request: "x"}); err == nil || !strings.Contains(err.Error(), "shop") || !strings.Contains(err.Error(), `target "new"`) {
		t.Fatalf("unknown project: %v", err)
	}
}

func TestCodeRequestMissingSecretsRefused(t *testing.T) {
	botBridgeNoDrive(t)
	f := newBotFixture(t)
	cf := newBotCodeFixture(t)
	codeSecretStoresFixture(t)
	cf.project.SecretRequirements = codeSecretTestReqs()
	if err := cf.projects.UpdateProject(context.Background(), cf.project); err != nil {
		t.Fatal(err)
	}
	src := f.newBot(store.BotScopePersonal, "Scout", false, nil)
	_, _, err := botCodeRequest(f.request(f.user).Context(), src, botCodeReq{Target: "shop", Mode: "factory", Request: "Add a coupon field"})
	if err == nil || !strings.Contains(err.Error(), "smoke-key") || !strings.Contains(err.Error(), "smoke-file") {
		t.Fatalf("missing secrets not refused: %v", err)
	}
	if len(f.run(src).Items) != 0 || len(cf.started) != 0 {
		t.Fatal("a refused request left work behind")
	}
}

func TestCodeRunDeliveryNotifiesBot(t *testing.T) {
	botBridgeNoDrive(t)
	f := newBotFixture(t)
	src := f.newBot(store.BotScopePersonal, "Scout", false, nil)
	ctx := f.request(f.user).Context()
	item, err := botTrackExternal(ctx, src, "Code Cloud · shop: coupon", process.ExternalRef{Type: process.ExternalCode, SessionID: "code-s1", ProjectID: "p1"})
	if err != nil {
		t.Fatal(err)
	}
	codeRun := &process.Run{Owner: &process.RunOwner{UserID: f.user}, DeliverSummary: "Coupon field added.",
		Requesters: []process.ExternalRef{{Type: process.ExternalBot, BotID: src.bot.ID, Scope: string(store.BotScopePersonal)}}}
	codeNotifyRequesters(ctx, "code-s1", codeRun, "https://gh.example/tester/shop/pull/7")
	run := f.run(src)
	it := run.Item(item.ID)
	if it.Status != process.ItemDone || it.External.URL != "https://gh.example/tester/shop/pull/7" || it.External.State != process.ExternalDelivered {
		t.Fatalf("item %+v %+v", it, it.External)
	}
	if last := run.Inbox[len(run.Inbox)-1]; !strings.Contains(last, "**Code Cloud** delivered · PR https://gh.example/tester/shop/pull/7") || !strings.Contains(last, "Coupon field added.") || !strings.Contains(last, "[Open in Code Cloud](#/code/s/code-s1)") {
		t.Fatalf("inbox %v", run.Inbox)
	}
	// A run owned by another user never reaches the Bot.
	other := &process.Run{Owner: &process.RunOwner{UserID: f.other}, Requesters: codeRun.Requesters}
	n := len(run.Inbox)
	codeNotifyRequesters(ctx, "code-s1", other, "https://x/pull/1")
	if got := f.run(src); len(got.Inbox) != n {
		t.Fatalf("foreign run notified the Bot: %v", got.Inbox)
	}
}

func TestCodeRequestNewSessionNormal(t *testing.T) {
	botBridgeNoDrive(t)
	f := newBotFixture(t)
	cf := newBotCodeFixture(t)
	src := f.newBot(store.BotScopePersonal, "Scout", false, nil)
	item, sid, err := botCodeRequest(f.request(f.user).Context(), src, botCodeReq{Target: "new", Request: "Build a todo app"})
	if err != nil {
		t.Fatal(err)
	}
	cf.mu.Lock()
	opened := append([]string(nil), cf.opened...)
	cf.mu.Unlock()
	if len(opened) != 1 || opened[0] != "" {
		t.Fatalf("opened %v", opened)
	}
	e := item.External
	if e.ProjectID != "" || e.Mode != process.ExternalModeNormal || e.Process != "" || e.SessionID != sid || e.Name != "new session" {
		t.Fatalf("item %+v", e)
	}
	if !strings.Contains(item.Title, "new session") {
		t.Fatalf("title %q", item.Title)
	}
}

func TestCodeRequestValidatesMode(t *testing.T) {
	botBridgeNoDrive(t)
	f := newBotFixture(t)
	cf := newBotCodeFixture(t)
	src := f.newBot(store.BotScopePersonal, "Scout", false, nil)
	ctx := f.request(f.user).Context()
	for name, req := range map[string]botCodeReq{
		"bad mode":            {Target: "new", Mode: "turbo", Request: "x"},
		"process with normal": {Target: "new", Mode: "normal", Process: "software-dev", Request: "x"},
		"no target":           {Request: "x"},
		"unknown process":     {Target: "new", Mode: "factory", Process: "ghost", Request: "x"},
	} {
		if _, _, err := botCodeRequest(ctx, src, req); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if len(cf.opened) != 0 || len(f.run(src).Items) != 0 {
		t.Fatal("a refused request opened a session or tracked an item")
	}
}

func TestCodeRequestRefusesUnofferedProcess(t *testing.T) {
	botBridgeNoDrive(t)
	f := newBotFixture(t)
	cf := newBotCodeFixture(t)
	mem := process.NewMemPackStore()
	saved := codeLibraryStore
	codeLibraryStore = func(*http.Request) process.PackStore { return mem }
	t.Cleanup(func() { codeLibraryStore = saved })
	src, _ := process.Builtin(process.DefaultPackID)
	cp, _ := process.ForkPack(src, "copy", "", "")
	if err := process.SavePack(context.Background(), mem, codeLibraryScope, cp, ""); err != nil {
		t.Fatal(err)
	}
	cf.project.Process = store.CodeProcessConfig{PackIDs: []string{"copy"}, PackID: "copy"}
	if err := cf.projects.UpdateProject(context.Background(), cf.project); err != nil {
		t.Fatal(err)
	}
	bot := f.newBot(store.BotScopePersonal, "Scout", false, nil)
	ctx := f.request(f.user).Context()
	if _, _, err := botCodeRequest(ctx, bot, botCodeReq{Target: "shop", Mode: "factory", Process: "software-dev", Request: "x"}); err == nil || !strings.Contains(err.Error(), "not available") {
		t.Fatalf("unoffered process: %v", err)
	}
	if len(cf.opened) != 0 || len(f.run(bot).Items) != 0 {
		t.Fatal("a refused request opened a session or tracked an item")
	}
	// The project's default is used when no process is named.
	item, _, err := botCodeRequest(ctx, bot, botCodeReq{Target: "shop", Mode: "factory", Request: "x"})
	if err != nil || item.External.Process != "copy" {
		t.Fatalf("default process: %+v %v", item, err)
	}
}

func TestCodeOptionsListsTargets(t *testing.T) {
	f := newBotFixture(t)
	newBotCodeFixture(t)
	opts := botCodeOptions(f.request(f.user).Context())
	raw, _ := json.Marshal(opts)
	s := string(raw)
	for _, want := range []string{`"newSession"`, `"id":"software-dev"`, `"name":"shop"`, `"repo":"tester/shop"`, `"defaultProcess":"software-dev"`, "no repository"} {
		if !strings.Contains(s, want) {
			t.Fatalf("options lack %s: %s", want, s)
		}
	}
}

func TestCodeRequestLegacyProjectField(t *testing.T) {
	botBridgeNoDrive(t)
	f := newBotFixture(t)
	cf := newBotCodeFixture(t)
	src := f.newBot(store.BotScopePersonal, "Scout", false, nil)
	env := &codeProcessEnv{}
	botBridgeHooks(env, src)
	if err := env.codeRequest(f.request(f.user).Context(), codeScriptStep{Op: "code_request", Project: "shop", Mode: "factory", Text: "Fix it"}); err != nil {
		t.Fatal(err)
	}
	if len(cf.opened) != 1 || cf.opened[0] != "shop" {
		t.Fatalf("opened %v", cf.opened)
	}
}

// botCodeFastWatch makes the Factory watcher poll quickly.
func botCodeFastWatch(t *testing.T) {
	t.Helper()
	old := botCodeWatchEvery
	botCodeWatchEvery = 20 * time.Millisecond
	t.Cleanup(func() { botCodeWatchEvery = old })
}

// botWaitInbox waits until the Bot's inbox has a message containing want.
func botWaitInbox(t *testing.T, f *botFixture, b *botTeam, want string) []string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		run := f.run(b)
		for _, m := range run.Inbox {
			if strings.Contains(m, want) {
				return run.Inbox
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no inbox message %q: %v", want, run.Inbox)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestCodeRequestNormalReportsFinished(t *testing.T) {
	botBridgeNoDrive(t)
	f := newBotFixture(t)
	newBotCodeFixture(t)
	var mu sync.Mutex
	var specs []codeTurnSpec
	old := codeRunTurn
	codeRunTurn = func(_ codeTurnContext, spec codeTurnSpec) codeTurnResult {
		mu.Lock()
		specs = append(specs, spec)
		mu.Unlock()
		return codeTurnResult{FinalText: "Login fixed.\nThe form validates now."}
	}
	t.Cleanup(func() { codeRunTurn = old })
	src := f.newBot(store.BotScopePersonal, "Scout", false, nil)
	item, sid, err := botCodeRequest(f.request(f.user).Context(), src, botCodeReq{Target: "new", Request: "Fix the login bug"})
	if err != nil {
		t.Fatal(err)
	}
	botWaitInbox(t, f, src, "**Code Cloud** finished: Login fixed.")
	inbox := botWaitInbox(t, f, src, "[Open in Code Cloud](#/code/s/"+sid+")")
	_ = inbox
	it := f.run(src).Item(item.ID)
	if it.Status != process.ItemDone || it.External.State != process.ExternalDone || it.External.Note != "Login fixed." || !strings.Contains(it.Answer, "validates") {
		t.Fatalf("item %+v %+v", it, it.External)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(specs) != 1 || specs[0].SessionID != sid || specs[0].Message != "Fix the login bug" || specs[0].Kind != codeTurnNormal || specs[0].AppName != CodeCloudAppName {
		t.Fatalf("turns %+v", specs)
	}
	if _, running := botCodeWatchers.Load(sid); running {
		t.Fatal("the finished turn is still registered")
	}
}

func TestCodeRequestNormalReportsFailure(t *testing.T) {
	botBridgeNoDrive(t)
	f := newBotFixture(t)
	newBotCodeFixture(t)
	old := codeRunTurn
	codeRunTurn = func(codeTurnContext, codeTurnSpec) codeTurnResult {
		return codeTurnResult{Err: fmt.Errorf("model unavailable")}
	}
	t.Cleanup(func() { codeRunTurn = old })
	src := f.newBot(store.BotScopePersonal, "Scout", false, nil)
	item, _, err := botCodeRequest(f.request(f.user).Context(), src, botCodeReq{Target: "new", Request: "Fix it"})
	if err != nil {
		t.Fatal(err)
	}
	botWaitInbox(t, f, src, "**Code Cloud** failed: model unavailable")
	it := f.run(src).Item(item.ID)
	if it.Status != process.ItemCancelled || it.External.State != process.ExternalFailed {
		t.Fatalf("item %+v %+v", it, it.External)
	}
}

func TestCodeRequestFactoryReportsApprovalAndFailure(t *testing.T) {
	botBridgeNoDrive(t)
	botCodeFastWatch(t)
	f := newBotFixture(t)
	cf := newBotCodeFixture(t)
	src := f.newBot(store.BotScopePersonal, "Scout", false, nil)
	ctx := context.Background()
	sid := "code-" + cf.project.ID[:8]
	if err := cf.projects.BindSession(ctx, &store.CodeSessionBinding{SessionID: sid, ProjectID: cf.project.ID, Role: store.CodeSessionProject}); err != nil {
		t.Fatal(err)
	}
	pack := softwarePack(t)
	run := process.NewRun(pack, "r1", "Add a coupon field", pack.Tracks[0].ID, nil, "coupon", time.Now())
	run.Gates = append(run.Gates, process.Gate{ID: "G-1", Kind: "REQ", Status: process.GatePending, RaisedAt: time.Now()})
	rec, _ := cf.projects.GetProcess(ctx, sid)
	if err := codeSaveRun(ctx, cf.projects, sid, rec, run); err != nil {
		t.Fatal(err)
	}
	item, got, err := botCodeRequest(f.request(f.user).Context(), src, botCodeReq{Target: "shop", Mode: "factory", Request: "Add a coupon field"})
	if err != nil || got != sid {
		t.Fatalf("request %v %s", err, got)
	}
	label := pack.KindLabel("REQ")
	botWaitInbox(t, f, src, "**Code Cloud** needs your approval: "+label)
	// Several more polls report it only once.
	time.Sleep(150 * time.Millisecond)
	n := 0
	for _, m := range f.run(src).Inbox {
		if strings.Contains(m, "needs your approval") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("approval reported %d times: %v", n, f.run(src).Inbox)
	}
	if it := f.run(src).Item(item.ID); it.External.State != process.ExternalNeedsApproval || len(it.External.Gates) != 1 || it.External.Gates[0] != "G-1" || it.External.Note != label {
		t.Fatalf("item %+v", it.External)
	}
	// The user approves in Code Cloud: the item goes back to working.
	if _, _, err := codeUpdateRun(ctx, cf.projects, sid, func(r *process.Run) (bool, error) {
		r.Gates[0].Status = process.GateApproved
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for f.run(src).Item(item.ID).External.State != process.ExternalWorking {
		if time.Now().After(deadline) {
			t.Fatalf("state after approval %+v", f.run(src).Item(item.ID).External)
		}
		time.Sleep(10 * time.Millisecond)
	}
	// The run fails: the Bot is told and the item is cancelled.
	if _, _, err := codeUpdateRun(ctx, cf.projects, sid, func(r *process.Run) (bool, error) {
		r.Status, r.Error = process.RunFailed, "the developer gave up"
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	botWaitInbox(t, f, src, "**Code Cloud** failed: the developer gave up · [Open in Code Cloud](#/code/s/"+sid+")")
	it := f.run(src).Item(item.ID)
	if it.Status != process.ItemCancelled || it.External.State != process.ExternalFailed {
		t.Fatalf("item %+v %+v", it, it.External)
	}
}

func TestCodeRequestNormalCutOffByRestart(t *testing.T) {
	botBridgeNoDrive(t)
	f := newBotFixture(t)
	newBotCodeFixture(t)
	src := f.newBot(store.BotScopePersonal, "Scout", false, nil)
	ctx := f.request(f.user).Context()
	item, err := botTrackExternal(ctx, src, "Code Cloud · new session: x", process.ExternalRef{Type: process.ExternalCode, SessionID: "code-lost", Mode: process.ExternalModeNormal, State: process.ExternalWorking})
	if err != nil {
		t.Fatal(err)
	}
	botRearmCodeWatchers(ctx, src)
	botWaitInbox(t, f, src, "cut off by a server restart")
	if it := f.run(src).Item(item.ID); it.Status != process.ItemCancelled || it.External.State != process.ExternalFailed {
		t.Fatalf("item %+v", it.External)
	}
	// Re-arming again does nothing.
	n := len(f.run(src).Inbox)
	botRearmCodeWatchers(ctx, src)
	time.Sleep(50 * time.Millisecond)
	if len(f.run(src).Inbox) != n {
		t.Fatal("re-armed twice")
	}
}

func TestCodeRequestFollowUpInSameSession(t *testing.T) {
	botBridgeNoDrive(t)
	f := newBotFixture(t)
	cf := newBotCodeFixture(t)
	var mu sync.Mutex
	var turns []codeTurnSpec
	codeRunTurn = func(_ codeTurnContext, spec codeTurnSpec) codeTurnResult {
		mu.Lock()
		turns = append(turns, spec)
		mu.Unlock()
		return codeTurnResult{FinalText: "Done: " + spec.Message}
	}
	src := f.newBot(store.BotScopePersonal, "Scout", false, nil)
	ctx := f.request(f.user).Context()
	first, sid, err := botCodeRequest(ctx, src, botCodeReq{Target: "new", Request: "Build a Pong game"})
	if err != nil {
		t.Fatal(err)
	}
	// While the first request runs, the session is busy.
	if _, _, err := botCodeRequest(ctx, src, botCodeReq{Target: first.ID, Request: "Add levels"}); err == nil || !strings.Contains(err.Error(), "still working") {
		t.Fatalf("busy session accepted: %v", err)
	}
	botWaitInbox(t, f, src, "finished: Done: Build a Pong game")
	// By item id: the same session, no new session opened.
	next, got, err := botCodeRequest(ctx, src, botCodeReq{Target: first.ID, Request: "Add Easy, Normal and Hard levels"})
	if err != nil || got != sid {
		t.Fatalf("follow-up %v %s want %s", err, got, sid)
	}
	if next.ID == first.ID || next.External.SessionID != sid || !strings.Contains(next.Title, "follow-up") {
		t.Fatalf("follow-up item %+v", next)
	}
	botWaitInbox(t, f, src, "finished: Done: Add Easy, Normal and Hard levels")
	// By session id too.
	if _, got, err := botCodeRequest(ctx, src, botCodeReq{Target: sid, Request: "Make the ball faster"}); err != nil || got != sid {
		t.Fatalf("by session id %v %s", err, got)
	}
	botWaitInbox(t, f, src, "finished: Done: Make the ball faster")
	cf.mu.Lock()
	opened, resumed := len(cf.opened), append([]string(nil), cf.resumed...)
	cf.mu.Unlock()
	if opened != 1 || len(resumed) != 2 || resumed[0] != sid {
		t.Fatalf("opened %d resumed %v", opened, resumed)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(turns) != 3 || turns[1].SessionID != sid {
		t.Fatalf("turns %+v", turns)
	}
	// code_options lists the session for follow-ups.
	raw, _ := json.Marshal(botCodeOptionsFor(ctx, src))
	if !strings.Contains(string(raw), `"session":"`+sid+`"`) {
		t.Fatalf("options lack the session: %s", raw)
	}
}

func TestCodeRequestFollowUpOnlyOwnSessions(t *testing.T) {
	botBridgeNoDrive(t)
	f := newBotFixture(t)
	cf := newBotCodeFixture(t)
	src := f.newBot(store.BotScopePersonal, "Scout", false, nil)
	other := f.newBot(store.BotScopePersonal, "Other", false, nil)
	ctx := f.request(f.user).Context()
	_, sid, err := botCodeRequest(ctx, other, botCodeReq{Target: "new", Request: "Build it"})
	if err != nil {
		t.Fatal(err)
	}
	botWaitInbox(t, f, other, "finished")
	// Another Bot's session (and any session not on this Bot's board) is
	// not a target: it is read as a project name and refused.
	for _, target := range []string{sid, "TK-1", "code-unknown"} {
		if _, _, err := botCodeRequest(ctx, src, botCodeReq{Target: target, Request: "Change it"}); err == nil || !strings.Contains(err.Error(), "no Code Cloud project") {
			t.Fatalf("foreign target %q accepted: %v", target, err)
		}
	}
	cf.mu.Lock()
	defer cf.mu.Unlock()
	if len(cf.opened) != 1 || len(cf.resumed) != 0 || len(f.run(src).Items) != 0 {
		t.Fatalf("a refused follow-up left work: opened %v resumed %v", cf.opened, cf.resumed)
	}
}

func TestCodeRequestFactoryFollowUpRefusedWhileRunOpen(t *testing.T) {
	botBridgeNoDrive(t)
	f := newBotFixture(t)
	cf := newBotCodeFixture(t)
	src := f.newBot(store.BotScopePersonal, "Scout", false, nil)
	ctx := f.request(f.user).Context()
	sid := "code-" + cf.project.ID[:8]
	item, err := botTrackExternal(ctx, src, "Code Cloud · shop: x", process.ExternalRef{Type: process.ExternalCode, SessionID: sid, ProjectID: cf.project.ID, Name: "shop", Mode: process.ExternalModeNormal, State: process.ExternalDone})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agentteam.Update(ctx, src.runStore(), src.bot.SessionID, func(r *process.Run) (bool, error) {
		return len(r.CloseExternal(botCodeMatch(sid), "ok", "", time.Now())) > 0, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := cf.projects.BindSession(context.Background(), &store.CodeSessionBinding{SessionID: sid, ProjectID: cf.project.ID, Role: store.CodeSessionProject}); err != nil {
		t.Fatal(err)
	}
	pack := softwarePack(t)
	run := process.NewRun(pack, "r1", "x", pack.Tracks[0].ID, nil, "x", time.Now())
	rec, _ := cf.projects.GetProcess(context.Background(), sid)
	if err := codeSaveRun(context.Background(), cf.projects, sid, rec, run); err != nil {
		t.Fatal(err)
	}
	if _, _, err := botCodeRequest(ctx, src, botCodeReq{Target: item.ID, Mode: "factory", Request: "Add a page"}); err == nil || !strings.Contains(err.Error(), "still open") {
		t.Fatalf("factory follow-up with an open run accepted: %v", err)
	}
	// Once the run is finished, a new Factory run starts in the same session.
	if _, _, err := codeUpdateRun(context.Background(), cf.projects, sid, func(r *process.Run) (bool, error) {
		r.Status = process.RunDelivered
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	next, got, err := botCodeRequest(ctx, src, botCodeReq{Target: item.ID, Mode: "factory", Request: "Add a page"})
	if err != nil || got != sid || next.External.ProjectID != cf.project.ID || next.External.Process != process.DefaultPackID {
		t.Fatalf("factory follow-up %v %s %+v", err, got, next)
	}
}

// botCodeSetFollower makes another replica (owner) follow the item of sid
// until until.
func botCodeSetFollower(t *testing.T, f *botFixture, b *botTeam, sid, owner string, until time.Time) {
	t.Helper()
	if _, err := agentteam.Update(context.Background(), b.runStore(), b.bot.SessionID, func(r *process.Run) (bool, error) {
		it := r.ExternalItem(botCodeMatch(sid))
		if it == nil {
			return false, fmt.Errorf("no open item for %s", sid)
		}
		u := until
		it.External.Follower, it.External.FollowUntil = owner, &u
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCodeRequestRearmLeavesTurnOfAnotherReplica(t *testing.T) {
	botBridgeNoDrive(t)
	f := newBotFixture(t)
	newBotCodeFixture(t)
	src := f.newBot(store.BotScopePersonal, "Scout", false, nil)
	ctx := f.request(f.user).Context()
	item, err := botTrackExternal(ctx, src, "Code Cloud · new session: x", process.ExternalRef{Type: process.ExternalCode, SessionID: "code-elsewhere", Mode: process.ExternalModeNormal, State: process.ExternalWorking})
	if err != nil {
		t.Fatal(err)
	}
	// The turn runs on another replica, which holds a live follow lease.
	botCodeSetFollower(t, f, src, "code-elsewhere", "replica-b", time.Now().Add(time.Minute))
	botRearmCodeWatchers(ctx, src)
	time.Sleep(100 * time.Millisecond)
	if it := f.run(src).Item(item.ID); it.Status.Closed() || it.External.State != process.ExternalWorking || len(f.run(src).Inbox) != 0 {
		t.Fatalf("a turn running on another replica was reported cut off: %+v %v", it.External, f.run(src).Inbox)
	}
	// Once that replica's lease runs out, the turn was cut off.
	botCodeSetFollower(t, f, src, "code-elsewhere", "replica-b", time.Now().Add(-time.Second))
	botCodeRearmed.Delete(src.bot.SessionID)
	botRearmCodeWatchers(ctx, src)
	botWaitInbox(t, f, src, "cut off by a server restart")
	if it := f.run(src).Item(item.ID); it.Status != process.ItemCancelled {
		t.Fatalf("item %+v", it)
	}
}

func TestCodeRequestFactoryWatchedByOneReplica(t *testing.T) {
	botBridgeNoDrive(t)
	botCodeFastWatch(t)
	f := newBotFixture(t)
	cf := newBotCodeFixture(t)
	src := f.newBot(store.BotScopePersonal, "Scout", false, nil)
	ctx := context.Background()
	sid := "code-" + cf.project.ID[:8]
	if err := cf.projects.BindSession(ctx, &store.CodeSessionBinding{SessionID: sid, ProjectID: cf.project.ID, Role: store.CodeSessionProject}); err != nil {
		t.Fatal(err)
	}
	pack := softwarePack(t)
	run := process.NewRun(pack, "r1", "x", pack.Tracks[0].ID, nil, "x", time.Now())
	run.Gates = append(run.Gates, process.Gate{ID: "G-1", Kind: "REQ", Status: process.GatePending, RaisedAt: time.Now()})
	rec, _ := cf.projects.GetProcess(ctx, sid)
	if err := codeSaveRun(ctx, cf.projects, sid, rec, run); err != nil {
		t.Fatal(err)
	}
	if _, err := botTrackExternal(f.request(f.user).Context(), src, "Code Cloud · shop: x", process.ExternalRef{Type: process.ExternalCode, SessionID: sid, ProjectID: cf.project.ID, Mode: process.ExternalModeFactory, State: process.ExternalWorking}); err != nil {
		t.Fatal(err)
	}
	// Replica B watches the run: this process stands by and reports nothing.
	botCodeSetFollower(t, f, src, sid, "replica-b", time.Now().Add(time.Minute))
	wctx, cancel := context.WithCancel(f.request(f.user).Context())
	done := make(chan struct{})
	go func() { defer close(done); botWatchCodeRun(wctx, src, sid) }()
	time.Sleep(150 * time.Millisecond)
	if n := len(f.run(src).Inbox); n != 0 {
		t.Fatalf("standby replica reported: %v", f.run(src).Inbox)
	}
	// B stops; this process takes over and reports the gate once.
	botCodeSetFollower(t, f, src, sid, "replica-b", time.Now().Add(-time.Second))
	botWaitInbox(t, f, src, "needs your approval")
	time.Sleep(150 * time.Millisecond)
	n := 0
	for _, m := range f.run(src).Inbox {
		if strings.Contains(m, "needs your approval") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("approval reported %d times", n)
	}
	// A watcher in another process that already saw the gate (Gates on the
	// item) does not report it again: botCodeReportGates checks in the update.
	botCodeReportGates(f.request(f.user).Context(), src, sid, []string{"Requirements"}, []string{"G-1"})
	n = 0
	for _, m := range f.run(src).Inbox {
		if strings.Contains(m, "needs your approval") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("duplicate gate report: %d", n)
	}
	cancel()
	<-done
}

func TestCodeRequestWatcherGiveUpClosesItem(t *testing.T) {
	botBridgeNoDrive(t)
	botCodeFastWatch(t)
	f := newBotFixture(t)
	newBotCodeFixture(t)
	oldFails := botCodeWatchFails
	botCodeWatchFails = 2
	t.Cleanup(func() { botCodeWatchFails = oldFails })
	src := f.newBot(store.BotScopePersonal, "Scout", false, nil)
	ctx := f.request(f.user).Context()
	// The Factory run of this session cannot be found.
	item, err := botTrackExternal(ctx, src, "Code Cloud · new session: x", process.ExternalRef{Type: process.ExternalCode, SessionID: "code-gone", Mode: process.ExternalModeFactory, State: process.ExternalWorking})
	if err != nil {
		t.Fatal(err)
	}
	botWatchCodeRun(ctx, src, "code-gone")
	botWaitInbox(t, f, src, "lost track of the Factory run")
	if it := f.run(src).Item(item.ID); it.Status != process.ItemCancelled || it.External.State != process.ExternalFailed {
		t.Fatalf("item after give-up %+v %+v", it, it.External)
	}
	// The session can be targeted again.
	if _, err := botCodePriorSession(f.run(src), item.ID); err != nil {
		t.Fatalf("session still blocked: %v", err)
	}
	// The maximum watch time also closes the item.
	oldMax := botCodeWatchMax
	botCodeWatchMax = time.Millisecond
	t.Cleanup(func() { botCodeWatchMax = oldMax })
	item2, err := botTrackExternal(ctx, src, "Code Cloud · new session: y", process.ExternalRef{Type: process.ExternalCode, SessionID: "code-slow", Mode: process.ExternalModeFactory, State: process.ExternalWorking})
	if err != nil {
		t.Fatal(err)
	}
	botWatchCodeRun(ctx, src, "code-slow")
	botWaitInbox(t, f, src, "stopped following the Factory run")
	if it := f.run(src).Item(item2.ID); it.Status != process.ItemCancelled {
		t.Fatalf("item after max %+v", it)
	}
}

func TestCodeRequestFailureClosesItemWhenRunNotOpen(t *testing.T) {
	botBridgeNoDrive(t)
	f := newBotFixture(t)
	newBotCodeFixture(t)
	src := f.newBot(store.BotScopePersonal, "Scout", false, nil)
	ctx := f.request(f.user).Context()
	item, err := botTrackExternal(ctx, src, "Code Cloud · new session: x", process.ExternalRef{Type: process.ExternalCode, SessionID: "code-x", Mode: process.ExternalModeNormal, State: process.ExternalWorking})
	if err != nil {
		t.Fatal(err)
	}
	// The Bot's run is paused, then the request fails.
	if _, err := agentteam.Update(ctx, src.runStore(), src.bot.SessionID, func(r *process.Run) (bool, error) {
		return r.Pause() == nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	botCodeReport(ctx, src, "code-x", process.ExternalFailed, "model unavailable")
	if it := f.run(src).Item(item.ID); it.Status != process.ItemCancelled || it.External.State != process.ExternalFailed {
		t.Fatalf("item %+v %+v (run %s)", it, it.External, f.run(src).Status)
	}
}

func TestCodeRequestConcurrentSameSession(t *testing.T) {
	botBridgeNoDrive(t)
	f := newBotFixture(t)
	newBotCodeFixture(t)
	release := make(chan struct{})
	codeRunTurn = func(_ codeTurnContext, spec codeTurnSpec) codeTurnResult {
		<-release
		return codeTurnResult{FinalText: "Done: " + spec.Message}
	}
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	src := f.newBot(store.BotScopePersonal, "Scout", false, nil)
	ctx := f.request(f.user).Context()
	// A finished first request leaves a session to follow up in.
	close(release)
	first, sid, err := botCodeRequest(ctx, src, botCodeReq{Target: "new", Request: "Build it"})
	if err != nil {
		t.Fatal(err)
	}
	botWaitInbox(t, f, src, "finished: Done: Build it")
	release = make(chan struct{})
	// Two follow-ups at once: only one is accepted.
	var wg sync.WaitGroup
	var mu sync.Mutex
	var ok, refused int
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _, err := botCodeRequest(ctx, src, botCodeReq{Target: first.ID, Request: fmt.Sprintf("Change %d", i)})
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				ok++
			} else if strings.Contains(err.Error(), "still working") {
				refused++
			} else {
				t.Errorf("follow-up %d: %v", i, err)
			}
		}(i)
	}
	wg.Wait()
	if ok != 1 || refused != 3 {
		t.Fatalf("accepted %d, refused %d", ok, refused)
	}
	open := 0
	for _, it := range f.run(src).Items {
		if it.External != nil && it.External.SessionID == sid && !it.Status.Closed() {
			open++
		}
	}
	if open != 1 {
		t.Fatalf("%d open items for the session", open)
	}
	close(release)
	botWaitInbox(t, f, src, "finished: Done: Change")
}

func TestCodeRequestStaleNormalItemReportedOnFollowUp(t *testing.T) {
	botBridgeNoDrive(t)
	f := newBotFixture(t)
	newBotCodeFixture(t)
	src := f.newBot(store.BotScopePersonal, "Scout", false, nil)
	ctx := f.request(f.user).Context()
	old, err := botTrackExternal(ctx, src, "Code Cloud · new session: x", process.ExternalRef{Type: process.ExternalCode, SessionID: "code-stale", Name: "new session", Mode: process.ExternalModeNormal, State: process.ExternalWorking})
	if err != nil {
		t.Fatal(err)
	}
	// Its follower is gone and its turn runs nowhere.
	botCodeSetFollower(t, f, src, "code-stale", "replica-b", time.Now().Add(-time.Second))
	next, sid, err := botCodeRequest(ctx, src, botCodeReq{Target: old.ID, Request: "Try again"})
	if err != nil || sid != "code-stale" {
		t.Fatalf("follow-up %v %s", err, sid)
	}
	botWaitInbox(t, f, src, old.ID+" was cut off by a server restart")
	if it := f.run(src).Item(old.ID); it.Status != process.ItemCancelled {
		t.Fatalf("stale item %+v", it)
	}
	botWaitInbox(t, f, src, "finished: Done.")
	_ = next
}

func TestBotCodeRearmCandidate(t *testing.T) {
	pack := softwarePack(t)
	mk := func(until *time.Time, closed bool) *store.AgentRunRecord {
		r := process.NewRun(pack, "r", "x", pack.Tracks[0].ID, nil, "bot", time.Now())
		r.Owner = &process.RunOwner{UserID: "u1", OrgSlug: "acme"}
		it, err := r.TrackExternal(botTrackKind(&r.Pack), "Code Cloud · x", process.ExternalRef{Type: process.ExternalCode, SessionID: "s1", Mode: process.ExternalModeFactory, Follower: "a", FollowUntil: until}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if closed {
			r.CloseExternal(botCodeMatch(it.External.SessionID), "ok", "", time.Now())
		}
		raw, _ := json.Marshal(r)
		return &store.AgentRunRecord{ID: "m", UserID: "u1", Run: raw}
	}
	past, future := time.Now().Add(-time.Second), time.Now().Add(time.Minute)
	if o, ok := BotCodeRearmCandidate(mk(&past, false), "acme", "", time.Now()); !ok || o.UserID != "u1" {
		t.Fatalf("expired follower not a candidate: %v %+v", ok, o)
	}
	if _, ok := BotCodeRearmCandidate(mk(&future, false), "acme", "", time.Now()); ok {
		t.Fatal("live follower is a candidate")
	}
	if _, ok := BotCodeRearmCandidate(mk(&past, true), "acme", "", time.Now()); ok {
		t.Fatal("closed item is a candidate")
	}
}
