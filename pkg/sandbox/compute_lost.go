package sandbox

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// ErrComputeLost means a managed sandbox could not be reached: the container
// is gone/stopped or it no longer answers (for example it exhausted its process
// limit). It is never inferred from an ordinary tool failure: a bounded
// liveness probe must fail as well. Overlay and /workspace data are unaffected.
var ErrComputeLost = errors.New("sandbox: compute lost")

// ErrComputeReplaced means compute was lost during a call and a fresh
// container was started over the same overlay and /workspace. The call that
// observed the loss did not complete and may have partly run; it is never
// replayed. The caller decides what to do next.
var ErrComputeReplaced = errors.New("sandbox: compute replaced")

// errNoNodeResponse marks an exec that ran but produced no node protocol reply.
var errNoNodeResponse = errors.New("backend exec: no node response")

// ComputeLostCause is a closed set of loss classifications.
type ComputeLostCause string

const (
	ComputeLostGone         ComputeLostCause = "gone"
	ComputeLostUnresponsive ComputeLostCause = "unresponsive"
	ComputeLostProcessLimit ComputeLostCause = "process_limit"
)

// ComputeLostError carries the loss cause, the process count when it could be
// read (0 when unknown) and the original transport error. The admitted token
// names the exact incarnation that was lost, so replacement can never destroy
// a newer one.
type ComputeLostError struct {
	Cause     ComputeLostCause
	Processes int
	Err       error
	token     ComputeRunToken
}

func (e *ComputeLostError) Error() string {
	return fmt.Sprintf("sandbox compute lost (%s): %v", e.Cause, e.Err)
}
func (e *ComputeLostError) Unwrap() error        { return e.Err }
func (e *ComputeLostError) Is(target error) bool { return target == ErrComputeLost }

// ComputeReplacedError reports a completed replacement. It carries no command
// output: the interrupted call's effects are unknown.
type ComputeReplacedError struct {
	Cause     ComputeLostCause
	Processes int
}

func (e *ComputeReplacedError) Error() string {
	return fmt.Sprintf("sandbox compute replaced after loss (%s)", e.Cause)
}
func (e *ComputeReplacedError) Is(target error) bool { return target == ErrComputeReplaced }

// processLimitText reports output from a container that could not fork.
func processLimitText(parts ...string) bool {
	for _, p := range parts {
		if strings.Contains(strings.ToLower(p), "resource temporarily unavailable") {
			return true
		}
	}
	return false
}

// SessionProcessCounter is an optional best-effort diagnostic. It must not
// exec inside the (possibly exhausted) container.
type SessionProcessCounter interface {
	SessionProcessCount(ctx context.Context, sessionID string) (int, error)
}
