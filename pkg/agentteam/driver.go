package agentteam

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SAP/astonish/pkg/process"
)

// Config holds the engine's timing and limits. Zero fields take the
// defaults (DefaultConfig).
type Config struct {
	LeaseTTL   time.Duration
	LeaseRenew time.Duration
	// BusyWait / BusyTries bound the wait for a running user turn before an
	// Orchestrator turn gives up.
	BusyWait  time.Duration
	BusyTries int
	// InterruptPoll is how often a running role turn checks for an
	// Orchestrator stop request; ProgressEvery how often it is sampled.
	InterruptPoll time.Duration
	ProgressEvery time.Duration
	// OrchTurnMax caps Orchestrator turns per driver pass; RunOrchTurnMax
	// over the whole run (persisted).
	OrchTurnMax    int
	RunOrchTurnMax int
	// StuckNotices is how many passes in a row may find pending handoffs
	// that cannot start before the run waits for the user.
	StuckNotices int
	// OrchWhileWorking lets an Orchestrator turn about new user input run
	// while role turns are still working (Bots answer while their team
	// works). Off by default: the Orchestrator then runs only between role
	// turns.
	OrchWhileWorking bool
	// SessionPerWork gives a role a fresh session per work (Handoff.Work):
	// Bots, whose long life spans unrelated requests. Off: one session per
	// role for the whole run (Code Cloud).
	SessionPerWork bool
}

// DefaultConfig is the production timing.
func DefaultConfig() Config {
	return Config{
		LeaseTTL: 60 * time.Second, LeaseRenew: 20 * time.Second,
		BusyWait: 5 * time.Second, BusyTries: 12,
		InterruptPoll: 2 * time.Second, ProgressEvery: 20 * time.Second,
		OrchTurnMax: 100, RunOrchTurnMax: 400, StuckNotices: 3,
	}
}

func (c Config) withDefaults() Config {
	d := DefaultConfig()
	if c.LeaseTTL <= 0 {
		c.LeaseTTL = d.LeaseTTL
	}
	if c.LeaseRenew <= 0 {
		c.LeaseRenew = d.LeaseRenew
	}
	if c.BusyWait <= 0 {
		c.BusyWait = d.BusyWait
	}
	if c.BusyTries <= 0 {
		c.BusyTries = d.BusyTries
	}
	if c.InterruptPoll <= 0 {
		c.InterruptPoll = d.InterruptPoll
	}
	if c.ProgressEvery <= 0 {
		c.ProgressEvery = d.ProgressEvery
	}
	if c.OrchTurnMax <= 0 {
		c.OrchTurnMax = d.OrchTurnMax
	}
	if c.RunOrchTurnMax <= 0 {
		c.RunOrchTurnMax = d.RunOrchTurnMax
	}
	if c.StuckNotices <= 0 {
		c.StuckNotices = d.StuckNotices
	}
	return c
}

// Team is everything a driver needs for one main session. Adapters build a
// Team per driver pass (it carries request-scoped services).
type Team struct {
	MainID    string
	Store     RunStore
	Host      SessionHost
	Prompts   Prompts
	Workspace Workspace // optional
	Deliverer Deliverer
	Scripted  Scripted // used for runs with Scripted set
	Gates     Gates    // optional approval gates
	// Owner identifies this process as a lease holder.
	Owner  string
	Config Config
	// Shutdown is cancelled when the server shuts down (nil: never).
	Shutdown context.Context
	// Log is a short tag for log lines (e.g. "code process").
	Log string

	// unresolved is set when an attempt could not be resolved because the
	// store stayed unreadable: the pass then ends without resting the run.
	unresolved atomic.Bool
}

func (t *Team) cfg() Config { return t.Config.withDefaults() }

func (t *Team) shuttingDown() bool { return t.Shutdown != nil && t.Shutdown.Err() != nil }

func (t *Team) tag() string {
	if t.Log == "" {
		return "agent team"
	}
	return t.Log
}

// Update reloads the run and applies fn until the CAS write wins. fn
// returns false to skip the write. A nil run (no current run) is returned
// as is.
func Update(ctx context.Context, s RunStore, mainID string, fn func(*process.Run) (bool, error)) (*process.Run, error) {
	for i := 0; i < 16; i++ {
		run, rev, err := s.Load(ctx, mainID)
		if err != nil || run == nil {
			return run, err
		}
		write, err := fn(run)
		if err != nil || !write {
			return run, err
		}
		run.UpdatedAt = time.Now()
		if _, err := s.CAS(ctx, mainID, rev, run); errors.Is(err, ErrConflict) {
			continue
		} else if err != nil {
			return nil, err
		}
		return run, nil
	}
	return nil, ErrConflict
}

func (t *Team) update(ctx context.Context, fn func(*process.Run) (bool, error)) (*process.Run, error) {
	return Update(ctx, t.Store, t.MainID, fn)
}

func (t *Team) load(ctx context.Context) (*process.Run, error) {
	run, _, err := t.Store.Load(ctx, t.MainID)
	return run, err
}

// OrchestratorDue reports whether the Orchestrator has something new.
func OrchestratorDue(run *process.Run) bool {
	return run.OrchPending || len(run.UnseenResults()) > 0 || len(run.Inbox) > 0 || len(run.Notices) > 0
}

// Drive drives the run until it rests, stops, is delivered, the lease is
// lost or the server shuts down. It must only be called with a context that
// carries the identity the run acts as.
func (t *Team) Drive(parent context.Context) {
	c := t.cfg()
	if t.shuttingDown() {
		// A lease taken for this pass (recovery, a user request) is
		// released so another process continues at its next sweep.
		_ = t.Store.ReleaseLease(context.WithoutCancel(parent), t.MainID, t.Owner)
		return
	}
	asked := time.Now()
	if err := t.Store.AcquireLease(parent, t.MainID, t.Owner, asked.Add(c.LeaseTTL)); err != nil {
		return // another driver holds the run
	}
	// The pass stops as soon as the lease is lost (another process took it)
	// or cannot be renewed before it would expire, so two drivers never
	// start turns for one run. Server shutdown stops it too.
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	if t.Shutdown != nil {
		stopOnShutdown := context.AfterFunc(t.Shutdown, cancel)
		defer stopOnShutdown()
	}
	// The lease is only as good as its last confirmed expiry. A deadline
	// timer, independent of the renewal call, cancels the pass (and so its
	// specialists) before that expiry, even while a renewal is blocked in
	// the store: another replica may take the run over once it expires.
	// The expiry counts from when the renewal was asked for (the store may
	// have written it at any point after), with a safety margin.
	margin := min(c.LeaseRenew, c.LeaseTTL/4)
	var expiryMu sync.Mutex
	expiry := asked.Add(c.LeaseTTL)
	deadline := time.AfterFunc(time.Until(expiry.Add(-margin)), func() {
		slog.Warn(t.tag()+": lease not renewed before it expires; stopping", "session", t.MainID)
		cancel()
	})
	defer deadline.Stop()
	stop := make(chan struct{})
	go func() {
		tk := time.NewTicker(c.LeaseRenew)
		defer tk.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tk.C:
				asked := time.Now()
				err := t.Store.AcquireLease(ctx, t.MainID, t.Owner, asked.Add(c.LeaseTTL))
				switch {
				case ctx.Err() != nil:
					return
				case err == nil:
					expiryMu.Lock()
					expiry = asked.Add(c.LeaseTTL)
					deadline.Reset(time.Until(expiry.Add(-margin)))
					expiryMu.Unlock()
				case errors.Is(err, ErrLeased):
					slog.Warn(t.tag()+": lease taken over; stopping", "session", t.MainID)
					cancel()
					return
				default:
					// A failed renewal leaves the deadline as it is: the
					// pass stops before the last confirmed expiry.
					slog.Warn(t.tag()+": lease renewal failed", "session", t.MainID, "error", err)
				}
			}
		}
	}()
	t.unresolved.Store(false)
	results := make(chan string, 64)
	inFlight := 0
	defer func() {
		// On shutdown the lease is released at once (role turns still in
		// flight write only to the buffered channel); otherwise every
		// started turn is waited for first.
		for ; inFlight > 0 && !t.shuttingDown(); inFlight-- {
			<-results
		}
		close(stop)
		_ = t.Store.ReleaseLease(context.WithoutCancel(parent), t.MainID, t.Owner)
	}()
	defer func() {
		if p := recover(); p != nil {
			slog.Error(t.tag()+": driver panic", "session", t.MainID, "panic", fmt.Sprint(p))
			_, _ = t.update(context.WithoutCancel(ctx), func(run *process.Run) (bool, error) {
				return run.Interrupt("the process driver crashed") == nil, nil
			})
		}
	}()
	// Work left in flight by a driver that died is recovered: saved reports
	// are applied, cut-off turns re-run, an Orchestrator turn is repeated.
	_, _ = t.update(ctx, func(run *process.Run) (bool, error) {
		return run.Status == process.RunRunning && run.Recover(time.Now()).Any(), nil
	})
	// A delivery notice lost to a crash after the delivery was recorded.
	if run, err := t.load(ctx); err == nil && run != nil {
		t.postDelivered(ctx, run)
	}
	orchTurns, stuck := 0, 0
	for {
		// Shutdown is checked directly as well: the cancel it triggers runs
		// asynchronously, and a role turn cut off by shutdown leaves its
		// handoff running for recovery, which must not be read as idle.
		if ctx.Err() != nil || t.shuttingDown() {
			return // lease lost or shutting down: leave the run as it is
		}
		if t.unresolved.Load() {
			// An attempt could not be resolved (store unreadable): stop
			// without resting so the run stays Running for recovery.
			return
		}
		run, err := t.load(ctx)
		if err != nil || run == nil || run.Status != process.RunRunning {
			return
		}
		if t.Gates != nil && run.GateSyncNeeded() {
			t.Gates.SyncIfNeeded(ctx, run)
			if run, err = t.load(ctx); err != nil || run == nil || run.Status != process.RunRunning {
				return
			}
		}
		// Start every pending handoff the rules allow now.
		for _, h := range run.PendingHandoffs() {
			if t.startHandoff(ctx, h.ID, results) {
				inFlight++
				stuck = 0
			}
		}
		if inFlight > 0 {
			if c.OrchWhileWorking && len(run.Inbox) > 0 && !run.DeliverRequested {
				if orchTurns >= c.OrchTurnMax || run.OrchTurns >= c.RunOrchTurnMax {
					_, _ = t.update(ctx, func(cur *process.Run) (bool, error) {
						return cur.Fail("the Orchestrator took too many turns without finishing", time.Now()) == nil, nil
					})
					return
				}
				orchTurns++
				if !t.orchestratorTurn(ctx, run) {
					return
				}
				continue
			}
			var poll <-chan time.Time
			if c.OrchWhileWorking {
				// Look for new user input now and then while roles work.
				poll = time.After(c.InterruptPoll)
			}
			select {
			case <-results:
				inFlight--
			case <-poll:
			case <-ctx.Done():
				return
			}
			continue
		}
		if ctx.Err() != nil || t.shuttingDown() || t.unresolved.Load() {
			return
		}
		run, err = t.load(ctx)
		if err != nil || run == nil || run.Status != process.RunRunning {
			return
		}
		if len(run.RunningHandoffs()) > 0 {
			// Nothing runs locally (no turn in flight), yet a handoff is
			// persisted Running: its result write failed somewhere. Spinning
			// here would keep renewing the lease and block recovery; end the
			// pass so the lease is released and the recovery sweep re-runs it.
			slog.Warn(t.tag()+": running handoff with no local turn; leaving it to recovery", "session", t.MainID)
			return
		}
		if run.DeliverRequested {
			t.doDeliver(ctx)
			continue
		}
		if len(run.PendingGates()) > 0 && !OrchestratorDue(run) {
			// Work waits for the user's approval: rest quietly (the gate
			// card asks the user; no "cannot start" notices).
			_, _ = t.update(ctx, func(cur *process.Run) (bool, error) {
				if cur.Status != process.RunRunning || len(cur.PendingGates()) == 0 || OrchestratorDue(cur) {
					return false, nil
				}
				cur.Rest(time.Now())
				return true, nil
			})
			if cur, _ := t.load(ctx); cur != nil && cur.Status == process.RunRunning {
				continue
			}
			return
		}
		if len(run.PendingHandoffs()) > 0 && !OrchestratorDue(run) {
			// Pending but not startable with nothing running: tell the
			// Orchestrator rather than spin, and after a few tries wait for
			// the user instead of spending more turns.
			stuck++
			if stuck > c.StuckNotices {
				_, _ = t.update(ctx, func(cur *process.Run) (bool, error) {
					cur.Notices = append(cur.Notices, "Handoffs still cannot start; waiting for the user.")
					return cur.WaitUser() == nil, nil
				})
				return
			}
			_, _ = t.update(ctx, func(cur *process.Run) (bool, error) {
				cur.Notices = append(cur.Notices, "Some handoffs could not start; check the board.")
				return true, nil
			})
			continue
		}
		if !OrchestratorDue(run) {
			_, _ = t.update(ctx, func(cur *process.Run) (bool, error) {
				if cur.Status != process.RunRunning || OrchestratorDue(cur) || len(cur.PendingHandoffs()) > 0 {
					return false, nil
				}
				cur.Rest(time.Now())
				return true, nil
			})
			if cur, _ := t.load(ctx); cur != nil && cur.Status == process.RunRunning {
				continue
			}
			return
		}
		if orchTurns >= c.OrchTurnMax || run.OrchTurns >= c.RunOrchTurnMax {
			_, _ = t.update(ctx, func(cur *process.Run) (bool, error) {
				return cur.Fail("the Orchestrator took too many turns without finishing", time.Now()) == nil, nil
			})
			return
		}
		orchTurns++
		if !t.orchestratorTurn(ctx, run) {
			return
		}
	}
}

// startHandoff marks a pending handoff running and starts its role turn.
func (t *Team) startHandoff(ctx context.Context, id string, results chan<- string) bool {
	attempt, epoch := 0, 0
	msg := ""
	run, err := t.update(ctx, func(cur *process.Run) (bool, error) {
		attempt = 0
		if cur.Status != process.RunRunning || cur.StartHandoff(id, time.Now()) != nil {
			return false, nil
		}
		h := cur.Handoff(id)
		attempt, epoch = h.Attempt, cur.Epoch
		// The message carries an Orchestrator correction once: build it,
		// then clear the correction in the same write.
		msg = t.Prompts.HandoffMessage(cur, h)
		h.Redirect, h.GateFeedback = "", ""
		return true, nil
	})
	if err != nil || run == nil || attempt == 0 {
		return false
	}
	go func() {
		defer func() {
			if p := recover(); p != nil && !t.shuttingDown() {
				slog.Error(t.tag()+": role turn panic", "session", t.MainID, "handoff", id, "panic", fmt.Sprint(p))
				// Never leave the handoff running: fail it so the
				// Orchestrator hears about it.
				t.finishHandoff(context.WithoutCancel(ctx), id, run.Handoff(id).Role, attempt, epoch, "the role turn crashed", process.Usage{}, nil)
			}
			results <- id
		}()
		t.runRole(ctx, run, id, attempt, epoch, msg)
	}()
	return true
}

// runRole runs one role turn for a handoff and finishes the handoff.
func (t *Team) runRole(ctx context.Context, run *process.Run, id string, attempt, epoch int, msg string) {
	h := run.Handoff(id)
	role := run.Pack.Role(h.Role)
	var roleSessionID atomic.Pointer[string]
	turnCtx, cancelCtx := context.WithCancel(ctx)
	// stopCtx ends only when this turn is stopped (or has ended), not when
	// the driver's pass ends: the host stops the turn's runner when it is
	// cancelled, also when that runner registers after the cancel.
	stopCtx, cancelStop := context.WithCancel(context.WithoutCancel(ctx))
	cancelTurn := func() { cancelCtx(); cancelStop() }
	defer cancelTurn()
	// The pass's context ends when this process loses the run's lease (or
	// shuts down). Lease loss must stop the runner: another owner recovers
	// the attempt, and two owners must never work on it. Shutdown leaves the
	// turn to be cut off by the server (its handoff stays Running for
	// recovery), so only a lease loss stops it here.
	stopOnLeaseLoss := context.AfterFunc(ctx, func() {
		if !t.shuttingDown() {
			cancelStop()
			if sid := roleSessionID.Load(); sid != nil {
				t.Host.StopTurn(*sid)
			}
		}
	})
	defer stopOnLeaseLoss()
	var stopped atomic.Bool
	finish := func(reason string, usage process.Usage, rep *process.Report) {
		cancelTurn()
		if ctx.Err() != nil && !t.shuttingDown() {
			// This process lost the run's lease: the new owner recovers the
			// attempt, so nothing is written here (a cut-off turn's error
			// must not fail the attempt the new owner re-runs).
			return
		}
		if t.shuttingDown() {
			// Cut off by shutdown: neither finished nor failed. The handoff
			// stays running (with any report the role already submitted)
			// for Recover on the process that picks the run up.
			return
		}
		if stopped.Load() || t.stopRequested(ctx, id, attempt) {
			// The Orchestrator interrupted this turn: apply its request (a
			// report the role already submitted still wins).
			t.applyInterrupt(ctx, id, h.Role, attempt, epoch, usage, rep)
			return
		}
		t.finishHandoff(ctx, id, h.Role, attempt, epoch, reason, usage, rep)
	}
	if role == nil {
		finish("unknown role "+string(h.Role), process.Usage{}, nil)
		return
	}
	// Admission fence: a pause, cancel or other epoch change that landed
	// after this handoff was marked running (and after the canceller
	// snapshotted the registered runners) must not start the turn.
	if ok, err := t.admission(ctx, id, attempt, epoch); err != nil {
		t.failUnreadable(ctx, id, h.Role, attempt, epoch, "the run state could not be read: "+err.Error())
		return
	} else if !ok {
		return
	}
	work := ""
	if t.cfg().SessionPerWork {
		work = h.Work
	}
	existing := ""
	if rs := run.Roles[h.Role]; rs != nil {
		existing = rs.SessionFor(work)
	}
	sid, err := t.Host.EnsureRoleSession(ctx, t.MainID, role, work, existing)
	if err != nil {
		finish("could not open the "+role.Name+" session: "+err.Error(), process.Usage{}, nil)
		return
	}
	// With sessions per work, RoleState.Work is the work of the role's
	// current conversation, also "" (the unlabeled session), so the UI opens
	// the session the role is really working in.
	perWork := t.cfg().SessionPerWork
	if rs := run.Roles[h.Role]; sid != existing || (perWork && (rs == nil || rs.Work != work)) {
		_, _ = t.update(ctx, func(cur *process.Run) (bool, error) {
			rs := cur.Role(h.Role)
			if rs == nil || (rs.SessionFor(work) == sid && (!perWork || rs.Work == work)) {
				return false, nil
			}
			rs.SetSession(work, sid)
			if perWork {
				rs.Work = work
			}
			return true, nil
		})
	}
	roleSessionID.Store(&sid)
	if msg == "" {
		msg = t.Prompts.HandoffMessage(run, h)
	}
	// Fence again right before the turn: opening the session can take a
	// while, and a canceller's runner snapshot may already be taken.
	if ok, err := t.admission(ctx, id, attempt, epoch); err != nil {
		t.failUnreadable(ctx, id, h.Role, attempt, epoch, "the run state could not be read: "+err.Error())
		return
	} else if !ok {
		return
	}
	go t.watchRole(turnCtx, id, attempt, epoch, sid, cancelTurn, &stopped)
	if run.Scripted && t.Scripted != nil {
		rep, err := t.Scripted.ScriptedRole(turnCtx, run, h, sid, msg)
		if errors.Is(err, ErrTurnAbandoned) {
			return
		}
		reason := ""
		if err != nil {
			reason = err.Error()
		}
		if err != nil && stopped.Load() {
			rep = nil // cut off by the Orchestrator: no scripted report
		}
		finish(reason, process.Usage{}, rep)
		return
	}
	// Final fence at runner registration. It fails closed: a turn whose
	// attempt cannot be verified does no work and is resolved below.
	var refused atomic.Bool
	var admitErr error
	turn := t.Host.RunTurn(stopCtx, TurnSpec{
		SessionID: sid, MainSessionID: t.MainID, Role: h.Role, Handoff: id, Attempt: attempt,
		Message: msg, SystemContext: t.Prompts.RoleSystemContext(run, role), Model: role.Model,
		Provider:   role.Provider,
		ToolGroups: append([]string(nil), role.ToolGroups...),
		Admit: func() bool {
			ok, err := t.admission(ctx, id, attempt, epoch)
			if !ok {
				admitErr = err
				refused.Store(true)
			}
			return ok
		},
	})
	if refused.Load() {
		if admitErr != nil {
			t.failUnreadable(ctx, id, h.Role, attempt, epoch, "the run state could not be read: "+admitErr.Error())
		}
		// Otherwise the run moved on (paused, cancelled, deleted): the
		// attempt stays as the new state left it.
		return
	}
	usage := turn.Usage
	if turn.Err == nil && !stopped.Load() && t.needsReportReminder(ctx, id, attempt, epoch) {
		// The turn ended without role_report. The work is usually done (the
		// role just stopped), so ask once in the same session instead of
		// failing the handoff and having the Orchestrator re-run all of it.
		var refusedAgain atomic.Bool
		again := t.Host.RunTurn(stopCtx, TurnSpec{
			SessionID: sid, MainSessionID: t.MainID, Role: h.Role, Handoff: id, Attempt: attempt,
			Message: ReportReminder, SystemContext: t.Prompts.RoleSystemContext(run, role), Model: role.Model,
			Provider:   role.Provider,
			ToolGroups: append([]string(nil), role.ToolGroups...),
			Admit: func() bool {
				ok, _ := t.admission(ctx, id, attempt, epoch)
				if !ok {
					refusedAgain.Store(true)
				}
				return ok
			},
		})
		if refusedAgain.Load() {
			// The run moved on (paused, cancelled, stopped): leave the
			// attempt as the new state has it.
			return
		}
		usage.Add(again.Usage)
		turn.Err = again.Err
	}
	reason := ""
	if turn.Err != nil {
		reason = "the " + role.Name + " turn failed: " + turn.Err.Error()
	}
	finish(reason, usage, nil)
}

// ReportReminder is the one follow-up a role gets when its turn ended
// without role_report.
const ReportReminder = "Your turn ended without role_report, so your work is not recorded. Do not redo or extend the work: check what you already did and call role_report now (status done, blocked or findings, with a summary the Orchestrator can act on). Then finish."

// needsReportReminder reports whether the running attempt ended without a
// submitted report and can still get one (same epoch, no stop request).
func (t *Team) needsReportReminder(ctx context.Context, id string, attempt, epoch int) bool {
	if ctx.Err() != nil || t.shuttingDown() {
		return false
	}
	run, err := t.load(context.WithoutCancel(ctx))
	if err != nil || run == nil || run.Epoch != epoch {
		return false
	}
	h := run.Handoff(id)
	return h != nil && h.Status == process.HandoffRunning && h.Attempt == attempt && h.Pending == nil && h.StopRequest == nil
}

// watchRole runs alongside a role turn: it stops the turn as soon as the
// Orchestrator asks for it (a stop request on the handoff, set by any
// process), and samples the turn's progress for process_status.
func (t *Team) watchRole(ctx context.Context, id string, attempt, epoch int, sid string, cancelTurn func(), stopped *atomic.Bool) {
	c := t.cfg()
	poll := time.NewTicker(c.InterruptPoll)
	defer poll.Stop()
	lastProgress := time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-poll.C:
		}
		cur, err := t.load(ctx)
		if err != nil {
			continue // a transient read error: check again next tick
		}
		if cur == nil || cur.Epoch != epoch {
			// Deleted, paused, cancelled or otherwise moved on: this turn's
			// result would be discarded, so stop it now (a turn that started
			// after the canceller stopped the registered runners included).
			cancelTurn()
			t.Host.StopTurn(sid)
			return
		}
		h := cur.Handoff(id)
		if h == nil || h.Status != process.HandoffRunning || h.Attempt != attempt {
			return
		}
		if h.StopRequest != nil {
			stopped.Store(true)
			cancelTurn()
			t.Host.StopTurn(sid)
			return
		}
		if t.Workspace != nil && time.Since(lastProgress) >= c.ProgressEvery {
			lastProgress = time.Now()
			p := t.Workspace.Progress(ctx, cur, h, sid)
			_, _ = t.update(ctx, func(r *process.Run) (bool, error) {
				return r.SetProgress(id, attempt, p), nil
			})
		}
	}
}

// admission reports whether a role turn may still start: the run is in the
// epoch the handoff started in (Pause, Cancel, Interrupt, Fail and Resume
// all move the epoch) and the attempt is still running. A turn that is not
// admitted leaves the handoff as the new state left it. A failed read is
// not a verdict: it is retried, and an error is returned only when the
// state stays unreadable, so the caller resolves the attempt instead of
// leaving it running without a turn.
func (t *Team) admission(ctx context.Context, id string, attempt, epoch int) (bool, error) {
	if ctx.Err() != nil {
		// The pass lost the run's lease (or the server is shutting down):
		// this process no longer owns the attempt.
		return false, nil
	}
	ctx = context.WithoutCancel(ctx)
	var err error
	for i := 0; i < admissionReads; i++ {
		if i > 0 {
			time.Sleep(admissionBackoff << (i - 1))
		}
		var run *process.Run
		run, err = t.load(ctx)
		if err != nil {
			continue
		}
		if run == nil || run.Epoch != epoch {
			return false, nil
		}
		h := run.Handoff(id)
		return h != nil && h.Status == process.HandoffRunning && h.Attempt == attempt, nil
	}
	return false, err
}

// failUnreadable fails an attempt whose admission could not be read. The
// store was failing, so the write is retried (with backoff, about a
// minute) until the attempt is no longer this running attempt. If the
// store stays down that long, the handoff is left Running for the recovery
// sweep, which restarts a running handoff whose driver is gone.
func (t *Team) failUnreadable(ctx context.Context, id string, roleID process.RoleID, attempt, epoch int, reason string) {
	ctx = context.WithoutCancel(ctx)
	wait := admissionBackoff
	for i := 0; i < 12; i++ {
		if t.shuttingDown() {
			return
		}
		t.finishHandoff(ctx, id, roleID, attempt, epoch, reason, process.Usage{}, nil)
		if run, err := t.load(ctx); err == nil {
			if run == nil {
				return
			}
			if h := run.Handoff(id); h == nil || h.Status != process.HandoffRunning || h.Attempt != attempt {
				return
			}
		}
		time.Sleep(wait)
		wait = min(wait*2, 10*time.Second)
	}
	// Still Running in the store and nothing runs it: this pass must not
	// rest the run (a waiting run is not recovered). The driver stops with
	// the run left Running, and the recovery sweep re-runs the attempt.
	t.unresolved.Store(true)
	slog.Error(t.tag()+": attempt left for recovery: the run state stays unreadable", "session", t.MainID, "handoff", id, "attempt", attempt)
}

// admissionReads and admissionBackoff bound the retries of an admission
// read (about 1.5 s in total).
const admissionReads = 5

var admissionBackoff = 100 * time.Millisecond

// stopRequested reports whether the Orchestrator asked to interrupt this
// attempt.
func (t *Team) stopRequested(ctx context.Context, id string, attempt int) bool {
	run, err := t.load(context.WithoutCancel(ctx))
	if err != nil || run == nil {
		return false
	}
	h := run.Handoff(id)
	return h != nil && h.Status == process.HandoffRunning && h.Attempt == attempt && h.StopRequest != nil
}

// applyInterrupt resolves the Orchestrator's stop request for a turn that
// ended. A report given by a scripted turn is submitted first, so it wins.
func (t *Team) applyInterrupt(ctx context.Context, id string, roleID process.RoleID, attempt, epoch int, usage process.Usage, rep *process.Report) {
	gates := t.prepareGates(ctx)
	_, err := t.update(context.WithoutCancel(ctx), func(cur *process.Run) (bool, error) {
		if cur.Epoch != epoch {
			return false, nil
		}
		ch := cur.Handoff(id)
		if ch == nil || ch.Status != process.HandoffRunning || ch.Attempt != attempt {
			return false, nil
		}
		if rep != nil && ch.Pending == nil {
			_ = cur.SubmitReport(id, attempt, *rep)
		}
		if _, err := cur.ApplyInterrupt(id, attempt, time.Now()); err != nil {
			if ferr := cur.FailHandoff(id, "the report could not be applied: "+err.Error(), time.Now()); ferr != nil {
				return false, nil
			}
		}
		gates(cur)
		cur.AddUsage(roleID, usage)
		return true, nil
	})
	if err != nil {
		// The interrupt is not recorded and no local turn runs the handoff:
		// end the pass without resting so the lease is released and the
		// recovery sweep resolves the persisted Running handoff.
		t.unresolved.Store(true)
		slog.Error(t.tag()+": apply interrupt", "session", t.MainID, "handoff", id, "error", err)
	}
}

// finishHandoff ends a running handoff attempt: the submitted (or given)
// report is applied, or the handoff fails with reason. A report that cannot
// be applied fails the handoff instead of leaving it running.
func (t *Team) finishHandoff(ctx context.Context, id string, roleID process.RoleID, attempt, epoch int, reason string, usage process.Usage, rep *process.Report) {
	gates := t.prepareGates(ctx)
	_, err := t.update(ctx, func(cur *process.Run) (bool, error) {
		if cur.Epoch != epoch {
			return false, nil
		}
		ch := cur.Handoff(id)
		if ch == nil || ch.Status != process.HandoffRunning || ch.Attempt != attempt {
			return false, nil
		}
		why := reason
		if rep != nil && why == "" {
			if err := cur.SubmitReport(id, attempt, *rep); err != nil {
				why = "invalid report: " + err.Error()
			}
		}
		before, _ := json.Marshal(cur)
		if _, err := cur.FinishHandoff(id, attempt, why, time.Now()); err != nil {
			// The report could not be applied (e.g. a finding the pack
			// cannot turn into an item): drop any partial change and fail
			// the attempt instead.
			if restored, derr := process.DecodeRun(before); derr == nil {
				*cur = *restored
			}
			ch = cur.Handoff(id)
			if ch == nil || ch.Status != process.HandoffRunning {
				return false, nil
			}
			if ferr := cur.FailHandoff(id, "the report could not be applied: "+err.Error(), time.Now()); ferr != nil {
				return false, nil
			}
		}
		gates(cur)
		cur.AddUsage(roleID, usage)
		return true, nil
	})
	if err != nil {
		// The attempt's result is not recorded and nothing runs it now: the
		// pass ends without resting, so the run stays Running and the
		// recovery sweep re-runs the attempt once the store answers.
		t.unresolved.Store(true)
		slog.Error(t.tag()+": finish handoff", "session", t.MainID, "handoff", id, "error", err)
	}
}

// prepareGates reads the gate inputs for a finishing handoff (a no-op
// change without gates).
func (t *Team) prepareGates(ctx context.Context) func(*process.Run) {
	if t.Gates == nil {
		return func(*process.Run) {}
	}
	if fn := t.Gates.Prepare(context.WithoutCancel(ctx)); fn != nil {
		return fn
	}
	return func(*process.Run) {}
}

func (t *Team) doDeliver(ctx context.Context) {
	run, err := t.load(ctx)
	if err != nil || run == nil {
		return
	}
	url, derr := t.Deliverer.Deliver(ctx, run)
	if t.shuttingDown() {
		return // delivery is re-run after recovery (it is idempotent)
	}
	delivered := false
	cur, err := t.update(ctx, func(cur *process.Run) (bool, error) {
		delivered = false
		if cur.Status != process.RunRunning || !cur.DeliverRequested {
			return false, nil
		}
		if derr != nil {
			cur.DeliverRequested = false
			cur.Notices = append(cur.Notices, "Delivery failed: "+derr.Error())
			return true, nil
		}
		delivered = cur.MarkDelivered(url, time.Now()) == nil
		return delivered, nil
	})
	if delivered && err == nil && cur != nil {
		t.postDelivered(ctx, cur)
	}
}

// postDelivered tells the deliverer's DeliveredNotifier about a delivery
// whose notice was not posted yet (Run.DossierPosted) and records it.
func (t *Team) postDelivered(ctx context.Context, run *process.Run) {
	n, ok := t.Deliverer.(DeliveredNotifier)
	if !ok || run.Dossier == nil || run.DossierPosted >= run.Dossier.Delivery {
		return
	}
	delivery := run.Dossier.Delivery
	if err := n.Delivered(context.WithoutCancel(ctx), run); err != nil {
		slog.Warn(t.tag()+": delivery notice", "session", t.MainID, "error", err)
		return
	}
	_, _ = t.update(context.WithoutCancel(ctx), func(cur *process.Run) (bool, error) {
		if cur.DossierPosted >= delivery {
			return false, nil
		}
		cur.DossierPosted = delivery
		return true, nil
	})
}

// orchestratorTurn runs one Orchestrator turn about everything new. It
// returns false when the driver should stop.
func (t *Team) orchestratorTurn(ctx context.Context, run *process.Run) bool {
	c := t.cfg()
	var seen []string
	for _, h := range run.UnseenResults() {
		seen = append(seen, h.ID)
	}
	inbox, notices, first := len(run.Inbox), len(run.Notices), run.OrchPending
	msg := t.Prompts.OrchestratorMessage(run)
	epoch := run.Epoch
	// The turn's inputs are recorded, not consumed: they are consumed when
	// the turn ends (EndOrchTurn), so a turn cut off by a restart is
	// repeated with the same inputs.
	_, _ = t.update(ctx, func(cur *process.Run) (bool, error) {
		if cur.Epoch != epoch {
			return false, nil
		}
		cur.BeginOrchTurn(seen, inbox, notices)
		if first {
			cur.OrchPending = false
		}
		cur.OrchTurns++
		return true, nil
	})
	var turn TurnResult
	if run.Scripted && t.Scripted != nil {
		turn = t.Scripted.ScriptedOrchestrator(ctx, msg)
	} else {
		spec := TurnSpec{SessionID: t.MainID, MainSessionID: t.MainID, Message: msg}
		for try := 0; ; try++ {
			turn = t.Host.RunTurn(ctx, spec)
			if !errors.Is(turn.Err, ErrTurnBusy) || try >= c.BusyTries {
				break
			}
			select {
			case <-ctx.Done():
				return false
			case <-time.After(c.BusyWait):
			}
		}
	}
	if t.shuttingDown() {
		return false // the turn is repeated after recovery
	}
	cur, err := t.update(ctx, func(cur *process.Run) (bool, error) {
		if cur.Epoch == epoch {
			cur.EndOrchTurn()
		}
		cur.AddUsage("", turn.Usage)
		if turn.Err != nil && cur.Status == process.RunRunning && cur.Epoch == epoch {
			cur.Error = "Orchestrator turn failed: " + turn.Err.Error()
			// A run with a persisted Running handoff is never rested: a
			// waiting run is not recovered, so that attempt would be
			// stranded. The run stays Running; the driver (or, when this
			// pass ends, the recovery sweep) resolves the handoff first.
			if len(cur.RunningHandoffs()) == 0 && !t.unresolved.Load() {
				cur.Rest(time.Now())
			}
		}
		return true, nil
	})
	return err == nil && cur != nil && cur.Status == process.RunRunning
}
