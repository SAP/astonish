package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/process"
	"github.com/SAP/astonish/pkg/store"
)

// fakeProcessEnv is an in-memory workspace, session store and turn
// executor for driver tests.
type fakeProcessEnv struct {
	mu       sync.Mutex
	files    map[string]string
	specs    []codeTurnSpec
	messages map[string][]string // session id → persisted "role: text"
	sessions map[process.RoleID]int
	// onTurn simulates the agent for a model turn.
	onTurn       func(spec codeTurnSpec) codeTurnResult
	runningRoles map[process.RoleID]bool
	overlap      map[string]bool // "a+b" for role pairs that overlapped
}

func newProcessTestEnv(t *testing.T) (*codeProcessEnv, *fakeProcessEnv, *memCodeProjects) {
	t.Helper()
	ps := newMemCodeProjects()
	if err := ps.EnsureStandaloneBinding(context.Background(), "s1", "u1"); err != nil {
		t.Fatal(err)
	}
	f := &fakeProcessEnv{files: map[string]string{}, messages: map[string][]string{}, sessions: map[process.RoleID]int{},
		runningRoles: map[process.RoleID]bool{}, overlap: map[string]bool{}}
	env := &codeProcessEnv{ps: ps, sessionID: "s1"}
	env.read = func(_ context.Context, rel string) (string, bool) {
		f.mu.Lock()
		defer f.mu.Unlock()
		v, ok := f.files[rel]
		return v, ok
	}
	env.write = func(_ context.Context, rel, content string) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.files[rel] = content
		return nil
	}
	env.appendLine = func(_ context.Context, rel, line string) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.files[rel] += line + "\n"
		return nil
	}
	env.turn = func(spec codeTurnSpec) codeTurnResult {
		f.mu.Lock()
		f.specs = append(f.specs, spec)
		cb := f.onTurn
		f.mu.Unlock()
		if cb != nil {
			return cb(spec)
		}
		return codeTurnResult{}
	}
	env.roleSession = func(role *process.RoleSpec, _, existing string) (string, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if existing != "" {
			return existing, nil
		}
		f.sessions[role.ID]++
		id := "s1-" + string(role.ID)
		_ = ps.BindRoleSession(context.Background(), id, "s1", "u1")
		return id, nil
	}
	env.persist = func(_ context.Context, sid, role, text string) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.messages[sid] = append(f.messages[sid], role+": "+text)
	}
	env.deliver = func(context.Context, *process.Run) (string, error) { return "https://example.test/pull/1", nil }
	oldDelay := codeScriptedStageDelay
	codeScriptedStageDelay = 0
	t.Cleanup(func() { codeScriptedStageDelay = oldDelay })
	return env, f, ps
}

// seedRun seeds a run with the pack's approval gates off (gate behavior
// is tested with seedGatedRun).
func seedRun(t *testing.T, ps *memCodeProjects, pack *process.Pack, request string, flags map[process.FlagID]bool, scripted bool, script []byte) *process.Run {
	t.Helper()
	return seedRunGates(t, ps, pack, request, flags, scripted, script, true)
}

// seedGatedRun seeds a run with the pack's approval gates on.
func seedGatedRun(t *testing.T, ps *memCodeProjects, pack *process.Pack, request string, scripted bool, script []byte) *process.Run {
	t.Helper()
	return seedRunGates(t, ps, pack, request, nil, scripted, script, false)
}

func seedRunGates(t *testing.T, ps *memCodeProjects, pack *process.Pack, request string, flags map[process.FlagID]bool, scripted bool, script []byte, gatesOff bool) *process.Run {
	t.Helper()
	run := process.NewRun(pack, "r1", request, pack.Tracks[0].ID, flags, "coupon", time.Now())
	run.FeatureDir, run.Scripted, run.Script, run.OrchPending = "docs/coupon", scripted, script, true
	run.GatesOff = gatesOff
	rec, _ := ps.GetProcess(context.Background(), "s1")
	rec.Feature = "coupon"
	if err := codeSaveRun(context.Background(), ps, "s1", rec, run); err != nil {
		t.Fatal(err)
	}
	return run
}

func softwarePack(t *testing.T) *process.Pack {
	t.Helper()
	p, err := process.Builtin(process.DefaultPackID)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func twoRolePack(t *testing.T) *process.Pack {
	t.Helper()
	data, err := os.ReadFile("../process/testdata/two-role.yaml")
	if err != nil {
		t.Fatal(err)
	}
	p, err := process.ParsePack(data)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func loadRun(t *testing.T, ps *memCodeProjects) (*process.Run, *store.CodeProcessRecord) {
	t.Helper()
	run, rec, err := codeLoadRun(context.Background(), ps, "s1")
	if err != nil || run == nil {
		t.Fatalf("run %v %v", run, err)
	}
	return run, rec
}

func itemStatuses(run *process.Run) map[string]process.ItemStatus {
	m := map[string]process.ItemStatus{}
	for _, it := range run.Items {
		m[it.ID] = it.Status
	}
	return m
}

// The built-in script with the pack's gates on: the run waits at the
// requirements gate until the user approves, then is delivered.
func TestCodeProcessScriptedSoftwareDevRunWithGates(t *testing.T) {
	env, _, ps := newProcessTestEnv(t)
	script, ok := process.BuiltinScript(process.DefaultPackID)
	if !ok {
		t.Fatal("no built-in script")
	}
	run := seedGatedRun(t, ps, softwarePack(t), "Add a coupon field to the checkout page", true, script)
	_, _, _ = codeUpdateRun(context.Background(), ps, "s1", func(r *process.Run) (bool, error) {
		r.Flags[process.FlagID("touches_ui")] = true
		return true, nil
	})
	_ = run
	env.drive(context.Background())
	got, _ := loadRun(t, ps)
	if got.Status != process.RunWaitingUser || len(got.PendingGates()) != 1 || got.PendingGates()[0].Spec != "requirements" {
		t.Fatalf("status %s gates %+v err %q", got.Status, got.Gates, got.Error)
	}
	if got.Item("CODE-1").Status == process.ItemDone {
		t.Fatal("code done before the requirements were approved")
	}
	if _, err := codeOpDecideGate(context.Background(), ps, "s1", got.PendingGates()[0].ID, true, "", "u1"); err != nil {
		t.Fatal(err)
	}
	env.drive(context.Background())
	got, _ = loadRun(t, ps)
	if got.Status != process.RunDelivered {
		t.Fatalf("status %s err %q gates %+v", got.Status, got.Error, got.Gates)
	}
}

func TestCodeProcessScriptedSoftwareDevRun(t *testing.T) {
	env, f, ps := newProcessTestEnv(t)
	script, ok := process.BuiltinScript(process.DefaultPackID)
	if !ok {
		t.Fatal("no built-in script")
	}
	seedRun(t, ps, softwarePack(t), "Add a coupon field to the checkout page", map[process.FlagID]bool{"touches_ui": true}, true, script)
	env.drive(context.Background())
	run, rec := loadRun(t, ps)
	if run.Status != process.RunDelivered || run.PRURL == "" || !run.Delivered {
		t.Fatalf("status %s err %q items %v", run.Status, run.Error, itemStatuses(run))
	}
	if len(run.Refusals) < 3 || !strings.Contains(run.Refusals[0].Reason, "No development work without a requirement") {
		t.Fatalf("refusals %+v", run.Refusals)
	}
	for id, st := range itemStatuses(run) {
		if st != process.ItemDone {
			t.Fatalf("item %s = %s", id, st)
		}
	}
	if c := run.Item("CLAR-1"); c == nil || c.Owner != "po" || c.Answer != "No: one coupon per order." || c.Parent != "CODE-1" {
		t.Fatalf("clarification %+v", c)
	}
	if c := run.Item("CLAR-2"); c == nil || c.Owner != "ux" {
		t.Fatalf("clarification %+v", c)
	}
	if b := run.Item("BUG-1"); b == nil || b.Owner != "dev" || b.Parent != "CODE-1" {
		t.Fatalf("bug %+v", b)
	}
	// One persistent session per role.
	for _, role := range []process.RoleID{"po", "architect", "ux", "dev", "qa"} {
		if f.sessions[role] != 1 || run.Roles[role].SessionID != "s1-"+string(role) {
			t.Fatalf("role %s sessions=%d %+v", role, f.sessions[role], run.Roles[role])
		}
	}
	if run.Roles["dev"].Turns != 3 {
		t.Fatalf("dev turns %d", run.Roles["dev"].Turns)
	}
	// Role sessions hold only their handoffs, never the main conversation.
	for _, m := range f.messages["s1-dev"] {
		if strings.Contains(m, "**New request**") || strings.Contains(m, "**Reports**") {
			t.Fatalf("dev session saw the Orchestrator conversation: %q", m)
		}
	}
	devUser := 0
	for _, m := range f.messages["s1-dev"] {
		if strings.HasPrefix(m, "user: **Orchestrator → Developer**") {
			devUser++
		}
	}
	if devUser != 3 {
		t.Fatalf("dev handoffs %d: %v", devUser, f.messages["s1-dev"])
	}
	if !strings.Contains(strings.Join(f.messages["s1-dev"], "\n"), "Answer: No: one coupon per order.") {
		t.Fatal("answers not handed back to the Developer")
	}
	for _, d := range []string{"requirements.md", "architecture.md", "ux-design.md", "qa-report.md"} {
		if strings.TrimSpace(f.files["docs/coupon/"+d]) == "" {
			t.Fatalf("missing %s", d)
		}
	}
	if rec.LeaseOwner != "" {
		t.Fatal("lease not released")
	}
	if len(f.specs) != 0 {
		t.Fatal("scripted run started model turns")
	}
	if strings.Count(strings.Join(f.messages["s1"], "\n"), "**Reports**") < 5 {
		t.Fatalf("Orchestrator turns %v", f.messages["s1"])
	}
	// The delivery posts the Dossier summary into the main chat once, with
	// a link to the full Dossier in the Process tab.
	summaries := 0
	for _, m := range f.messages["s1"] {
		if strings.HasPrefix(m, "model: **Delivery Dossier**") {
			summaries++
			if !strings.Contains(m, "[pull request](https://example.test/pull/1)") || !strings.Contains(m, "]("+process.DossierChatLink+")") || !strings.Contains(m, "| Lead time |") {
				t.Fatalf("summary %s", m)
			}
		}
	}
	if summaries != 1 || run.Dossier == nil {
		t.Fatalf("dossier summaries %d dossier %v", summaries, run.Dossier != nil)
	}
}

func TestCodeProcessFollowupReopensDeliveredRun(t *testing.T) {
	env, f, ps := newProcessTestEnv(t)
	script, _ := process.BuiltinScript(process.DefaultPackID)
	seedRun(t, ps, softwarePack(t), "Add a coupon field", nil, true, script)
	env.drive(context.Background())
	run, _ := loadRun(t, ps)
	if run.Status != process.RunDelivered {
		t.Fatalf("first delivery: %s %q", run.Status, run.Error)
	}
	// The user reports a bug to the Orchestrator.
	_, _, _ = codeUpdateRun(context.Background(), ps, "s1", func(cur *process.Run) (bool, error) {
		if err := cur.Reopen(); err != nil {
			return false, err
		}
		cur.Inbox = append(cur.Inbox, "Spaces in coupon codes are rejected")
		return true, cur.Wake()
	})
	env.drive(context.Background())
	run, _ = loadRun(t, ps)
	if run.Status != process.RunDelivered {
		t.Fatalf("follow-up: %s %q %v", run.Status, run.Error, itemStatuses(run))
	}
	b := run.Item("BUG-2")
	if b == nil || b.Status != process.ItemDone || b.Parent != "" {
		t.Fatalf("follow-up bug %+v", b)
	}
	if f.sessions["dev"] != 1 || run.Roles["dev"].Turns != 4 {
		t.Fatalf("dev session not reused: %d sessions, %d turns", f.sessions["dev"], run.Roles["dev"].Turns)
	}
	if !strings.Contains(strings.Join(f.messages["s1"], "\n"), "Spaces in coupon codes are rejected") {
		t.Fatal("user follow-up not given to the Orchestrator")
	}
}

func TestDriverParallelNonExclusive(t *testing.T) {
	env, f, ps := newProcessTestEnv(t)
	seedRun(t, ps, softwarePack(t), "x", nil, false, nil)
	_, _, _ = codeUpdateRun(context.Background(), ps, "s1", func(run *process.Run) (bool, error) {
		run.OrchPending = false
		for _, k := range []process.KindID{"REQ", "ARCH", "UX"} {
			it, _ := run.CreateItem(k, string(k), "", "", "", time.Now())
			if _, err := run.Assign(run.Pack.Kind(k).Owner, []string{it.ID}, "go", time.Now()); err != nil {
				return false, err
			}
		}
		return true, nil
	})
	release := make(chan struct{})
	var started sync.WaitGroup
	started.Add(3)
	f.onTurn = func(spec codeTurnSpec) codeTurnResult {
		if spec.Role == "" {
			return codeTurnResult{}
		}
		started.Done()
		<-release
		_, _, _ = codeUpdateRun(context.Background(), ps, "s1", func(run *process.Run) (bool, error) {
			return true, run.SubmitReport(spec.Handoff, spec.Attempt, process.Report{Status: process.ReportDone, Summary: "ok"})
		})
		return codeTurnResult{}
	}
	done := make(chan struct{})
	go func() { env.drive(context.Background()); close(done) }()
	waited := make(chan struct{})
	go func() { started.Wait(); close(waited) }()
	select {
	case <-waited:
	case <-time.After(5 * time.Second):
		t.Fatal("document roles did not run in parallel")
	}
	close(release)
	<-done
	run, _ := loadRun(t, ps)
	for id, st := range itemStatuses(run) {
		if st != process.ItemDone {
			t.Fatalf("%s = %s", id, st)
		}
	}
	for _, s := range f.specs {
		if s.Role != "" && (s.MainSessionID != "s1" || s.SessionID != "s1-"+string(s.Role) || !strings.Contains(s.SystemContext, "role_report")) {
			t.Fatalf("role spec %+v", s)
		}
	}
}

func TestDriverSerializesExclusive(t *testing.T) {
	env, f, ps := newProcessTestEnv(t)
	seedRun(t, ps, softwarePack(t), "x", nil, false, nil)
	_, _, _ = codeUpdateRun(context.Background(), ps, "s1", func(run *process.Run) (bool, error) {
		run.OrchPending = false
		run.Prior["REQ"] = true
		code, _ := run.CreateItem("CODE", "code", "", "", "", time.Now())
		bug, _ := run.CreateItem("BUG", "bug", "", "", "", time.Now())
		_, err := run.Assign("dev", []string{code.ID}, "go", time.Now())
		if err != nil {
			return false, err
		}
		// A review of a done work item, queued while dev is pending.
		rev, _ := run.CreateItem("REV", "review", "", "", bug.ID, time.Now())
		_, err = run.Assign("qa", []string{rev.ID}, "go", time.Now())
		return err == nil, err
	})
	var mu sync.Mutex
	active, maxActive := 0, 0
	f.onTurn = func(spec codeTurnSpec) codeTurnResult {
		if spec.Role == "" {
			return codeTurnResult{}
		}
		mu.Lock()
		active++
		if active > maxActive {
			maxActive = active
		}
		mu.Unlock()
		time.Sleep(50 * time.Millisecond)
		rep := process.Report{Status: process.ReportDone, Summary: "ok"}
		if spec.Role == "qa" {
			rep.Verdict = process.VerdictApproved
		}
		_, _, _ = codeUpdateRun(context.Background(), ps, "s1", func(run *process.Run) (bool, error) {
			return true, run.SubmitReport(spec.Handoff, spec.Attempt, rep)
		})
		mu.Lock()
		active--
		mu.Unlock()
		return codeTurnResult{}
	}
	env.drive(context.Background())
	if maxActive != 1 {
		t.Fatalf("writes_code roles overlapped: max %d", maxActive)
	}
	run, _ := loadRun(t, ps)
	if run.Item("CODE-1").Status != process.ItemDone || run.Item("REV-1").Status != process.ItemDone {
		t.Fatalf("items %v", itemStatuses(run))
	}
}

func TestRoleReportRequired(t *testing.T) {
	env, _, ps := newProcessTestEnv(t)
	seedRun(t, ps, softwarePack(t), "x", nil, false, nil)
	_, _, _ = codeUpdateRun(context.Background(), ps, "s1", func(run *process.Run) (bool, error) {
		run.OrchPending = false
		it, _ := run.CreateItem("REQ", "r", "", "", "", time.Now())
		_, err := run.Assign("po", []string{it.ID}, "go", time.Now())
		return err == nil, err
	})
	env.drive(context.Background())
	run, _ := loadRun(t, ps)
	h := run.Handoffs[0]
	if h.Status != process.HandoffFailed || h.Error != "the turn ended without a report" || run.Item("REQ-1").Status != process.ItemBlocked {
		t.Fatalf("handoff %+v", h)
	}
	if !h.Seen || run.Status != process.RunWaitingUser {
		t.Fatalf("the Orchestrator was not told: seen=%v status=%s", h.Seen, run.Status)
	}
}

func TestReportsTriggerOrchestratorTurn(t *testing.T) {
	env, f, ps := newProcessTestEnv(t)
	seedRun(t, ps, softwarePack(t), "Add a footer", nil, false, nil)
	f.onTurn = func(spec codeTurnSpec) codeTurnResult {
		if spec.Role != "" {
			_, _, _ = codeUpdateRun(context.Background(), ps, "s1", func(run *process.Run) (bool, error) {
				return true, run.SubmitReport(spec.Handoff, spec.Attempt, process.Report{Status: process.ReportDone, Summary: "requirements done"})
			})
			return codeTurnResult{}
		}
		if strings.HasPrefix(spec.Message, "**New request**") {
			created, err := codeOpCreateItems(context.Background(), ps, "s1", []CodeProcessItemArg{{Kind: "REQ", Title: "Requirements"}})
			if err != nil {
				t.Errorf("create: %v", err)
				return codeTurnResult{}
			}
			if _, refusal, err := codeOpAssign(context.Background(), ps, "s1", "po", []string{created[0].ID}, "Write it."); err != nil || refusal != nil {
				t.Errorf("assign: %v %v", refusal, err)
			}
		}
		return codeTurnResult{Usage: process.Usage{InputTokens: 10}}
	}
	env.drive(context.Background())
	var orch []codeTurnSpec
	for _, s := range f.specs {
		if s.Role == "" {
			orch = append(orch, s)
		}
	}
	if len(orch) != 2 || !strings.HasPrefix(orch[0].Message, "**New request**") || !strings.Contains(orch[1].Message, "**Reports**") ||
		!strings.Contains(orch[1].Message, "requirements done") {
		t.Fatalf("orchestrator turns %+v", orch)
	}
	if orch[0].SessionID != "s1" || orch[0].MainSessionID != "s1" {
		t.Fatalf("orchestrator spec %+v", orch[0])
	}
	run, _ := loadRun(t, ps)
	if run.Status != process.RunWaitingUser || run.Usage.InputTokens != 20 {
		t.Fatalf("status %s usage %+v", run.Status, run.Usage)
	}
}

func TestWaitingUserThenUserTurnResumes(t *testing.T) {
	env, f, ps := newProcessTestEnv(t)
	seedRun(t, ps, softwarePack(t), "x", nil, false, nil)
	env.drive(context.Background())
	run, _ := loadRun(t, ps)
	if run.Status != process.RunWaitingUser {
		t.Fatalf("status %s", run.Status)
	}
	n := len(f.specs)
	// A waiting run does not drive.
	env.drive(context.Background())
	if len(f.specs) != n {
		t.Fatal("waiting run drove")
	}
	_, _, _ = codeUpdateRun(context.Background(), ps, "s1", func(cur *process.Run) (bool, error) {
		cur.Inbox = append(cur.Inbox, "please continue")
		return true, cur.Wake()
	})
	env.drive(context.Background())
	if len(f.specs) != n+1 || !strings.Contains(f.specs[n].Message, "please continue") {
		t.Fatalf("specs %+v", f.specs[n:])
	}
}

func TestPauseStopsRoleTurns(t *testing.T) {
	env, f, ps := newProcessTestEnv(t)
	seedRun(t, ps, softwarePack(t), "x", nil, false, nil)
	_, _, _ = codeUpdateRun(context.Background(), ps, "s1", func(run *process.Run) (bool, error) {
		run.OrchPending = false
		it, _ := run.CreateItem("REQ", "r", "", "", "", time.Now())
		_, err := run.Assign("po", []string{it.ID}, "go", time.Now())
		return err == nil, err
	})
	first := true
	f.onTurn = func(spec codeTurnSpec) codeTurnResult {
		if spec.Role == "" {
			return codeTurnResult{}
		}
		if first {
			first = false
			_, _, _ = codeUpdateRun(context.Background(), ps, "s1", func(run *process.Run) (bool, error) { return run.Pause() == nil, nil })
			return codeTurnResult{Err: errors.New("stopped")}
		}
		_, _, _ = codeUpdateRun(context.Background(), ps, "s1", func(run *process.Run) (bool, error) {
			return true, run.SubmitReport(spec.Handoff, spec.Attempt, process.Report{Status: process.ReportDone, Summary: "ok"})
		})
		return codeTurnResult{}
	}
	env.drive(context.Background())
	run, _ := loadRun(t, ps)
	if run.Status != process.RunPaused || run.Handoffs[0].Status != process.HandoffPending || run.Item("REQ-1").Status != process.ItemAssigned {
		t.Fatalf("after pause: %s %+v", run.Status, run.Handoffs[0])
	}
	_, _, _ = codeUpdateRun(context.Background(), ps, "s1", func(run *process.Run) (bool, error) { return run.Resume() == nil, nil })
	env.drive(context.Background())
	run, _ = loadRun(t, ps)
	if run.Item("REQ-1").Status != process.ItemDone || run.Handoffs[0].Attempt != 2 {
		t.Fatalf("after resume: %v %+v", itemStatuses(run), run.Handoffs[0])
	}
}

func TestProcessLeasePreventsSecondDriver(t *testing.T) {
	env, f, ps := newProcessTestEnv(t)
	seedRun(t, ps, softwarePack(t), "x", nil, false, nil)
	if err := ps.AcquireProcessLease(context.Background(), "s1", "other-pod", time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	env.drive(context.Background())
	if len(f.specs) != 0 {
		t.Fatal("second driver ran a turn")
	}
}

func TestCodeProcessInterruptedOnExpiredLease(t *testing.T) {
	_, _, ps := newProcessTestEnv(t)
	seedRun(t, ps, softwarePack(t), "x", nil, false, nil)
	run, rec := loadRun(t, ps)
	if got := codeEffectiveStatus(run, rec, time.Now()); got != process.RunInterrupted {
		t.Fatalf("no lease = %s", got)
	}
	_ = ps.AcquireProcessLease(context.Background(), "s1", "pod", time.Now().Add(time.Minute))
	_, rec = loadRun(t, ps)
	if got := codeEffectiveStatus(run, rec, time.Now()); got != process.RunRunning {
		t.Fatalf("live lease = %s", got)
	}
	view := codeProcessViewOf(rec, run, true, nil)
	if view.Run == nil || view.Run.Status != string(process.RunRunning) || !view.Run.Standalone || len(view.Run.Pack.Roles) != 5 || view.Run.Pack.Rules == "" {
		t.Fatalf("view %+v", view.Run)
	}
}

func TestCodeProcessLegacyRunIsHistoryOnly(t *testing.T) {
	_, _, ps := newProcessTestEnv(t)
	rec, _ := ps.GetProcess(context.Background(), "s1")
	rec.Run = json.RawMessage(`{"id":"old","request":"legacy","status":"delivered","stages":[]}`)
	if _, err := ps.CASProcess(context.Background(), "s1", rec.Rev, *rec); err != nil {
		t.Fatal(err)
	}
	run, rec, err := codeLoadRun(context.Background(), ps, "s1")
	if err != nil || run != nil {
		t.Fatalf("legacy decoded as current: %v %v", run, err)
	}
	view := codeProcessViewOf(rec, nil, true, nil)
	if view.Run != nil || len(view.History) != 1 || view.History[0].ID != "old" {
		t.Fatalf("view %+v", view)
	}
}

func TestCodeProcessScriptedRequiresTestRoutes(t *testing.T) {
	t.Setenv("ASTONISH_CODE_TEST_ROUTES", "")
	t.Setenv("ASTONISH_CODE_PROCESS_SCRIPTED", "1")
	if _, err := codeProcessScripted(true); err == nil {
		t.Fatal("scripted accepted without test routes")
	}
	if s, err := codeProcessScripted(false); err != nil || s {
		t.Fatalf("env scripted without test routes = %v %v", s, err)
	}
	t.Setenv("ASTONISH_CODE_TEST_ROUTES", "1")
	if s, err := codeProcessScripted(true); err != nil || !s {
		t.Fatalf("scripted with test routes = %v %v", s, err)
	}
	t.Setenv("ASTONISH_CODE_PROCESS_SCRIPTED", "")
	if s, _ := codeProcessScripted(false); s {
		t.Fatal("scripted without request or env")
	}
}

func TestExtraPacksRequireTestRoutes(t *testing.T) {
	dir := t.TempDir()
	data, _ := os.ReadFile("../process/testdata/two-role.yaml")
	if err := os.WriteFile(dir+"/two-role.yaml", data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ASTONISH_CODE_PROCESS_EXTRA_PACKS", dir)
	t.Setenv("ASTONISH_CODE_TEST_ROUTES", "")
	if _, err := defaultCodePackSource().Pack(context.Background(), "two-role"); err == nil {
		t.Fatal("extra pack loaded without test routes")
	}
	t.Setenv("ASTONISH_CODE_TEST_ROUTES", "1")
	p, err := defaultCodePackSource().Pack(context.Background(), "two-role")
	if err != nil || p.Name != "Writing desk" {
		t.Fatalf("extra pack %v %v", p, err)
	}
	if _, err := (codeDirPackSource{dir: dir}).Pack(context.Background(), "../x"); err == nil {
		t.Fatal("path id accepted")
	}
}

func TestPackResolutionOrder(t *testing.T) {
	ctx := httptest.NewRequest(http.MethodGet, "/", nil)
	p, err := codeResolvePack(ctx, "", nil)
	if err != nil || p.ID != process.DefaultPackID {
		t.Fatalf("default %v %v", p, err)
	}
	proj := &store.CodeProject{Process: store.CodeProcessConfig{PackID: "nope"}}
	if _, err := codeResolvePack(ctx, "", proj); !errors.Is(err, process.ErrUnknownPack) {
		t.Fatalf("project pack %v", err)
	}
	if p, err := codeResolvePack(ctx, process.DefaultPackID, proj); err != nil || p.ID != process.DefaultPackID {
		t.Fatalf("request wins %v %v", p, err)
	}
}

func TestCodeProcessClassification(t *testing.T) {
	p := softwarePack(t)
	if tr, fl := classifyCodeRequest(context.Background(), nil, p, "x"); tr != "feature" || len(fl) != 0 {
		t.Fatalf("nil llm = %s %v", tr, fl)
	}
	cases := []struct {
		text  string
		track process.TrackID
		ui    bool
	}{
		{`{"track":"bug","flags":["touches_ui"]}`, "bug", true},
		{"```json\n{\"track\":\"chore\",\"flags\":[\"mobile\"]}\n```", "chore", false},
		{"not json", "feature", false},
		{`{"track":"epic"}`, "feature", false},
	}
	for _, c := range cases {
		tr, fl := codeParseClassification(p, c.text)
		if tr != c.track || fl["touches_ui"] != c.ui || len(fl) > 1 {
			t.Fatalf("%q = %s %v", c.text, tr, fl)
		}
	}
}

func TestTwoRolePackDrivesARun(t *testing.T) {
	env, f, ps := newProcessTestEnv(t)
	script := []byte(`[
	  {"op":"create","label":"d","kind":"DRAFT","title":"First draft"},
	  {"op":"create","label":"c","kind":"CHECK","title":"Check the draft","parent":"d"},
	  {"op":"expect_deliver_refused","expect":"nothing to deliver"},
	  {"op":"expect_refusal","role":"reviewer","items":["c"],"expect":"Nothing to check without a draft"},
	  {"op":"assign","role":"writer","items":["d"],"text":"Write it.","report":{"status":"done","summary":"drafted"}},
	  {"op":"wait"},
	  {"op":"assign","role":"reviewer","items":["c"],"text":"Check it.","report":{"status":"findings","summary":"too long","verdict":"changes_requested","findings":[{"title":"Too long"}]}},
	  {"op":"wait"},
	  {"op":"assign","role":"writer","items":["DRAFT-2"],"text":"Shorten it.","report":{"status":"done","summary":"shortened"}},
	  {"op":"wait"},
	  {"op":"create","label":"c2","kind":"CHECK","title":"Check again","parent":"DRAFT-2"},
	  {"op":"assign","role":"reviewer","items":["c2"],"text":"Check it.","report":{"status":"done","summary":"good","verdict":"approved"}},
	  {"op":"wait"},
	  {"op":"deliver","text":"done"}
	]`)
	seedRun(t, ps, twoRolePack(t), "Write a haiku", nil, true, script)
	env.drive(context.Background())
	run, _ := loadRun(t, ps)
	if run.Status != process.RunDelivered {
		t.Fatalf("status %s %q %v", run.Status, run.Error, itemStatuses(run))
	}
	if len(run.Roles) != 2 || f.sessions["writer"] != 1 || f.sessions["reviewer"] != 1 || run.Roles["writer"].Turns != 2 {
		t.Fatalf("roles %+v sessions %v", run.Roles, f.sessions)
	}
	if strings.TrimSpace(f.files["docs/coupon/draft.md"]) == "" {
		t.Fatal("draft not written")
	}
}

func TestIdleSweepSkipsRunningProcess(t *testing.T) {
	_, _, ps := newProcessTestEnv(t)
	if codeProcessBlocksIdle(context.Background(), ps, "s1") {
		t.Fatal("no run blocks idle")
	}
	seedRun(t, ps, softwarePack(t), "x", nil, false, nil)
	if codeProcessBlocksIdle(context.Background(), ps, "s1") {
		t.Fatal("run without a live driver blocks idle")
	}
	_ = ps.AcquireProcessLease(context.Background(), "s1", "pod", time.Now().Add(time.Minute))
	if !codeProcessBlocksIdle(context.Background(), ps, "s1") {
		t.Fatal("driven run does not block idle")
	}
	_, _, _ = codeUpdateRun(context.Background(), ps, "s1", func(run *process.Run) (bool, error) { return run.Pause() == nil, nil })
	if codeProcessBlocksIdle(context.Background(), ps, "s1") {
		t.Fatal("paused run blocks idle")
	}
}

func TestCodeSessionViewProcessSummary(t *testing.T) {
	_, _, ps := newProcessTestEnv(t)
	if got := codeSessionProcessSummary(context.Background(), ps, "s1"); got != nil {
		t.Fatalf("no run = %+v", got)
	}
	seedRun(t, ps, softwarePack(t), "x", nil, false, nil)
	_, _, _ = codeUpdateRun(context.Background(), ps, "s1", func(run *process.Run) (bool, error) {
		_, _ = run.CreateItem("REQ", "r", "", "", "", time.Now())
		return true, nil
	})
	_ = ps.AcquireProcessLease(context.Background(), "s1", "pod", time.Now().Add(time.Minute))
	got := codeSessionProcessSummary(context.Background(), ps, "s1")
	if got == nil || got.Status != "running" || got.Open != 1 || got.Total != 1 {
		t.Fatalf("running = %+v", got)
	}
	_ = ps.ReleaseProcessLease(context.Background(), "s1", "pod")
	if got := codeSessionProcessSummary(context.Background(), ps, "s1"); got == nil || got.Status != "interrupted" {
		t.Fatalf("no lease = %+v", got)
	}
	_, _, _ = codeUpdateRun(context.Background(), ps, "s1", func(run *process.Run) (bool, error) { return run.Cancel(time.Now()) == nil, nil })
	if got := codeSessionProcessSummary(context.Background(), ps, "s1"); got != nil {
		t.Fatalf("terminal = %+v", got)
	}
	if codeSessionProcessSummary(context.Background(), nil, "s1") != nil {
		t.Fatal("nil store")
	}
}

// assignOne seeds a run with one REQ item handed to the Product Owner.
func assignOne(t *testing.T, ps *memCodeProjects) {
	t.Helper()
	seedRun(t, ps, softwarePack(t), "x", nil, false, nil)
	_, _, _ = codeUpdateRun(context.Background(), ps, "s1", func(run *process.Run) (bool, error) {
		run.OrchPending = false
		it, _ := run.CreateItem("REQ", "r", "", "", "", time.Now())
		_, err := run.Assign("po", []string{it.ID}, "go", time.Now())
		return err == nil, err
	})
}

func TestRoleTurnPanicFailsHandoff(t *testing.T) {
	env, f, ps := newProcessTestEnv(t)
	assignOne(t, ps)
	f.onTurn = func(spec codeTurnSpec) codeTurnResult {
		if spec.Role != "" {
			panic("boom")
		}
		return codeTurnResult{}
	}
	env.drive(context.Background())
	run, _ := loadRun(t, ps)
	h := run.Handoffs[0]
	if h.Status != process.HandoffFailed || !strings.Contains(h.Error, "crashed") || run.Roles["po"].Status == process.RoleRunning {
		t.Fatalf("handoff after panic %+v role %+v", h, run.Roles["po"])
	}
}

func TestUnappliableReportFailsHandoff(t *testing.T) {
	env, f, ps := newProcessTestEnv(t)
	seedRun(t, ps, softwarePack(t), "x", nil, false, nil)
	_, _, _ = codeUpdateRun(context.Background(), ps, "s1", func(run *process.Run) (bool, error) {
		run.OrchPending = false
		it, _ := run.CreateItem("REQ", "r", "", "", "", time.Now())
		_, err := run.Assign("po", []string{it.ID}, "go", time.Now())
		return err == nil, err
	})
	f.onTurn = func(spec codeTurnSpec) codeTurnResult {
		if spec.Role == "" {
			return codeTurnResult{}
		}
		// Valid when submitted; the item disappears before the turn ends,
		// so applying it fails.
		_, _, _ = codeUpdateRun(context.Background(), ps, "s1", func(run *process.Run) (bool, error) {
			if err := run.SubmitReport(spec.Handoff, spec.Attempt, process.Report{Status: process.ReportBlocked, Summary: "?", Questions: []process.Question{{Topic: "ux", Text: "colour?"}}}); err != nil {
				return false, err
			}
			run.Pack.BlockedKind = "NOPE"
			return true, nil
		})
		return codeTurnResult{}
	}
	env.drive(context.Background())
	run, _ := loadRun(t, ps)
	if h := run.Handoffs[0]; h.Status != process.HandoffFailed || !strings.Contains(h.Error, "could not be applied") {
		t.Fatalf("handoff %+v", h)
	}
	if len(run.Items) != 1 {
		t.Fatalf("partial report left items: %+v", run.Items)
	}
}

// leaseLossPS reports the lease as taken over once the driver is running.
type leaseLossPS struct {
	*memCodeProjects
	lost atomicBool
}

type atomicBool struct {
	mu sync.Mutex
	v  bool
}

func (b *atomicBool) set(v bool) { b.mu.Lock(); b.v = v; b.mu.Unlock() }
func (b *atomicBool) get() bool  { b.mu.Lock(); defer b.mu.Unlock(); return b.v }

func (p *leaseLossPS) AcquireProcessLease(ctx context.Context, id, owner string, until time.Time) error {
	if p.lost.get() {
		return store.ErrCodeProcessLeased
	}
	return p.memCodeProjects.AcquireProcessLease(ctx, id, owner, until)
}

func TestDriverStopsWhenLeaseIsTakenOver(t *testing.T) {
	env, f, ps := newProcessTestEnv(t)
	lp := &leaseLossPS{memCodeProjects: ps}
	env.ps = lp
	oldRenew := codeProcessLeaseRenew
	codeProcessLeaseRenew = 20 * time.Millisecond
	t.Cleanup(func() { codeProcessLeaseRenew = oldRenew })
	assignOne(t, ps)
	f.onTurn = func(spec codeTurnSpec) codeTurnResult {
		if spec.Role == "" {
			t.Error("an Orchestrator turn ran after the lease was lost")
			return codeTurnResult{}
		}
		lp.lost.set(true)
		time.Sleep(150 * time.Millisecond) // several renew ticks
		return codeTurnResult{Err: errors.New("stopped")}
	}
	done := make(chan struct{})
	go func() { env.drive(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("driver kept running after losing its lease")
	}
}

func TestStuckHandoffsWaitForUser(t *testing.T) {
	env, f, ps := newProcessTestEnv(t)
	seedRun(t, ps, softwarePack(t), "x", nil, false, nil)
	// Two writes_code handoffs, one of them can never start because the
	// role it waits on is marked running by a turn that never ends.
	_, _, _ = codeUpdateRun(context.Background(), ps, "s1", func(run *process.Run) (bool, error) {
		run.OrchPending = false
		req, _ := run.CreateItem("REQ", "r", "", "", "", time.Now())
		run.Item(req.ID).Status = process.ItemDone
		code, _ := run.CreateItem("CODE", "c", "", "", "", time.Now())
		_, err := run.Assign("dev", []string{code.ID}, "go", time.Now())
		run.Roles["qa"].Status = process.RoleRunning // exclusive writes_code held forever
		return err == nil, err
	})
	orch := 0
	f.onTurn = func(spec codeTurnSpec) codeTurnResult {
		if spec.Role == "" {
			orch++
		}
		return codeTurnResult{}
	}
	env.drive(context.Background())
	run, _ := loadRun(t, ps)
	if run.Status != process.RunWaitingUser || orch > codeProcessStuckNotices+1 {
		t.Fatalf("stuck run: status %s after %d Orchestrator turns", run.Status, orch)
	}
}
