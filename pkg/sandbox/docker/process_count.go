package docker

import (
	"context"
	"strconv"
	"strings"
)

// SessionProcessCount reports the container's current process count without
// exec'ing inside it (an exhausted container cannot fork). It takes the larger
// of the Engine's cgroup accounting (`docker stats`, the counter the pids limit
// enforces) and the host's process listing (`docker top`); either can briefly
// read low while the container is saturated.
func (db *DockerBackend) SessionProcessCount(ctx context.Context, sessionID string) (int, error) {
	name := containerName(sessionID)
	best, lastErr := 0, error(nil)
	if out, err := runDocker(ctx, db.cfg.ContainerRuntimePath, "stats", "--no-stream", "--format", "{{.PIDs}}", name); err == nil {
		if n, perr := strconv.Atoi(strings.TrimSpace(string(out))); perr == nil {
			best = n
		}
	} else {
		lastErr = err
	}
	if out, err := runDocker(ctx, db.cfg.ContainerRuntimePath, "top", name, "-eo", "pid"); err == nil {
		n := 0
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if _, perr := strconv.Atoi(strings.TrimSpace(line)); perr == nil {
				n++
			}
		}
		best = max(best, n)
	} else if lastErr == nil {
		lastErr = err
	}
	if best == 0 && lastErr != nil {
		return 0, lastErr
	}
	return best, nil
}
