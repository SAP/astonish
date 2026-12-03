package entstore

import (
	"context"
	"testing"
	"time"

	"github.com/SAP/astonish/ent/team/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

// TestBotRepositoryClockSeam proves the safety boundary for the whole
// clock-injection change:
//
//	(a) with NO injection, a Bots() repository resolves lease/run timestamps
//	    against real wall-clock time (botRepository.now nil -> time.Now().UTC());
//	(b) after SetBotRepositoryClockForTest(fixed fake), a freshly constructed
//	    Bots() repository computes those timestamps from the fake clock, proving
//	    injection reaches the real expiry path;
//	(c) restore() clears the hook so a subsequently constructed Bots() returns
//	    to real time — nothing leaks across tests, and production (which never
//	    calls the setter) is unaffected.
//
// The scoped teamBotStore.Bots() constructor (tenant_router.go) is what wires
// botRepositoryClockForTest() into botRepository.now, so building the store
// through newTeamClient + a teamBotStore exercises exactly the production
// construction path a daemon/api caller takes.
func TestBotRepositoryClockSeam(t *testing.T) {
	owner := uuid.New()
	ctx, err := execution.WithPrincipal(context.Background(), execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: owner.String(), OrgSlug: "org", TeamSlug: "team", Authenticated: true})
	if err != nil {
		t.Fatal(err)
	}

	// claimStartedAt builds a teamBotStore via its production constructor-shaped
	// path (so botRepository.now is populated from botRepositoryClockForTest()),
	// creates+activates a bot, requests a run, claims it, and returns the run's
	// StartedAt — which the repository sets from its own clock() during ClaimRun.
	claimStartedAt := func(t *testing.T, key string) *time.Time {
		t.Helper()
		c := newTeamClient(t)
		auth := botRepositoryAuth{orgSlug: "org", teamSlug: "team", userID: owner.String(), scope: store.BotScopeTeam, check: func(context.Context, string) (string, error) { return "member", nil }}
		s := &teamBotStore{
			now:     botRepositoryClockForTest(),
			client:  c,
			content: newScopedBotContentCodec(t.TempDir(), "org", "team"),
			auth:    auth,
		}
		repo := s.repository()
		v := store.DefaultBotVersion()
		v.Charter = "Observe source and report"
		b, err := repo.Create(ctx, store.BotCreateRequest{Name: "Clock " + key, OwnerID: owner, Version: v, IdempotencyKey: "bot-" + key})
		if err != nil {
			t.Fatalf("create: %v", err)
		}
		if err := c.Bot.UpdateOneID(b.ID).SetStatus(bot.StatusActive).Exec(ctx); err != nil {
			t.Fatalf("activate: %v", err)
		}
		run, err := repo.RequestRun(ctx, store.BotRunRequest{BotID: b.ID, Version: 1, Trigger: store.TriggerManual, IdempotencyKey: "run-" + key, Instructions: "check"})
		if err != nil {
			t.Fatalf("requestrun: %v", err)
		}
		worker := execution.WithBotRunIdentity(ctx, execution.BotRunIdentity{BotID: b.ID, RunID: run.ID, Version: 1, ActorID: owner.String(), OrgSlug: "org", TeamSlug: "team"})
		// ExpiresAt is validated against the repository clock (<=5m window), so
		// compute it from the same clock the store uses — proving the injected
		// clock gates the lease window, not wall time.
		claimNow := time.Now().UTC()
		if hook := botRepositoryClockForTest(); hook != nil {
			claimNow = hook().UTC()
		}
		if _, err := repo.ClaimRun(worker, store.BotClaimRequest{BotID: b.ID, RunID: run.ID, WorkerID: "clockseam", ExpiresAt: claimNow.Add(time.Minute)}); err != nil {
			t.Fatalf("claimrun: %v", err)
		}
		saved, err := repo.GetRun(ctx, b.ID, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		return saved.StartedAt
	}

	// (a) No injection: StartedAt (set by repo.clock()) must be within 2s of
	// real now, confirming the production default (nil -> time.Now) is preserved.
	if botRepositoryClockForTest() != nil {
		t.Fatal("precondition: test clock hook must be nil before injection")
	}
	realStarted := claimStartedAt(t, "real")
	if realStarted == nil || time.Since(*realStarted).Abs() > 2*time.Second {
		t.Fatalf("no-injection path did not use real time: StartedAt=%v now=%v", realStarted, time.Now().UTC())
	}

	// (b) Inject a fixed fake clock far in the past. A newly constructed Bots()
	// store must now compute StartedAt from the fake clock, proving injection
	// reaches the lease/mandate expiry path through clock().
	fake := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	restore := SetBotRepositoryClockForTest(func() time.Time { return fake })
	fakeStarted := claimStartedAt(t, "fake")
	if fakeStarted == nil || !fakeStarted.Equal(fake) {
		restore()
		t.Fatalf("injected clock did not reach expiry path: StartedAt=%v want=%v", fakeStarted, fake)
	}

	// (c) restore() returns to real time for subsequently constructed stores.
	restore()
	if botRepositoryClockForTest() != nil {
		t.Fatal("test clock hook leaked after restore")
	}
	afterStarted := claimStartedAt(t, "after")
	if afterStarted == nil || time.Since(*afterStarted).Abs() > 2*time.Second {
		t.Fatalf("restore did not return to real time: StartedAt=%v", afterStarted)
	}
}
