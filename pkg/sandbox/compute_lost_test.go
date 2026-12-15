package sandbox

import (
	"context"
	"errors"
	"sync"
	"testing"
)

func TestComputeLostClassification(t *testing.T) {
	transport := errors.New("backend exec: no node response")
	lost := &ComputeLostError{Cause: ComputeLostProcessLimit, Processes: 500, Err: transport}
	if !errors.Is(lost, ErrComputeLost) || !errors.Is(lost, transport) {
		t.Fatal("compute lost must match ErrComputeLost and unwrap the transport error")
	}
	if errors.Is(lost, ErrComputeReplaced) {
		t.Fatal("loss is not a replacement")
	}
	replaced := &ComputeReplacedError{Cause: ComputeLostGone}
	if !errors.Is(replaced, ErrComputeReplaced) || errors.Is(replaced, ErrComputeLost) {
		t.Fatal("replacement must match only ErrComputeReplaced")
	}
	if !processLimitText("", "fork: Resource temporarily unavailable") || processLimitText("permission denied") {
		t.Fatal("process-limit marker detection")
	}
}

func TestComputeLifecycleReplaceActive(t *testing.T) {
	c, hooks, _ := lifecycleFixture(t)
	var mu sync.Mutex
	var destroyed []ComputeRunToken
	var acquired []ComputeRunToken
	hooks.Destroy = func(_ context.Context, tok ComputeRunToken) error {
		mu.Lock()
		destroyed = append(destroyed, tok)
		mu.Unlock()
		return nil
	}
	hooks.Acquire = func(ctx context.Context, tok ComputeRunToken, prev *ComputeRunToken) error {
		mu.Lock()
		acquired = append(acquired, tok)
		mu.Unlock()
		if len(acquired) > 1 && (!isComputeReplacement(ctx) || prev != nil) {
			t.Error("replacement acquire must be marked and have no predecessor")
		}
		return nil
	}
	first, err := c.Acquire(context.Background(), c.Snapshot().Token.Owner, c.Snapshot().Token.Recipe)
	if err != nil {
		t.Fatal(err)
	}
	// Concurrent callers observing the same loss converge on one replacement.
	var wg sync.WaitGroup
	results := make([]ComputeLease, 4)
	errs := make([]error, 4)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i] = c.ReplaceActive(context.Background(), first.Token)
		}()
	}
	wg.Wait()
	for i := range results {
		if errs[i] != nil {
			t.Fatalf("replace %d: %v", i, errs[i])
		}
		if results[i].Token != results[0].Token {
			t.Fatal("concurrent replacements diverged")
		}
	}
	next := results[0]
	if len(destroyed) != 1 || destroyed[0] != first.Token {
		t.Fatalf("exact lost incarnation destroyed once, got %v", destroyed)
	}
	if len(acquired) != 2 {
		t.Fatalf("one replacement acquire, got %d", len(acquired))
	}
	if next.Token.Owner != first.Token.Owner || next.Token.Recipe != first.Token.Recipe {
		t.Fatal("replacement must keep owner and recipe")
	}
	if next.Token.Incarnation == first.Token.Incarnation || next.Token.Epoch <= first.Token.Epoch {
		t.Fatal("replacement must be a fresh incarnation with a newer epoch")
	}
	if s := c.Snapshot(); s.State != ComputeActive || s.Token != next.Token {
		t.Fatalf("replacement must be active, got %+v", s)
	}
	// A stale token that is neither current nor its direct predecessor is rejected.
	stale := computeTokenFixture()
	if _, err := c.ReplaceActive(context.Background(), stale); !errors.Is(err, ErrComputeLifecycleStale) {
		t.Fatalf("stale replacement: %v", err)
	}
	if err := c.Release(context.Background(), next.Token); err != nil {
		t.Fatal(err)
	}
}

func TestComputeLifecycleReplaceDestroyFailureCloses(t *testing.T) {
	c, hooks, _ := lifecycleFixture(t)
	lease, err := c.Acquire(context.Background(), c.Snapshot().Token.Owner, c.Snapshot().Token.Recipe)
	if err != nil {
		t.Fatal(err)
	}
	acquires := 0
	hooks.Acquire = func(context.Context, ComputeRunToken, *ComputeRunToken) error { acquires++; return nil }
	hooks.Destroy = func(context.Context, ComputeRunToken) error { return errors.New("docker rm failed") }
	if _, err := c.ReplaceActive(context.Background(), lease.Token); err == nil {
		t.Fatal("destroy failure must fail replacement")
	}
	if acquires != 0 {
		t.Fatal("no replacement may be admitted when exact destroy fails")
	}
	if s := c.Snapshot(); s.State != ComputeUncertain {
		t.Fatalf("slot must stay uncertain, got %d", s.State)
	}
}
