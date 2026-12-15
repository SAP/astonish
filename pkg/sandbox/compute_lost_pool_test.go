package sandbox

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// lossPoolBackend fails node dispatch and answers the liveness probe as configured.
type lossPoolBackend struct {
	*verifiedLifecyclePoolBackend
	state     SessionState
	nodeOut   string
	nodeErr   error
	probeOK   bool
	probeOut  string
	processes int
	nodeCalls int
}

func (b *lossPoolBackend) SessionState(context.Context, string) (SessionState, error) {
	return b.state, nil
}
func (b *lossPoolBackend) SessionProcessCount(context.Context, string) (int, error) {
	return b.processes, nil
}
func (b *lossPoolBackend) Exec(ctx context.Context, _ string, spec ExecSpec) (*ExecResult, error) {
	if len(spec.Command) == 1 && spec.Command[0] == "/bin/true" {
		if b.probeOK {
			return &ExecResult{}, nil
		}
		return &ExecResult{ExitCode: 126, Stderr: []byte(b.probeOut)}, nil
	}
	b.nodeCalls++
	if b.nodeErr != nil {
		return nil, b.nodeErr
	}
	return &ExecResult{ExitCode: 1, Stderr: []byte(b.nodeOut)}, nil
}

func TestComputeLostPoolClassification(t *testing.T) {
	cases := []struct {
		name      string
		backend   lossPoolBackend
		wantLost  bool
		wantCause ComputeLostCause
		wantProcs int
	}{
		{name: "unresponsive", backend: lossPoolBackend{state: SessionStateRunning}, wantLost: true, wantCause: ComputeLostUnresponsive, wantProcs: 3},
		{name: "process_limit", backend: lossPoolBackend{state: SessionStateRunning, nodeOut: "sh: fork: Resource temporarily unavailable"}, wantLost: true, wantCause: ComputeLostProcessLimit, wantProcs: 3},
		{name: "process_limit_probe", backend: lossPoolBackend{state: SessionStateRunning, probeOut: "exec failed: resource temporarily unavailable"}, wantLost: true, wantCause: ComputeLostProcessLimit, wantProcs: 3},
		{name: "gone", backend: lossPoolBackend{state: SessionStateGone, nodeErr: errors.New("container not running")}, wantLost: true, wantCause: ComputeLostGone},
		{name: "ordinary_failure", backend: lossPoolBackend{state: SessionStateRunning, probeOK: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			backend := tc.backend
			backend.verifiedLifecyclePoolBackend = &verifiedLifecyclePoolBackend{&lifecyclePoolBackend{}}
			backend.processes = 3
			p, id := bindLifecyclePool(t, &backend, time.Now)
			lease, err := p.AcquireRun(context.Background(), id)
			if err != nil {
				t.Fatal(err)
			}
			_, err = p.GetOrCreate(id).Call(id, "shell_command", nil)
			var lost *ComputeLostError
			if got := errors.As(err, &lost); got != tc.wantLost {
				t.Fatalf("lost=%v, want %v (err=%v)", got, tc.wantLost, err)
			}
			if tc.wantLost {
				if !errors.Is(err, ErrComputeLost) || lost.Cause != tc.wantCause || lost.Processes != tc.wantProcs {
					t.Fatalf("cause=%s processes=%d, want %s/%d", lost.Cause, lost.Processes, tc.wantCause, tc.wantProcs)
				}
			} else if err == nil || errors.Is(err, ErrComputeLost) || !strings.Contains(err.Error(), "no node response") {
				t.Fatalf("ordinary failure must keep the original error, got %v", err)
			}
			if backend.nodeCalls != 1 {
				t.Fatalf("command dispatched %d times; must never be replayed", backend.nodeCalls)
			}
			// Chat-managed compute (no Bot admission) only reports the loss.
			if backend.destroys.Load() != 0 {
				t.Fatal("unadmitted managed compute must not be replaced by the pool")
			}
			_ = p.CancelRun(context.Background(), id, lease.Token)
		})
	}
}
