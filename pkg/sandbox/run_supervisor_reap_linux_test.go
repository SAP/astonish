//go:build linux

package sandbox

import (
	"errors"
	"testing"

	"golang.org/x/sys/unix"
)

// The isolated worker must exit once its PID namespace has no other process
// left; staying resident leaked its tasks against the pids limit.
func TestReapNamespaceExitsWhenEmpty(t *testing.T) {
	seq := []error{nil, unix.EINTR, nil, unix.ECHILD}
	calls := 0
	err := reapNamespace(func() error { e := seq[calls]; calls++; return e })
	if err != nil || calls != len(seq) {
		t.Fatalf("reapNamespace = %v after %d calls", err, calls)
	}
	boom := errors.New("boom")
	if err := reapNamespace(func() error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("unexpected error passthrough: %v", err)
	}
}
