package sandbox

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestComputeRunScopeSealAndJoin(t *testing.T) {
	token := computeTokenFixture()
	scope, err := NewComputeRunScope(context.Background(), token)
	if err != nil {
		t.Fatal(err)
	}
	op, finish, err := scope.BeginOperation(context.Background(), token)
	if err != nil {
		t.Fatal(err)
	}
	stale := token
	stale.Epoch++
	if err := scope.Seal(stale); !errors.Is(err, ErrComputeScopeToken) {
		t.Fatal(err)
	}
	if err := scope.CancelAndJoin(context.Background(), stale); !errors.Is(err, ErrComputeScopeToken) {
		t.Fatal(err)
	}
	if op.Err() != nil {
		t.Fatal("stale token canceled successor")
	}
	if err := scope.Seal(token); err != nil {
		t.Fatal(err)
	}
	if _, _, err := scope.BeginOperation(context.Background(), token); !errors.Is(err, ErrComputeScopeSealed) {
		t.Fatal(err)
	}
	if op.Err() != nil {
		t.Fatal("seal canceled existing operation")
	}
	joinCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := scope.CancelAndJoin(joinCtx, token); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unfinished host operation joined: %v", err)
	}
	select {
	case <-op.Done():
	case <-time.After(time.Second):
		t.Fatal("operation not canceled")
	}
	finish()
	finish()
	if err := scope.CancelAndJoin(context.Background(), token); err != nil {
		t.Fatal(err)
	}
	if _, _, err := scope.BeginOperation(context.Background(), token); !errors.Is(err, ErrComputeScopeSealed) {
		t.Fatal("scope reopened")
	}
}

func TestComputeRunScopeCancellationAndValidation(t *testing.T) {
	token := computeTokenFixture()
	if _, err := NewComputeRunScope(nilContext(), token); err == nil {
		t.Fatal("nil parent accepted")
	}
	if _, err := NewComputeRunScope(context.Background(), ComputeRunToken{}); err == nil {
		t.Fatal("zero token accepted")
	}
	parent, cancel := context.WithCancel(context.Background())
	scope, err := NewComputeRunScope(parent, token)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := scope.BeginOperation(nilContext(), token); err == nil {
		t.Fatal("nil operation accepted")
	}
	stale := token
	stale.Incarnation = ComputeIncarnation{}
	if _, _, err := scope.BeginOperation(parent, stale); !errors.Is(err, ErrComputeScopeToken) {
		t.Fatal(err)
	}
	request, requestCancel := context.WithCancel(context.Background())
	op, finish, err := scope.BeginOperation(request, token)
	if err != nil {
		t.Fatal(err)
	}
	requestCancel()
	<-op.Done()
	finish()
	op, finish, err = scope.BeginOperation(context.Background(), token)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case <-op.Done():
	case <-time.After(time.Second):
		t.Fatal("parent cancellation lost")
	}
	if _, _, err := scope.BeginOperation(context.Background(), token); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	finish()
	if err := scope.CancelAndJoin(nilContext(), token); err == nil {
		t.Fatal("nil join accepted")
	}
	if err := scope.CancelAndJoin(context.Background(), token); err != nil {
		t.Fatal(err)
	}
}

func TestComputeRunScopeConcurrentSeal(t *testing.T) {
	token := computeTokenFixture()
	scope, err := NewComputeRunScope(context.Background(), token)
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 100 {
		wg.Go(func() {
			<-start
			_, finish, err := scope.BeginOperation(context.Background(), token)
			if err == nil {
				finish()
				finish()
			} else if !errors.Is(err, ErrComputeScopeSealed) {
				t.Error(err)
			}
		})
	}
	close(start)
	if err := scope.Seal(token); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := scope.CancelAndJoin(ctx, token); err != nil {
		t.Fatal(err)
	}
}

// nilContext deliberately exercises nil-context validation.
func nilContext() context.Context { return nil }
