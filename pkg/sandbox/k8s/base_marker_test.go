package k8s

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
)

func TestK8sBaseImageMarkerCache(t *testing.T) {
	b, _ := newBackendWithFakeClient(t)
	calls := 0
	result := func() ([]byte, error) { return []byte(`{"core":true}`), nil }
	old := readBaseMarkerFn
	readBaseMarkerFn = func(*K8sBackend, context.Context) ([]byte, error) { calls++; return result() }
	t.Cleanup(func() { readBaseMarkerFn = old; baseMarkers.Delete(b.baseMarkerKey()) })

	for range 2 {
		if data, err := b.BaseImageMarker(); err != nil || string(data) != `{"core":true}` {
			t.Fatalf("marker %q %v", data, err)
		}
	}
	if calls != 1 {
		t.Fatalf("found marker read %d times, want cached", calls)
	}

	baseMarkers.Delete(b.baseMarkerKey())
	calls = 0
	result = func() ([]byte, error) { return nil, fmt.Errorf("transient") }
	_, _ = b.BaseImageMarker()
	_, _ = b.BaseImageMarker()
	if calls != 2 {
		t.Fatalf("transient errors must not be cached (calls=%d)", calls)
	}

	calls = 0
	result = func() ([]byte, error) { return nil, fmt.Errorf("none: %w", os.ErrNotExist) }
	if _, err := b.BaseImageMarker(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing marker: %v", err)
	}
	_, _ = b.BaseImageMarker()
	if calls != 1 {
		t.Fatalf("missing marker cached briefly (calls=%d)", calls)
	}
}
