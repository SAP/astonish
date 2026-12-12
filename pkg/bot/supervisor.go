package bot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// RunPreparation is supplied by trusted composition, not a dispatch request.
// Ready must verify the wired Runtime enforces action policy, fresh authorization,
// fencing, sandbox readiness and shared usage accounting. A policy alone is not
// an execution guard. No production readiness adapter is installed here.
type RunPreparation struct {
	// ToolExecutionMode is private server-selected guidance and dispatch mode for
	// registry-backed runs; the zero value preserves classified execution.
	ToolExecutionMode execution.ToolExecutionMode `json:"-"`
	Mandate           *MandateExecution
	Authorization     execution.BotTurnAuthorizer
	Policy            *execution.RunPolicy
	Budget            execution.RunBudget
}
type RunReadiness func(context.Context, store.BotRunInput) (RunPreparation, error)

type SupervisorConfig struct {
	Store   store.BotStore
	Runtime Runtime
	Homes   HomeManager
	Ready   RunReadiness
	// Events must persist before publication. A viewer connection is not an
	// appropriate sink: its disconnection must not control the worker lifetime.
	Events                 EventSink
	WorkerID               string
	LeaseDuration          time.Duration
	RenewInterval          time.Duration
	ProgressYieldRequested func() bool
	// BeginHeartbeatReads optionally owns immutable-byte reuse for one synchronous
	// heartbeat. It must not cache authority or leases; its close runs before any
	// wait or runtime cancellation. Each heartbeat gets a fresh operation.
	BeginHeartbeatReads func(context.Context) (context.Context, func())
}

// Supervisor executes one already admitted manual/scheduled run or explicitly requeued exact
// approval checkpoint. It does not poll, schedule, retry effects, or expose HTTP.
// Execute's context must be daemon-owned and authenticated as the Bot owner;
// service-principal delegation remains a separate, unimplemented boundary.
type Supervisor struct {
	config SupervisorConfig
	inputs store.BotRuntimeStore
}

func NewSupervisor(c SupervisorConfig) (*Supervisor, error) {
	if c.Store == nil || c.Runtime == nil || c.Homes == nil || c.Ready == nil || c.Events == nil {
		return nil, fmt.Errorf("%w: supervisor dependencies are not ready", store.ErrBotUnsupported)
	}
	inputs, ok := c.Store.(store.BotRuntimeStore)
	if !ok {
		return nil, store.ErrBotUnsupported
	}
	if strings.TrimSpace(c.WorkerID) == "" {
		return nil, store.ErrBotInvalid
	}
	if c.LeaseDuration == 0 {
		c.LeaseDuration = time.Minute
	}
	if c.RenewInterval == 0 {
		c.RenewInterval = c.LeaseDuration / 3
	}
	if c.LeaseDuration <= 0 || c.LeaseDuration > 5*time.Minute || c.RenewInterval <= 0 || c.RenewInterval >= c.LeaseDuration {
		return nil, store.ErrBotInvalid
	}
	return &Supervisor{config: c, inputs: inputs}, nil
}

// Execute returns the runtime result and any execution/commit error. Only a nil
// error proves a committed successful orchestration; a nonnil error may accompany
// a durably recorded failed/partial result. Cancellation or lease loss never
// commits the late result: existing recovery must fence/reconcile that attempt.
func (s *Supervisor) Execute(ctx context.Context, botID store.BotID, runID store.RunID) (out RunResult, outErr error) {
	var zero RunResult
	p, ok := execution.PrincipalFromContext(ctx)
	if !ok || p.Validate() != nil || p.Kind != execution.PrincipalKindUser {
		return zero, store.ErrBotForbidden
	}
	input, err := s.inputs.LoadRunInput(ctx, botID, runID)
	if err != nil {
		return zero, err
	}
	if input == nil || input.Bot.ID != botID || input.Run.ID != runID || input.Run.BotID != botID || input.Bot.OwnerID.String() != p.Subject {
		return zero, store.ErrBotForbidden
	}
	if !input.Run.Intent.AllowsStatus(input.Bot.Status) || input.Run.Status != store.RunQueued || input.Run.Version != input.Bot.Version || input.Version.BotID != botID || input.Version.Version != input.Run.Version || input.Run.SessionID == uuid.Nil || strings.TrimSpace(input.Instructions) == "" {
		return zero, store.ErrBotConflict
	}
	// Trigger and instructions come exclusively from the owner-authenticated
	// durable input binding. HTTP RequestRun remains manual-only; scheduler
	// admission validates its saved enabled job before this worker can claim it.
	switch input.Run.Trigger {
	case store.TriggerManual, store.TriggerCron, store.TriggerGoalDeadline:
	case store.TriggerHook, store.TriggerWebhook, store.TriggerChannel:
		if !input.ExternalAdmissionValidated || input.Run.TriggerID == uuid.Nil {
			return zero, store.ErrBotForbidden
		}
	default:
		return zero, store.ErrBotUnsupported
	}
	if err := ValidateVersion(input.Version); err != nil {
		return zero, err
	}
	if input.Version.Budget.MaxRuntimeSeconds > int64((1<<63-1)/int64(time.Second)) {
		return zero, store.ErrBotInvalid
	}
	identity := execution.BotRunIdentity{BotID: botID, RunID: runID, Version: input.Run.Version, ActorID: p.Subject, OrgSlug: p.OrgSlug, TeamSlug: p.TeamSlug}
	if err := identity.Validate(); err != nil {
		return zero, store.ErrBotForbidden
	}
	ctx = execution.WithBotRunIdentity(ctx, identity)
	ctx = WithApprovalStore(ctx, s.config.Store)
	prepared, err := s.config.Ready(ctx, *input)
	if err != nil {
		var denied *RunError
		if errors.As(err, &denied) && denied.Class == ErrorPermission {
			if len(input.Run.Checkpoint) > 0 {
				// Admission has not claimed or dispatched this continuation. Leave
				// its exact saved checkpoint and approval untouched for fresh checks.
				return zero, err
			}
			// Terminalize denied queued attempts without touching a home/model/tool.
			now := time.Now().UTC()
			lease, claimErr := s.config.Store.ClaimRun(ctx, store.BotClaimRequest{BotID: botID, RunID: runID, WorkerID: s.config.WorkerID, Now: now, ExpiresAt: now.Add(s.config.LeaseDuration)})
			if claimErr != nil {
				return zero, errors.Join(err, claimErr)
			}
			result := supervisorOutcome(zero, err)
			result.Usage = input.Run.Usage
			if input.Run.Lease.Fence == 0 && input.Run.StartedAt == nil && len(input.Run.Checkpoint) == 0 && input.Run.Usage == (store.BotUsage{}) {
				result.Usage.CostMicros = new(int64)
			}
			if bindErr := s.bindFailureWork(ctx, lease, &result, err); bindErr != nil {
				return result, errors.Join(err, bindErr)
			}
			commitErr := s.config.Store.CommitRun(ctx, store.BotRunCommit{ModelSelection: result.ModelSelection, Lease: lease, Status: result.Status, Report: result.Report, Usage: result.Usage})
			return result, errors.Join(err, commitErr)
		}
		return zero, err
	}
	if release, ok := prepared.Budget.(interface{ Release(context.Context) error }); ok {
		defer func() { outErr = errors.Join(outErr, release.Release(ctx)) }()
	}
	if prepared.Mandate != nil {
		if input.Run.MandateRef == nil || *input.Run.MandateRef != prepared.Mandate.Authorization.Ref() {
			return zero, store.ErrBotForbidden
		}
		if err := prepared.Mandate.Check(ctx); err != nil {
			return zero, err
		}
		p = prepared.Mandate.Authorization.Principal(execution.Surface("daemon"))
		ctx, err = execution.WithPrincipal(ctx, p)
		if err != nil {
			return zero, err
		}
	}
	if prepared.Budget == nil || !input.Run.ExecutionMode.Valid() {
		return zero, store.ErrBotUnsupported
	}
	if prepared.Mandate == nil && input.Run.IsInteractiveChat() {
		if prepared.Authorization == nil || prepared.Policy != nil || input.Run.CallerCeiling == nil {
			return zero, store.ErrBotForbidden
		}
		p = input.Run.CallerCeiling.Principal
		if p.Subject != identity.ActorID || p.OrgSlug != identity.OrgSlug || p.TeamSlug != identity.TeamSlug {
			return zero, store.ErrBotForbidden
		}
		ctx, err = execution.WithPrincipal(ctx, p)
		if err != nil {
			return zero, err
		}
		ctx = execution.WithBotTurnAuthorizer(ctx, prepared.Authorization)
		if err := prepared.Authorization.Authorize(ctx, execution.CapabilityChat); err != nil {
			return zero, err
		}
	} else {
		if prepared.Policy == nil {
			return zero, store.ErrBotUnsupported
		}
		if prepared.Policy.Identity() != identity || prepared.Authorization != nil {
			return zero, store.ErrBotForbidden
		}
		ctx = execution.WithRunPolicy(ctx, prepared.Policy)
	}
	if err := prepared.Budget.Check(ctx); err != nil {
		return zero, err
	}
	// Storage must already be durably registered. Ensure may recover that exact
	// binding but cannot silently replace the home's identity, revision or scope.
	home := input.Bot.Home
	if input.Run.RequiresPhysicalHome() {
		if home.ID == uuid.Nil || home.BotID != botID || home.Scope != input.Bot.Scope || home.Revision < 1 || home.Backend == "" || home.StorageKey == "" {
			return zero, store.ErrBotUnsupported
		}
		actual, err := s.config.Homes.Ensure(ctx, HomeRequest{BotID: botID, Scope: input.Bot.Scope, Template: input.Version.SandboxTemplate})
		if err != nil {
			return zero, err
		}
		if actual != home {
			return zero, store.ErrBotConflict
		}
	}
	now := time.Now().UTC()
	lease, err := s.config.Store.ClaimRun(ctx, store.BotClaimRequest{BotID: botID, RunID: runID, WorkerID: s.config.WorkerID, Now: now, ExpiresAt: now.Add(s.config.LeaseDuration)})
	if err != nil {
		return zero, err
	}
	var reservation *store.BotExecutorReservation
	var executorCommit sandbox.BotExecutorCommit
	if input.Run.RequiresPhysicalHome() {
		if executors, ok := s.config.Store.(store.BotRunExecutorStore); ok {
			// Executor reservation is meaningful only when the Home manager can
			// bind an exact physical executor. Generic supervisor test homes still
			// model retained binding, but deliberately have no backend executor.
			if executorHomes, ok := s.config.Homes.(interface{ SupportsBotRunExecutorBinding() bool }); ok && executorHomes.SupportsBotRunExecutorBinding() {
				reservation, err = executors.ReserveBotRunExecutor(ctx, lease, home)
				if err != nil {
					return zero, err
				}
				executorCommit = func(work func() (*store.BotExecutorIdentity, error)) (*store.BotExecutorIdentity, error) {
					return executors.WithBotRunExecutorCommit(ctx, *reservation, work)
				}
			}
		}
	}
	var expiry time.Time
	if prepared.Mandate != nil {
		expiry = prepared.Mandate.Authorization.Snapshot().ExpiresAt
	} else if input.Run.IsInteractiveChat() && input.Run.CallerCeiling != nil {
		expiry = input.Run.CallerCeiling.ExpiresAt
	}
	runCtx, cancel, err := RunContext(ctx, input.Version.Budget, prepared.Budget, input.Run.Usage, expiry)
	if err != nil {
		return zero, err
	}
	defer cancel()
	// Renewal covers home binding as well as Start. A lost lease cancels the
	// context immediately and invokes Runtime.Cancel with a bounded cleanup ctx.
	var mu sync.Mutex
	latest := lease
	var renewalErr error
	stop := make(chan struct{})
	done := make(chan struct{})
	renewInterval := s.config.RenewInterval
	if renewInterval <= 0 {
		renewInterval = s.config.LeaseDuration / 3
	}
	go func() {
		defer close(done)
		defer func() {
			if runCtx.Err() == nil {
				return
			}
			mu.Lock()
			renewalErr = errors.Join(renewalErr, runCtx.Err())
			l := latest
			mu.Unlock()
			if s.config.Runtime != nil {
				cleanup, release := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				cancelErr := s.config.Runtime.Cancel(cleanup, l)
				release()
				mu.Lock()
				renewalErr = errors.Join(renewalErr, cancelErr)
				mu.Unlock()
			}
		}()
		ticker := time.NewTicker(renewInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-runCtx.Done():
				return
			case <-ticker.C:
				mu.Lock()
				l := latest
				mu.Unlock()
				next, renewErr := s.renewHeartbeat(runCtx, prepared, l)
				mu.Lock()
				if renewErr != nil {
					renewalErr = renewErr
				} else {
					latest = next
				}
				mu.Unlock()
				if renewErr != nil {
					cancel()
				}
			}
		}
	}()
	input.Run.Lease = lease
	input.Run.Status = store.RunRunning
	input.Run.StartedAt = &now
	request := RunRequest{ToolExecutionMode: prepared.ToolExecutionMode, PlanMode: input.PlanMode, Task: input.Task.Clone(), Work: input.Work.Clone(), Mandate: prepared.Mandate, Bot: input.Bot, Version: input.Version, Run: input.Run, Principal: p, Authorization: prepared.Authorization, Interactive: prepared.Mandate == nil && input.Run.IsInteractiveChat(), Policy: prepared.Policy, Budget: prepared.Budget, Goals: input.Goals, Instructions: input.Instructions, Attachments: input.Attachments, Now: now}
	request.Progress = input.Progress.Clone()
	request.ProgressYieldRequested = s.config.ProgressYieldRequested
	request.ProgressStore, _ = s.config.Store.(store.BotProgressStore)
	request.CurrentLease = func() store.BotLease { mu.Lock(); defer mu.Unlock(); return latest }
	result := zero
	if workStore, ok := s.config.Store.(store.BotWorkStore); ok {
		request.Work, err = workStore.LoadWork(runCtx, lease)
	}
	if err == nil && input.Run.RequiresPhysicalHome() {
		err = s.config.Homes.BindRun(runCtx, HomeRunBinding{Template: input.Version.SandboxTemplate, Executor: reservation, ExecutorCommit: executorCommit, Home: home, PhysicalSessionID: input.Run.SessionID, Lease: lease})
	}
	if err == nil {
		err = runCtx.Err()
	}
	if err == nil {
		if len(request.Run.Checkpoint) > 0 || request.Progress != nil {
			result, err = s.config.Runtime.Resume(runCtx, request, s.config.Events)
		} else {
			result, err = s.config.Runtime.Start(runCtx, request, s.config.Events)
		}
		if err == nil && result.Failure != nil {
			err = result.Failure
		}
	}
	// If cancellation races with Start returning, wait for the cancellation path
	// rather than letting a successful late result escape the fence.
	if runCtx.Err() == nil {
		close(stop)
	}
	<-done
	mu.Lock()
	lease = latest
	lost := renewalErr
	mu.Unlock()
	if joiner, ok := s.config.Runtime.(RunJoiner); ok {
		cleanup, release := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		joinErr := joiner.JoinRun(cleanup, lease)
		release()
		if joinErr != nil {
			return result, errors.Join(err, lost, runCtx.Err(), joinErr)
		}
	}
	if lost != nil || runCtx.Err() != nil {
		return result, errors.Join(err, lost, runCtx.Err())
	}
	if result.ProgressCheckpoint != nil {
		if err != nil || result.ValidateCheckpoints() != nil || result.Status != store.RunQueued || result.ProgressCheckpoint.Phase != store.BotProgressSuspended {
			return result, errors.Join(err, store.ErrBotInvalid)
		}
		// CheckpointProgress committed the queued handoff and released the lease.
		return result, nil
	}
	outcomeErr := err
	var denial *RunError
	if errors.As(err, &denial) && denial.Class == ErrorBlocked && !denial.UncertainEffect && result.Status == store.RunWaitingApproval && result.Failure == nil && len(input.Run.Checkpoint) > 0 && bytes.Equal(result.Checkpoint, input.Run.Checkpoint) {
		// The adapter attests a pre-dispatch denial. Preserve a waiting result
		// only with the same exact checkpoint and still-unused durable authority.
		checkpoint, checkpointErr := DecodeApprovalCheckpoint(result.Checkpoint, input.Run)
		if resumes, ok := s.config.Store.(store.BotApprovalResumeStore); ok && checkpointErr == nil {
			approval, approvalErr := resumes.LoadResumeApproval(ctx, lease)
			if approvalErr == nil && approval != nil && approval.Status == store.ApprovalApproved && checkpoint.Matches(*approval) {
				outcomeErr = nil
			}
		}
	}
	result = supervisorOutcome(result, outcomeErr)
	if transitionErr := ValidateRunTransition(store.RunRunning, result.Status, RunTransitionGuard{}); transitionErr != nil {
		return result, errors.Join(err, transitionErr)
	}
	if bindErr := s.bindFailureWork(ctx, lease, &result, err); bindErr != nil {
		return result, errors.Join(err, bindErr)
	}
	commitErr := s.config.Store.CommitRun(ctx, store.BotRunCommit{ModelSelection: result.ModelSelection, Lease: lease, Status: result.Status, Report: result.Report, Usage: result.Usage, Todos: result.Todos, Checkpoint: result.Checkpoint})
	return result, errors.Join(err, commitErr)
}

// renewHeartbeat retains every fresh authority, budget and lease check. Only
// immutable content bytes may be reused, and only until this call returns.
func (s *Supervisor) renewHeartbeat(ctx context.Context, prepared RunPreparation, lease store.BotLease) (store.BotLease, error) {
	ctx, release := context.WithDeadline(ctx, lease.ExpiresAt)
	defer release()
	if s.config.BeginHeartbeatReads != nil {
		var end func()
		ctx, end = s.config.BeginHeartbeatReads(ctx)
		defer end()
	}
	var err error
	if prepared.Authorization != nil {
		err = prepared.Authorization.Authorize(ctx, execution.CapabilityChat)
	}
	if prepared.Mandate != nil {
		err = prepared.Mandate.Check(ctx)
	}
	if err == nil {
		err = prepared.Budget.Check(ctx)
	}
	if err != nil {
		return store.BotLease{}, err
	}
	return s.config.Store.RenewLease(ctx, lease, time.Now().UTC().Add(s.config.LeaseDuration))
}

// bindFailureWork supplies only missing failure metadata from the leased store.
// It cannot repair a supplied projection, certify a candidate, or heal a forged
// employee envelope. Successful answers remain entirely the adapter's contract.
func (s *Supervisor) bindFailureWork(ctx context.Context, lease store.BotLease, result *RunResult, cause error) error {
	if result.Status == store.RunSucceeded || result.Report.Work != nil {
		return nil
	}
	if result.Report.EmployeeMessage != nil && result.Report.ValidateEmployeeMessageIntegrity(result.Status) != nil {
		return store.ErrBotInvalid
	}
	workStore, ok := s.config.Store.(store.BotWorkStore)
	if !ok {
		return nil
	}
	work, err := workStore.LoadWork(ctx, lease)
	if err != nil {
		return err
	}
	if work == nil || work.Protocol != store.BotWorkProtocolAgentLedV1 {
		return nil
	}
	result.Report.Work = store.BuildBotWorkProjection(work)
	if result.Report.Work == nil {
		return store.ErrBotInvalid
	}
	message := ComposeEmployeeMessage(ctx, result.Status, result.Report, cause, EmployeeMessageOptions{Work: work})
	result.Report.EmployeeMessage = &message
	return nil
}

func supervisorOutcome(result RunResult, err error) (out RunResult) {
	source := result.Report.EmployeeMessageSourceDigest(result.Status)
	valid := result.Report.ValidateEmployeeMessageIntegrity(result.Status) == nil
	defer func() {
		// Do not repair forged runner envelopes. Commit must reject them, even
		// when an execution error also changes the outcome.
		if out.Report.EmployeeMessage != nil && !valid {
			return
		}
		if out.Report.EmployeeMessage == nil || source != out.Report.EmployeeMessageSourceDigest(out.Status) {
			cause := err
			if cause == nil && out.Failure != nil {
				cause = out.Failure
			}
			message := EmployeeMessageFallback(out.Status, out.Report, cause)
			out.Report.EmployeeMessage = &message
		}
	}()
	failure := result.Failure
	if failure == nil {
		_ = errors.As(err, &failure)
	}
	if err == nil && failure == nil {
		return result
	}
	// Unknown errors are not safe to retry. Preserve evidence/checkpoints/usage,
	// but never persist success after an execution error or uncertain effect.
	result.Status = store.RunFailed
	if failure != nil {
		result.Failure = failure
		if failure.UncertainEffect {
			result.Status = store.RunPartial
		} else if failure.Class == ErrorInterrupted {
			result.Status = store.RunInterrupted
		}
	}
	if strings.TrimSpace(result.Report.Summary) == "" {
		result.Report.Summary = "Run did not complete; execution requires review."
	}
	return result
}
