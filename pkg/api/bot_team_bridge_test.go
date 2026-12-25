package api

import (
	"context"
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
	requests []string
}

func newBotCodeFixture(t *testing.T) *botCodeFixture {
	t.Helper()
	cf := &botCodeFixture{projects: newMemCodeProjects()}
	cf.project = &store.CodeProject{Name: "shop", Slug: "tester-shop", RepoOwner: "tester", RepoName: "shop", CloneURL: "https://gh.example/tester/shop.git", CurrentEnv: 1, Status: store.CodeProjectReady}
	if err := cf.projects.CreateProject(context.Background(), cf.project); err != nil {
		t.Fatal(err)
	}
	oldEnabled, oldOpen, oldStart := codeCloudEnabledFn, botOpenCodeSession, botStartCodeRun
	codeCloudEnabledFn = func() bool { return true }
	codeProjectStoreOverride = cf.projects
	botOpenCodeSession = func(_ *http.Request, p *store.CodeProject, _ string) (string, error) { return "code-" + p.ID[:8], nil }
	botStartCodeRun = func(_ context.Context, sid, request, _ string, _ bool, req process.ExternalRef) error {
		cf.mu.Lock()
		defer cf.mu.Unlock()
		cf.started = append(cf.started, req)
		cf.requests = append(cf.requests, sid+": "+request)
		return nil
	}
	t.Cleanup(func() {
		codeCloudEnabledFn, botOpenCodeSession, botStartCodeRun = oldEnabled, oldOpen, oldStart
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
	item, sid, err := botCodeRequest(ctx, src, "shop", "Add a coupon field to checkout", "")
	if err != nil {
		t.Fatal(err)
	}
	if item.External == nil || item.External.Type != process.ExternalCode || item.External.SessionID != sid || item.External.ProjectID != cf.project.ID {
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
	if _, _, err := botCodeRequest(ctx, src, "nope", "x", ""); err == nil || !strings.Contains(err.Error(), "shop") {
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
	_, _, err := botCodeRequest(f.request(f.user).Context(), src, "shop", "Add a coupon field", "")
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
	if it.Status != process.ItemDone || it.External.URL != "https://gh.example/tester/shop/pull/7" {
		t.Fatalf("item %+v %+v", it, it.External)
	}
	if last := run.Inbox[len(run.Inbox)-1]; !strings.Contains(last, "**Code Cloud** delivered · PR https://gh.example/tester/shop/pull/7") || !strings.Contains(last, "Coupon field added.") {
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
