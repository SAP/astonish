package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/process"
	"github.com/SAP/astonish/pkg/store"
)

// startCutOff starts the run's first pending handoff as a dead driver
// would have left it: running, optionally with a submitted report.
func startCutOff(t *testing.T, ps *memCodeProjects, rep *process.Report) string {
	t.Helper()
	id := ""
	_, _, err := codeUpdateRun(context.Background(), ps, "s1", func(run *process.Run) (bool, error) {
		h := run.PendingHandoffs()[0]
		id = h.ID
		if err := run.StartHandoff(h.ID, time.Now()); err != nil {
			return false, err
		}
		if rep != nil {
			if err := run.SubmitReport(h.ID, 1, *rep); err != nil {
				return false, err
			}
		}
		return true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func roleSpecs(f *fakeProcessEnv, role process.RoleID) []codeTurnSpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []codeTurnSpec
	for _, s := range f.specs {
		if s.Role == role {
			out = append(out, s)
		}
	}
	return out
}

func orchSpecs(f *fakeProcessEnv) []codeTurnSpec { return roleSpecs(f, "") }

func reportingTurns(ps *memCodeProjects) func(spec codeTurnSpec) codeTurnResult {
	return func(spec codeTurnSpec) codeTurnResult {
		if spec.Role != "" {
			_, _, _ = codeUpdateRun(context.Background(), ps, "s1", func(run *process.Run) (bool, error) {
				return true, run.SubmitReport(spec.Handoff, spec.Attempt, process.Report{Status: process.ReportDone, Summary: "done again"})
			})
		}
		return codeTurnResult{}
	}
}

func TestRecoverAppliesReportSavedBeforeCrash(t *testing.T) {
	env, f, ps := newProcessTestEnv(t)
	assignOne(t, ps)
	id := startCutOff(t, ps, &process.Report{Status: process.ReportDone, Summary: "requirements written"})
	f.onTurn = reportingTurns(ps)
	env.drive(context.Background())
	if n := len(roleSpecs(f, "po")); n != 0 {
		t.Fatalf("the finished role turn re-ran %d time(s)", n)
	}
	run, _ := loadRun(t, ps)
	h := run.Handoff(id)
	if h.Status != process.HandoffDone || h.Attempt != 1 || h.Report == nil || h.Report.Summary != "requirements written" {
		t.Fatalf("handoff %+v", h)
	}
	if run.RecoveredAt == nil || run.Recoveries != 1 {
		t.Fatalf("recovery not recorded: %+v %d", run.RecoveredAt, run.Recoveries)
	}
	orch := orchSpecs(f)
	if len(orch) == 0 || !strings.Contains(orch[0].Message, "its report was applied") || !strings.Contains(orch[0].Message, "requirements written") {
		t.Fatalf("Orchestrator not told: %+v", orch)
	}
}

func TestRecoverRerunsInterruptedRoleWithNote(t *testing.T) {
	env, f, ps := newProcessTestEnv(t)
	assignOne(t, ps)
	id := startCutOff(t, ps, nil)
	f.onTurn = reportingTurns(ps)
	env.drive(context.Background())
	po := roleSpecs(f, "po")
	if len(po) != 1 || po[0].Attempt != 2 || !strings.HasPrefix(po[0].Message, codeInterruptedNote) {
		t.Fatalf("role turns %+v", po)
	}
	run, _ := loadRun(t, ps)
	h := run.Handoff(id)
	if h.Status != process.HandoffDone || h.Recoveries != 1 || h.Interrupted {
		t.Fatalf("handoff %+v", h)
	}
	orch := orchSpecs(f)
	if len(orch) == 0 || !strings.Contains(orch[0].Message, "interrupted by a server restart") {
		t.Fatalf("Orchestrator not told: %+v", orch)
	}
}

func TestRecoverRepeatsInterruptedOrchestratorTurn(t *testing.T) {
	env, f, ps := newProcessTestEnv(t)
	seedRun(t, ps, softwarePack(t), "Add a footer", nil, false, nil)
	// A dead driver had started an Orchestrator turn about the request and
	// a user message: nothing was consumed.
	_, _, _ = codeUpdateRun(context.Background(), ps, "s1", func(run *process.Run) (bool, error) {
		run.Inbox = append(run.Inbox, "make it blue")
		run.BeginOrchTurn(nil, 1, 0)
		run.OrchPending = false
		return true, nil
	})
	env.drive(context.Background())
	orch := orchSpecs(f)
	if len(orch) == 0 {
		t.Fatal("the Orchestrator turn was not repeated")
	}
	m := orch[0].Message
	if !strings.HasPrefix(m, "**New request**") || !strings.Contains(m, "make it blue") || !strings.Contains(m, "is repeated") {
		t.Fatalf("repeated turn message %q", m)
	}
	run, _ := loadRun(t, ps)
	if run.OrchActive || len(run.Inbox) != 0 {
		t.Fatalf("turn inputs not consumed after the repeat: active=%v inbox=%v", run.OrchActive, run.Inbox)
	}
}

func TestRecoverDeliveryIdempotent(t *testing.T) {
	env, _, ps := newProcessTestEnv(t)
	seedRun(t, ps, softwarePack(t), "x", nil, false, nil)
	_, _, _ = codeUpdateRun(context.Background(), ps, "s1", func(run *process.Run) (bool, error) {
		run.OrchPending = false
		run.DeliverRequested = true
		return true, nil
	})
	var mu sync.Mutex
	calls := 0
	env.deliver = func(context.Context, *process.Run) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		return "https://example.test/pull/1", nil
	}
	env.drive(context.Background())
	env.drive(context.Background())
	run, _ := loadRun(t, ps)
	if run.Status != process.RunDelivered || run.PRURL != "https://example.test/pull/1" || calls != 1 {
		t.Fatalf("status %s pr %q calls %d", run.Status, run.PRURL, calls)
	}
}

// recoverTestRequest builds an owner-scoped recovery request for s1.
func recoverTestRequest(t *testing.T, ps *memCodeProjects, user string) *http.Request {
	t.Helper()
	saved := codeProjectStoreOverride
	codeProjectStoreOverride = ps
	t.Cleanup(func() { codeProjectStoreOverride = saved })
	ctx, err := CodeProcessRecoveryContext(context.Background(), CodeRecoveryOwner{UserID: user, OrgSlug: "o", TeamSlug: "t"})
	if err != nil {
		t.Fatal(err)
	}
	r, _ := http.NewRequestWithContext(ctx, http.MethodGet, "/internal/code/process/recover", nil)
	return r
}

// stubRecovery swaps the session check, container and driver of
// CodeProcessRecover; drives counts started drivers.
func stubRecovery(t *testing.T, sessionOK bool, containerErr error) *atomic.Int64 {
	t.Helper()
	sc, rc, rd := codeRecoverSessionCheck, codeRecoverContainer, codeRecoverDrive
	t.Cleanup(func() { codeRecoverSessionCheck, codeRecoverContainer, codeRecoverDrive = sc, rc, rd })
	codeRecoverSessionCheck = func(*http.Request, string) (bool, error) { return sessionOK, nil }
	codeRecoverContainer = func(*http.Request, string) error { return containerErr }
	drives := &atomic.Int64{}
	codeRecoverDrive = func(codeTurnContext, string) { drives.Add(1) }
	return drives
}

func waitDrives(drives *atomic.Int64, want int64) bool {
	for i := 0; i < 100; i++ {
		if drives.Load() >= want {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

func TestRecoverRecoversExpiredRunAsOwner(t *testing.T) {
	_, _, ps := newProcessTestEnv(t)
	assignOne(t, ps)
	startCutOff(t, ps, nil)
	_ = ps.AcquireProcessLease(context.Background(), "s1", "dead-pod", time.Now().Add(-time.Second))
	drives := stubRecovery(t, true, nil)
	if got := CodeProcessRecover(recoverTestRequest(t, ps, "u1"), "s1"); got != CodeRecoverRecovered {
		t.Fatalf("outcome %s", got)
	}
	if !waitDrives(drives, 1) {
		t.Fatal("no driver started")
	}
	run, rec := loadRun(t, ps)
	if rec.LeaseOwner != codeProcessOwner || run.Handoffs[0].Status != process.HandoffPending || !run.Handoffs[0].Interrupted {
		t.Fatalf("lease %q handoff %+v", rec.LeaseOwner, run.Handoffs[0])
	}
}

func TestRecoverRefusesNonOwner(t *testing.T) {
	_, _, ps := newProcessTestEnv(t)
	assignOne(t, ps)
	drives := stubRecovery(t, true, nil)
	if got := CodeProcessRecover(recoverTestRequest(t, ps, "intruder"), "s1"); got != CodeRecoverRevoked {
		t.Fatalf("outcome %s", got)
	}
	run, _ := loadRun(t, ps)
	if run.Status != process.RunInterrupted || !strings.Contains(run.Error, "recovery refused") || drives.Load() != 0 {
		t.Fatalf("status %s error %q drives %d", run.Status, run.Error, drives.Load())
	}
}

func TestRecoverRefusesDeletedSession(t *testing.T) {
	_, _, ps := newProcessTestEnv(t)
	assignOne(t, ps)
	drives := stubRecovery(t, false, nil)
	if got := CodeProcessRecover(recoverTestRequest(t, ps, "u1"), "s1"); got != CodeRecoverRevoked {
		t.Fatalf("outcome %s", got)
	}
	run, rec := loadRun(t, ps)
	if run.Status != process.RunInterrupted || !strings.Contains(run.Error, "no longer exists") || drives.Load() != 0 || rec.LeaseOwner != "" {
		t.Fatalf("status %s error %q drives %d lease %q", run.Status, run.Error, drives.Load(), rec.LeaseOwner)
	}
}

func TestRecoverContainerFailureInterrupts(t *testing.T) {
	_, _, ps := newProcessTestEnv(t)
	assignOne(t, ps)
	drives := stubRecovery(t, true, errors.New("no capacity"))
	// The container comes back in the background (one slow container must
	// not hold up the sweep), so the failure shows on the run afterwards.
	if got := CodeProcessRecover(recoverTestRequest(t, ps, "u1"), "s1"); got != CodeRecoverRecovered {
		t.Fatalf("outcome %s", got)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if run, rec := loadRun(t, ps); run.Status == process.RunInterrupted && rec.LeaseOwner == "" || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	run, rec := loadRun(t, ps)
	if run.Status != process.RunInterrupted || !strings.Contains(run.Error, "no capacity") || drives.Load() != 0 || rec.LeaseOwner != "" {
		t.Fatalf("status %s error %q drives %d lease %q", run.Status, run.Error, drives.Load(), rec.LeaseOwner)
	}
}

func TestRecoverSkipsLiveLeasePausedAndWaiting(t *testing.T) {
	_, _, ps := newProcessTestEnv(t)
	assignOne(t, ps)
	drives := stubRecovery(t, true, nil)
	r := recoverTestRequest(t, ps, "u1")
	_ = ps.AcquireProcessLease(context.Background(), "s1", "live-pod", time.Now().Add(time.Minute))
	if got := CodeProcessRecover(r, "s1"); got != CodeRecoverSkipped {
		t.Fatalf("live lease: %s", got)
	}
	_ = ps.ReleaseProcessLease(context.Background(), "s1", "live-pod")
	for _, to := range []func(*process.Run) error{(*process.Run).Pause, (*process.Run).WaitUser} {
		_, _, _ = codeUpdateRun(context.Background(), ps, "s1", func(run *process.Run) (bool, error) {
			if run.Status != process.RunRunning {
				if err := run.Resume(); err != nil {
					run.Status = process.RunRunning
				}
			}
			return true, to(run)
		})
		if got := CodeProcessRecover(r, "s1"); got != CodeRecoverSkipped {
			t.Fatalf("status %s: %s", func() process.RunStatus { run, _ := loadRun(t, ps); return run.Status }(), got)
		}
	}
	if drives.Load() != 0 {
		t.Fatalf("drives %d", drives.Load())
	}
}

// resetCodeShutdown gives a test its own shutdown context.
func resetCodeShutdown(t *testing.T) {
	t.Helper()
	oldCtx, oldCancel := codeShutdownCtx, codeShutdownCancel
	codeShutdownCtx, codeShutdownCancel = context.WithCancel(context.Background())
	t.Cleanup(func() {
		codeShutdownCancel()
		codeShutdownCtx, codeShutdownCancel = oldCtx, oldCancel
	})
}

func TestShutdownLeavesHandoffForRecovery(t *testing.T) {
	resetCodeShutdown(t)
	env, f, ps := newProcessTestEnv(t)
	assignOne(t, ps)
	f.onTurn = func(spec codeTurnSpec) codeTurnResult {
		if spec.Role != "" {
			codeShutdownCancel() // the pod is shutting down mid-turn
			return codeTurnResult{Err: context.Canceled}
		}
		return codeTurnResult{}
	}
	env.drive(context.Background())
	// Wait for the role goroutine to finish and release the lease; a fixed
	// sleep flakes on a loaded CI runner.
	_, rec := loadRun(t, ps)
	for deadline := time.Now().Add(5 * time.Second); rec.LeaseOwner != "" && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
		_, rec = loadRun(t, ps)
	}
	time.Sleep(50 * time.Millisecond)
	run, rec := loadRun(t, ps)
	if h := run.Handoffs[0]; h.Status != process.HandoffRunning || h.Error != "" {
		t.Fatalf("handoff after shutdown %+v", h)
	}
	if rec.LeaseOwner != "" {
		t.Fatalf("lease kept on shutdown: %q", rec.LeaseOwner)
	}
	// Another pod (here: a fresh shutdown context) recovers and re-runs it.
	codeShutdownCtx, codeShutdownCancel = context.WithCancel(context.Background())
	f.onTurn = reportingTurns(ps)
	// The interrupted driver's role goroutine may still be finishing on a
	// loaded machine; a recovery pass that starts before it is done finds
	// nothing to re-run, exactly like a sweep that is too early. Sweep again
	// until the re-run lands, as the daemon's recovery loop does.
	env.drive(context.Background())
	po := roleSpecs(f, "po")
	for deadline := time.Now().Add(10 * time.Second); len(po) < 2 && time.Now().Before(deadline); po = roleSpecs(f, "po") {
		time.Sleep(20 * time.Millisecond)
		env.drive(context.Background())
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if run, _ := loadRun(t, ps); run.Handoffs[0].Status == process.HandoffDone {
			break
		}
	}
	if len(po) != 2 || po[1].Attempt != 2 || !strings.HasPrefix(po[1].Message, codeInterruptedNote) {
		t.Fatalf("role turns %+v", po)
	}
	if run, _ := loadRun(t, ps); run.Handoffs[0].Status != process.HandoffDone {
		t.Fatalf("handoff %+v", run.Handoffs[0])
	}
}

func TestCodeRecoveryPrincipalScoped(t *testing.T) {
	if _, err := CodeProcessRecoveryContext(context.Background(), CodeRecoveryOwner{UserID: "u1", OrgSlug: "o"}); err == nil {
		t.Fatal("incomplete owner accepted")
	}
	ctx, err := CodeProcessRecoveryContext(context.Background(), CodeRecoveryOwner{UserID: "u1", OrgSlug: "o", TeamSlug: "t"})
	if err != nil {
		t.Fatal(err)
	}
	p, ok := execution.PrincipalFromContext(ctx)
	if !ok || p.Authentication != execution.AuthMethodCodeRecovery || p.Subject != "u1" || len(p.Roles) != 0 || len(p.Scopes) != 0 || p.OrgSlug != "o" || p.TeamSlug != "t" {
		t.Fatalf("principal %+v", p)
	}
	pu := PlatformUserFromContext(ctx)
	if pu == nil || pu.ID != "u1" || pu.Role != "member" || pu.PlatformRole != "" {
		t.Fatalf("platform user %+v", pu)
	}
	tc := store.TenantContextFrom(ctx)
	if tc == nil || tc.OrgSlug != "o" || tc.TeamSlug != "t" || tc.UserID != "u1" {
		t.Fatalf("tenant %+v", tc)
	}
	r, _ := http.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
	if effectiveUserID(r) != "u1" {
		t.Fatalf("effective user %q", effectiveUserID(r))
	}
}

func TestCodeProcessStartRecordsOwner(t *testing.T) {
	// The owner fallback: a run without Owner recovers as the binding's
	// user in the scanned team; a run with Owner keeps its own.
	_, _, ps := newProcessTestEnv(t)
	assignOne(t, ps)
	rec, _ := ps.GetProcess(context.Background(), "s1")
	b, _ := ps.GetBinding(context.Background(), "s1")
	o, ok := CodeProcessRecoverCandidate(rec, b, "o", "t", time.Now())
	if !ok || o.UserID != "u1" || o.TeamSlug != "t" {
		t.Fatalf("fallback owner %+v %v", o, ok)
	}
	_, _, _ = codeUpdateRun(context.Background(), ps, "s1", func(run *process.Run) (bool, error) {
		run.Owner = &process.RunOwner{UserID: "u2", OrgSlug: "o2", TeamSlug: "t2"}
		return true, nil
	})
	rec, _ = ps.GetProcess(context.Background(), "s1")
	if o, ok := CodeProcessRecoverCandidate(rec, b, "o", "t", time.Now()); !ok || o != (CodeRecoveryOwner{UserID: "u2", OrgSlug: "o2", TeamSlug: "t2"}) {
		t.Fatalf("run owner %+v %v", o, ok)
	}
}

func TestUserMessageRecoversStaleRun(t *testing.T) {
	_, _, ps := newProcessTestEnv(t)
	assignOne(t, ps)
	startCutOff(t, ps, nil)
	saved := codeProjectStoreOverride
	codeProjectStoreOverride = ps
	t.Cleanup(func() { codeProjectStoreOverride = saved })
	r, _ := http.NewRequest(http.MethodPost, "/api/studio/chat", nil)
	// A live lease (another pod drives it): the user turn leaves it alone.
	_ = ps.AcquireProcessLease(context.Background(), "s1", "live-pod", time.Now().Add(time.Minute))
	if undo := codeProcessBeforeUserTurn(r, "s1"); undo != nil {
		t.Fatal("reopened a running run")
	}
	if run, _ := loadRun(t, ps); run.Handoffs[0].Status != process.HandoffRunning {
		t.Fatalf("live run recovered: %+v", run.Handoffs[0])
	}
	// The driver died: the user's turn sees the recovered board.
	_ = ps.ReleaseProcessLease(context.Background(), "s1", "live-pod")
	undo := codeProcessBeforeUserTurn(r, "s1")
	run, rec := loadRun(t, ps)
	// The lease stays with this process for the user's turn, so no sweep
	// starts an Orchestrator turn in the session meanwhile.
	if rec.LeaseOwner != codeProcessOwner || undo == nil {
		t.Fatalf("recovery lease not held for the turn: %q (undo %v)", rec.LeaseOwner, undo != nil)
	}
	if got, _ := ps.ListRecoverableProcesses(context.Background(), time.Now(), 10); len(got) != 0 {
		t.Fatalf("the sweep would take the run during the user's turn: %d", len(got))
	}
	// A turn rejected before it starts gives the lease up.
	undo()
	if _, rec := loadRun(t, ps); rec.LeaseOwner != "" {
		t.Fatalf("lease kept after the turn was rejected: %q", rec.LeaseOwner)
	}
	h := run.Handoffs[0]
	if h.Status != process.HandoffPending || !h.Interrupted || run.Item("REQ-1").Status != process.ItemAssigned {
		t.Fatalf("handoff %+v item %+v", h, run.Item("REQ-1"))
	}
	ctxText := codeProcessTurnContext(r, "s1")
	if !strings.Contains(ctxText, "REQ-1 [assigned]") {
		t.Fatalf("Orchestrator context still shows stale work: %s", ctxText)
	}
	if len(run.Notices) == 0 || !strings.Contains(strings.Join(run.Notices, "\n"), "interrupted by a server restart") {
		t.Fatalf("notices %v", run.Notices)
	}
}

// A run another pod took over (live lease) is never recovered by a user
// request or Continue: its running turn is not reverted under that pod.
func TestResumeLeavesTakenOverRunAlone(t *testing.T) {
	_, _, ps := newProcessTestEnv(t)
	assignOne(t, ps)
	startCutOff(t, ps, nil)
	saved := codeProjectStoreOverride
	codeProjectStoreOverride = ps
	t.Cleanup(func() { codeProjectStoreOverride = saved })
	_ = ps.AcquireProcessLease(context.Background(), "s1", "other-pod", time.Now().Add(time.Minute))
	r, _ := http.NewRequest(http.MethodPost, "/api/code/sessions/s1/process/continue", nil)
	if _, err := codeResumeProcessRun(r, "s1"); err != nil {
		t.Fatal(err)
	}
	if codeRecoverStaleRun(context.Background(), ps, "s1") {
		t.Fatal("recovered a run another pod drives")
	}
	run, rec := loadRun(t, ps)
	if h := run.Handoffs[0]; h.Status != process.HandoffRunning || h.Recoveries != 0 || rec.LeaseOwner != "other-pod" {
		t.Fatalf("handoff %+v lease %q", h, rec.LeaseOwner)
	}
}

// A panic while the container comes back releases the lease and stops its
// renewal for good (no leaked renewer keeping a driverless run leased).
func TestRecoverPanicStopsLeaseRenewal(t *testing.T) {
	_, _, ps := newProcessTestEnv(t)
	assignOne(t, ps)
	startCutOff(t, ps, nil)
	setLeaseTiming(t, 300*time.Millisecond)
	_ = ps.AcquireProcessLease(context.Background(), "s1", "dead-pod", time.Now().Add(-time.Second))
	drives := stubRecovery(t, true, nil)
	codeRecoverContainer = func(*http.Request, string) error { panic("boom") }
	if got := CodeProcessRecover(recoverTestRequest(t, ps, "u1"), "s1"); got != CodeRecoverRecovered {
		t.Fatalf("outcome %s", got)
	}
	waitFor(t, func() bool {
		run, rec := loadRun(t, ps)
		return run.Status == process.RunInterrupted && rec.LeaseOwner == ""
	}, "run interrupted, lease free")
	// Several renewal periods later the lease is still free.
	time.Sleep(4 * codeProcessLeaseRenew)
	if _, rec := loadRun(t, ps); rec.LeaseOwner != "" || drives.Load() != 0 {
		t.Fatalf("lease re-acquired after the panic: %q drives %d", rec.LeaseOwner, drives.Load())
	}
}

// When another pod takes the run over while the container comes back, the
// recovery leaves the run alone: no Recover, no driver.
func TestRecoverLeaseLostDuringPrepareSkipsRecover(t *testing.T) {
	_, _, ps := newProcessTestEnv(t)
	assignOne(t, ps)
	startCutOff(t, ps, nil)
	setLeaseTiming(t, 300*time.Millisecond)
	_ = ps.AcquireProcessLease(context.Background(), "s1", "dead-pod", time.Now().Add(-time.Second))
	drives := stubRecovery(t, true, nil)
	renew := codeProcessLeaseRenew
	done := make(chan struct{})
	codeRecoverContainer = func(*http.Request, string) error {
		defer close(done)
		// Another pod takes the run (as after renewals failed for a TTL).
		ps.mu.Lock()
		p := ps.proc("s1")
		p.leaseOwner, p.leaseUntil = "other-pod", time.Now().Add(time.Minute)
		ps.mu.Unlock()
		time.Sleep(3 * renew)
		return nil
	}
	if got := CodeProcessRecover(recoverTestRequest(t, ps, "u1"), "s1"); got != CodeRecoverRecovered {
		t.Fatalf("outcome %s", got)
	}
	<-done
	time.Sleep(2 * renew)
	run, rec := loadRun(t, ps)
	if h := run.Handoffs[0]; h.Status != process.HandoffRunning || h.Recoveries != 0 || rec.LeaseOwner != "other-pod" || drives.Load() != 0 {
		t.Fatalf("handoff %+v lease %q drives %d", h, rec.LeaseOwner, drives.Load())
	}
}

// Only a bounded number of recoveries prepare containers at once; beyond
// that the run's lease is not taken (left for the next sweep or another pod).
func TestRecoverBoundsConcurrentPreparation(t *testing.T) {
	_, _, ps := newProcessTestEnv(t)
	assignOne(t, ps)
	startCutOff(t, ps, nil)
	_ = ps.AcquireProcessLease(context.Background(), "s1", "dead-pod", time.Now().Add(-time.Second))
	stubRecovery(t, true, nil)
	saved := codeRecoverSlots
	codeRecoverSlots = make(chan struct{}, 1)
	codeRecoverSlots <- struct{}{} // another recovery is preparing
	t.Cleanup(func() { codeRecoverSlots = saved })
	if got := CodeProcessRecover(recoverTestRequest(t, ps, "u1"), "s1"); got != CodeRecoverBusy {
		t.Fatalf("outcome %s", got)
	}
	if _, rec := loadRun(t, ps); rec.LeaseOwner != "dead-pod" {
		t.Fatalf("lease taken without a free slot: %q", rec.LeaseOwner)
	}
	<-codeRecoverSlots
	if got := CodeProcessRecover(recoverTestRequest(t, ps, "u1"), "s1"); got != CodeRecoverRecovered {
		t.Fatalf("outcome with a free slot %s", got)
	}
	waitFor(t, func() bool { return len(codeRecoverSlots) == 0 }, "slot freed")
}

func setLeaseTiming(t *testing.T, ttl time.Duration) {
	t.Helper()
	ot, or := codeProcessLeaseTTL, codeProcessLeaseRenew
	codeProcessLeaseTTL, codeProcessLeaseRenew = ttl, ttl/3
	t.Cleanup(func() { codeProcessLeaseTTL, codeProcessLeaseRenew = ot, or })
}
