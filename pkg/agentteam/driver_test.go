package agentteam

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/process"
)

// memStore is an in-memory RunStore with a lease.
type memStore struct {
	mu         sync.Mutex
	raw        []byte
	rev        int64
	leaseOwner string
	leaseUntil time.Time
}

func (s *memStore) Load(_ context.Context, _ string) (*process.Run, int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.raw == nil {
		return nil, s.rev, nil
	}
	run, err := process.DecodeRun(s.raw)
	return run, s.rev, err
}

func (s *memStore) CAS(_ context.Context, _ string, rev int64, run *process.Run) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rev != s.rev {
		return 0, ErrConflict
	}
	raw, err := json.Marshal(run)
	if err != nil {
		return 0, err
	}
	s.raw, s.rev = raw, s.rev+1
	return s.rev, nil
}

func (s *memStore) AcquireLease(_ context.Context, _, owner string, until time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.leaseOwner != "" && s.leaseOwner != owner && time.Now().Before(s.leaseUntil) {
		return ErrLeased
	}
	s.leaseOwner, s.leaseUntil = owner, until
	return nil
}

func (s *memStore) ReleaseLease(_ context.Context, _, owner string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.leaseOwner == owner {
		s.leaseOwner, s.leaseUntil = "", time.Time{}
	}
	return nil
}

func (s *memStore) run(t *testing.T) *process.Run {
	t.Helper()
	r, _, err := s.Load(context.Background(), "m")
	if err != nil || r == nil {
		t.Fatalf("load: %v", err)
	}
	return r
}

func (s *memStore) put(t *testing.T, run *process.Run) {
	t.Helper()
	raw, _ := json.Marshal(run)
	s.mu.Lock()
	s.raw, s.rev = raw, s.rev+1
	s.mu.Unlock()
}

// fakeHost runs role turns with a function; Orchestrator turns with orch.
type fakeHost struct {
	store   *memStore
	role    func(spec TurnSpec) TurnResult
	orch    func(spec TurnSpec) TurnResult
	stopped sync.Map
	mu      sync.Mutex
	running int
	maxPar  int
	// provider/model record the last role turn's LLM choice.
	provider string
	model    string
}

func (h *fakeHost) EnsureRoleSession(_ context.Context, _ string, role *process.RoleSpec, work, existing string) (string, error) {
	if existing != "" {
		return existing, nil
	}
	if work != "" {
		return "s-" + string(role.ID) + "-" + work, nil
	}
	return "s-" + string(role.ID), nil
}

func (h *fakeHost) RunTurn(_ context.Context, spec TurnSpec) TurnResult {
	if spec.Role == "" {
		if h.orch != nil {
			return h.orch(spec)
		}
		return TurnResult{}
	}
	h.mu.Lock()
	h.running++
	h.provider, h.model = spec.Provider, spec.Model
	if h.running > h.maxPar {
		h.maxPar = h.running
	}
	h.mu.Unlock()
	defer func() { h.mu.Lock(); h.running--; h.mu.Unlock() }()
	return h.role(spec)
}

func (h *fakeHost) StopTurn(sessionID string) { h.stopped.Store(sessionID, true) }

type fakePrompts struct{}

func (fakePrompts) OrchestratorMessage(*process.Run) string { return "reports" }
func (fakePrompts) HandoffMessage(_ *process.Run, h *process.Handoff) string {
	if h.Redirect != "" {
		return "correction: " + h.Redirect
	}
	if h.Interrupted {
		return "interrupted note"
	}
	return "do " + strings.Join(h.Items, ",")
}
func (fakePrompts) RoleSystemContext(*process.Run, *process.RoleSpec) string { return "" }

type fakeDeliverer struct{ n atomic.Int32 }

func (d *fakeDeliverer) Deliver(context.Context, *process.Run) (string, error) {
	d.n.Add(1)
	return "https://example.test/done", nil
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

func newTeam(s *memStore, h *fakeHost) *Team {
	return &Team{
		MainID: "m", Store: s, Host: h, Prompts: fakePrompts{}, Deliverer: &fakeDeliverer{}, Owner: "me",
		Config: Config{LeaseTTL: 30 * time.Second, LeaseRenew: 50 * time.Millisecond, InterruptPoll: 10 * time.Millisecond,
			ProgressEvery: time.Hour, BusyWait: 10 * time.Millisecond},
	}
}

// roleReport makes a role turn submit a done report.
func doneReport(s *memStore, spec TurnSpec) TurnResult {
	_ = SubmitReport(context.Background(), s, "m", spec.Handoff, spec.Attempt, process.Report{Status: process.ReportDone, Summary: "ok"})
	return TurnResult{}
}

func TestDriverParallelUnlessExclusive(t *testing.T) {
	p := twoRolePack(t)
	// Make both roles non-exclusive and give each an item: they must overlap.
	s := &memStore{}
	run := process.NewRun(p, "r1", "write", "piece", nil, "f", time.Now())
	s.put(t, run)
	ctx := context.Background()
	items, err := CreateItems(ctx, s, "m", []ItemArg{{Kind: "DRAFT", Title: "a"}, {Kind: "DRAFT", Title: "b"}})
	if err != nil {
		t.Fatal(err)
	}
	// Two drafts to the same writer would be one role; use writer twice via
	// two handoffs is serialised by role. Use writer + a NOTE for reviewer.
	note, err := CreateItems(ctx, s, "m", []ItemArg{{Kind: "NOTE", Title: "q", Owner: "reviewer", Parent: items[0].ID}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ref, err := Assign(ctx, s, "m", "writer", []string{items[1].ID}, "go"); err != nil || ref != nil {
		t.Fatalf("assign writer: %v %v", err, ref)
	}
	if _, ref, err := Assign(ctx, s, "m", "reviewer", []string{note[0].ID}, "answer"); err != nil || ref != nil {
		t.Fatalf("assign reviewer: %v %v", err, ref)
	}
	h := &fakeHost{store: s}
	h.role = func(spec TurnSpec) TurnResult {
		time.Sleep(150 * time.Millisecond)
		return doneReport(s, spec)
	}
	newTeam(s, h).Drive(ctx)
	if h.maxPar < 2 {
		t.Fatalf("roles without an exclusive capability should run in parallel, max %d", h.maxPar)
	}
	got := s.run(t)
	for _, id := range []string{items[1].ID, note[0].ID} {
		if it := got.Item(id); it == nil || it.Status != process.ItemDone {
			t.Fatalf("%s not done: %+v", id, it)
		}
	}
}

func TestDriverLeaseTakeoverStops(t *testing.T) {
	p := twoRolePack(t)
	s := &memStore{}
	s.put(t, process.NewRun(p, "r1", "write", "piece", nil, "f", time.Now()))
	ctx := context.Background()
	items, _ := CreateItems(ctx, s, "m", []ItemArg{{Kind: "DRAFT", Title: "a"}})
	if _, ref, err := Assign(ctx, s, "m", "writer", []string{items[0].ID}, "go"); err != nil || ref != nil {
		t.Fatalf("assign: %v %v", err, ref)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	h := &fakeHost{store: s}
	h.role = func(spec TurnSpec) TurnResult {
		close(started)
		<-release
		return doneReport(s, spec)
	}
	team := newTeam(s, h)
	done := make(chan struct{})
	go func() { team.Drive(ctx); close(done) }()
	<-started
	// Another process takes the lease over.
	s.mu.Lock()
	s.leaseOwner, s.leaseUntil = "other", time.Now().Add(time.Hour)
	s.mu.Unlock()
	// The in-flight turn is stopped (the host's StopTurn); this role ignores
	// it and runs on until released, and the driver waits for it.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := h.stopped.Load("s-writer"); ok {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, ok := h.stopped.Load("s-writer"); !ok {
		t.Fatal("losing the lease did not stop the role's runner")
	}
	select {
	case <-done:
		t.Fatal("driver must wait for its in-flight turn")
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("driver did not stop after losing the lease")
	}
	if got := s.run(t); got.Status != process.RunRunning {
		t.Fatalf("run status %s; the new driver owns it", got.Status)
	}
	if s.leaseOwner != "other" {
		t.Fatalf("lease owner %q, want other", s.leaseOwner)
	}
}

func TestInterruptRedirectRequeuesWithCorrection(t *testing.T) {
	p := twoRolePack(t)
	s := &memStore{}
	s.put(t, process.NewRun(p, "r1", "write", "piece", nil, "f", time.Now()))
	ctx := context.Background()
	items, _ := CreateItems(ctx, s, "m", []ItemArg{{Kind: "DRAFT", Title: "a"}})
	hh, _, _ := Assign(ctx, s, "m", "writer", []string{items[0].ID}, "go")
	var msgs []string
	var mu sync.Mutex
	h := &fakeHost{store: s}
	h.role = func(spec TurnSpec) TurnResult {
		mu.Lock()
		msgs = append(msgs, spec.Message)
		n := len(msgs)
		mu.Unlock()
		if n == 1 {
			if ref, err := Interrupt(ctx, s, "m", hh.ID, "redirect", "focus on pricing"); err != nil || ref != nil {
				t.Errorf("interrupt: %v %v", err, ref)
			}
			for i := 0; i < 200; i++ {
				if _, ok := h.stopped.Load(spec.SessionID); ok {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			return TurnResult{}
		}
		return doneReport(s, spec)
	}
	newTeam(s, h).Drive(ctx)
	if len(msgs) != 2 || !strings.Contains(msgs[1], "correction: focus on pricing") {
		t.Fatalf("redirect should re-run the handoff with the correction, got %q", msgs)
	}
	if it := s.run(t).Item(items[0].ID); it.Status != process.ItemDone {
		t.Fatalf("item %s", it.Status)
	}
}

func TestOrchTurnInputsConsumedOnlyAtEnd(t *testing.T) {
	p := twoRolePack(t)
	s := &memStore{}
	run := process.NewRun(p, "r1", "write", "piece", nil, "f", time.Now())
	run.Inbox = []string{"hello"}
	s.put(t, run)
	h := &fakeHost{store: s}
	var during *process.Run
	h.orch = func(TurnSpec) TurnResult {
		during = s.run(t)
		return TurnResult{}
	}
	newTeam(s, h).Drive(context.Background())
	if during == nil || !during.OrchActive || len(during.Inbox) != 1 {
		t.Fatalf("inputs must stay recorded while the turn runs: %+v", during)
	}
	got := s.run(t)
	if got.OrchActive || len(got.Inbox) != 0 {
		t.Fatalf("inputs must be consumed when the turn ends: active=%v inbox=%v", got.OrchActive, got.Inbox)
	}
	if got.Status != process.RunWaitingUser {
		t.Fatalf("status %s, want waiting_user", got.Status)
	}
}

// TestDriverOrchWhileWorkingAnswersDuringRoleTurn proves that with
// OrchWhileWorking the Orchestrator answers new user input while a role
// turn is still running, and that the role's result is still applied.
func TestDriverOrchWhileWorkingAnswersDuringRoleTurn(t *testing.T) {
	p, err := process.Builtin("assistant")
	if err != nil {
		t.Fatal(err)
	}
	s := &memStore{}
	run := process.NewRun(p, "r1", "research", "request", nil, "f", time.Now())
	s.put(t, run)
	ctx := context.Background()
	items, err := CreateItems(ctx, s, "m", []ItemArg{{Kind: "TASK", Title: "research", Owner: "generalist"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ref, err := Assign(ctx, s, "m", "generalist", []string{items[0].ID}, "go"); err != nil || ref != nil {
		t.Fatalf("assign: %v %v", err, ref)
	}
	release := make(chan struct{})
	var answeredWhileWorking atomic.Bool
	h := &fakeHost{store: s}
	h.role = func(spec TurnSpec) TurnResult {
		// The user writes while the role works.
		_, _ = Update(ctx, s, "m", func(r *process.Run) (bool, error) { return r.Input("how is it going?") == nil, nil })
		<-release
		return doneReport(s, spec)
	}
	h.orch = func(spec TurnSpec) TurnResult {
		cur := s.run(t)
		if len(cur.Inbox) > 0 && cur.Handoffs[0].Status == process.HandoffRunning {
			answeredWhileWorking.Store(true)
			close(release)
		}
		return TurnResult{}
	}
	team := newTeam(s, h)
	team.Config.OrchWhileWorking = true
	done := make(chan struct{})
	go func() { team.Drive(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("driver did not finish")
	}
	if !answeredWhileWorking.Load() {
		t.Fatal("the Orchestrator did not answer while the role worked")
	}
	if got := s.run(t).Handoffs[0].Status; got != process.HandoffDone {
		t.Fatalf("handoff %s", got)
	}
}

// gatedHost blocks EnsureRoleSession until released, so a test can change
// the run between the handoff starting and its turn.
type gatedHost struct {
	*fakeHost
	opening chan struct{}
	release chan struct{}
}

func (h *gatedHost) EnsureRoleSession(ctx context.Context, main string, role *process.RoleSpec, work, existing string) (string, error) {
	select {
	case h.opening <- struct{}{}:
	default:
	}
	<-h.release
	return h.fakeHost.EnsureRoleSession(ctx, main, role, work, existing)
}

// TestDriverPauseDuringRoleStartupNeverRunsTurn: a pause that lands after
// the handoff was marked running — after the pauser stopped the runners it
// could see — fences the role turn out: it never starts.
func TestDriverPauseDuringRoleStartupNeverRunsTurn(t *testing.T) {
	p := twoRolePack(t)
	s := &memStore{}
	s.put(t, process.NewRun(p, "r1", "write", "piece", nil, "f", time.Now()))
	ctx := context.Background()
	items, err := CreateItems(ctx, s, "m", []ItemArg{{Kind: "DRAFT", Title: "a"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ref, err := Assign(ctx, s, "m", "writer", []string{items[0].ID}, "go"); err != nil || ref != nil {
		t.Fatalf("assign: %v %v", err, ref)
	}
	var turns atomic.Int32
	h := &gatedHost{fakeHost: &fakeHost{store: s}, opening: make(chan struct{}, 1), release: make(chan struct{})}
	h.role = func(spec TurnSpec) TurnResult { turns.Add(1); return doneReport(s, spec) }
	team := newTeam(s, h.fakeHost)
	team.Host = h
	done := make(chan struct{})
	go func() { team.Drive(ctx); close(done) }()
	select {
	case <-h.opening:
	case <-time.After(5 * time.Second):
		t.Fatal("the role session was never opened")
	}
	// The user pauses while the role is starting up.
	if _, err := Update(ctx, s, "m", func(cur *process.Run) (bool, error) { return cur.Pause() == nil, nil }); err != nil {
		t.Fatal(err)
	}
	close(h.release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the driver did not stop after the pause")
	}
	if n := turns.Load(); n != 0 {
		t.Fatalf("a role turn ran after the pause (%d)", n)
	}
	if got := s.run(t); got.Status != process.RunPaused {
		t.Fatalf("status %s", got.Status)
	}
}

// admitHost runs role turns like a host that registers the runner and then
// asks spec.Admit; before admitting it lets the test change the run (the
// window after the driver's last check and before registration).
type admitHost struct {
	*fakeHost
	beforeRegister func()
	ran            atomic.Int32
	refused        atomic.Int32
}

func (h *admitHost) RunTurn(ctx context.Context, spec TurnSpec) TurnResult {
	if spec.Role == "" {
		return h.fakeHost.RunTurn(ctx, spec)
	}
	if h.beforeRegister != nil {
		h.beforeRegister()
	}
	// The runner is registered here; the host asks the final fence.
	if spec.Admit != nil && !spec.Admit() {
		h.refused.Add(1)
		return TurnResult{Err: context.Canceled}
	}
	h.ran.Add(1)
	return doneReport(h.store, spec)
}

func oneHandoffRun(t *testing.T) (*memStore, context.Context) {
	t.Helper()
	s := &memStore{}
	s.put(t, process.NewRun(twoRolePack(t), "r1", "write", "piece", nil, "f", time.Now()))
	ctx := context.Background()
	items, err := CreateItems(ctx, s, "m", []ItemArg{{Kind: "DRAFT", Title: "a"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ref, err := Assign(ctx, s, "m", "writer", []string{items[0].ID}, "go"); err != nil || ref != nil {
		t.Fatalf("assign: %v %v", err, ref)
	}
	return s, ctx
}

// TestDriverPauseBeforeRunnerRegistrationStopsTurn: a pause that lands
// after the driver's last admission check but before the host registers
// the runner is caught by the fence at registration.
func TestDriverPauseBeforeRunnerRegistrationStopsTurn(t *testing.T) {
	s, ctx := oneHandoffRun(t)
	h := &admitHost{fakeHost: &fakeHost{store: s}}
	h.beforeRegister = func() {
		if _, err := Update(ctx, s, "m", func(cur *process.Run) (bool, error) { return cur.Pause() == nil, nil }); err != nil {
			t.Error(err)
		}
	}
	team := newTeam(s, h.fakeHost)
	team.Host = h
	done := make(chan struct{})
	go func() { team.Drive(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("driver did not stop")
	}
	if h.ran.Load() != 0 || h.refused.Load() != 1 {
		t.Fatalf("ran=%d refused=%d, want the registered runner refused", h.ran.Load(), h.refused.Load())
	}
	if got := s.run(t); got.Status != process.RunPaused {
		t.Fatalf("status %s", got.Status)
	}
}

// TestDriverStopsRoleTurnWhenRunDeleted: a role turn whose run record is
// deleted is stopped by the watcher (a missing run is not "keep going").
func TestDriverStopsRoleTurnWhenRunDeleted(t *testing.T) {
	s, ctx := oneHandoffRun(t)
	started := make(chan TurnSpec, 1)
	h := &fakeHost{store: s}
	h.role = func(spec TurnSpec) TurnResult {
		started <- spec
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if _, ok := h.stopped.Load(spec.SessionID); ok {
				return TurnResult{Err: context.Canceled}
			}
			time.Sleep(5 * time.Millisecond)
		}
		return TurnResult{}
	}
	team := newTeam(s, h)
	go team.Drive(ctx)
	<-started
	s.mu.Lock()
	s.raw, s.rev = nil, s.rev+1 // the Bot was deleted
	s.mu.Unlock()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := h.stopped.Load("s-writer"); ok {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the role turn of a deleted run was not stopped")
}

// flakyStore fails Load a given number of times once armed; with failAll
// every Load fails until the first CAS attempt after arming (the attempt
// being resolved), which is let through.
type flakyStore struct {
	*memStore
	fail    atomic.Int32
	failAll atomic.Bool
}

func (f *flakyStore) Load(ctx context.Context, id string) (*process.Run, int64, error) {
	if f.failAll.Load() {
		return nil, 0, errTransient
	}
	if f.fail.Load() > 0 && f.fail.Add(-1) >= 0 {
		return nil, 0, errTransient
	}
	return f.memStore.Load(ctx, id)
}

var errTransient = errors.New("transient store error")

// armingHost arms the store's failures when the role session opens, i.e.
// after Running was saved and before the admission check.
type armingHost struct {
	*fakeHost
	arm func()
}

func (h *armingHost) EnsureRoleSession(ctx context.Context, main string, role *process.RoleSpec, work, existing string) (string, error) {
	h.arm()
	return h.fakeHost.EnsureRoleSession(ctx, main, role, work, existing)
}

// TestDriverAdmissionReadErrorNeverStrandsHandoff: a one-shot store read
// error after Running was saved is retried and the turn runs; reads that
// fail for every admission retry fail the attempt (recorded once the store
// answers again) instead of leaving it Running with no runner.
func TestDriverAdmissionReadErrorNeverStrandsHandoff(t *testing.T) {
	old := admissionBackoff
	admissionBackoff = time.Millisecond
	t.Cleanup(func() { admissionBackoff = old })
	for _, tc := range []struct {
		name     string
		failures int32
		wantRan  bool
	}{{"one-shot", 1, true}, {"every-retry", 0, false}} {
		t.Run(tc.name, func(t *testing.T) {
			mem, ctx := oneHandoffRun(t)
			fs := &flakyStore{memStore: mem}
			var ran atomic.Int32
			fh := &fakeHost{store: mem}
			fh.role = func(spec TurnSpec) TurnResult { ran.Add(1); return doneReport(mem, spec) }
			var armed atomic.Bool
			h := &armingHost{fakeHost: fh, arm: func() {
				if armed.CompareAndSwap(false, true) {
					if tc.wantRan {
						fs.fail.Store(tc.failures)
						return
					}
					// Unreadable for the whole admission window, then
					// readable again so the failure can be recorded.
					fs.failAll.Store(true)
					time.AfterFunc(time.Duration(admissionReads)*admissionBackoff*8, func() { fs.failAll.Store(false) })
				}
			}}
			team := newTeam(mem, fh)
			team.Store, team.Host = fs, h
			done := make(chan struct{})
			go func() { team.Drive(ctx); close(done) }()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("driver did not finish")
			}
			hs := mem.run(t).Handoffs
			if len(hs) != 1 || hs[0].Status == process.HandoffRunning {
				t.Fatalf("handoff stranded: %+v", hs)
			}
			if tc.wantRan && ran.Load() != 1 {
				t.Fatalf("turn did not run after a transient error (ran=%d, status %s)", ran.Load(), hs[0].Status)
			}
			if !tc.wantRan && (ran.Load() != 0 || hs[0].Status != process.HandoffFailed || !strings.Contains(hs[0].Error, "could not be read")) {
				t.Fatalf("unreadable state: ran=%d status=%s error=%q, want failed", ran.Load(), hs[0].Status, hs[0].Error)
			}
		})
	}
}

// TestDriverFinalAdmissionFailsClosed: when the final check at runner
// registration cannot read the run state, the turn is refused (no agent
// work) and the attempt is resolved, not admitted unverified.
func TestDriverFinalAdmissionFailsClosed(t *testing.T) {
	old := admissionBackoff
	admissionBackoff = time.Millisecond
	t.Cleanup(func() { admissionBackoff = old })
	mem, ctx := oneHandoffRun(t)
	fs := &flakyStore{memStore: mem}
	h := &admitHost{fakeHost: &fakeHost{store: mem}}
	h.beforeRegister = func() {
		// Unreadable through the whole final admission, then back.
		fs.failAll.Store(true)
		time.AfterFunc(time.Duration(admissionReads)*admissionBackoff*8, func() { fs.failAll.Store(false) })
	}
	team := newTeam(mem, h.fakeHost)
	team.Store, team.Host = fs, h
	done := make(chan struct{})
	go func() { team.Drive(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("driver did not finish")
	}
	if h.ran.Load() != 0 || h.refused.Load() != 1 {
		t.Fatalf("ran=%d refused=%d: an unverified turn must not run", h.ran.Load(), h.refused.Load())
	}
	if hs := mem.run(t).Handoffs; hs[0].Status != process.HandoffFailed || !strings.Contains(hs[0].Error, "could not be read") {
		t.Fatalf("attempt not resolved: %+v", hs[0])
	}
}

// casFailStore fails every CAS while failCAS is set (reads work).
type casFailStore struct {
	*flakyStore
	failCAS atomic.Bool
}

func (c *casFailStore) CAS(ctx context.Context, id string, rev int64, run *process.Run) (int64, error) {
	if c.failCAS.Load() {
		return 0, errTransient
	}
	return c.memStore.CAS(ctx, id, rev, run)
}

// TestDriverUnresolvedAttemptLeavesRunRunning: when admission cannot read
// the state and every write resolving the attempt fails too, the pass ends
// without resting the run (a waiting run is never recovered). It stays
// Running with the attempt Running; once the store works again, recovery
// re-runs the attempt.
func TestDriverUnresolvedAttemptLeavesRunRunning(t *testing.T) {
	old := admissionBackoff
	admissionBackoff = time.Millisecond
	t.Cleanup(func() { admissionBackoff = old })
	mem, ctx := oneHandoffRun(t)
	cs := &casFailStore{flakyStore: &flakyStore{memStore: mem}}
	var ran atomic.Int32
	fh := &fakeHost{store: mem}
	fh.role = func(spec TurnSpec) TurnResult { ran.Add(1); return doneReport(mem, spec) }
	var armed atomic.Bool
	h := &armingHost{fakeHost: fh, arm: func() {
		if armed.CompareAndSwap(false, true) {
			// Reads fail for the admission retries; writes keep failing.
			cs.failAll.Store(true)
			cs.failCAS.Store(true)
			time.AfterFunc(time.Duration(admissionReads)*admissionBackoff*8, func() { cs.failAll.Store(false) })
		}
	}}
	team := newTeam(mem, fh)
	team.Store, team.Host = cs, h
	done := make(chan struct{})
	go func() { team.Drive(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("driver did not finish")
	}
	got := mem.run(t)
	if got.Status != process.RunRunning || got.Handoffs[0].Status != process.HandoffRunning || ran.Load() != 0 {
		t.Fatalf("status %s, handoff %s, ran %d: the run must stay Running for recovery", got.Status, got.Handoffs[0].Status, ran.Load())
	}
	// The store recovers; the next pass (the recovery sweep) re-runs it.
	cs.failCAS.Store(false)
	team2 := newTeam(mem, fh)
	team2.Drive(ctx)
	if ran.Load() != 1 {
		t.Fatalf("recovery did not re-run the attempt (ran=%d)", ran.Load())
	}
	if h := mem.run(t).Handoffs[0]; h.Status != process.HandoffDone || h.Attempt != 2 {
		t.Fatalf("after recovery: %+v", h)
	}
}

// TestDriverLeaseLossStopsRoleRunner: when another process takes the lease
// over, the old owner stops its running specialist (the role stays active
// until it is cancelled) and writes nothing for that attempt; the new owner
// recovers it.
func TestDriverLeaseLossStopsRoleRunner(t *testing.T) {
	s, ctx := oneHandoffRun(t)
	started := make(chan struct{})
	h := &fakeHost{store: s}
	var turnCtxStopped atomic.Bool
	ctxHost := &ctxRoleHost{fakeHost: h, run: func(tctx context.Context, spec TurnSpec) TurnResult {
		close(started)
		// Active until stopped: by the attempt context or by StopTurn.
		for {
			if tctx.Err() != nil {
				turnCtxStopped.Store(true)
				return TurnResult{Err: tctx.Err()}
			}
			if _, ok := h.stopped.Load(spec.SessionID); ok {
				return TurnResult{Err: context.Canceled}
			}
			time.Sleep(5 * time.Millisecond)
		}
	}}
	team := newTeam(s, h)
	team.Host = ctxHost
	done := make(chan struct{})
	go func() { team.Drive(ctx); close(done) }()
	<-started
	s.mu.Lock()
	s.leaseOwner, s.leaseUntil = "other", time.Now().Add(time.Hour)
	s.mu.Unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the old owner's specialist kept working after the lease was lost")
	}
	if _, ok := h.stopped.Load("s-writer"); !ok || !turnCtxStopped.Load() {
		t.Fatalf("runner not stopped (StopTurn=%v, attempt ctx=%v)", ok, turnCtxStopped.Load())
	}
	got := s.run(t)
	if got.Status != process.RunRunning || got.Handoffs[0].Status != process.HandoffRunning || got.Handoffs[0].Attempt != 1 {
		t.Fatalf("the old owner wrote the attempt: run %s handoff %+v", got.Status, got.Handoffs[0])
	}
}

// ctxRoleHost runs role turns with the attempt context the driver passes.
type ctxRoleHost struct {
	*fakeHost
	run func(ctx context.Context, spec TurnSpec) TurnResult
}

func (h *ctxRoleHost) RunTurn(ctx context.Context, spec TurnSpec) TurnResult {
	if spec.Role == "" {
		return h.fakeHost.RunTurn(ctx, spec)
	}
	return h.run(ctx, spec)
}

// TestDriverOrchFailureWhileWorkingKeepsRunRunning: with OrchWhileWorking,
// an Orchestrator turn that fails while a role is still running does not
// rest the run (a waiting run is not recovered, so the Running handoff
// would be stranded): the run stays Running and the role's result is
// applied when it finishes.
func TestDriverOrchFailureWhileWorkingKeepsRunRunning(t *testing.T) {
	p, err := process.Builtin("assistant")
	if err != nil {
		t.Fatal(err)
	}
	s := &memStore{}
	s.put(t, process.NewRun(p, "r1", "research", "request", nil, "f", time.Now()))
	ctx := context.Background()
	items, err := CreateItems(ctx, s, "m", []ItemArg{{Kind: "TASK", Title: "research", Owner: "generalist"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ref, err := Assign(ctx, s, "m", "generalist", []string{items[0].ID}, "go"); err != nil || ref != nil {
		t.Fatalf("assign: %v %v", err, ref)
	}
	release := make(chan struct{})
	var statusAfterFailure atomic.Value
	h := &fakeHost{store: s}
	h.role = func(spec TurnSpec) TurnResult {
		_, _ = Update(ctx, s, "m", func(r *process.Run) (bool, error) { return r.Input("how is it going?") == nil, nil })
		<-release
		return doneReport(s, spec)
	}
	var orchCalls atomic.Int32
	h.orch = func(spec TurnSpec) TurnResult {
		if orchCalls.Add(1) == 1 {
			// Fails while the role is still running; check the run after
			// the driver applied the failure, then let the role finish.
			go func() {
				time.Sleep(100 * time.Millisecond)
				statusAfterFailure.Store(s.run(t).Status)
				close(release)
			}()
			return TurnResult{Err: errors.New("model unavailable")}
		}
		return TurnResult{}
	}
	team := newTeam(s, h)
	team.Config.OrchWhileWorking = true
	done := make(chan struct{})
	go func() { team.Drive(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("driver did not finish")
	}
	if st, _ := statusAfterFailure.Load().(process.RunStatus); st != process.RunRunning {
		t.Fatalf("run status after the failed Orchestrator turn = %s, want running (a role was still working)", st)
	}
	if got := s.run(t); got.Handoffs[0].Status == process.HandoffRunning {
		t.Fatalf("the role's handoff was left running: %+v", got.Handoffs[0])
	}
}

// TestRunRolePassesRoleProvider: a role's provider and model reach its turn.
func TestRunRolePassesRoleProvider(t *testing.T) {
	p, err := process.Builtin("assistant")
	if err != nil {
		t.Fatal(err)
	}
	p, err = p.UpdateRole("generalist", func(r *process.RoleSpec) { r.Provider, r.Model = "openai", "gpt-x" })
	if err != nil {
		t.Fatal(err)
	}
	s := &memStore{}
	s.put(t, process.NewRun(p, "r1", "research", "request", nil, "f", time.Now()))
	ctx := context.Background()
	items, err := CreateItems(ctx, s, "m", []ItemArg{{Kind: "TASK", Title: "research", Owner: "generalist"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ref, err := Assign(ctx, s, "m", "generalist", []string{items[0].ID}, "go"); err != nil || ref != nil {
		t.Fatalf("assign: %v %v", err, ref)
	}
	h := &fakeHost{store: s}
	h.role = func(spec TurnSpec) TurnResult { return doneReport(s, spec) }
	team := newTeam(s, h)
	done := make(chan struct{})
	go func() { team.Drive(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("driver did not finish")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.provider != "openai" || h.model != "gpt-x" {
		t.Fatalf("role turn got provider/model %q/%q, want openai/gpt-x", h.provider, h.model)
	}
}

// stallStore blocks lease renewals (after the first acquire) while stall
// is set, like a store whose request hangs.
type stallStore struct {
	*memStore
	stall   atomic.Bool
	release chan struct{}
	calls   atomic.Int32
}

func (s *stallStore) AcquireLease(ctx context.Context, id, owner string, until time.Time) error {
	if s.calls.Add(1) > 1 && s.stall.Load() {
		select {
		case <-s.release:
		case <-ctx.Done():
		}
		return ctx.Err()
	}
	return s.memStore.AcquireLease(ctx, id, owner, until)
}

// TestDriverStalledRenewalStopsSpecialistBeforeExpiry: a lease renewal that
// hangs in the store never lets a specialist run past the lease's last
// confirmed expiry: the pass is cancelled and the runner stopped before
// another replica could take the run over.
func TestDriverStalledRenewalStopsSpecialistBeforeExpiry(t *testing.T) {
	mem, ctx := oneHandoffRun(t)
	st := &stallStore{memStore: mem, release: make(chan struct{})}
	defer close(st.release)
	started := make(chan struct{})
	var stoppedAt atomic.Int64
	h := &fakeHost{store: mem}
	ch := &ctxRoleHost{fakeHost: h, run: func(tctx context.Context, spec TurnSpec) TurnResult {
		close(started)
		<-tctx.Done() // works until stopped
		stoppedAt.Store(time.Now().UnixNano())
		return TurnResult{Err: tctx.Err()}
	}}
	team := newTeam(mem, h)
	team.Store, team.Host = st, ch
	team.Config.LeaseTTL, team.Config.LeaseRenew = 600*time.Millisecond, 50*time.Millisecond
	done := make(chan struct{})
	go func() { team.Drive(ctx); close(done) }()
	<-started
	// From now on renewals hang; the last confirmed expiry is at most
	// LeaseTTL from now.
	st.stall.Store(true)
	expiry := time.Now().Add(team.Config.LeaseTTL)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the specialist kept working while the lease renewal hung")
	}
	if at := time.Unix(0, stoppedAt.Load()); stoppedAt.Load() == 0 || !at.Before(expiry) {
		t.Fatalf("specialist stopped at %v, after the lease expiry %v", at, expiry)
	}
}

// TestDriverCompletionWriteFailureNeverParksRun: when the write that
// completes a role's handoff fails, the driver's idle path does not move
// the run to WaitingUser (recovery would never select it); once the store
// works again, recovery re-runs the attempt.
func TestDriverCompletionWriteFailureNeverParksRun(t *testing.T) {
	mem, ctx := oneHandoffRun(t)
	cs := &casFailStore{flakyStore: &flakyStore{memStore: mem}}
	var ran atomic.Int32
	fh := &fakeHost{store: mem}
	fh.role = func(spec TurnSpec) TurnResult {
		if spec.Message == ReportReminder {
			return TurnResult{} // the report reminder: the store still fails
		}
		ran.Add(1)
		// The role's own report is lost too, and every later write fails
		// (the completion write included).
		cs.failCAS.Store(true)
		return TurnResult{}
	}
	team := newTeam(mem, fh)
	team.Store = cs
	done := make(chan struct{})
	go func() { team.Drive(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("driver did not finish")
	}
	got := mem.run(t)
	if got.Status != process.RunRunning || got.Handoffs[0].Status != process.HandoffRunning {
		t.Fatalf("run %s handoff %s: a failed completion write must leave the run Running for recovery", got.Status, got.Handoffs[0].Status)
	}
	cs.failCAS.Store(false)
	fh.role = func(spec TurnSpec) TurnResult { ran.Add(1); return doneReport(mem, spec) }
	newTeam(mem, fh).Drive(ctx)
	if h := mem.run(t).Handoffs[0]; h.Status != process.HandoffDone || ran.Load() != 2 {
		t.Fatalf("after recovery: %+v (ran %d)", h, ran.Load())
	}
}

// TestDriverInterruptWriteFailureReleasesLease: when the write that
// applies an Orchestrator interrupt fails, the pass ends (no spinning on a
// persisted Running handoff with no local turn) and releases the lease, so
// recovery can take the run over; once the store works, recovery re-runs it.
func TestDriverInterruptWriteFailureReleasesLease(t *testing.T) {
	mem, ctx := oneHandoffRun(t)
	cs := &casFailStore{flakyStore: &flakyStore{memStore: mem}}
	hid := mem.run(t).Handoffs[0].ID
	var ran atomic.Int32
	fh := &fakeHost{store: mem}
	fh.role = func(spec TurnSpec) TurnResult {
		if ran.Add(1) == 1 {
			if ref, err := Interrupt(ctx, mem, "m", hid, "redirect", "focus"); err != nil || ref != nil {
				t.Errorf("interrupt: %v %v", err, ref)
			}
			stopSeen := false
			for i := 0; i < 400; i++ {
				if _, ok := fh.stopped.Load(spec.SessionID); ok {
					stopSeen = true
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			// The driver must have acted on the interrupt (stopped this
			// turn) before the write fails, so the test exercises the
			// interrupt path, not an ordinary completion failure.
			if !stopSeen {
				t.Error("the interrupt was never observed (no StopTurn)")
			}
			cs.failCAS.Store(true) // applying the interrupt fails
			return TurnResult{}
		}
		return doneReport(mem, spec)
	}
	team := newTeam(mem, fh)
	team.Store = cs
	done := make(chan struct{})
	go func() { team.Drive(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the driver kept the pass (and its lease) after the interrupt write failed")
	}
	mem.mu.Lock()
	owner := mem.leaseOwner
	mem.mu.Unlock()
	if owner != "" {
		t.Fatalf("lease still held by %q", owner)
	}
	if got := mem.run(t); got.Status != process.RunRunning || got.Handoffs[0].Status != process.HandoffRunning {
		t.Fatalf("run %s handoff %s, want both Running for recovery", got.Status, got.Handoffs[0].Status)
	}
	cs.failCAS.Store(false)
	newTeam(mem, fh).Drive(ctx)
	if h := mem.run(t).Handoffs[0]; h.Status != process.HandoffDone {
		t.Fatalf("after recovery: %+v", h)
	}
}

// noticeDeliverer is a deliverer with a DeliveredNotifier whose first post
// fails (a lost notice).
type noticeDeliverer struct {
	fakeDeliverer
	fail  atomic.Int32
	posts atomic.Int32
}

func (d *noticeDeliverer) Delivered(_ context.Context, run *process.Run) error {
	if run.Dossier == nil {
		return errors.New("no dossier")
	}
	if d.fail.Add(-1) >= 0 {
		return errors.New("post failed")
	}
	d.posts.Add(1)
	return nil
}

func TestDeliveredNoticePostedOnceAndRetried(t *testing.T) {
	s := &memStore{}
	run := process.NewRun(twoRolePack(t), "r1", "write", "piece", nil, "f", time.Now())
	run.DeliverRequested = true
	s.put(t, run)
	d := &noticeDeliverer{}
	d.fail.Store(1)
	team := newTeam(s, &fakeHost{store: s})
	team.Deliverer = d
	team.doDeliver(context.Background())
	got := s.run(t)
	if got.Status != process.RunDelivered || got.Dossier == nil || got.DossierPosted != 0 || d.posts.Load() != 0 {
		t.Fatalf("after a failed post: status %s posted %d posts %d", got.Status, got.DossierPosted, d.posts.Load())
	}
	// The next pass (recovery, a later driver) posts the lost notice once.
	team.postDelivered(context.Background(), got)
	team.postDelivered(context.Background(), s.run(t))
	if got := s.run(t); got.DossierPosted != 1 || d.posts.Load() != 1 {
		t.Fatalf("posted %d posts %d", got.DossierPosted, d.posts.Load())
	}
}

func TestRoleTurnWithoutReportGetsOneReminder(t *testing.T) {
	p := twoRolePack(t)
	s := &memStore{}
	s.put(t, process.NewRun(p, "r1", "write", "piece", nil, "f", time.Now()))
	ctx := context.Background()
	items, _ := CreateItems(ctx, s, "m", []ItemArg{{Kind: "DRAFT", Title: "a"}})
	if _, ref, err := Assign(ctx, s, "m", "writer", []string{items[0].ID}, "go"); err != nil || ref != nil {
		t.Fatalf("assign: %v %v", err, ref)
	}
	var msgs []string
	var mu sync.Mutex
	h := &fakeHost{store: s}
	h.role = func(spec TurnSpec) TurnResult {
		mu.Lock()
		msgs = append(msgs, spec.Message)
		n := len(msgs)
		mu.Unlock()
		if n == 1 {
			// The role did the work but stopped without role_report.
			return TurnResult{Usage: process.Usage{InputTokens: 10}}
		}
		if spec.Message != ReportReminder || spec.SessionID != "s-writer" {
			t.Errorf("reminder turn = %q in %q", spec.Message, spec.SessionID)
		}
		r := doneReport(s, spec)
		r.Usage = process.Usage{InputTokens: 5}
		return r
	}
	newTeam(s, h).Drive(ctx)
	got := s.run(t)
	if len(msgs) != 2 {
		t.Fatalf("role turns = %d, want the turn plus one reminder: %q", len(msgs), msgs)
	}
	hd := got.Handoffs[0]
	if hd.Status != process.HandoffDone || got.Item(items[0].ID).Status != process.ItemDone {
		t.Fatalf("handoff %s (%s), item %s; want done after the reminder", hd.Status, hd.Error, got.Item(items[0].ID).Status)
	}
	if u := got.Role("writer").Usage.InputTokens; u != 15 {
		t.Fatalf("writer usage = %d, want both turns (15)", u)
	}
}

func TestRoleTurnStillWithoutReportFailsAfterOneReminder(t *testing.T) {
	p := twoRolePack(t)
	s := &memStore{}
	s.put(t, process.NewRun(p, "r1", "write", "piece", nil, "f", time.Now()))
	ctx := context.Background()
	items, _ := CreateItems(ctx, s, "m", []ItemArg{{Kind: "DRAFT", Title: "a"}})
	if _, ref, err := Assign(ctx, s, "m", "writer", []string{items[0].ID}, "go"); err != nil || ref != nil {
		t.Fatalf("assign: %v %v", err, ref)
	}
	var turns atomic.Int32
	h := &fakeHost{store: s}
	h.role = func(spec TurnSpec) TurnResult { turns.Add(1); return TurnResult{} }
	newTeam(s, h).Drive(ctx)
	got := s.run(t)
	if n := turns.Load(); n != 2 {
		t.Fatalf("role turns = %d, want 2 (no second reminder)", n)
	}
	if hd := got.Handoffs[0]; hd.Status != process.HandoffFailed || hd.Error != "the turn ended without a report" {
		t.Fatalf("handoff = %s %q", hd.Status, hd.Error)
	}
}

func TestRoleTurnErrorGetsNoReminder(t *testing.T) {
	p := twoRolePack(t)
	s := &memStore{}
	s.put(t, process.NewRun(p, "r1", "write", "piece", nil, "f", time.Now()))
	ctx := context.Background()
	items, _ := CreateItems(ctx, s, "m", []ItemArg{{Kind: "DRAFT", Title: "a"}})
	if _, ref, err := Assign(ctx, s, "m", "writer", []string{items[0].ID}, "go"); err != nil || ref != nil {
		t.Fatalf("assign: %v %v", err, ref)
	}
	var turns atomic.Int32
	h := &fakeHost{store: s}
	h.role = func(spec TurnSpec) TurnResult { turns.Add(1); return TurnResult{Err: errors.New("provider down")} }
	newTeam(s, h).Drive(ctx)
	if n := turns.Load(); n != 1 {
		t.Fatalf("role turns = %d, want 1 (a failed turn is not reminded)", n)
	}
	if hd := s.run(t).Handoffs[0]; hd.Status != process.HandoffFailed || !strings.Contains(hd.Error, "provider down") {
		t.Fatalf("handoff = %s %q", hd.Status, hd.Error)
	}
}
