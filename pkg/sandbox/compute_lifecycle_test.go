package sandbox

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

func computeTokenFixture() ComputeRunToken {
	return ComputeRunToken{Owner: ComputeOwner{Kind: ComputeOwnerChat, OrgID: "org-a", Scope: store.FileResourceUser, OwnerID: "user-a", ResourceID: uuid.NewString()}, Recipe: RecipeDigest(strings.Repeat("a", 64)), Incarnation: ComputeIncarnation(uuid.New()), Epoch: 1, RunID: uuid.New()}
}

func TestComputeRunTokenValidation(t *testing.T) {
	base := computeTokenFixture()
	if err := base.Validate(); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(*ComputeRunToken){
		"kind":         func(v *ComputeRunToken) { v.Owner.Kind = "other" },
		"scope":        func(v *ComputeRunToken) { v.Owner.Scope = "org" },
		"org":          func(v *ComputeRunToken) { v.Owner.OrgID = "../org" },
		"owner":        func(v *ComputeRunToken) { v.Owner.OwnerID = "user/a" },
		"unicode":      func(v *ComputeRunToken) { v.Owner.OwnerID = "üser" },
		"resource":     func(v *ComputeRunToken) { v.Owner.ResourceID = "session" },
		"noncanonical": func(v *ComputeRunToken) { v.Owner.ResourceID = strings.ToUpper("abcdefab-abcd-abcd-abcd-abcdefabcdef") },
		"nil-resource": func(v *ComputeRunToken) { v.Owner.ResourceID = uuid.Nil.String() },
		"recipe-short": func(v *ComputeRunToken) { v.Recipe = "abcd" },
		"recipe-upper": func(v *ComputeRunToken) { v.Recipe = RecipeDigest(strings.Repeat("A", 64)) },
		"recipe-hex":   func(v *ComputeRunToken) { v.Recipe = RecipeDigest(strings.Repeat("g", 64)) },
		"incarnation":  func(v *ComputeRunToken) { v.Incarnation = ComputeIncarnation(uuid.Nil) },
		"epoch":        func(v *ComputeRunToken) { v.Epoch = 0 },
		"run":          func(v *ComputeRunToken) { v.RunID = uuid.Nil },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			v := base
			mutate(&v)
			if v.Validate() == nil {
				t.Fatal("invalid identity accepted")
			}
		})
	}
	for _, mutate := range []func(*ComputeOwner){func(o *ComputeOwner) { o.OrgID = "foreign" }, func(o *ComputeOwner) { o.OwnerID = "foreign" }, func(o *ComputeOwner) { o.Scope = store.FileResourceTeam }, func(o *ComputeOwner) { o.Kind = ComputeOwnerBot }, func(o *ComputeOwner) { o.ResourceID = uuid.NewString() }} {
		foreign := base.Owner
		mutate(&foreign)
		if base.Owner.ValidateOwner(foreign) == nil {
			t.Fatal("foreign owner accepted")
		}
	}
	if base.Owner.ValidateOwner(base.Owner) != nil {
		t.Fatal("exact owner rejected")
	}
}

func releaseProofFixture() store.BotExecutorReleaseProof {
	return store.BotExecutorReleaseProof{Ownership: store.BotExecutorOwnership{BotID: uuid.New(), OrgID: "org-a", Scope: store.BotScopePersonal, OwnerID: "user-a", Backend: "docker", DeploymentLocator: "deployment-a", ResourceName: "container-a", ResourceID: "immutable-id", RecipeDigest: strings.Repeat("a", 64), Incarnation: uuid.New()}, RunID: uuid.New(), RunFence: 1, Epoch: 1, Generation: uuid.New()}
}

func TestBotExecutorReleaseContractFailsClosed(t *testing.T) {
	proof := releaseProofFixture()
	if err := proof.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, ctx := range []context.Context{nil, context.Background(), store.WithBotExecutorReleaseVerifier(context.Background(), nil), store.WithBotExecutorQuiescenceVerifier(context.Background(), func(context.Context, store.BotExecutorIdentity) error { return nil })} {
		if err := store.VerifyBotExecutorRelease(ctx, proof); !errors.Is(err, store.ErrBotForbidden) {
			t.Fatalf("forged proof accepted: %v", err)
		}
	}
	failure := errors.New("containment unknown")
	ctx := store.WithBotExecutorReleaseVerifier(context.Background(), func(_ context.Context, got store.BotExecutorReleaseProof) error {
		if got != proof {
			t.Fatal("proof changed")
		}
		return failure
	})
	if err := store.VerifyBotExecutorRelease(ctx, proof); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	ctx = store.WithBotExecutorReleaseVerifier(context.Background(), func(context.Context, store.BotExecutorReleaseProof) error { return nil })
	if err := store.VerifyBotExecutorRelease(ctx, proof); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.BotExecutorQuiescenceVerifierFromContext(ctx); ok {
		t.Fatal("release grants destruction proof")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if !errors.Is(store.VerifyBotExecutorRelease(canceled, proof), context.Canceled) {
		t.Fatal("canceled release accepted")
	}
	// Compile-time comparability guards for the existing v1 identity contracts.
	_ = map[store.BotExecutorReservation]bool{}
	_ = map[store.BotExecutorIdentity]bool{}
	if store.BotExecutorReleased == store.BotExecutorQuiesced {
		t.Fatal("release aliases destruction")
	}
}

func TestBotExecutorReleaseProofValidation(t *testing.T) {
	base := releaseProofFixture()
	cases := map[string]func(*store.BotExecutorReleaseProof){
		"bot":             func(p *store.BotExecutorReleaseProof) { p.Ownership.BotID = uuid.Nil },
		"org":             func(p *store.BotExecutorReleaseProof) { p.Ownership.OrgID = "../org" },
		"owner":           func(p *store.BotExecutorReleaseProof) { p.Ownership.OwnerID = "" },
		"scope":           func(p *store.BotExecutorReleaseProof) { p.Ownership.Scope = "org" },
		"backend":         func(p *store.BotExecutorReleaseProof) { p.Ownership.Backend = "openshell" },
		"deployment":      func(p *store.BotExecutorReleaseProof) { p.Ownership.DeploymentLocator = "" },
		"name":            func(p *store.BotExecutorReleaseProof) { p.Ownership.ResourceName = "" },
		"immutable":       func(p *store.BotExecutorReleaseProof) { p.Ownership.ResourceID = "" },
		"locator-control": func(p *store.BotExecutorReleaseProof) { p.Ownership.ResourceID = "id\n" },
		"namespace":       func(p *store.BotExecutorReleaseProof) { p.Ownership.Namespace = "namespace" },
		"k8s-namespace":   func(p *store.BotExecutorReleaseProof) { p.Ownership.Backend = "k8s" },
		"recipe":          func(p *store.BotExecutorReleaseProof) { p.Ownership.RecipeDigest = strings.Repeat("A", 64) },
		"incarnation":     func(p *store.BotExecutorReleaseProof) { p.Ownership.Incarnation = uuid.Nil },
		"run":             func(p *store.BotExecutorReleaseProof) { p.RunID = uuid.Nil },
		"fence":           func(p *store.BotExecutorReleaseProof) { p.RunFence = 0 },
		"epoch":           func(p *store.BotExecutorReleaseProof) { p.Epoch = 0 },
		"generation":      func(p *store.BotExecutorReleaseProof) { p.Generation = uuid.Nil },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			p := base
			mutate(&p)
			if p.Validate() == nil {
				t.Fatal("malformed release accepted")
			}
		})
	}
	k8s := base
	k8s.Ownership.Backend = "k8s"
	k8s.Ownership.Namespace = "namespace-a"
	if err := k8s.Validate(); err != nil {
		t.Fatal(err)
	}
}

func lifecycleFixture(t *testing.T) (*ComputeLifecycle, *ComputeLifecycleCallbacks, *time.Time) {
	t.Helper()
	token := computeTokenFixture()
	now := time.Unix(1000, 0)
	hooks := &ComputeLifecycleCallbacks{
		Acquire:            func(context.Context, ComputeRunToken, *ComputeRunToken) error { return nil },
		TerminateAndVerify: func(context.Context, ComputeRunToken) error { return nil },
		Destroy:            func(context.Context, ComputeRunToken) error { return nil },
		Stop:               func(context.Context, ComputeRunToken) error { return nil },
	}
	c, err := NewComputeLifecycle(ComputeLifecycleConfig{Owner: token.Owner, Recipe: token.Recipe, IdleTimeout: time.Minute, CleanupTimeout: time.Second, Now: func() time.Time { return now }, Callbacks: hooks})
	if err != nil {
		t.Fatal(err)
	}
	return c, hooks, &now
}

func TestComputeLifecycleDurableReleaseBeforeWarm(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			c, hooks, _ := lifecycleFixture(t)
			terminated, confirmed, destroyed := false, false, false
			hooks.TerminateAndVerify = func(context.Context, ComputeRunToken) error { terminated = true; return nil }
			hooks.ConfirmRelease = func(_ context.Context, token ComputeRunToken) error {
				if !terminated || c.Snapshot().State != ComputeSealing || c.Snapshot().Token != token {
					t.Error("release proof ran outside sealed exact run")
				}
				confirmed = true
				if fail {
					return errors.New("SQL confirmation rejected")
				}
				return nil
			}
			hooks.Destroy = func(context.Context, ComputeRunToken) error { destroyed = true; return nil }
			lease, err := c.Acquire(context.Background(), c.Snapshot().Token.Owner, c.Snapshot().Token.Recipe)
			if err != nil {
				t.Fatal(err)
			}
			err = c.Release(context.Background(), lease.Token)
			if !confirmed || (err != nil) != fail || destroyed != fail {
				t.Fatalf("confirmation/fallback: confirmed=%v destroyed=%v err=%v", confirmed, destroyed, err)
			}
			if !fail && c.Snapshot().State != ComputeWarmIdle {
				t.Fatal("confirmed resource not warm")
			}
			if fail && c.Snapshot().State == ComputeWarmIdle {
				t.Fatal("unconfirmed resource became warm")
			}
		})
	}
}

func TestComputeLifecycleBusyImmunity(t *testing.T) {
	c, hooks, now := lifecycleFixture(t)
	stops := 0
	hooks.Stop = func(context.Context, ComputeRunToken) error { stops++; return nil }
	lease, err := c.Acquire(context.Background(), c.Snapshot().Token.Owner, c.Snapshot().Token.Recipe)
	if err != nil {
		t.Fatal(err)
	}
	*now = now.Add(time.Hour)
	if err := c.EvictIdle(context.Background(), lease.Token); !errors.Is(err, ErrComputeLifecycleBusy) {
		t.Fatalf("active preparation evicted: %v", err)
	}
	if stops != 0 {
		t.Fatal("stopped active admission")
	}
}

func TestComputeLifecycleIdleResumeAndStaleTimer(t *testing.T) {
	c, hooks, now := lifecycleFixture(t)
	stops := 0
	hooks.Stop = func(context.Context, ComputeRunToken) error { stops++; return nil }
	s := c.Snapshot()
	first, err := c.Acquire(context.Background(), s.Token.Owner, s.Token.Recipe)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Release(context.Background(), first.Token); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(time.Minute)
	second, err := c.Acquire(context.Background(), s.Token.Owner, s.Token.Recipe)
	if err != nil {
		t.Fatal(err)
	}
	if second.Token.Incarnation != first.Token.Incarnation || second.Token.Epoch <= first.Token.Epoch || second.Token.RunID == first.Token.RunID {
		t.Fatal("authority not renewed")
	}
	if err := c.EvictIdle(context.Background(), first.Token); !errors.Is(err, ErrComputeLifecycleStale) {
		t.Fatalf("stale timer accepted: %v", err)
	}
	if err := c.Release(context.Background(), first.Token); !errors.Is(err, ErrComputeLifecycleStale) {
		t.Fatal(err)
	}
	if err := c.Release(context.Background(), second.Token); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(time.Minute)
	if err := c.EvictIdle(context.Background(), second.Token); err != nil {
		t.Fatal(err)
	}
	if stops != 1 || c.Snapshot().State != ComputeStopped {
		t.Fatal("idle resource not stopped")
	}
	third, err := c.Acquire(context.Background(), s.Token.Owner, s.Token.Recipe)
	if err != nil {
		t.Fatal(err)
	}
	if third.Token.Epoch <= second.Token.Epoch {
		t.Fatal("stopped resume reused epoch")
	}
}

func TestComputeLifecycleUnsafeReleaseDestructiveFallback(t *testing.T) {
	for _, missing := range []bool{false, true} {
		t.Run(fmt.Sprint(missing), func(t *testing.T) {
			c, hooks, _ := lifecycleFixture(t)
			failure := errors.New("untrusted containment")
			if missing {
				hooks.TerminateAndVerify = nil
			} else {
				hooks.TerminateAndVerify = func(context.Context, ComputeRunToken) error { return failure }
			}
			var destroyed ComputeRunToken
			hooks.Destroy = func(_ context.Context, token ComputeRunToken) error { destroyed = token; return nil }
			s := c.Snapshot()
			lease, err := c.Acquire(context.Background(), s.Token.Owner, s.Token.Recipe)
			if err != nil {
				t.Fatal(err)
			}
			if err := c.Release(context.Background(), lease.Token); err == nil {
				t.Fatal("unsafe release accepted")
			}
			if destroyed != lease.Token || c.Snapshot().State != ComputeAbsent {
				t.Fatal("unsafe resource retained")
			}
		})
	}
}

func TestComputeLifecycleCancellationJoin(t *testing.T) {
	c, hooks, _ := lifecycleFixture(t)
	s := c.Snapshot()
	lease, err := c.Acquire(context.Background(), s.Token.Owner, s.Token.Recipe)
	if err != nil {
		t.Fatal(err)
	}
	op, finish, err := lease.Scope.BeginOperation(context.Background(), lease.Token)
	if err != nil {
		t.Fatal(err)
	}
	closed := make(chan struct{})
	allowJoin := make(chan struct{})
	destroyed := make(chan struct{}, 1)
	if err := c.RegisterCloseRun(lease.Token, func(context.Context) error { close(closed); <-allowJoin; finish(); return nil }); err != nil {
		t.Fatal(err)
	}
	hooks.Destroy = func(context.Context, ComputeRunToken) error { destroyed <- struct{}{}; return nil }
	result := make(chan error, 1)
	go func() { result <- c.CancelAndJoin(context.Background(), lease.Token) }()
	<-closed
	<-op.Done()
	select {
	case <-result:
		t.Fatal("cleanup did not join")
	default:
	}
	close(allowJoin)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	select {
	case <-destroyed:
	default:
		t.Fatal("canceled resource retained")
	}
	if c.Snapshot().State != ComputeAbsent {
		t.Fatal("cancel failed to fence")
	}
}

func TestComputeLifecycleExactAdmission(t *testing.T) {
	c, hooks, _ := lifecycleFixture(t)
	s := c.Snapshot()
	calls := 0
	hooks.Acquire = func(_ context.Context, got ComputeRunToken, previous *ComputeRunToken) error {
		calls++
		if got.Owner != s.Token.Owner || got.Recipe != s.Token.Recipe || got.Validate() != nil {
			t.Fatal("wrong admission token")
		}
		if calls == 1 && previous != nil {
			t.Fatal("absent had predecessor")
		}
		return nil
	}
	foreign := s.Token.Owner
	foreign.OwnerID = "foreign"
	if _, err := c.Acquire(context.Background(), foreign, s.Token.Recipe); err == nil {
		t.Fatal("foreign owner admitted")
	}
	if _, err := c.Acquire(context.Background(), s.Token.Owner, RecipeDigest(strings.Repeat("b", 64))); err == nil {
		t.Fatal("wrong recipe admitted")
	}
	if calls != 0 {
		t.Fatal("invalid admission touched backend")
	}
	lease, err := c.Acquire(context.Background(), s.Token.Owner, s.Token.Recipe)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Acquire(context.Background(), s.Token.Owner, s.Token.Recipe); !errors.Is(err, ErrComputeLifecycleBusy) {
		t.Fatal(err)
	}
	if err := c.Release(context.Background(), lease.Token); err != nil {
		t.Fatal(err)
	}
	if _, _, err := lease.Scope.BeginOperation(context.Background(), lease.Token); !errors.Is(err, ErrComputeScopeSealed) {
		t.Fatal("released scope reopened", err)
	}
}

func TestComputeLifecycleCloseFailureAndDestroyFailure(t *testing.T) {
	c, hooks, _ := lifecycleFixture(t)
	s := c.Snapshot()
	lease, err := c.Acquire(context.Background(), s.Token.Owner, s.Token.Recipe)
	if err != nil {
		t.Fatal(err)
	}
	closeErr := errors.New("close failed")
	destroyErr := errors.New("teardown unknown")
	if err := c.RegisterCloseRun(lease.Token, func(context.Context) error { return closeErr }); err != nil {
		t.Fatal(err)
	}
	hooks.Destroy = func(context.Context, ComputeRunToken) error { return destroyErr }
	err = c.Release(context.Background(), lease.Token)
	if !errors.Is(err, closeErr) || !errors.Is(err, destroyErr) || c.Snapshot().State != ComputeUncertain {
		t.Fatal("failure not fenced", err)
	}
	if _, err := c.Acquire(context.Background(), s.Token.Owner, s.Token.Recipe); !errors.Is(err, ErrComputeLifecycleBusy) {
		t.Fatal("uncertain successor admitted", err)
	}
}

func TestComputeLifecycleShutdownJoinsOutsideLocks(t *testing.T) {
	c, hooks, _ := lifecycleFixture(t)
	s := c.Snapshot()
	lease, err := c.Acquire(context.Background(), s.Token.Owner, s.Token.Recipe)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	joined := make(chan struct{})
	if err := c.RegisterCloseRun(lease.Token, func(ctx context.Context) error { _ = c.Snapshot(); close(started); <-joined; return nil }); err != nil {
		t.Fatal(err)
	}
	hooks.Destroy = func(context.Context, ComputeRunToken) error { _ = c.Snapshot(); return nil }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.Shutdown(ctx) }()
	<-started
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := c.Acquire(context.Background(), s.Token.Owner, s.Token.Recipe); !errors.Is(err, ErrComputeLifecycleClosed) {
		t.Fatal("shutdown admitted work", err)
	}
	close(joined)
	if err := c.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestComputeLifecycleAcquireFailureExactTeardown(t *testing.T) {
	c, hooks, _ := lifecycleFixture(t)
	s := c.Snapshot()
	failure := errors.New("acquisition uncertain")
	var submitted, destroyed ComputeRunToken
	hooks.Acquire = func(_ context.Context, token ComputeRunToken, _ *ComputeRunToken) error {
		submitted = token
		return failure
	}
	hooks.Destroy = func(_ context.Context, token ComputeRunToken) error { destroyed = token; return nil }
	if _, err := c.Acquire(context.Background(), s.Token.Owner, s.Token.Recipe); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	if submitted != destroyed || c.Snapshot().State != ComputeAbsent {
		t.Fatal("uncertain acquisition not destroyed exactly")
	}
	hooks.Acquire = func(context.Context, ComputeRunToken, *ComputeRunToken) error { return nil }
	lease, err := c.Acquire(context.Background(), s.Token.Owner, s.Token.Recipe)
	if err != nil {
		t.Fatal(err)
	}
	if lease.Token.Epoch <= submitted.Epoch || lease.Token.Incarnation == submitted.Incarnation {
		t.Fatal("destroyed authority revived")
	}
}

func TestComputeLifecycleShutdownWarmPreservesResource(t *testing.T) {
	c, hooks, _ := lifecycleFixture(t)
	s := c.Snapshot()
	lease, err := c.Acquire(context.Background(), s.Token.Owner, s.Token.Recipe)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Release(context.Background(), lease.Token); err != nil {
		t.Fatal(err)
	}
	stopped := false
	hooks.Stop = func(_ context.Context, token ComputeRunToken) error {
		if token != lease.Token {
			t.Fatal("wrong stop token")
		}
		stopped = true
		return nil
	}
	hooks.Destroy = func(context.Context, ComputeRunToken) error { t.Fatal("warm shutdown destroyed bytes"); return nil }
	if err := c.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !stopped || c.Snapshot().State != ComputeStopped {
		t.Fatal("warm shutdown did not stop")
	}
}
