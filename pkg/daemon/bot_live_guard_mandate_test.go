package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

type liveGuardMandateRuntime struct {
	cleanupMandateRuntime
	checks  int
	revoked bool
}

func (r *liveGuardMandateRuntime) VerifyBotMandate(ctx context.Context, ref execution.BotMandateRef, purpose execution.BotMandatePurpose) (execution.BotMandate, error) {
	r.checks++
	if err := ctx.Err(); err != nil {
		return execution.BotMandate{}, err
	}
	if r.revoked {
		return execution.BotMandate{}, store.ErrBotForbidden
	}
	return r.cleanupMandateRuntime.VerifyBotMandate(ctx, ref, purpose)
}

func liveGuardMandate(t *testing.T) (*bot.MandateExecution, *liveGuardMandateRuntime) {
	t.Helper()
	r := &liveGuardMandateRuntime{cleanupMandateRuntime: cleanupMandateRuntime{ref: execution.BotMandateRef{ID: uuid.New(), BotID: uuid.New(), OwnerID: uuid.NewString(), OrgSlug: "org", TeamSlug: "team", Revision: 1}}}
	auth, err := execution.VerifyBotMandateAuthorization(context.Background(), r, r.ref, execution.BotMandatePurposeTask)
	if err != nil {
		t.Fatal(err)
	}
	r.checks = 0
	return &bot.MandateExecution{Runtime: r, Authorization: auth, Identity: execution.BotRunIdentity{BotID: r.ref.BotID, ActorID: r.ref.OwnerID, OrgSlug: r.ref.OrgSlug, TeamSlug: r.ref.TeamSlug}}, r
}

func liveGuardMandateRequest(t *testing.T, m *bot.MandateExecution) bot.RunRequest {
	t.Helper()
	meter, err := bot.NewRunBudget(store.BudgetSpec{MaxRuntimeSeconds: 60}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return bot.RunRequest{
		Bot:     store.Bot{ID: m.Identity.BotID, OwnerID: uuid.New(), Status: store.BotActive, Version: 1},
		Version: store.BotVersion{Version: 1},
		Run:     store.BotRun{ID: uuid.New(), SessionID: uuid.New(), Status: store.RunRunning, Lease: store.BotLease{Fence: 1, WorkerID: "worker", ExpiresAt: time.Now().Add(time.Minute)}},
		Mandate: m,
		Budget:  &bot.MandateBudget{SharedRunBudget: meter, Mandate: m},
	}
}

func TestBotLiveGuardMandateSingleCheckAndFreshBoundary(t *testing.T) {
	m, rt := liveGuardMandate(t)
	req := liveGuardMandateRequest(t, m)
	guard := botLiveGuard{repo: &workerEventRepo{b: req.Bot, r: req.Run}, request: req}
	for i := 1; i <= 2; i++ {
		if err := guard.check(context.Background()); err != nil || rt.checks != i {
			t.Fatalf("check %d: err=%v authority observations=%d", i, err, rt.checks)
		}
	}
	rt.revoked = true
	if err := guard.check(context.Background()); !errors.Is(err, store.ErrBotForbidden) || rt.checks != 3 {
		t.Fatalf("revoked boundary: err=%v authority observations=%d", err, rt.checks)
	}
}

type liveGuardCustomBudget struct {
	execution.RunBudget
	check func(context.Context) error
}

func (b liveGuardCustomBudget) Check(ctx context.Context) error { return b.check(ctx) }

func TestBotLiveGuardMandateFallback(t *testing.T) {
	for _, kind := range []string{"plain", "custom", "mismatched"} {
		t.Run(kind, func(t *testing.T) {
			m, rt := liveGuardMandate(t)
			req := liveGuardMandateRequest(t, m)
			budget := req.Budget.(*bot.MandateBudget)
			switch kind {
			case "plain":
				req.Budget = budget.SharedRunBudget
			case "custom":
				req.Budget = liveGuardCustomBudget{RunBudget: budget, check: func(ctx context.Context) error {
					rt.revoked = true
					return budget.Check(ctx)
				}}
			case "mismatched":
				other, otherRT := liveGuardMandate(t)
				otherRT.revoked = true
				budget.Mandate = other
			}
			guard := botLiveGuard{repo: &workerEventRepo{b: req.Bot, r: req.Run}, request: req}
			err := guard.check(context.Background())
			if kind == "plain" {
				if err != nil || rt.checks != 1 {
					t.Fatalf("plain budget: %v, observations=%d", err, rt.checks)
				}
			} else if !errors.Is(err, store.ErrBotForbidden) || rt.checks == 0 {
				t.Fatalf("fallback bypassed request mandate or callback revocation: %v, observations=%d", err, rt.checks)
			}
		})
	}
}

func TestBotLiveGuardMandateBudgetFailurePrecedence(t *testing.T) {
	m, rt := liveGuardMandate(t)
	req := liveGuardMandateRequest(t, m)
	cap := int64(1)
	meter, err := bot.NewRunBudget(store.BudgetSpec{MaxRuntimeSeconds: 60, MaxTokens: &cap}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := meter.ReserveModel(context.Background(), execution.BudgetReservation{OutputTokens: 1}); err != nil {
		t.Fatal(err)
	}
	req.Budget = &bot.MandateBudget{SharedRunBudget: meter, Mandate: m}
	guard := botLiveGuard{repo: &workerEventRepo{b: req.Bot, r: req.Run}, request: req}
	if err := guard.check(context.Background()); !errors.Is(err, bot.ErrBudgetExceeded) || rt.checks != 1 {
		t.Fatalf("budget ceiling: %v, observations=%d", err, rt.checks)
	}
	rt.revoked = true
	if err := guard.check(context.Background()); !errors.Is(err, store.ErrBotForbidden) || rt.checks != 2 {
		t.Fatalf("mandate precedence: %v, observations=%d", err, rt.checks)
	}
}
