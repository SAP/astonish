package sandbox

import (
	"context"
	"sync"
	"testing"
)

type retainPoolBackend struct {
	Backend
	mu        sync.Mutex
	destroyed []string
}

func (*retainPoolBackend) Kind() BackendKind { return BackendKind("docker") }
func (b *retainPoolBackend) DestroySession(_ context.Context, id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.destroyed = append(b.destroyed, id)
	return nil
}

// Retained (Code Cloud) sessions must survive pool shutdown; ordinary
// sessions keep being destroyed.
func TestBackendPoolCleanupKeepsRetainedSessions(t *testing.T) {
	b := &retainPoolBackend{}
	pool := NewBackendPool(b, ResourceLimits{})
	RetainPoolSession(pool, "kept")
	if pool.GetOrCreate("kept") == nil || pool.GetOrCreate("ephemeral") == nil {
		t.Fatal("pool returned nil client")
	}
	pool.Cleanup()
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.destroyed) != 1 || b.destroyed[0] != "ephemeral" {
		t.Fatalf("destroyed = %v, want only [ephemeral]", b.destroyed)
	}
}

// Remove (the explicit delete path) clears retention so a reused ID is not
// silently retained and the map does not grow without bound.
func TestBackendPoolRemoveClearsRetention(t *testing.T) {
	b := &retainPoolBackend{}
	pool := NewBackendPool(b, ResourceLimits{}).(*backendPool)
	RetainPoolSession(pool, "s")
	pool.GetOrCreate("s")
	pool.Remove("s")
	pool.mu.Lock()
	_, still := pool.retained["s"]
	pool.mu.Unlock()
	if still {
		t.Fatal("retention survived Remove")
	}
	pool.GetOrCreate("s")
	pool.Cleanup()
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.destroyed) != 1 || b.destroyed[0] != "s" {
		t.Fatalf("destroyed = %v, want [s] after retention cleared", b.destroyed)
	}
}
