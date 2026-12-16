package api

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"github.com/google/uuid"
	"google.golang.org/adk/model"
	"google.golang.org/adk/session"
	"google.golang.org/genai"
)

// One effect lane belongs to the original run, not to a conversation or command.
// Reads and command acceptance never wait for this lane.
type botEmployeeWorkerControl struct {
	changed               chan struct{}
	done                  chan struct{}
	cancel                context.CancelFunc
	result                *bot.EmployeeChatResult
	err                   error
	steering              []botEmployeeSteering
	lastProductive        time.Time
	lastActivity          time.Time
	intervention          bool
	watchdogNotified      bool
	intervenedFingerprint string
	productive            map[string]bool
	correctionArtifact    *store.BotArtifact
	correctionCall        string
}

type botEmployeeWorkerClock struct {
	Now        func() time.Time
	After      func(time.Duration) <-chan time.Time
	Inactivity time.Duration
	Cadence    time.Duration
}
type botEmployeeSteering struct {
	command store.BotWorkerCommandReceipt
	message string
}

var _ bot.EmployeeWorkerControlService = (*botEmployeeChatService)(nil)

func (s *botEmployeeChatService) initControlLocked() {
	if s.workers == nil {
		s.workers = map[string]*botEmployeeWorker{}
	}
	if s.lane == nil {
		s.lane = make(chan struct{}, 1)
		s.lane <- struct{}{}
	}
}
func (s *botEmployeeChatService) acquireLane(ctx context.Context) error {
	s.mu.Lock()
	s.initControlLocked()
	lane := s.lane
	s.mu.Unlock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-lane:
		return nil
	}
}
func (s *botEmployeeChatService) releaseLane() {
	s.mu.Lock()
	lane := s.lane
	s.mu.Unlock()
	if lane != nil {
		select {
		case lane <- struct{}{}:
		default:
		}
	}
}
func (s *botEmployeeChatService) releaseParent() {
	s.mu.Lock()
	held := s.laneHeld
	s.laneHeld = false
	s.mu.Unlock()
	if held {
		s.releaseLane()
	}
}
func (s *botEmployeeChatService) parentPermit(ctx context.Context) error {
	// The model may emit several parallel tool calls; each runs this permit
	// concurrently. Check-and-acquire must be atomic, otherwise a second call
	// observes laneHeld=false, then blocks forever on the lane the first call
	// already took for this same parent turn.
	if err := s.acquireParentPermit(ctx); err != nil {
		return err
	}
	defer s.releaseParentPermit()
	s.mu.Lock()
	held := s.laneHeld
	s.mu.Unlock()
	if held {
		return botWorkBoundary(ctx, s.req)
	}
	if err := s.acquireLane(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	s.laneHeld = true
	s.mu.Unlock()
	return botWorkBoundary(ctx, s.req)
}

// acquireParentPermit serializes parentPermit's check-and-acquire without
// holding s.mu while waiting on the lane.
func (s *botEmployeeChatService) acquireParentPermit(ctx context.Context) error {
	s.mu.Lock()
	if s.permit == nil {
		s.permit = make(chan struct{}, 1)
		s.permit <- struct{}{}
	}
	permit := s.permit
	s.mu.Unlock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-permit:
		return nil
	}
}
func (s *botEmployeeChatService) releaseParentPermit() {
	s.mu.Lock()
	permit := s.permit
	s.mu.Unlock()
	permit <- struct{}{}
}
func (s *botEmployeeChatService) parentBoundary() *agent.BotWorkerBoundary {
	hook := &agent.BotWorkerBoundary{PermitTool: s.parentPermit}
	// Terminal Await keeps its bounded observation return, but the next parent
	// turn must join private dispatch before settling parent usage or reading work.
	joinParent := func(ctx context.Context) error {
		s.releaseParent()
		s.mu.Lock()
		terminal := s.terminalAwaited
		var joins []chan struct{}
		if terminal && bot.ProgressExecutionEnabled(s.req) {
			for _, w := range s.workers {
				if w.control != nil && w.control.done != nil {
					joins = append(joins, w.control.done)
				}
			}
		}
		s.mu.Unlock()
		for _, done := range joins {
			select {
			case <-done:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if terminal && bot.ProgressExecutionEnabled(s.req) {
			entstore.EndImmutableReadWindow(ctx)
		}
		return nil
	}
	hook.Drain = joinParent
	hook.Boundary = func(ctx context.Context, request *model.LLMRequest) error {
		if err := joinParent(ctx); err != nil {
			return err
		}
		s.releaseParent()
		s.mu.Lock()
		awaited := s.progressAwaited
		s.progressAwaited = false
		s.terminalAwaited = false
		live := map[string]bool{}
		unknown := false
		for id, w := range s.workers {
			state := s.ledger.Workers[id]
			if state.Settlement == store.BotWorkerEffectsUnknown {
				unknown = true
			}
			if w.control != nil && w.control.done != nil {
				select {
				case <-w.control.done:
				default:
					live[id] = true
				}
			}
		}
		s.mu.Unlock()
		park := bot.ProgressExecutionEnabled(s.req) && (awaited || hook.ControlOnly) && len(live) != 0
		hook.ControlOnly = false
		if park {
			// Control-model bookkeeping must use a fresh fenced work revision; the
			// immutable read window belongs to preparation, not the parked lane.
			entstore.EndImmutableReadWindow(ctx)
			if unknown {
				return bot.ErrProgressBoundaryUnsafe
			}
			if p, ok := bot.ProgressDispatchFromContext(ctx).(*botProgressRuntime); ok {
				if err := p.controlBoundary(ctx, live); err != nil {
					return err
				}
			} else if bot.ProgressDispatchFromContext(ctx) != nil {
				return bot.ErrProgressBoundaryUnsafe
			}
			hook.ControlOnly = true
			if request != nil {
				request.Contents = append(request.Contents, &genai.Content{Role: "user", Parts: []*genai.Part{genai.NewPartFromText("Private work is still live. This is an intervention-only boundary: observe, await, steer or stop the existing worker. Do not start other work or declare completion; effects have not joined.")}})
			}
		}
		return botWorkBoundary(ctx, s.req)
	}
	return hook
}
func (s *botEmployeeChatService) mergeCompletion(c ChatCompletion) {
	s.mu.Lock()
	defer s.mu.Unlock()
	mergeBotEmployeeCompletion(&s.completion, c)
}
func (s *botEmployeeChatService) snapshotLocked(w *botEmployeeWorker) bot.EmployeeWorkerSnapshot {
	state := s.ledger.Workers[w.id]
	out := bot.EmployeeWorkerSnapshot{WorkerID: w.id, DispatchID: state.DispatchID, Sequence: state.Sequence, Lifecycle: state.Lifecycle, Settlement: state.Settlement, ProgressFingerprint: state.ProgressFingerprint}
	if w.control != nil && w.control.result != nil {
		raw, _ := json.Marshal(w.control.result)
		_ = json.Unmarshal(raw, &out.Result)
	}
	if w.control != nil && w.control.intervention && out.Result == nil {
		out.Result = &bot.EmployeeChatResult{WorkerID: w.id, Status: bot.EmployeeChatPartial, Limitations: []string{"No new digest-bound evidence or settled obligation outcome for two minutes; choose a narrow correction, stop, or a different method."}}
	}
	return out
}
func (s *botEmployeeChatService) controlEventLocked(ctx context.Context, w *botEmployeeWorker, kind store.BotWorkerControlEvent, settlement store.BotWorkerSettlement, command *store.BotWorkerCommandReceipt, ref string, joined bool) error {
	state := s.ledger.Workers[w.id]
	lease := s.req.Run.Lease
	if s.req.CurrentLease != nil {
		lease = s.req.CurrentLease()
	}
	dispatch := state.DispatchID
	if kind == store.BotWorkerStartAccepted || kind == store.BotWorkerContinueAccepted {
		dispatch = uuid.NewString()
	}
	e := store.BotPrivateWorkerControlEnvelope{SchemaVersion: 1, BotID: s.req.Bot.ID, RunID: s.req.Run.ID, WorkerID: w.id, DispatchID: dispatch, Fence: state.Fence, Sequence: state.Sequence + 1, Event: kind, Settlement: settlement, Command: command, InstructionRef: ref}
	if e.Fence == 0 {
		e.Fence = lease.Fence
	}
	if kind == store.BotWorkerApprovalWaiting {
		e.ApprovalID = w.approvalID
		e.ActionDigest = w.actionDigest
	}
	if kind == store.BotWorkerProgress {
		e.ProgressFingerprint = ref
		e.InstructionRef = ""
	}
	guard := store.BotWorkerControlGuard{AssignmentOpen: !s.closed, Authorized: true, CurrentFence: e.Fence, Joined: joined}
	if kind == store.BotWorkerContinueAccepted && state.Lifecycle == store.BotWorkerWaitingApproval {
		resume, _ := agent.BotPolicyRuntimeFromContext(ctx).Guard.(*botResumeGuard)
		if resume == nil || resume.approval.ID != state.ApprovalID || resume.approval.ActionDigest != state.ActionDigest || resume.approval.Status != store.ApprovalApproved {
			return store.ErrBotForbidden
		}
		// This is server-selected exact-action admission, not an effect grant. The
		// existing resume guard consumes the approval immediately before dispatch.
		guard.ApprovalConsumed, guard.ApprovalID, guard.ActionDigest = true, resume.approval.ID, resume.approval.ActionDigest
	}
	next, err := store.ReduceBotWorkerControlLedger(s.ledger, e, guard)
	if err != nil {
		return err
	}
	if s.resources == nil || s.resources.Transcript == nil {
		return store.ErrBotUnsupported
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if err = s.resources.Transcript.AppendBotRunEvent(ctx, lease, s.req.Run.SessionID, &session.Event{ID: uuid.NewString(), Author: "bot_runtime", Timestamp: time.Now(), Actions: session.EventActions{StateDelta: map[string]any{store.BotPrivateWorkerControlKey: json.RawMessage(raw)}}}); err != nil {
		return err
	}
	s.ledger = next
	if w.control != nil {
		close(w.control.changed)
		w.control.changed = make(chan struct{})
	}
	return nil
}
func (s *botEmployeeChatService) invocation(ctx context.Context, request any) (string, string, error) {
	if err := botWorkBoundary(ctx, s.req); err != nil {
		return "", "", err
	}
	invocation, ok := bot.EmployeeWorkerInvocationFromContext(ctx)
	if !ok || invocation.FunctionCallID == "" {
		return "", "", store.ErrBotForbidden
	}
	// Public inputs cannot replace the service-owned policy, principal or budget.
	if invocation.OriginalRun != nil && (invocation.OriginalRun.Run.ID != s.req.Run.ID || invocation.OriginalRun.Bot.ID != s.req.Bot.ID || invocation.OriginalRun.Policy != s.req.Policy) {
		return "", "", store.ErrBotForbidden
	}
	digest, err := store.BotWorkerRequestDigest(request)
	return invocation.FunctionCallID, digest, err
}
func (s *botEmployeeChatService) command(ctx context.Context, request any, id string, seq int64, message string, kind store.BotWorkerControlEvent) (*bot.EmployeeWorkerControlReceipt, error) {
	call, digest, err := s.invocation(ctx, struct {
		Kind    store.BotWorkerControlEvent
		Request any
	}{kind, request})
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.initControlLocked()
	if s.closed {
		return nil, store.ErrBotConflict
	}
	prior, err := s.ledger.CommandReceipt(call, digest)
	if err != nil {
		return nil, err
	}
	if prior != nil {
		w := s.workers[s.ledger.CommandWorkers[call]]
		state := s.ledger.Workers[w.id]
		return &bot.EmployeeWorkerControlReceipt{Command: *prior, Snapshot: s.snapshotLocked(w), Applied: state.Applied[call]}, nil
	}
	w := s.workers[id]
	if kind == store.BotWorkerStartAccepted {
		if s.resources == nil || s.resources.WorkerFactory == nil {
			return nil, store.ErrBotUnsupported
		}
		for _, state := range s.ledger.Workers {
			if state.Settlement == store.BotWorkerEffectsUnknown {
				return nil, store.ErrBotConflict
			}
		}
		if len(s.workers) >= 16 {
			return nil, store.ErrBotConflict
		}
		w = &botEmployeeWorker{id: uuid.NewString(), control: &botEmployeeWorkerControl{changed: make(chan struct{})}}
		s.workers[w.id] = w
	} else if w == nil || w.control == nil {
		return nil, store.ErrBotForbidden
	}
	state := s.ledger.Workers[w.id]
	if kind == store.BotWorkerContinueAccepted && !workerDispatchJoined(w) {
		return nil, store.ErrBotConflict
	}
	if kind == store.BotWorkerContinueAccepted || kind == store.BotWorkerSteerAccepted {
		if err := employeeCorrectionBudget(ctx, s.req); err != nil {
			return nil, err
		}
	}
	if state.Sequence != seq {
		return nil, store.ErrBotConflict
	}
	if kind == store.BotWorkerSteerAccepted && len(w.control.steering) >= 8 {
		return nil, store.ErrBotConflict
	}
	receipt := store.BotWorkerCommandReceipt{CommandID: call, RequestDigest: digest, ReceiptID: uuid.NewString(), Sequence: state.Sequence + 1}
	settlement := state.Settlement
	if kind == store.BotWorkerStartAccepted {
		settlement = store.BotWorkerEffectsKnown
	}
	ref := ""
	if message != "" {
		ref, _ = store.BotWorkerRequestDigest(message)
	}
	if err := s.controlEventLocked(ctx, w, kind, settlement, &receipt, ref, false); err != nil {
		return nil, err
	}
	if kind == store.BotWorkerContinueAccepted || kind == store.BotWorkerSteerAccepted {
		if a := s.latestInspectedArtifactLocked(); a != nil {
			w.control.correctionArtifact = a
			w.control.correctionCall = call
		}
	}
	switch kind {
	case store.BotWorkerStartAccepted, store.BotWorkerContinueAccepted:
		s.launchLocked(ctx, w, message)
	case store.BotWorkerSteerAccepted:
		w.control.intervention = false
		w.control.steering = append(w.control.steering, botEmployeeSteering{receipt, message})
	case store.BotWorkerStopAccepted:
		if w.control.cancel != nil {
			w.control.cancel()
		}
	}
	return &bot.EmployeeWorkerControlReceipt{Command: receipt, Snapshot: s.snapshotLocked(w)}, nil
}
func (s *botEmployeeChatService) Start(ctx context.Context, r bot.EmployeeWorkerStartRequest) (*bot.EmployeeWorkerControlReceipt, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	return s.command(ctx, r, "", 0, r.Message, store.BotWorkerStartAccepted)
}
func (s *botEmployeeChatService) Continue(ctx context.Context, r bot.EmployeeWorkerContinueRequest) (*bot.EmployeeWorkerControlReceipt, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	return s.command(ctx, r, r.WorkerID, r.ExpectedSequence, r.Message, store.BotWorkerContinueAccepted)
}
func (s *botEmployeeChatService) Steer(ctx context.Context, r bot.EmployeeWorkerSteerRequest) (*bot.EmployeeWorkerControlReceipt, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	return s.command(ctx, r, r.WorkerID, r.ExpectedSequence, r.Message, store.BotWorkerSteerAccepted)
}
func (s *botEmployeeChatService) Stop(ctx context.Context, r bot.EmployeeWorkerStopRequest) (*bot.EmployeeWorkerControlReceipt, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	receipt, err := s.command(ctx, r, r.WorkerID, r.ExpectedSequence, "", store.BotWorkerStopAccepted)
	if err != nil {
		return nil, err
	}
	s.releaseParent()
	s.mu.Lock()
	w := s.workers[r.WorkerID]
	done := w.control.done
	s.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return receipt, ctx.Err()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Joining proves execution ownership ended, not that its effects are known.
	// A failed fencing append must never be replaced by a stronger known stop.
	if s.ledger.Workers[w.id].Lifecycle == store.BotWorkerStopRequested {
		if w.pending != "" && w.approvalID == uuid.Nil {
			err = s.controlEventLocked(ctx, w, store.BotWorkerDispatchFenced, store.BotWorkerEffectsUnknown, nil, "", true)
		} else {
			if w.pending != "" {
				err = s.record(ctx, botEmployeeWorkerTrace{WorkerID: w.id, DispatchID: w.pending, Phase: botEmployeeWorkerSettled})
			}
			if err == nil {
				err = s.controlEventLocked(ctx, w, store.BotWorkerStopJoined, store.BotWorkerEffectsKnown, nil, "", true)
			}
			if err == nil {
				w.pending, w.actionDigest, w.approvalID = "", "", uuid.Nil
			}
		}
	}
	if w.pending != "" && w.approvalID == uuid.Nil {
		err = errors.Join(err, w.control.err)
	}
	receipt.Snapshot = s.snapshotLocked(w)
	receipt.Applied = receipt.Snapshot.Lifecycle == store.BotWorkerStopped
	return receipt, err
}
func (s *botEmployeeChatService) Observe(ctx context.Context, r bot.EmployeeWorkerObserveRequest) (*bot.EmployeeWorkerSnapshot, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	if err := botWorkBoundary(ctx, s.req); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.workers[r.WorkerID]
	if w == nil || w.control == nil {
		// A handle from employee_chat (or an unknown id) is not a controlled
		// worker. This is a correctable call, never an authority failure: the
		// model must not turn it into an unrecoverable run error.
		return nil, &bot.ToolArgumentError{Cause: errors.New("worker_id has no durable control handle; employee_chat workers are not observable")}
	}
	out := s.snapshotLocked(w)
	if r.ExpectedSequence > out.Sequence {
		return nil, store.ErrBotConflict
	}
	return &out, nil
}
func (s *botEmployeeChatService) workerClock() botEmployeeWorkerClock {
	c := botEmployeeWorkerClock{Now: time.Now, After: time.After, Inactivity: 2 * time.Minute, Cadence: 5 * time.Second}
	if s.clock != nil {
		if s.clock.Now != nil {
			c.Now = s.clock.Now
		}
		if s.clock.After != nil {
			c.After = s.clock.After
		}
		if s.clock.Inactivity > 0 {
			c.Inactivity = s.clock.Inactivity
		}
		if s.clock.Cadence > 0 {
			c.Cadence = s.clock.Cadence
		}
	}
	return c
}

// watchdogLocked wakes the Employee once per unchanged productive fingerprint.
// Dispatch activity, tokens and waiting heartbeats never postpone this deadline.
func (s *botEmployeeChatService) watchdogLocked(ctx context.Context, w *botEmployeeWorker) error {
	state := s.ledger.Workers[w.id]
	c := s.workerClock()
	if state.Lifecycle != store.BotWorkerRunning || c.Now().Sub(w.control.lastProductive) < c.Inactivity || w.control.watchdogNotified || w.control.intervenedFingerprint == state.ProgressFingerprint && w.control.intervenedFingerprint != "" {
		return nil
	}
	if err := s.controlEventLocked(ctx, w, store.BotWorkerProgress, state.Settlement, nil, state.ProgressFingerprint, false); err != nil {
		return err
	}
	w.control.intervention = true
	w.control.watchdogNotified = true
	w.control.intervenedFingerprint = state.ProgressFingerprint
	return nil
}

func (s *botEmployeeChatService) Await(ctx context.Context, r bot.EmployeeWorkerAwaitRequest) (*bot.EmployeeWorkerSnapshot, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	s.releaseParent()
	if _, err := s.Observe(ctx, bot.EmployeeWorkerObserveRequest{WorkerID: r.WorkerID, ExpectedSequence: r.ExpectedSequence}); err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.progressAwaited = r.Condition != bot.EmployeeWorkerWaitTerminal
	s.terminalAwaited = r.Condition == bot.EmployeeWorkerWaitTerminal
	s.mu.Unlock()
	// The sealed native adapter records the invocation-bound service return once
	// Await has returned. Do not mint a second outcome here: duplicate receipts
	// correctly fail closed, even when both observations are read-only.
	timer := time.NewTimer(time.Duration(r.WaitMillis) * time.Millisecond)
	defer timer.Stop()
	for {
		out, err := s.Observe(ctx, bot.EmployeeWorkerObserveRequest{WorkerID: r.WorkerID, ExpectedSequence: r.ExpectedSequence})
		if err != nil {
			return nil, err
		}
		s.mu.Lock()
		w := s.workers[r.WorkerID]
		if err := s.watchdogLocked(ctx, w); err != nil {
			s.mu.Unlock()
			return nil, err
		}
		changed := w.control.changed
		current := s.snapshotLocked(w)
		intervention := w.control.intervention && current.Sequence > r.ExpectedSequence
		s.mu.Unlock()
		if r.SatisfiedBy(current) || intervention {
			if intervention && !r.SatisfiedBy(current) {
				// A watchdog wakeup is a request for responsive supervision, even
				// when the caller originally asked to wait for terminal completion.
				s.mu.Lock()
				s.terminalAwaited = false
				s.progressAwaited = true
				s.mu.Unlock()
			}
			// Terminal state is durably written just before the dispatch goroutine
			// releases its lane. Do not hand a terminal wait back to the Employee
			// until that last join has completed (the finalization barrier checks it).
			if current.Lifecycle == store.BotWorkerCompleted || current.Lifecycle == store.BotWorkerFailed || current.Lifecycle == store.BotWorkerStopped || current.Lifecycle == store.BotWorkerFenced || current.Lifecycle == store.BotWorkerWaitingApproval {
				s.mu.Lock()
				done := w.control.done
				s.mu.Unlock()
				if done != nil {
					select {
					case <-done:
					case <-ctx.Done():
						return nil, ctx.Err()
					case <-timer.C:
						return out, nil
					}
				}
			}
			return &current, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			return out, nil
		case <-changed:
		case <-s.workerClock().After(s.workerClock().Cadence):
		}
	}
}

// workerDispatchJoined checks execution ownership, not a parked model boundary.
// Call while holding s.mu; no command may replace a live cancellation/join pair.
func workerDispatchJoined(w *botEmployeeWorker) bool {
	if w.control.done == nil {
		return true
	}
	select {
	case <-w.control.done:
		return true
	default:
		return false
	}
}

func (s *botEmployeeChatService) launchLocked(ctx context.Context, w *botEmployeeWorker, message string) {
	owner := s.owner
	if owner == nil {
		owner = ctx
	}
	owner, cancel := context.WithCancel(owner)
	w.control.cancel = cancel
	w.control.done = make(chan struct{})
	w.control.result = nil
	w.control.err = nil
	w.control.lastProductive = s.workerClock().Now()
	w.control.intervention = false
	w.control.watchdogNotified = false
	done := w.control.done
	go func() {
		defer close(done)
		defer cancel()
		defer func() {
			if recover() != nil {
				// Do not serialize panic values: they may contain private tool inputs.
				durable, finish := context.WithTimeout(context.WithoutCancel(owner), 5*time.Second)
				defer finish()
				// Recovery persistence is another trusted callback boundary. A second
				// panic must neither escape nor retain the service lock; the durable
				// ledger stays unchanged and pending effects remain un-attested.
				defer func() {
					if recover() != nil {
						s.mu.Lock()
						defer s.mu.Unlock()
						w.control.err = errors.New("private worker recovery persistence panicked; effects are not attested")
					}
				}()
				s.finishControl(durable, w, nil, errors.New("private worker execution panicked; effects are not attested"))
			}
		}()
		if err := s.acquireLane(owner); err != nil {
			s.finishControl(owner, w, nil, err)
			return
		}
		defer s.releaseLane()
		err := func() error {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.controlEventLocked(owner, w, store.BotWorkerDispatchStarted, store.BotWorkerEffectsUnsettled, nil, "", false)
		}()
		if err != nil {
			s.finishControl(owner, w, nil, err)
			return
		}
		owner = agent.WithBotWorkerBoundary(owner, &agent.BotWorkerBoundary{WorkerOnly: true, DispatchOwner: w.id, Boundary: func(ctx context.Context, request *model.LLMRequest) error { return s.workerBoundary(ctx, w, request) }, PermitTool: func(ctx context.Context) error { return botWorkBoundary(ctx, s.req) }, Activity: func(_ context.Context, _ store.BotProgressDispatchKind, _ bool) {
			s.mu.Lock()
			defer s.mu.Unlock()
			w.control.lastActivity = s.workerClock().Now()
		}})
		result, err := s.executeWorkerTurn(agent.WithBotPrivateWorkerExecution(owner), w, message)
		s.finishControl(owner, w, result, err)
	}()
}

// productiveWorkerBoundary reads trusted persisted receipts, never raw model notes.
func (s *botEmployeeChatService) productiveWorkerBoundary(ctx context.Context, w *botEmployeeWorker) error {
	var identities []string
	if s.resources.PublishedFiles != nil {
		for _, a := range s.resources.PublishedFiles() {
			if a.ContentRef != nil && a.ContentRef.Validate() == nil {
				d, _ := store.BotWorkerRequestDigest(a.ContentRef)
				identities = append(identities, "artifact:"+d)
			}
		}
	}
	if s.resources.Work != nil {
		lease := s.req.Run.Lease
		if s.req.CurrentLease != nil {
			lease = s.req.CurrentLease()
		}
		work, err := s.resources.Work.LoadWork(ctx, lease)
		if err != nil {
			return err
		}
		if work != nil && work.AgentWork != nil {
			for _, e := range work.AgentWork.Evidence {
				if e.RunID == s.req.Run.ID && e.EventID != "" && e.CallID != "" && len(e.Digest) == 64 {
					identities = append(identities, "evidence:"+e.Digest)
				}
			}
			for _, item := range work.AgentWork.Items {
				if item.Status == store.BotWorkItemCompleted || item.Status == store.BotWorkItemBlocked {
					d, _ := store.BotWorkerRequestDigest(struct {
						ID     store.RunID
						Status store.BotWorkItemStatus
					}{item.ID, item.Status})
					identities = append(identities, "obligation:"+d)
				}
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if w.control.productive == nil {
		w.control.productive = map[string]bool{}
	}
	changed := false
	for _, id := range identities {
		if !w.control.productive[id] {
			w.control.productive[id] = true
			changed = true
		}
	}
	state := s.ledger.Workers[w.id]
	if !changed || state.Lifecycle != store.BotWorkerRunning {
		return nil
	}
	fingerprint, _ := store.BotWorkerRequestDigest(w.control.productive)
	if err := s.controlEventLocked(ctx, w, store.BotWorkerProgress, state.Settlement, nil, fingerprint, false); err != nil {
		return err
	}
	w.control.lastProductive = s.workerClock().Now()
	w.control.intervention = false
	w.control.watchdogNotified = false
	return nil
}

func (s *botEmployeeChatService) workerBoundary(ctx context.Context, w *botEmployeeWorker, request *model.LLMRequest) error {
	if err := s.productiveWorkerBoundary(ctx, w); err != nil {
		return err
	}
	if err := botWorkBoundary(ctx, s.req); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.ledger.Workers[w.id]
	if state.Lifecycle == store.BotWorkerStopRequested {
		return context.Canceled
	}
	if len(w.control.steering) == 0 {
		return nil
	}
	if state.Lifecycle == store.BotWorkerRunning {
		if err := s.controlEventLocked(ctx, w, store.BotWorkerBoundaryJoined, store.BotWorkerEffectsKnown, nil, "", true); err != nil {
			return err
		}
	}
	for _, steer := range w.control.steering {
		ref, _ := store.BotWorkerRequestDigest(steer.message)
		if err := s.controlEventLocked(ctx, w, store.BotWorkerSteerApplied, store.BotWorkerEffectsKnown, &steer.command, ref, true); err != nil {
			return err
		}
		request.Contents = append(request.Contents, &genai.Content{Role: "user", Parts: []*genai.Part{genai.NewPartFromText(steer.message)}})
	}
	w.control.steering = nil
	return nil
}
func (s *botEmployeeChatService) finishControl(ctx context.Context, w *botEmployeeWorker, result *bot.EmployeeChatResult, err error) {
	// Cancellation joins first; durable settlement uses the original live owner,
	// never the canceled dispatch context. Unknown responses stay fenced.
	durable := s.owner
	if durable == nil {
		durable = context.WithoutCancel(ctx)
	}
	durable, cancel := context.WithTimeout(context.WithoutCancel(durable), 5*time.Second)
	defer cancel()
	s.mu.Lock()
	defer s.mu.Unlock()
	w.control.result = result
	w.control.err = err
	state := s.ledger.Workers[w.id]
	kind := store.BotWorkerDispatchCompleted
	settlement := store.BotWorkerEffectsKnown
	if w.pending != "" && w.approvalID == uuid.Nil {
		kind = store.BotWorkerDispatchFenced
		settlement = store.BotWorkerEffectsUnknown
	} else if state.Lifecycle == store.BotWorkerStopRequested {
		kind = store.BotWorkerStopJoined
	} else if w.approvalID != uuid.Nil {
		kind = store.BotWorkerApprovalWaiting
	} else if err != nil || result == nil || result.Status == bot.EmployeeChatFailed {
		kind = store.BotWorkerDispatchFailed
	}
	if saveErr := s.controlEventLocked(durable, w, kind, settlement, nil, "", true); saveErr != nil {
		w.control.err = saveErr
	}
}
func (s *botEmployeeChatService) joinWorkers() {
	s.releaseParent()
	s.mu.Lock()
	var waits []chan struct{}
	for _, w := range s.workers {
		if w.control != nil && w.control.done != nil {
			w.control.cancel()
			waits = append(waits, w.control.done)
		}
	}
	s.mu.Unlock()
	for _, done := range waits {
		<-done
	}
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
}
func (s *botEmployeeChatService) restoreControl(events session.Events) error {
	var ledger store.BotWorkerControlLedger
	for event := range events.All() {
		e, present, err := store.DecodeBotPrivateWorkerControl(event)
		if err != nil {
			return err
		}
		if !present {
			continue
		}
		if e.BotID != s.req.Bot.ID || e.RunID != s.req.Run.ID {
			return store.ErrBotForbidden
		}
		guard := store.BotWorkerControlGuard{AssignmentOpen: true, Authorized: true, CurrentFence: e.Fence, Joined: true}
		state := ledger.Workers[e.WorkerID]
		if e.Event == store.BotWorkerContinueAccepted && state.Lifecycle == store.BotWorkerWaitingApproval && e.Command != nil && e.Command.CommandID == "approval-resume:"+state.ApprovalID.String() {
			guard.ApprovalConsumed, guard.ApprovalID, guard.ActionDigest = true, state.ApprovalID, state.ActionDigest
		}
		ledger, err = store.ReduceBotWorkerControlLedger(ledger, e, guard)
		if err != nil {
			return err
		}
	}
	s.ledger = ledger
	for id, state := range ledger.Workers {
		w := s.workers[id]
		if w == nil {
			w = &botEmployeeWorker{id: id}
			s.workers[id] = w
		}
		w.control = &botEmployeeWorkerControl{changed: make(chan struct{})}
		restored := store.RestoreBotWorkerControl(state)
		if restored.Lifecycle == store.BotWorkerFenced && state.Lifecycle != store.BotWorkerFenced {
			ctx := s.owner
			if ctx == nil {
				return store.ErrBotConflict
			}
			if err := s.controlEventLocked(ctx, w, store.BotWorkerDispatchFenced, store.BotWorkerEffectsUnknown, nil, "", true); err != nil {
				return err
			}
		}
		if state.Lifecycle == store.BotWorkerStopped {
			w.approvalID = uuid.Nil
			w.actionDigest = ""
		}
	}
	return nil
}

func (s *botEmployeeChatService) finalizationErrorLocked() error {
	for key := range s.completion.reportBodies {
		if !strings.HasPrefix(key, "employee-correction:") {
			continue
		}
		call := strings.TrimPrefix(key, "employee-correction:")
		var revision store.BotArtifact
		raw := s.completion.reportBodies["employee-correction-result:"+call]
		if raw == "" || json.Unmarshal([]byte(raw), &revision) != nil || s.completion.reportBodies["employee-inspection:"+revision.ID.String()] != raw {
			return store.ErrBotConflict
		}
	}
	for id, state := range s.ledger.Workers {
		w := s.workers[id]
		if state.Lifecycle == store.BotWorkerQueued || state.Lifecycle == store.BotWorkerRunning || state.Lifecycle == store.BotWorkerParked || state.Lifecycle == store.BotWorkerStopRequested || w != nil && w.control != nil && len(w.control.steering) != 0 {
			return store.ErrBotConflict
		}
		// Restore retains accepted receipts even when their private messages are
		// unavailable. They must not disappear from the completion barrier.
		for command, kind := range state.CommandKinds {
			if kind == store.BotWorkerSteerAccepted && !state.Applied[command] {
				return store.ErrBotConflict
			}
		}
		if w != nil && w.control != nil && w.control.done != nil {
			select {
			case <-w.control.done:
			default:
				return store.ErrBotConflict
			}
		}
	}
	return nil
}
