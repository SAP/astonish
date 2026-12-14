package sandbox

import (
	"context"
	"errors"
	"sync"
)

var (
	ErrComputeScopeSealed = errors.New("sandbox: compute run scope sealed")
	ErrComputeScopeToken  = errors.New("sandbox: compute run scope token mismatch")
)

// ComputeRunScope owns host-side operation lifetimes only. BeginOperation must
// precede dispatch, and its completion function must run only after all streams,
// transports and goroutines owned by that operation have joined. Seal rejects
// further dispatch. CancelAndJoin seals, cancels and waits for those completions;
// a timeout leaves the scope sealed and can be retried to finish joining.
//
// Neither a successful join nor a counter/PID snapshot proves kernel-enforced
// descendant containment, absence of detached processes, or safe warm release.
// Exact backend containment verification is a separate trusted obligation.
type ComputeRunScope interface {
	BeginOperation(context.Context, ComputeRunToken) (context.Context, func(), error)
	Seal(ComputeRunToken) error
	CancelAndJoin(context.Context, ComputeRunToken) error
}

type hostComputeRunScope struct {
	token       ComputeRunToken
	ctx         context.Context
	cancel      context.CancelFunc
	mu          sync.Mutex
	sealed      bool
	active      uint64
	drained     chan struct{}
	drainClosed bool
}

// NewComputeRunScope creates a single-epoch host scope, not an admission or
// release authority. Scopes are never reopened or rebound to successor epochs.
func NewComputeRunScope(parent context.Context, token ComputeRunToken) (ComputeRunScope, error) {
	if parent == nil {
		return nil, errors.New("sandbox: nil compute scope context")
	}
	if err := token.Validate(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	return &hostComputeRunScope{token: token, ctx: ctx, cancel: cancel, drained: make(chan struct{})}, nil
}

func (s *hostComputeRunScope) BeginOperation(parent context.Context, token ComputeRunToken) (context.Context, func(), error) {
	if parent == nil {
		return nil, nil, errors.New("sandbox: nil operation context")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if token != s.token {
		return nil, nil, ErrComputeScopeToken
	}
	if s.sealed {
		return nil, nil, ErrComputeScopeSealed
	}
	if err := s.ctx.Err(); err != nil {
		return nil, nil, err
	}
	if err := parent.Err(); err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(s.ctx, cancel)
	s.active++
	var once sync.Once
	finish := func() {
		once.Do(func() {
			stop()
			cancel()
			s.mu.Lock()
			defer s.mu.Unlock()
			s.active--
			s.closeDrained()
		})
	}
	return ctx, finish, nil
}

func (s *hostComputeRunScope) closeDrained() {
	if s.sealed && s.active == 0 && !s.drainClosed {
		close(s.drained)
		s.drainClosed = true
	}
}
func (s *hostComputeRunScope) Seal(token ComputeRunToken) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if token != s.token {
		return ErrComputeScopeToken
	}
	s.sealed = true
	s.closeDrained()
	return nil
}
func (s *hostComputeRunScope) CancelAndJoin(ctx context.Context, token ComputeRunToken) error {
	if ctx == nil {
		return errors.New("sandbox: nil compute join context")
	}
	if err := s.Seal(token); err != nil {
		return err
	}
	s.cancel()
	select {
	case <-s.drained:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
