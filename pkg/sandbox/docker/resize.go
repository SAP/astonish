// resize.go — live CPU/memory changes for running sessions (sandbox.SessionResizer).
package docker

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/SAP/astonish/pkg/sandbox"
)

var _ sandbox.SessionResizer = (*DockerBackend)(nil)

// updateLimitArgs builds the `docker update` argv for the non-zero CPU and
// memory fields of l. Swap is set to twice the memory so a lowered memory
// limit never fails against an older, larger swap ceiling.
func updateLimitArgs(cname string, l sandbox.ResourceLimits) []string {
	args := []string{"update"}
	if l.CPUs > 0 {
		args = append(args, eqFlag("--cpus", strconv.Itoa(l.CPUs)))
	}
	if l.MemoryMiB > 0 {
		args = append(args, eqFlag("--memory", fmt.Sprintf("%dm", l.MemoryMiB)),
			eqFlag("--memory-swap", fmt.Sprintf("%dm", 2*l.MemoryMiB)))
	}
	return append(args, cname)
}

// UpdateSessionLimits implements sandbox.SessionResizer. It runs
// `docker update` on the session container (skipped when the container does
// not exist) and records the new limits in the session's recovery metadata so
// a later recreate keeps them.
func (db *DockerBackend) UpdateSessionLimits(ctx context.Context, sessionID string, l sandbox.ResourceLimits) error {
	if sessionID == "" {
		return fmt.Errorf("sandbox/docker: update limits: session id is required")
	}
	if l.CPUs <= 0 && l.MemoryMiB <= 0 {
		return nil
	}
	if _, err := runDocker(ctx, db.cfg.ContainerRuntimePath, updateLimitArgs(containerName(sessionID), l)...); err != nil && !isDockerNotFoundError(err) {
		return fmt.Errorf("sandbox/docker: update limits: %w", err)
	}
	unlock, err := db.lockSession(ctx, sessionID)
	if err != nil {
		return err
	}
	defer unlock()
	m, err := db.readSessionMetadata(sessionID)
	if err != nil {
		return fmt.Errorf("sandbox/docker: update limits metadata: %w", err)
	}
	if m == nil {
		return nil
	}
	if l.CPUs > 0 {
		m.Limits.CPUs = l.CPUs
	}
	if l.MemoryMiB > 0 {
		m.Limits.MemoryMiB = l.MemoryMiB
	}
	if err := db.writeSessionMetadata(m); err != nil {
		return fmt.Errorf("sandbox/docker: update limits metadata: %w", err)
	}
	return nil
}

// HostCapacity implements sandbox.SessionResizer using `docker info`.
func (db *DockerBackend) HostCapacity(ctx context.Context) (sandbox.HostCapacity, error) {
	out, err := runDocker(ctx, db.cfg.ContainerRuntimePath, "info", "--format", "{{.NCPU}} {{.MemTotal}}")
	if err != nil {
		return sandbox.HostCapacity{}, fmt.Errorf("sandbox/docker: host capacity: %w", err)
	}
	return parseHostCapacity(string(out))
}

func parseHostCapacity(out string) (sandbox.HostCapacity, error) {
	fields := strings.Fields(out)
	if len(fields) < 2 {
		return sandbox.HostCapacity{}, fmt.Errorf("sandbox/docker: host capacity: unexpected docker info output %q", strings.TrimSpace(out))
	}
	cpus, err1 := strconv.Atoi(fields[0])
	mem, err2 := strconv.ParseInt(fields[1], 10, 64)
	if err1 != nil || err2 != nil {
		return sandbox.HostCapacity{}, fmt.Errorf("sandbox/docker: host capacity: unexpected docker info output %q", strings.TrimSpace(out))
	}
	return sandbox.HostCapacity{CPUs: cpus, MemoryMiB: int(mem / (1024 * 1024))}, nil
}
