package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"google.golang.org/adk/session"

	"github.com/SAP/astonish/pkg/agentteam"
	"github.com/SAP/astonish/pkg/process"
	"github.com/SAP/astonish/pkg/store"
)

// TestBotWorkViewListsWorks: a Bot run requires works and the team view
// lists them with their progress, the items and handoffs carrying their work.
func TestBotWorkViewListsWorks(t *testing.T) {
	f := newBotFixture(t)
	bt := f.newBot(store.BotScopePersonal, "Travel", false, nil)
	ctx := f.request(f.user).Context()
	if !f.run(bt).WorksRequired {
		t.Fatal("a new Bot run must require works")
	}
	items, err := agentteam.CreateItemsWithWork(ctx, bt.runStore(), bt.bot.SessionID, []agentteam.ItemArg{
		{Kind: "TASK", Title: "plan lisbon", Owner: "generalist", Work: "lisbon", WorkTitle: "Lisbon trip"},
		{Kind: "TASK", Title: "plan porto", Owner: "generalist", Work: "porto", WorkTitle: "Porto trip"},
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, ref, err := agentteam.Assign(ctx, bt.runStore(), bt.bot.SessionID, "generalist", []string{items[0].ID}, "go"); err != nil || ref != nil {
		t.Fatalf("assign: %v %v", err, ref)
	}
	view, err := botTeamView(ctx, bt)
	if err != nil || view.Run == nil {
		t.Fatalf("view: %v", err)
	}
	got := map[string]CodeProcessWorkView{}
	for _, w := range view.Run.Works {
		got[w.ID] = w
	}
	if got["lisbon"].Title != "Lisbon trip" || got["porto"].Title != "Porto trip" || got["lisbon"].Status != string(process.WorkActive) || got["lisbon"].Total != 1 {
		t.Fatalf("works %+v", view.Run.Works)
	}
	for _, it := range view.Run.Items {
		if it.Work == "" {
			t.Fatalf("item without work %+v", it)
		}
	}
	if len(view.Run.Handoffs) != 1 || view.Run.Handoffs[0].Work != "lisbon" {
		t.Fatalf("handoffs %+v", view.Run.Handoffs)
	}
	raw, _ := json.Marshal(view)
	if !strings.Contains(string(raw), `"works":[`) {
		t.Fatalf("json has no works: %s", raw)
	}
}

// TestCodeProcessViewHasNoWorks: Code Cloud runs never get a works list.
func TestCodeProcessViewHasNoWorks(t *testing.T) {
	p, err := process.Builtin("assistant")
	if err != nil {
		t.Fatal(err)
	}
	run := process.NewRun(p, "r1", "help", p.Tracks[0].ID, nil, "feature", time.Now())
	if _, err := run.CreateItem("TASK", "one", "", "generalist", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	v := codeProcessViewOf(&store.CodeProcessRecord{}, run, true, nil)
	if v.Run.Works != nil {
		t.Fatalf("works %+v", v.Run.Works)
	}
	raw, _ := json.Marshal(v)
	if strings.Contains(string(raw), `"works"`) {
		t.Fatalf("Code Cloud view must not carry works: %s", raw)
	}
}

// TestScriptWritesAllowSubfolders: a scripted role can write into a work's
// outputs folder; paths that leave it are refused.
func TestScriptWritesAllowSubfolders(t *testing.T) {
	ok := json.RawMessage(`[{"op":"assign","role":"generalist","items":["t"],"report":{"status":"done","summary":"s"},"writes":{"lisbon/Plan.md":"# x"}}]`)
	if _, err := codeParseScript(ok); err != nil {
		t.Fatalf("subfolder refused: %v", err)
	}
	for _, bad := range []string{"../x.md", "/abs.md", "a/../b.md", ""} {
		raw, _ := json.Marshal([]map[string]any{{"op": "assign", "role": "generalist", "items": []string{"t"},
			"report": map[string]any{"status": "done", "summary": "s"}, "writes": map[string]string{bad: "x"}}})
		if _, err := codeParseScript(raw); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
}

func botWorkDelete(f *botFixture, bt *botTeam, work string) *httptest.ResponseRecorder {
	base := f.request(f.user)
	r := httptest.NewRequest(http.MethodDelete, "/api/studio/bots/"+bt.bot.ID+"/works/"+work, nil).WithContext(base.Context())
	r = mux.SetURLVars(r, map[string]string{"id": bt.bot.ID, "work": work})
	w := httptest.NewRecorder()
	BotWorkDeleteHandler(w, r)
	return w
}

// stubWorkFiles records the file removals the handler asks for.
func stubWorkFiles(t *testing.T) *[]string {
	t.Helper()
	var calls []string
	old := botRemoveWorkFilesFor
	botRemoveWorkFilesFor = func(_ *http.Request, _ *botTeam, dir string, c process.WorkCleanup) error {
		s, err := botRemoveWorkScript("/root/workspace", dir, c)
		if err != nil {
			return err
		}
		calls = append(calls, s)
		return nil
	}
	t.Cleanup(func() { botRemoveWorkFilesFor = old })
	return &calls
}

// twoWorkBot is a Bot with works lisbon and porto, each with a generalist
// session; lisbon's task is done.
func twoWorkBot(t *testing.T, f *botFixture) (*botTeam, []string) {
	t.Helper()
	bt := f.newBot(store.BotScopePersonal, "Trips", false, nil)
	r := f.request(f.user)
	ctx := r.Context()
	svc := store.FromRequest(r)
	if _, err := svc.PersonalSessions.Create(ctx, &session.CreateRequest{AppName: BotAppName, UserID: f.user, SessionID: bt.bot.SessionID}); err != nil {
		t.Fatal(err)
	}
	role := &process.RoleSpec{ID: "generalist", Name: "Generalist"}
	var sids []string
	for _, w := range []string{"lisbon", "porto"} {
		sid, err := botEnsureRoleSession(r, bt, role, w, "")
		if err != nil {
			t.Fatal(err)
		}
		sids = append(sids, sid)
	}
	items, err := agentteam.CreateItemsWithWork(ctx, bt.runStore(), bt.bot.SessionID, []agentteam.ItemArg{
		{Kind: "TASK", Title: "plan lisbon", Owner: "generalist", Work: "lisbon", WorkTitle: "Lisbon trip"},
		{Kind: "TASK", Title: "plan porto", Owner: "generalist", Work: "porto", WorkTitle: "Porto trip"},
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agentteam.Update(ctx, bt.runStore(), bt.bot.SessionID, func(run *process.Run) (bool, error) {
		rs := run.Role("generalist")
		rs.SetSession("lisbon", sids[0])
		rs.SetSession("porto", sids[1])
		h, err := run.Assign("generalist", []string{items[0].ID}, "go", time.Now())
		if err != nil {
			return false, err
		}
		if err := run.StartHandoff(h.ID, time.Now()); err != nil {
			return false, err
		}
		_, err = run.ApplyReport(h.ID, process.Report{Status: process.ReportDone, Summary: "ok", Artifacts: []process.ArtifactRef{{Name: "lisbon/Plan.md"}}}, time.Now())
		return true, err
	}); err != nil {
		t.Fatal(err)
	}
	return bt, sids
}

func TestBotWorkDeleteRemovesSessionsAndKeepsOther(t *testing.T) {
	calls := stubWorkFiles(t)
	f := newBotFixture(t)
	bt, sids := twoWorkBot(t, f)
	w := botWorkDelete(f, bt, "lisbon")
	if w.Code != http.StatusOK {
		t.Fatalf("HTTP %d %s", w.Code, w.Body)
	}
	r := f.request(f.user)
	svc := store.FromRequest(r)
	if resp, err := svc.PersonalSessions.Get(r.Context(), &session.GetRequest{AppName: BotAppName, UserID: f.user, SessionID: sids[0]}); err == nil && resp != nil && resp.Session != nil {
		t.Fatal("the deleted work's session survived")
	}
	if resp, err := svc.PersonalSessions.Get(r.Context(), &session.GetRequest{AppName: BotAppName, UserID: f.user, SessionID: sids[1]}); err != nil || resp == nil || resp.Session == nil {
		t.Fatalf("the other work's session was deleted: %v", err)
	}
	run := f.run(bt)
	if len(run.Works) != 1 || run.Works[0].ID != "porto" || run.Roles["generalist"].SessionFor("lisbon") != "" {
		t.Fatalf("works %+v roles %+v", run.Works, run.Roles["generalist"])
	}
	for _, it := range run.Items {
		if it.Work == "lisbon" {
			t.Fatalf("item kept: %+v", it)
		}
	}
	if len(run.Notices) == 0 || !strings.Contains(run.Notices[len(run.Notices)-1], "deleted the work lisbon (Lisbon trip)") {
		t.Fatalf("notice %v", run.Notices)
	}
	if len(*calls) != 1 || !strings.Contains((*calls)[0], `D="$O"/'lisbon'`) {
		t.Fatalf("file removal %q", *calls)
	}
	if run.WorkCleanupPending("lisbon") {
		t.Fatal("the cleanup stayed recorded after the files were removed")
	}
	if w.Header().Get(botWorkFilesHeader) != "true" {
		t.Fatalf("files header %q", w.Header().Get(botWorkFilesHeader))
	}
	if !strings.Contains(w.Body.String(), `"works":[`) {
		t.Fatalf("response is not the team view: %s", w.Body)
	}
}

func TestBotWorkDeleteRefusedWhileRunning(t *testing.T) {
	calls := stubWorkFiles(t)
	f := newBotFixture(t)
	bt, _ := twoWorkBot(t, f)
	ctx := f.request(f.user).Context()
	if _, err := agentteam.Update(ctx, bt.runStore(), bt.bot.SessionID, func(run *process.Run) (bool, error) {
		var id string
		for _, it := range run.Items {
			if it.Work == "porto" {
				id = it.ID
			}
		}
		_, err := run.Assign("generalist", []string{id}, "go", time.Now())
		return true, err
	}); err != nil {
		t.Fatal(err)
	}
	before := f.run(bt)
	w := botWorkDelete(f, bt, "porto")
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "An agent is working on this work") {
		t.Fatalf("HTTP %d %s", w.Code, w.Body)
	}
	after := f.run(bt)
	if len(after.Items) != len(before.Items) || len(after.Works) != 2 || len(*calls) != 0 {
		t.Fatalf("a refused delete changed something: %d→%d items, works %+v, calls %v", len(before.Items), len(after.Items), after.Works, *calls)
	}
}

func TestBotWorkDeleteUnknown404AndBadSlug400(t *testing.T) {
	stubWorkFiles(t)
	f := newBotFixture(t)
	bt, _ := twoWorkBot(t, f)
	if w := botWorkDelete(f, bt, "nope"); w.Code != http.StatusNotFound {
		t.Fatalf("unknown: HTTP %d %s", w.Code, w.Body)
	}
	for _, bad := range []string{"..", "a%2Fb", "-x"} {
		if w := botWorkDelete(f, bt, bad); w.Code != http.StatusBadRequest {
			t.Fatalf("%q: HTTP %d %s", bad, w.Code, w.Body)
		}
	}
}

// A failed file removal keeps the cleanup on the run: the work's id stays
// reserved, the response says the files were not removed, and the next
// Lead turn retries it.
func TestBotWorkDeleteCleanupFailureIsRetried(t *testing.T) {
	f := newBotFixture(t)
	bt, _ := twoWorkBot(t, f)
	waitRetries(t)
	fail := true
	var tried []process.WorkCleanup
	old := botRemoveWorkFilesFor
	botRemoveWorkFilesFor = func(_ *http.Request, _ *botTeam, _ string, c process.WorkCleanup) error {
		tried = append(tried, c)
		if fail {
			return errors.New("computer unavailable")
		}
		return nil
	}
	t.Cleanup(func() { botRemoveWorkFilesFor = old })
	w := botWorkDelete(f, bt, "lisbon")
	if w.Code != http.StatusOK || w.Header().Get(botWorkFilesHeader) != "false" {
		t.Fatalf("HTTP %d header %q", w.Code, w.Header().Get(botWorkFilesHeader))
	}
	run := f.run(bt)
	if !run.WorkCleanupPending("lisbon") {
		t.Fatal("failed cleanup not recorded")
	}
	c := run.WorkCleanups[0]
	if len(run.WorkCleanups) != 1 || len(c.Files) != 1 || c.Files[0] != "lisbon/Plan.md" || c.Attempts != 1 ||
		c.LastError != "computer unavailable" || c.NextAt == nil || c.Blocked {
		t.Fatalf("cleanup %+v", run.WorkCleanups)
	}
	var view CodeProcessView
	_ = json.Unmarshal(w.Body.Bytes(), &view)
	if view.Run == nil || len(view.Run.WorkCleanups) != 1 || view.Run.WorkCleanups[0].LastError != "computer unavailable" {
		t.Fatalf("view cleanups: %s", w.Body)
	}
	// The id is reserved while the files are still there.
	ctx := f.request(f.user).Context()
	if _, err := agentteam.CreateItemsWithWork(ctx, bt.runStore(), bt.bot.SessionID, []agentteam.ItemArg{
		{Kind: "TASK", Title: "again", Owner: "generalist", Work: "lisbon"},
	}, true); err == nil || !strings.Contains(err.Error(), "just deleted") {
		t.Fatalf("reuse of a deleted work while its files remain: %v", err)
	}
	if c.NextAt.Before(time.Now().Add(20 * time.Second)) {
		t.Fatalf("the first retry is due too early: %s", c.NextAt)
	}
	// Not due yet: a Lead turn does not retry.
	botRetryWorkCleanups(f.request(f.user), bt, f.run(bt))
	if len(tried) != 1 {
		t.Fatalf("retried before the delay: %d", len(tried))
	}
	makeCleanupsDue(t, f, bt)
	fail = false
	botRetryWorkCleanups(f.request(f.user), bt, f.run(bt))
	if len(tried) != 2 || f.run(bt).WorkCleanupPending("lisbon") || len(f.run(bt).WorkCleanups) != 0 {
		t.Fatalf("retry: tried %d, pending %v", len(tried), f.run(bt).WorkCleanups)
	}
	if _, err := agentteam.CreateItemsWithWork(ctx, bt.runStore(), bt.bot.SessionID, []agentteam.ItemArg{
		{Kind: "TASK", Title: "again", Owner: "generalist", Work: "lisbon"},
	}, true); err != nil {
		t.Fatalf("the id stays reserved after the cleanup: %v", err)
	}
}

// waitRetries makes botRetryWorkCleanups wait for its background work.
func waitRetries(t *testing.T) {
	t.Helper()
	old := botCleanupRetryWait
	botCleanupRetryWait = func(done <-chan struct{}) { <-done }
	t.Cleanup(func() { botCleanupRetryWait = old })
}

// makeCleanupsDue moves every recorded cleanup's next try into the past.
func makeCleanupsDue(t *testing.T, f *botFixture, bt *botTeam) {
	t.Helper()
	past := time.Now().Add(-time.Minute)
	if _, err := agentteam.Update(f.request(f.user).Context(), bt.runStore(), bt.bot.SessionID, func(run *process.Run) (bool, error) {
		for i := range run.WorkCleanups {
			run.WorkCleanups[i].NextAt = &past
		}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A failure that retrying cannot fix (an unsafe outputs folder) blocks the
// cleanup at once: no retries, the id is released, the user sees the reason
// and can dismiss it.
func TestBotWorkCleanupPermanentFailureIsBlockedAndDismissable(t *testing.T) {
	f := newBotFixture(t)
	bt, _ := twoWorkBot(t, f)
	waitRetries(t)
	calls := 0
	old := botRemoveWorkFilesFor
	botRemoveWorkFilesFor = func(_ *http.Request, _ *botTeam, _ string, _ process.WorkCleanup) error {
		calls++
		return fmt.Errorf("%w: outputs folder is a symlink", errBotWorkCleanupPermanent)
	}
	t.Cleanup(func() { botRemoveWorkFilesFor = old })
	if w := botWorkDelete(f, bt, "lisbon"); w.Code != http.StatusOK {
		t.Fatalf("HTTP %d", w.Code)
	}
	run := f.run(bt)
	if len(run.WorkCleanups) != 1 || !run.WorkCleanups[0].Blocked || run.WorkCleanups[0].LastError != "outputs folder is a symlink" {
		t.Fatalf("cleanup %+v", run.WorkCleanups)
	}
	// A blocked cleanup keeps the name reserved: the old files may still be
	// in the folder. The Lead is told.
	if !run.WorkCleanupPending("lisbon") {
		t.Fatal("a blocked cleanup released the name")
	}
	if n := len(run.Notices); n == 0 || !strings.Contains(run.Notices[n-1], "could not be removed") {
		t.Fatalf("no notice for the Lead: %v", run.Notices)
	}
	makeCleanupsDue(t, f, bt)
	botRetryWorkCleanups(f.request(f.user), bt, f.run(bt))
	if calls != 1 {
		t.Fatalf("a blocked cleanup was retried: %d calls", calls)
	}
	base := f.request(f.user)
	dismiss := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodDelete, "/api/studio/bots/"+bt.bot.ID+"/works/lisbon/cleanup", nil).WithContext(base.Context())
		r = mux.SetURLVars(r, map[string]string{"id": bt.bot.ID, "work": "lisbon"})
		w := httptest.NewRecorder()
		BotWorkCleanupDismissHandler(w, r)
		return w
	}
	if w := dismiss(); w.Code != http.StatusOK || len(f.run(bt).WorkCleanups) != 0 || f.run(bt).WorkCleanupPending("lisbon") {
		t.Fatalf("dismiss HTTP %d cleanups %+v", w.Code, f.run(bt).WorkCleanups)
	}
	if w := dismiss(); w.Code != http.StatusNotFound {
		t.Fatalf("second dismiss HTTP %d", w.Code)
	}
}

// Retries stop after MaxWorkCleanupAttempts and the cleanup is blocked.
func TestBotWorkCleanupStopsAfterMaxAttempts(t *testing.T) {
	f := newBotFixture(t)
	bt, _ := twoWorkBot(t, f)
	waitRetries(t)
	calls := 0
	old := botRemoveWorkFilesFor
	botRemoveWorkFilesFor = func(_ *http.Request, _ *botTeam, _ string, _ process.WorkCleanup) error {
		calls++
		return errors.New("computer unavailable")
	}
	t.Cleanup(func() { botRemoveWorkFilesFor = old })
	botWorkDelete(f, bt, "lisbon")
	for i := 0; i < process.MaxWorkCleanupAttempts+3; i++ {
		makeCleanupsDue(t, f, bt)
		botRetryWorkCleanups(f.request(f.user), bt, f.run(bt))
	}
	run := f.run(bt)
	if calls != process.MaxWorkCleanupAttempts || len(run.WorkCleanups) != 1 || !run.WorkCleanups[0].Blocked {
		t.Fatalf("calls %d cleanups %+v", calls, run.WorkCleanups)
	}
}

// A Lead turn never waits for a slow retry.
func TestBotWorkCleanupRetryDoesNotBlockTheTurn(t *testing.T) {
	f := newBotFixture(t)
	bt, _ := twoWorkBot(t, f)
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	fail := true
	old := botRemoveWorkFilesFor
	botRemoveWorkFilesFor = func(_ *http.Request, _ *botTeam, _ string, _ process.WorkCleanup) error {
		if fail {
			return errors.New("computer unavailable")
		}
		started <- struct{}{}
		<-release
		return nil
	}
	t.Cleanup(func() { botRemoveWorkFilesFor = old })
	botWorkDelete(f, bt, "lisbon")
	makeCleanupsDue(t, f, bt)
	fail = false
	begin := time.Now()
	botRetryWorkCleanups(f.request(f.user), bt, f.run(bt))
	if d := time.Since(begin); d > time.Second {
		t.Fatalf("the turn waited %s for the retry", d)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the background retry did not start")
	}
	// A second turn while it runs does not start another retry.
	botRetryWorkCleanups(f.request(f.user), bt, f.run(bt))
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for len(f.run(bt).WorkCleanups) != 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if len(f.run(bt).WorkCleanups) != 0 {
		t.Fatalf("cleanup not finished: %+v", f.run(bt).WorkCleanups)
	}
	if len(started) != 0 {
		t.Fatal("a second retry ran while the first was running")
	}
}

// Another user cannot delete a work of someone else's Bot.
func TestBotWorkDeleteOtherUser404(t *testing.T) {
	calls := stubWorkFiles(t)
	f := newBotFixture(t)
	bt, _ := twoWorkBot(t, f)
	base := f.request(f.other)
	r := httptest.NewRequest(http.MethodDelete, "/api/studio/bots/"+bt.bot.ID+"/works/lisbon", nil).WithContext(base.Context())
	r = mux.SetURLVars(r, map[string]string{"id": bt.bot.ID, "work": "lisbon"})
	w := httptest.NewRecorder()
	BotWorkDeleteHandler(w, r)
	if w.Code != http.StatusNotFound || len(f.run(bt).Works) != 2 || len(*calls) != 0 {
		t.Fatalf("HTTP %d works %d calls %d", w.Code, len(f.run(bt).Works), len(*calls))
	}
}

// A Bot run stored before works were required gets the requirement when it
// is loaded, so its tasks need a work too.
func TestBotLegacyRunRequiresWorks(t *testing.T) {
	f := newBotFixture(t)
	bt := f.newBot(store.BotScopePersonal, "Old", false, nil)
	ctx := f.request(f.user).Context()
	rec, err := bt.stores.Runs.Get(ctx, bt.bot.SessionID)
	if err != nil || rec == nil {
		t.Fatalf("run record: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(rec.Run, &raw); err != nil {
		t.Fatal(err)
	}
	delete(raw, "worksRequired")
	legacy, _ := json.Marshal(raw)
	next := *rec
	next.Run = legacy
	if _, err := bt.stores.Runs.CAS(ctx, bt.bot.SessionID, rec.Rev, next); err != nil {
		t.Fatal(err)
	}
	if got, _ := bt.stores.Runs.Get(ctx, bt.bot.SessionID); strings.Contains(string(got.Run), "worksRequired") {
		t.Fatal("fixture still has the flag")
	}
	if !f.run(bt).WorksRequired {
		t.Fatal("a legacy Bot run does not require works")
	}
	if _, err := agentteam.CreateItemsWithWork(ctx, bt.runStore(), bt.bot.SessionID, []agentteam.ItemArg{
		{Kind: "TASK", Title: "no work", Owner: "generalist"},
	}, true); err == nil || !strings.Contains(err.Error(), "every task needs a work") {
		t.Fatalf("unlabeled task on a legacy run: %v", err)
	}
}

// A delete request removing a work's files and a Lead turn's background
// retry never run the removal at the same time: the new record is not due
// yet, and a due one is skipped while the request holds the work's lock.
func TestBotWorkCleanupNeverRunsTwiceAtOnce(t *testing.T) {
	f := newBotFixture(t)
	bt, _ := twoWorkBot(t, f)
	waitRetries(t)
	var mu sync.Mutex
	running, maxRunning, calls := 0, 0, 0
	inRequest := make(chan struct{})
	release := make(chan struct{})
	old := botRemoveWorkFilesFor
	botRemoveWorkFilesFor = func(_ *http.Request, _ *botTeam, _ string, _ process.WorkCleanup) error {
		mu.Lock()
		running++
		calls++
		maxRunning = max(maxRunning, running)
		first := calls == 1
		mu.Unlock()
		if first {
			close(inRequest)
			<-release
		}
		mu.Lock()
		running--
		mu.Unlock()
		return nil
	}
	t.Cleanup(func() { botRemoveWorkFilesFor = old })
	done := make(chan *httptest.ResponseRecorder)
	go func() { done <- botWorkDelete(f, bt, "lisbon") }()
	<-inRequest
	// A Lead turn while the request removes the files: the record is not due.
	botRetryWorkCleanups(f.request(f.user), bt, f.run(bt))
	// Even when due, the retry skips the work while the request holds it.
	makeCleanupsDue(t, f, bt)
	botRetryWorkCleanups(f.request(f.user), bt, f.run(bt))
	close(release)
	if w := <-done; w.Code != http.StatusOK {
		t.Fatalf("HTTP %d", w.Code)
	}
	// After the request finished the cleanup, a retry has nothing to do.
	botRetryWorkCleanups(f.request(f.user), bt, f.run(bt))
	mu.Lock()
	defer mu.Unlock()
	if maxRunning != 1 || calls != 1 || len(f.run(bt).WorkCleanups) != 0 {
		t.Fatalf("concurrent removals %d, calls %d, cleanups %+v", maxRunning, calls, f.run(bt).WorkCleanups)
	}
}
