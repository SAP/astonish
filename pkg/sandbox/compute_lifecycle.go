package sandbox

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

// Compute ownership describes identity only, never authorization. Admission must
// separately resolve current tenant membership and acquire a fresh run fence.
type ComputeOwnerKind string

const (
	ComputeOwnerChat ComputeOwnerKind = "chat"
	ComputeOwnerBot  ComputeOwnerKind = "bot"
)

type ComputeOwner struct {
	Kind       ComputeOwnerKind
	OrgID      string
	Scope      store.FileResourceScope
	OwnerID    string
	ResourceID string
}

func (o ComputeOwner) Validate() error {
	if o.Kind != ComputeOwnerChat && o.Kind != ComputeOwnerBot {
		return errors.New("sandbox: invalid compute owner kind")
	}
	if o.Scope != store.FileResourceUser && o.Scope != store.FileResourceTeam {
		return errors.New("sandbox: invalid compute owner scope")
	}
	if !store.ValidFileStorageIdentity(o.OrgID) || !store.ValidFileStorageIdentity(o.OwnerID) || !store.CanonicalFileStorageUUID(o.ResourceID) {
		return errors.New("sandbox: invalid compute owner identity")
	}
	return nil
}

func (o ComputeOwner) ValidateOwner(expected ComputeOwner) error {
	if err := o.Validate(); err != nil {
		return err
	}
	if err := expected.Validate(); err != nil {
		return err
	}
	if o != expected {
		return errors.New("sandbox: compute owner mismatch")
	}
	return nil
}

// RecipeDigest is the lowercase SHA-256 of a canonical, fully resolved recipe.
// Validation does not compute that recipe or establish compatibility.
type RecipeDigest string

func (d RecipeDigest) Validate() error {
	b, err := hex.DecodeString(string(d))
	if err != nil || len(b) != 32 || hex.EncodeToString(b) != string(d) {
		return errors.New("sandbox: invalid compute recipe digest")
	}
	return nil
}

type ComputeIncarnation uuid.UUID
type ComputeRunEpoch uint64

func (i ComputeIncarnation) Validate() error {
	if uuid.UUID(i) == uuid.Nil {
		return errors.New("sandbox: missing compute incarnation")
	}
	return nil
}
func (e ComputeRunEpoch) Validate() error {
	if e == 0 {
		return errors.New("sandbox: missing compute run epoch")
	}
	return nil
}

// ComputeRunToken is comparable so stale callbacks can be checked against the
// entire admitted owner, recipe, physical incarnation and run epoch. It is not a
// bearer credential. Backend immutable-object locators remain backend-owned.
type ComputeRunToken struct {
	Owner       ComputeOwner
	Recipe      RecipeDigest
	Incarnation ComputeIncarnation
	Epoch       ComputeRunEpoch
	RunID       uuid.UUID
}

func (t ComputeRunToken) Validate() error {
	if err := t.Owner.Validate(); err != nil {
		return err
	}
	if err := t.Recipe.Validate(); err != nil {
		return err
	}
	if err := t.Incarnation.Validate(); err != nil {
		return err
	}
	if err := t.Epoch.Validate(); err != nil {
		return err
	}
	if t.RunID == uuid.Nil {
		return errors.New("sandbox: missing compute run identity")
	}
	return nil
}

// ComputeState describes admission, never a kernel containment attestation.
type ComputeState uint8

const (
	ComputeAbsent ComputeState = iota
	ComputeAcquiring
	ComputeActive
	ComputeSealing
	ComputeWarmIdle
	ComputeEvicting
	ComputeStopped
	ComputeUncertain
)

var (
	ErrComputeLifecycleBusy          = errors.New("sandbox: compute lifecycle busy")
	ErrComputeLifecycleStale         = errors.New("sandbox: stale compute lifecycle token")
	ErrComputeLifecycleClosed        = errors.New("sandbox: compute lifecycle shut down")
	ErrComputeContainmentUnsupported = errors.New("sandbox: trusted compute release verification unavailable")
	// ErrPriorSessionContainerRunning means a prior daemon's container for the
	// session is still running and cannot be safely adopted or stopped.
	ErrPriorSessionContainerRunning = errors.New("sandbox: prior session container is still running")
)

// ComputeLifecycleCallbacks are trusted backend seams, not generic Backend
// methods. They must implement immutable-object AND current-epoch CAS. Acquire
// must verify the exact owner/recipe/incarnation, install token as current
// authority before dispatch, and reject incompatible retained compute. previous
// is nil for absent compute; otherwise it identifies the retained predecessor.
// TerminateAndVerify must fence launch, join ALL descendants under enforced
// containment, revoke credentials/network grants and attest empty scope. Host
// counters, process lists and legacy func() cleanup are not such proof.
// Destroy tears down only token's exact incarnation/epoch. Stop persists the
// retained overlay and stops only that warm token, preserving shared file bytes.
// Callbacks must honor context, join their workers before returning, and must
// not invoke a blocking lifecycle cleanup method from within themselves.
// Configure once before using the controller; do not mutate concurrently.
type ComputeLifecycleCallbacks struct {
	Acquire func(context.Context, ComputeRunToken, *ComputeRunToken) error
	// AcquireAuthority replaces provisional authority with a durable admission token.
	AcquireAuthority   func(context.Context, ComputeRunToken, *ComputeRunToken) (ComputeRunToken, error)
	ConfirmRelease     func(context.Context, ComputeRunToken) error
	TerminateAndVerify func(context.Context, ComputeRunToken) error
	Destroy            func(context.Context, ComputeRunToken) error
	Stop               func(context.Context, ComputeRunToken) error
}

type ComputeLifecycleConfig struct {
	Owner          ComputeOwner
	Recipe         RecipeDigest
	IdleTimeout    time.Duration
	CleanupTimeout time.Duration
	Now            func() time.Time
	Callbacks      *ComputeLifecycleCallbacks
}

type ComputeLease struct {
	Token ComputeRunToken
	Scope ComputeRunScope
}

type ComputeLifecycleSnapshot struct {
	State     ComputeState
	Token     ComputeRunToken
	IdleSince time.Time
}

// ComputeLifecycle is one daemon-owned owner/recipe slot. Acquire immediately
// marks preparation/model waiting busy; no tool launch is needed. File access
// must not call Acquire or refresh idle time. Epochs are monotonic for this
// controller's lifetime; restart must reconcile/fence any old physical authority
// before constructing a new controller. No backend callback executes under mu.
type ComputeLifecycle struct {
	mu        sync.Mutex
	cfg       ComputeLifecycleConfig
	state     ComputeState
	token     ComputeRunToken
	epoch     ComputeRunEpoch
	scope     ComputeRunScope
	closers   []func(context.Context) error
	idleSince time.Time
	closed    bool
	done      chan struct{}
	opCancel  context.CancelFunc
	result    error
	// replaceMu serializes replacements; concurrent callers observing the same
	// lost token converge on the single fresh incarnation.
	replaceMu sync.Mutex
}

func NewComputeLifecycle(cfg ComputeLifecycleConfig) (*ComputeLifecycle, error) {
	if err := cfg.Owner.Validate(); err != nil {
		return nil, err
	}
	if err := cfg.Recipe.Validate(); err != nil {
		return nil, err
	}
	if cfg.IdleTimeout <= 0 || cfg.CleanupTimeout <= 0 {
		return nil, errors.New("sandbox: positive compute idle and cleanup timeouts required")
	}
	if cfg.Callbacks == nil || (cfg.Callbacks.Acquire == nil && cfg.Callbacks.AcquireAuthority == nil) || cfg.Callbacks.Destroy == nil {
		return nil, errors.New("sandbox: compute acquire and exact destroy callbacks required")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &ComputeLifecycle{cfg: cfg, state: ComputeAbsent, token: ComputeRunToken{Owner: cfg.Owner, Recipe: cfg.Recipe}}, nil
}

func (c *ComputeLifecycle) Snapshot() ComputeLifecycleSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	return ComputeLifecycleSnapshot{State: c.state, Token: c.token, IdleSince: c.idleSince}
}

func (c *ComputeLifecycle) Acquire(ctx context.Context, owner ComputeOwner, recipe RecipeDigest) (ComputeLease, error) {
	if ctx == nil {
		return ComputeLease{}, errors.New("sandbox: nil compute acquisition context")
	}
	if err := owner.ValidateOwner(c.cfg.Owner); err != nil {
		return ComputeLease{}, err
	}
	if recipe != c.cfg.Recipe {
		return ComputeLease{}, errors.New("sandbox: compute recipe mismatch")
	}
	if err := ctx.Err(); err != nil {
		return ComputeLease{}, err
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ComputeLease{}, ErrComputeLifecycleClosed
	}
	if c.done != nil || (c.state != ComputeAbsent && c.state != ComputeWarmIdle && c.state != ComputeStopped) {
		c.mu.Unlock()
		return ComputeLease{}, ErrComputeLifecycleBusy
	}
	if c.epoch == ^ComputeRunEpoch(0) {
		c.mu.Unlock()
		return ComputeLease{}, errors.New("sandbox: compute epoch exhausted")
	}
	var previous *ComputeRunToken
	incarnation := ComputeIncarnation(uuid.New())
	if c.state != ComputeAbsent {
		old := c.token
		previous = &old
		incarnation = old.Incarnation
	}
	c.epoch++
	token := ComputeRunToken{Owner: owner, Recipe: recipe, Incarnation: incarnation, Epoch: c.epoch, RunID: uuid.New()}
	c.token = token
	c.state = ComputeAcquiring
	c.idleSince = time.Time{}
	c.done = make(chan struct{})
	done := c.done
	opCtx, cancel := context.WithCancel(ctx)
	c.opCancel = cancel
	c.mu.Unlock()
	var err error
	if c.cfg.Callbacks.AcquireAuthority != nil {
		token, err = c.cfg.Callbacks.AcquireAuthority(opCtx, token, previous)
		if err == nil {
			err = token.Validate()
		}
		if err == nil && (token.Owner != owner || token.Recipe != recipe) {
			err = ErrComputeLifecycleStale
		}
		c.mu.Lock()
		c.token = token
		if token.Epoch > c.epoch {
			c.epoch = token.Epoch
		}
		c.mu.Unlock()
	} else {
		err = c.cfg.Callbacks.Acquire(opCtx, token, previous)
	}
	if err == nil {
		err = opCtx.Err()
	}
	c.mu.Lock()
	if c.closed && err == nil {
		err = ErrComputeLifecycleClosed
	}
	if err == nil {
		c.scope, err = NewComputeRunScope(context.Background(), token)
		if err == nil {
			c.state = ComputeActive
			c.closers = nil
		}
	}
	if err != nil {
		c.state = ComputeUncertain
	}
	c.mu.Unlock()
	if err != nil {
		err = errors.Join(err, c.destroy(token))
	}
	cancel()
	c.mu.Lock()
	c.result = err
	c.opCancel = nil
	close(done)
	c.done = nil
	scope := c.scope
	c.mu.Unlock()
	if err != nil {
		return ComputeLease{}, err
	}
	return ComputeLease{Token: token, Scope: scope}, nil
}

// RegisterCloseRun registers a joining, error-returning transport/worker cleanup
// before sealing. Streams must also remain counted in lease.Scope until joined.
func (c *ComputeLifecycle) RegisterCloseRun(token ComputeRunToken, closeRun func(context.Context) error) error {
	if closeRun == nil {
		return errors.New("sandbox: nil compute CloseRun")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if token != c.token {
		return ErrComputeLifecycleStale
	}
	if c.state != ComputeActive || c.done != nil {
		return ErrComputeLifecycleBusy
	}
	c.closers = append(c.closers, closeRun)
	return nil
}

func (c *ComputeLifecycle) Release(ctx context.Context, token ComputeRunToken) error {
	return c.cleanup(ctx, token, true)
}

// CancelAndJoin never authorizes warm handoff, even when host joins succeed.
func (c *ComputeLifecycle) CancelAndJoin(ctx context.Context, token ComputeRunToken) error {
	return c.cleanup(ctx, token, false)
}

func waitCompute(ctx context.Context, done <-chan struct{}) error {
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *ComputeLifecycle) cleanup(ctx context.Context, token ComputeRunToken, warm bool) error {
	if ctx == nil {
		return errors.New("sandbox: nil compute cleanup context")
	}
	c.mu.Lock()
	if token != c.token {
		c.mu.Unlock()
		return ErrComputeLifecycleStale
	}
	if c.state == ComputeSealing {
		done := c.done
		// Cancellation of an in-progress clean release must veto warm reuse.
		if !warm && c.opCancel != nil {
			c.opCancel()
		}
		c.mu.Unlock()
		if err := waitCompute(ctx, done); err != nil {
			return err
		}
		c.mu.Lock()
		err := c.result
		c.mu.Unlock()
		return err
	}
	if c.state != ComputeActive || c.done != nil {
		c.mu.Unlock()
		return ErrComputeLifecycleBusy
	}
	c.state = ComputeSealing
	scope := c.scope
	closers := append([]func(context.Context) error(nil), c.closers...)
	sealErr := scope.Seal(token)
	c.done = make(chan struct{})
	done := c.done
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.cfg.CleanupTimeout)
	c.opCancel = cancel
	stop := context.AfterFunc(ctx, cancel)
	c.mu.Unlock()
	go func() {
		defer cancel()
		defer stop()
		// Run closes concurrently with CancelAndJoin: closing a stream may be what
		// permits its operation completion to join. Every callback is joined.
		joined := make(chan error, 1)
		go func() {
			results := make(chan error, len(closers)+1)
			go func() { results <- scope.CancelAndJoin(cleanupCtx, token) }()
			for _, closeRun := range closers {
				go func() { results <- closeRun(cleanupCtx) }()
			}
			var err error
			for range len(closers) + 1 {
				err = errors.Join(err, <-results)
			}
			joined <- err
		}()
		err := sealErr
		allJoined := false
		select {
		case joinErr := <-joined:
			err = errors.Join(err, joinErr)
			allJoined = true
		case <-cleanupCtx.Done():
			err = errors.Join(err, cleanupCtx.Err())
		}
		if err == nil && warm {
			if c.cfg.Callbacks.TerminateAndVerify == nil {
				err = ErrComputeContainmentUnsupported
			} else {
				err = c.cfg.Callbacks.TerminateAndVerify(cleanupCtx, token)
			}
		}
		if err == nil && warm && c.cfg.Callbacks.ConfirmRelease != nil {
			err = c.cfg.Callbacks.ConfirmRelease(cleanupCtx, token)
		}
		if err == nil {
			err = cleanupCtx.Err()
		}
		c.mu.Lock()
		if c.closed && warm {
			err = errors.Join(err, ErrComputeLifecycleClosed)
		}
		// Check cancellation under the same mutex used by concurrent CancelAndJoin.
		if cleanupCtx.Err() != nil {
			err = errors.Join(err, cleanupCtx.Err())
		}
		retain := warm && err == nil
		if retain {
			c.state = ComputeWarmIdle
			c.idleSince = c.cfg.Now()
		} else {
			c.state = ComputeUncertain
		}
		c.mu.Unlock()
		if !retain {
			destroyErr := c.destroy(token)
			err = errors.Join(err, destroyErr)
			// A timed-out host join cannot admit a successor even if compute was
			// killed. Keep cleanup in flight until callbacks really return; callers
			// still have their own bounded wait. Then retry the sealed scope join.
			if !allJoined {
				c.mu.Lock()
				c.state = ComputeUncertain
				c.mu.Unlock()
				err = errors.Join(err, <-joined)
				joinCtx, joinCancel := context.WithTimeout(context.Background(), c.cfg.CleanupTimeout)
				joinErr := scope.CancelAndJoin(joinCtx, token)
				joinCancel()
				err = errors.Join(err, joinErr)
				if destroyErr == nil && joinErr == nil {
					c.mu.Lock()
					c.state = ComputeAbsent
					c.mu.Unlock()
				}
			}
		}
		c.mu.Lock()
		c.result = err
		c.opCancel = nil
		close(done)
		c.done = nil
		c.mu.Unlock()
	}()
	if err := waitCompute(ctx, done); err != nil {
		return err
	}
	c.mu.Lock()
	err := c.result
	c.mu.Unlock()
	return err
}

// ReplaceActive retires the exact lost incarnation and admits a fresh one for
// the same owner and recipe. It is the mid-run recovery for compute that died
// or stopped answering: the overlay volume and the retained file storage are
// not touched by Destroy, so the replacement boots over the same filesystem.
// Only the exact active token may be replaced; a concurrent caller that lost
// the race receives the replacement already admitted. Nothing is replayed.
func (c *ComputeLifecycle) ReplaceActive(ctx context.Context, lost ComputeRunToken) (ComputeLease, error) {
	if ctx == nil {
		return ComputeLease{}, errors.New("sandbox: nil compute replacement context")
	}
	c.replaceMu.Lock()
	defer c.replaceMu.Unlock()
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ComputeLease{}, ErrComputeLifecycleClosed
	}
	if c.token != lost {
		current := ComputeLease{Token: c.token, Scope: c.scope}
		active := c.state == ComputeActive && c.done == nil && current.Token.Owner == lost.Owner && current.Token.Incarnation != lost.Incarnation
		c.mu.Unlock()
		if active {
			return current, nil // already replaced by a concurrent caller
		}
		return ComputeLease{}, ErrComputeLifecycleStale
	}
	if c.state != ComputeActive || c.done != nil {
		c.mu.Unlock()
		return ComputeLease{}, ErrComputeLifecycleBusy
	}
	c.state = ComputeSealing
	scope := c.scope
	closers := append([]func(context.Context) error(nil), c.closers...)
	// Publish the in-flight operation so concurrent cleanup/shutdown wait for
	// the exact destroy instead of observing a half-sealed slot.
	c.done = make(chan struct{})
	done := c.done
	c.mu.Unlock()
	if scope != nil {
		_ = scope.Seal(lost)
		// Compute is already lost: in-flight operations (for example a run-long
		// browser binding) are cancelled and joined best effort, briefly.
		joinTimeout := min(c.cfg.CleanupTimeout, 5*time.Second)
		joinCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), joinTimeout)
		results := make(chan error, len(closers)+1)
		go func() { results <- scope.CancelAndJoin(joinCtx, lost) }()
		for _, closeRun := range closers {
			go func() { results <- closeRun(joinCtx) }()
		}
		for range len(closers) + 1 {
			<-results // dead compute: joins are best effort, destroy is exact
		}
		cancel()
	}
	destroyErr := c.destroy(lost)
	c.mu.Lock()
	c.result = destroyErr
	close(done)
	c.done = nil
	closed := c.closed
	c.mu.Unlock()
	if destroyErr != nil {
		return ComputeLease{}, fmt.Errorf("sandbox: destroy lost compute: %w", destroyErr)
	}
	if closed {
		return ComputeLease{}, ErrComputeLifecycleClosed
	}
	return c.Acquire(withComputeReplacement(ctx), c.cfg.Owner, c.cfg.Recipe)
}

type computeReplacementKey struct{}

func withComputeReplacement(ctx context.Context) context.Context {
	return context.WithValue(ctx, computeReplacementKey{}, true)
}

// isComputeReplacement reports an Acquire issued by ReplaceActive: the run's
// durable admission already exists and must be reused, never resubmitted.
func isComputeReplacement(ctx context.Context) bool {
	v, _ := ctx.Value(computeReplacementKey{}).(bool)
	return v
}

func (c *ComputeLifecycle) destroy(token ComputeRunToken) error {
	ctx, cancel := context.WithTimeout(context.Background(), c.cfg.CleanupTimeout)
	defer cancel()
	err := c.cfg.Callbacks.Destroy(ctx, token)
	if err == nil {
		err = ctx.Err()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if token != c.token {
		return errors.Join(err, ErrComputeLifecycleStale)
	}
	if err == nil {
		c.state = ComputeAbsent
		c.scope = nil
		c.closers = nil
		c.idleSince = time.Time{}
	} else {
		c.state = ComputeUncertain
	}
	return err
}

// EvictIdle consumes a timer's exact snapshot token. Only verified WarmIdle is
// eligible; file calls and wall-clock file timestamps never affect idleSince.
func (c *ComputeLifecycle) EvictIdle(ctx context.Context, token ComputeRunToken) error {
	if ctx == nil {
		return errors.New("sandbox: nil compute eviction context")
	}
	c.mu.Lock()
	if token != c.token {
		c.mu.Unlock()
		return ErrComputeLifecycleStale
	}
	if c.done != nil || c.state != ComputeWarmIdle || c.cfg.Now().Sub(c.idleSince) < c.cfg.IdleTimeout {
		c.mu.Unlock()
		return ErrComputeLifecycleBusy
	}
	if c.closed {
		c.mu.Unlock()
		return ErrComputeLifecycleClosed
	}
	c.state = ComputeEvicting
	c.done = make(chan struct{})
	done := c.done
	opCtx, cancel := context.WithTimeout(ctx, c.cfg.CleanupTimeout)
	c.opCancel = cancel
	c.mu.Unlock()
	var err error
	if c.cfg.Callbacks.Stop == nil {
		err = errors.New("sandbox: retained compute stop unavailable")
	} else {
		err = c.cfg.Callbacks.Stop(opCtx, token)
	}
	if err == nil {
		err = opCtx.Err()
	}
	c.mu.Lock()
	if err == nil {
		c.state = ComputeStopped
	} else {
		c.state = ComputeUncertain
	}
	c.mu.Unlock()
	if err != nil {
		err = errors.Join(err, c.destroy(token))
	}
	cancel()
	c.mu.Lock()
	c.result = err
	c.opCancel = nil
	close(done)
	c.done = nil
	c.mu.Unlock()
	return err
}

// Shutdown fences admission immediately, cancels and joins ongoing acquisition
// or cleanup outside locks, then destructively joins active runs or stops clean
// retained compute. ctx bounds the caller's wait; callbacks must honor context.
func (c *ComputeLifecycle) Shutdown(ctx context.Context) error {
	if ctx == nil {
		return errors.New("sandbox: nil compute shutdown context")
	}
	for {
		c.mu.Lock()
		c.closed = true
		if c.done != nil {
			done := c.done
			if c.opCancel != nil {
				c.opCancel()
			}
			c.mu.Unlock()
			if err := waitCompute(ctx, done); err != nil {
				return err
			}
			continue
		}
		token := c.token
		state := c.state
		var shutdownDone chan struct{}
		if state == ComputeWarmIdle {
			c.state = ComputeEvicting
			c.done = make(chan struct{})
			shutdownDone = c.done
		}
		c.mu.Unlock()
		switch state {
		case ComputeActive:
			return c.CancelAndJoin(ctx, token)
		case ComputeAbsent, ComputeStopped:
			return nil
		case ComputeWarmIdle:
			// Shutdown is not an idle timer, but still preserves retained bytes.
			done := shutdownDone
			go func() {
				opCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.cfg.CleanupTimeout)
				defer cancel()
				var err error
				if c.cfg.Callbacks.Stop == nil {
					err = ErrComputeContainmentUnsupported
				} else {
					err = c.cfg.Callbacks.Stop(opCtx, token)
				}
				if err == nil {
					err = opCtx.Err()
				}
				if err != nil {
					err = errors.Join(err, c.destroy(token))
				}
				c.mu.Lock()
				if err == nil {
					c.state = ComputeStopped
				}
				c.result = err
				close(done)
				c.done = nil
				c.mu.Unlock()
			}()
			if err := waitCompute(ctx, done); err != nil {
				return err
			}
			c.mu.Lock()
			err := c.result
			c.mu.Unlock()
			return err
		default:
			return fmt.Errorf("sandbox: shutdown compute remains uncertain (state %d)", state)
		}
	}
}
