package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/SAP/astonish/pkg/agentteam"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/process"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// Code Cloud process-run recovery.
//
// A run whose driver died (its pod was deleted, crashed or killed) still
// reads as running, but its lease expires. The recovery sweep on every API
// pod (pkg/daemon/code_cloud_recover.go) finds such runs and continues them
// as their owner: it builds a request context limited to the owner
// (CodeProcessRecoveryContext) and calls CodeProcessRecover. That is the one
// place a server acts without a live user request. The principal uses the
// code_process_recovery authentication method, is never accepted on an HTTP
// surface, and only reaches the run's main session and its role sessions:
// CodeProcessRecover re-checks the owner and the session on every pickup,
// and the driver it starts only touches that run.

// CodeRecoveryOwner is the identity a recovered run continues as.
type CodeRecoveryOwner struct {
	UserID, OrgSlug, TeamSlug string
}

// CodeRecoverOutcome is what one recovery attempt did.
type CodeRecoverOutcome string

const (
	CodeRecoverRecovered CodeRecoverOutcome = "recovered"
	CodeRecoverSkipped   CodeRecoverOutcome = "skipped"
	CodeRecoverLeased    CodeRecoverOutcome = "leased"
	CodeRecoverRevoked   CodeRecoverOutcome = "revoked"
	CodeRecoverFailed    CodeRecoverOutcome = "failed"
	// CodeRecoverBusy: this process is already preparing as many recovered
	// containers as it allows; the run is left for the next sweep.
	CodeRecoverBusy CodeRecoverOutcome = "busy"
)

// codeRecoverSessionCheck says whether sessionID is a Code Cloud session
// owned by the request's user (tests swap it).
var codeRecoverSessionCheck = func(r *http.Request, sessionID string) (bool, error) {
	metas, err := listCodeSessionMetas(r)
	if err != nil {
		return false, err
	}
	uid := effectiveUserID(r)
	for _, m := range metas {
		if m.ID == sessionID {
			return m.UserID == "" || m.UserID == uid, nil
		}
	}
	return false, nil
}

// codeRecoverDrive starts the driver of a recovered run (tests swap it).
var codeRecoverDrive = codeDriveProcess

// codeRecoverContainer brings the session's container back and restarts
// its services (tests swap it).
var codeRecoverContainer = func(r *http.Request, sessionID string) error {
	pool, err := codeSandboxPoolCtx(r.Context())
	if err != nil {
		return err
	}
	codeBindScope(r, pool, sessionID)
	backend := pool.GetBackend()
	ctx, cancel := context.WithTimeout(r.Context(), codeProvisionTimeout)
	defer cancel()
	if state, err := backend.SessionState(ctx, sessionID); err != nil || state != sandbox.SessionStateRunning {
		if err := codeProvision(ctx, r, pool, sessionID); err != nil {
			return fmt.Errorf("start the session container: %w", err)
		}
		codeDockerUp(ctx, pool, sessionID)
	}
	// Services (dev servers) died with the container or the pod's exec
	// streams; restart those that were running.
	if err := codeResumeTargets(ctx, backend, sessionID, codeSessionToken(r, sessionID)); err != nil {
		slog.Info("code process recover: resume targets", "session", sessionID, "error", err)
	}
	return nil
}

// CodeProcessRecoverCandidate reports whether a run needs recovery: a v2
// run that is running (or has a delivery requested while open) and whose
// lease is not live. Its owner comes from the run, else from the binding
// and the team being scanned.
func CodeProcessRecoverCandidate(rec *store.CodeProcessRecord, b *store.CodeSessionBinding, org, team string, now time.Time) (CodeRecoveryOwner, bool) {
	run, err := codeDecodeRun(rec)
	if err != nil || run == nil {
		return CodeRecoveryOwner{}, false
	}
	if !codeRecoverable(run) || codeLeaseLive(rec, now) {
		return CodeRecoveryOwner{}, false
	}
	o := CodeRecoveryOwner{OrgSlug: org, TeamSlug: team}
	if b != nil {
		o.UserID = b.UserID
	}
	if run.Owner != nil && run.Owner.UserID != "" {
		o.UserID = run.Owner.UserID
		if run.Owner.OrgSlug != "" {
			o.OrgSlug = run.Owner.OrgSlug
		}
		if run.Owner.TeamSlug != "" {
			o.TeamSlug = run.Owner.TeamSlug
		}
	}
	return o, o.UserID != ""
}

// codeRecoverable: only a running run (including one with a delivery
// requested) is taken over; paused, waiting and closed runs never are.
func codeRecoverable(run *process.Run) bool { return agentteam.Recoverable(run) }

// CodeProcessRecoveryContext adds the owner-scoped identity a recovered run
// continues as. It carries no roles and the code_process_recovery method.
func CodeProcessRecoveryContext(base context.Context, o CodeRecoveryOwner) (context.Context, error) {
	if o.UserID == "" || o.OrgSlug == "" || o.TeamSlug == "" {
		return nil, errors.New("recovery owner is incomplete")
	}
	ctx := store.WithTenantContext(base, &store.TenantContext{OrgSlug: o.OrgSlug, TeamSlug: o.TeamSlug, UserID: o.UserID})
	ctx = WithPlatformUser(ctx, &PlatformUser{ID: o.UserID, OrgSlug: o.OrgSlug, TeamSlug: o.TeamSlug, Role: "member"})
	return execution.WithPrincipal(ctx, execution.Principal{
		Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodCodeRecovery,
		Surface: execution.SurfaceStudio, Subject: o.UserID, Issuer: "astonish",
		OrgSlug: o.OrgSlug, TeamSlug: o.TeamSlug, Authenticated: true,
	})
}

// CodeProcessMarkInterrupted stops a running run that cannot be recovered
// by the server, with a reason the user sees; Continue resumes it with the
// user's own request. Callers that are not the run's driver must hold the
// lease (see CodeProcessRefuseRecovery).
func CodeProcessMarkInterrupted(ctx context.Context, ps store.CodeProjectStore, sessionID, reason string) error {
	if ps == nil {
		return nil
	}
	return agentteam.MarkInterrupted(ctx, codeRunStore{ps: ps}, sessionID, reason)
}

// CodeProcessRefuseRecovery interrupts a run the server must not continue,
// under the run's lease, so it never races a pod that has just taken the run
// over. It returns CodeRecoverLeased when another driver holds the lease.
func CodeProcessRefuseRecovery(ctx context.Context, ps store.CodeProjectStore, sessionID, reason string) CodeRecoverOutcome {
	if ps == nil {
		return CodeRecoverSkipped
	}
	return CodeRecoverOutcome(agentteam.RefuseRecovery(ctx, codeRunStore{ps: ps}, sessionID, codeProcessOwner, codeProcessLeaseTTL, reason))
}

// codeHoldLease renews this process's lease on a run (container preparation
// can outlast the lease TTL) until stop is called, the context ends or
// server shutdown begins. The returned context is cancelled as soon as the
// lease is lost. stop is idempotent and must always be called.
func codeHoldLease(ctx context.Context, ps store.CodeProjectStore, sessionID string) (lost context.Context, stop func()) {
	// Read the process-wide settings once, here, not in the goroutine.
	return agentteam.HoldLease(ctx, codeRunStore{ps: ps}, sessionID, codeProcessOwner, codeProcessLeaseTTL, codeProcessLeaseRenew, codeShutdownCtx)
}

// codeRecoverSlots bounds how many recoveries prepare containers at once in
// this process. The sweep only takes a run's lease when a slot is free, so a
// pod never grabs more runs than it can bring back; the rest stay for the
// next sweep (on this pod or another). Tests swap it.
var codeRecoverSlots = make(chan struct{}, 4)

// CodeProcessRecover continues the session's run as its owner after its
// driver died. r must carry the owner-scoped recovery context (or a live
// user request of the owner). Authorization and the lease are settled
// synchronously; bringing the container back and starting the driver run in
// the background, so one slow container never holds up the sweep.
func CodeProcessRecover(r *http.Request, sessionID string) CodeRecoverOutcome {
	ps := codeProjectStore(r)
	if ps == nil || codeShuttingDown() {
		return CodeRecoverSkipped
	}
	ctx := r.Context()
	rec, err := ps.GetProcess(ctx, sessionID)
	if err != nil || rec == nil {
		return CodeRecoverSkipped
	}
	b, _ := ps.GetBinding(ctx, sessionID)
	if b == nil || b.Role == store.CodeSessionAgent {
		return CodeRecoverSkipped
	}
	tc := store.TenantContextFrom(ctx)
	org, team := "", ""
	if tc != nil {
		org, team = tc.OrgSlug, tc.TeamSlug
	}
	owner, ok := CodeProcessRecoverCandidate(rec, b, org, team, time.Now())
	if !ok {
		return CodeRecoverSkipped
	}
	refuse := func(why string) CodeRecoverOutcome {
		return CodeProcessRefuseRecovery(ctx, ps, sessionID, "recovery refused: "+why)
	}
	if owner.UserID != effectiveUserID(r) {
		return refuse("the run belongs to another user")
	}
	if tc != nil && (owner.OrgSlug != tc.OrgSlug || owner.TeamSlug != tc.TeamSlug) {
		return refuse("the run belongs to another team")
	}
	if okSession, err := codeRecoverSessionCheck(r, sessionID); err != nil {
		slog.Warn("code process recover: session check", "session", sessionID, "error", err)
		return CodeRecoverFailed
	} else if !okSession {
		return refuse("the session no longer exists or is not the owner's")
	}
	slots := codeRecoverSlots
	select {
	case slots <- struct{}{}:
	default:
		return CodeRecoverBusy // the next sweep takes it (here or on another pod)
	}
	freeSlot := func() { <-slots }
	if err := ps.AcquireProcessLease(ctx, sessionID, codeProcessOwner, time.Now().Add(codeProcessLeaseTTL)); err != nil {
		freeSlot()
		if errors.Is(err, store.ErrCodeProcessLeased) {
			return CodeRecoverLeased
		}
		return CodeRecoverFailed
	}
	tcx := newCodeTurnContext(r)
	bg := context.WithoutCancel(ctx)
	prepare, drive := codeRecoverContainer, codeRecoverDrive
	go func() {
		lost, stopHold := codeHoldLease(bg, ps, sessionID)
		slotHeld := true
		releaseSlot := func() {
			if slotHeld {
				slotHeld = false
				freeSlot()
			}
		}
		defer func() {
			stopHold()
			releaseSlot()
			if p := recover(); p != nil {
				slog.Error("code process recover: panic", "session", sessionID, "panic", fmt.Sprint(p))
				_ = CodeProcessMarkInterrupted(bg, ps, sessionID, "recovery failed: internal error")
				_ = ps.ReleaseProcessLease(bg, sessionID, codeProcessOwner)
			}
		}()
		err := prepare(tcx.request(http.MethodGet, "/internal/code/process/recover"), sessionID)
		stopHold()
		releaseSlot()
		// The run may have been taken over while the container came back
		// (renewals failed for a whole TTL). Recover must then not touch
		// it: it would revert the other pod's running turns.
		if lost.Err() != nil {
			slog.Warn("code process recover: lease lost during preparation; leaving the run to its new driver", "session", sessionID)
			return
		}
		if aerr := ps.AcquireProcessLease(bg, sessionID, codeProcessOwner, time.Now().Add(codeProcessLeaseTTL)); aerr != nil {
			slog.Warn("code process recover: lease lost before recover", "session", sessionID, "error", aerr)
			return
		}
		if err != nil {
			slog.Warn("code process recover: container", "session", sessionID, "error", err)
			_ = CodeProcessMarkInterrupted(bg, ps, sessionID, "recovery failed: "+err.Error())
			_ = ps.ReleaseProcessLease(bg, sessionID, codeProcessOwner)
			return
		}
		report, err := agentteam.ApplyRecover(bg, codeRunStore{ps: ps}, sessionID)
		if err != nil {
			slog.Warn("code process recover: applying recovery failed", "session", sessionID, "error", err)
			_ = ps.ReleaseProcessLease(bg, sessionID, codeProcessOwner)
			return
		}
		slog.Info("code process recover: continuing run", "session", sessionID, "owner", owner.UserID,
			"applied", report.Applied, "restarted", report.Restarted, "failed", report.Failed,
			"interrupted", report.Interrupted, "orchRepeated", report.OrchRepeated)
		drive(tcx, sessionID)
	}()
	return CodeRecoverRecovered
}
