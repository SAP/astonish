package daemon

import (
	"context"
	"errors"
	"time"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// botSessionDestructionVerifier must inspect physical execution, not the session
// registry: DestroySession may only have requested asynchronous deletion.
type botSessionDestructionVerifier interface {
	VerifySessionDestroyed(context.Context, string) error
}

// confirmCancelledRun settles an interrupted or terminal attempt after Execute
// joins, or after restart when its former lease was revoked/expired. Immutable
// executor revocation requires durable SQL exclusion first; cancellation, lease
// expiry, and missing aliases never substitute for physical quiescence proof.
func (w *BotWorker) confirmCancelledRun(ctx context.Context, repo store.BotStore, id store.BotID, rid store.RunID) error {
	c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	run, err := repo.GetRun(c, id, rid)
	if err != nil {
		return err
	}
	// ConfirmCleanup rechecks the exact active-run/fence binding before and
	// after verification. Never adopt a still-leased foreign worker.
	// Waiting approvals and suspended progress are joined invocation boundaries,
	// not permission to keep the old physical writer alive for the next fence.
	// Only saved checkpoints with a released lease qualify as safe handoffs.
	handoff := run.Lease.ExpiresAt.IsZero() && (run.Status == store.RunWaitingApproval || run.Status == store.RunQueued) && (len(run.Checkpoint) > 0 || run.Progress != nil)
	if (run.Status != store.RunInterrupted && !run.Status.Terminal() && !handoff) || (run.Lease.WorkerID != w.config.WorkerID && !run.Lease.ExpiresAt.IsZero() && time.Now().Before(run.Lease.ExpiresAt)) {
		return nil
	}
	if run.Status.Terminal() && run.Lease.Fence == 0 {
		return nil // cancelled/skipped before claim: no leased executor existed
	}
	if run.BotID != id || run.ID != rid || run.SessionID == (store.RunID{}) || run.Lease.Fence < 1 {
		return store.ErrBotConflict
	}
	verify, _ := w.config.Sandbox.(botSessionDestructionVerifier)
	cleanup, ok := repo.(store.BotCleanupStore)
	if !ok {
		return store.ErrBotUnsupported
	}
	b, err := repo.Get(c, id)
	if err != nil {
		return err
	}
	p, ok := execution.PrincipalFromContext(c)
	if !ok || p.Validate() != nil || p.Kind != execution.PrincipalKindUser || p.Subject != b.OwnerID.String() {
		return store.ErrBotForbidden
	}
	internal, err := execution.WithPrincipal(c, execution.Principal{Kind: execution.PrincipalKindService, Authentication: execution.AuthMethodLocalOS, Surface: execution.SurfaceCode, ClientID: w.config.WorkerID, OrgSlug: p.OrgSlug, TeamSlug: p.TeamSlug, Scopes: []string{store.BotCleanupScope}, Authenticated: true})
	if err != nil {
		return err
	}
	verifyPhysical := func(c context.Context) error {
		if verify == nil {
			return store.ErrBotUnsupported
		}
		return verify.VerifySessionDestroyed(c, run.SessionID.String())
	}
	if _, physical := w.config.Sandbox.(sandbox.BotRunExecutorBackend); physical {
		if _, durable := repo.(store.BotRunExecutorStore); !durable {
			return store.ErrBotUnsupported // never downgrade immutable compute to alias proof
		}
	}
	if executors, ok := repo.(store.BotRunExecutorStore); ok {
		control, lookupErr := executors.GetBotRunExecutor(c, id, rid, run.Lease.Fence)
		if lookupErr == nil {
			physical, supported := w.config.Sandbox.(sandbox.BotRunExecutorBackend)
			if control == nil || control.State == store.BotExecutorRestoredHeld {
				return store.ErrBotUnsupported
			}
			control, err = executors.BeginBotRunExecutorRevocation(internal, id, rid, run.Lease.Fence)
			if err != nil {
				return err
			}
			if control.State == store.BotExecutorWithdrawn {
				if discard, ok := w.config.Pool.(sandbox.BotRunExecutorDiscarder); ok {
					if err = discard.DiscardBotRunExecutor(control.Reservation); err != nil {
						return err
					}
				}
				if run.Status.Terminal() || handoff {
					return nil
				}
				// Durable withdrawal excludes all physical submission. This proves
				// only the exact logical teardown, not physical object absence.
				verifyPhysical = func(context.Context) error { return nil }
			} else {
				if !supported || control.Identity == nil {
					return store.ErrBotUnsupported // submission uncertainty cannot synthesize physical proof
				}
				identity := *control.Identity
				if pool, ok := w.config.Pool.(sandbox.BotRunExecutorPool); ok {
					err = pool.ReleaseBotRunExecutor(identity)
				} else {
					err = physical.RevokeBotRunExecutor(c, identity)
				}
				if err != nil {
					return err
				}
				internal = store.WithBotExecutorQuiescenceVerifier(internal, physical.VerifyBotRunExecutor)
				if err = executors.ConfirmBotRunExecutorQuiesced(internal, identity); err != nil {
					return err
				}
				if run.Status.Terminal() || handoff {
					// FinishRun durably cleared the active lease and advanced the root
					// fence. Quiescing controls releases admission without rewriting
					// the historical outcome or granting alias-based authority.
					return nil
				}
				verifyPhysical = func(c context.Context) error { return physical.VerifyBotRunExecutor(c, identity) }
			}
		} else if !errors.Is(lookupErr, store.ErrBotNotFound) {
			return lookupErr
		} else if handoff && b.Home.ID == (store.BotID{}) && run.Status == store.RunWaitingApproval && len(run.Checkpoint) > 0 && run.TitleConfirmation != nil && run.TitleConfirmation.State == store.BotTitleConfirmationWaiting && run.TitleConfirmation.BotID == id && run.TitleConfirmation.RunID == rid {
			// The title-question runtime never provisions compute. Only its exact
			// released checkpoint with no Home and no executor control is exempt.
			return nil
		} else {
			if _, supported := w.config.Sandbox.(sandbox.BotRunExecutorBackend); supported {
				return store.ErrBotUnsupported // immutable-capable backend cannot accept alias proof
			}
			// Missing executor control does not prove no compute. A non-executor
			// backend may proceed only to the exact generic cleanup receipt path below,
			// which rechecks typed control and physical proof under the root fence.
			if run.Status != store.RunInterrupted && !run.Status.Terminal() {
				return store.ErrBotConflict
			}
		}
	}
	if handoff {
		return store.ErrBotUnsupported // safe continuation never accepts legacy alias proof
	}
	if run.Status.Terminal() {
		return nil // legacy terminal history has no immutable deletion authority
	}
	q := store.BotCleanupRequest{Kind: store.BotCleanupRunTeardown, BotID: id, RunID: rid, RunFence: run.Lease.Fence, Fence: run.Lease.Fence + 1, ExpectedRevision: b.Revision, Home: b.Home}
	internal = store.WithBotCleanupVerifier(internal, func(c context.Context, got store.BotCleanupRequest) error {
		if got != q {
			return store.ErrBotForbidden
		}
		return verifyPhysical(c)
	})
	err = cleanup.ConfirmCleanup(internal, q)
	if !errors.Is(err, store.ErrBotConflict) {
		return err
	}
	// A stale root cannot be rewritten. Persist only exact physical session proof.
	confirmation, ok := repo.(store.BotRunTeardownConfirmationStore)
	if !ok {
		return store.ErrBotUnsupported
	}
	proof := store.BotRunTeardownConfirmation{BotID: id, RunID: rid, SessionID: run.SessionID, RunFence: run.Lease.Fence}
	internal = store.WithBotRunTeardownVerifier(internal, func(c context.Context, got store.BotRunTeardownConfirmation) error {
		if got != proof {
			return store.ErrBotForbidden
		}
		return verifyPhysical(c)
	})
	return confirmation.ConfirmBotRunTeardown(internal, proof)
}
