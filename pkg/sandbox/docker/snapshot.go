package docker

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"

	"github.com/SAP/astonish/pkg/sandbox"
)

var _ sandbox.SessionSnapshotter = (*DockerBackend)(nil)

// Shared with the Kubernetes backend (pkg/sandbox/snapshot_scripts.go).
var (
	snapshotSizeScript = func(exclude []string) string { return sandbox.SnapshotSizeScript(mountUpper, exclude) }
	snapshotScanScript = sandbox.SnapshotScanScript(mountUpper)
	snapshotPatterns   = sandbox.SnapshotPatterns
	snapshotExcluded   = sandbox.SnapshotExcluded
	parseSnapshotScan  = sandbox.ParseSnapshotScan
)

// SnapshotSize estimates the layer a snapshot would produce.
func (db *DockerBackend) SnapshotSize(ctx context.Context, sessionID string, o sandbox.SnapshotOptions) (int64, error) {
	if err := sandbox.ValidateSnapshotExcludes(o.Exclude); err != nil {
		return 0, err
	}
	cmd := exec.CommandContext(ctx, db.cfg.ContainerRuntimePath, "exec", containerName(sessionID), "sh", "-c", snapshotSizeScript(o.Exclude)) // #nosec G204 -- validated excludes
	out, err := cmd.CombinedOutput()
	if err != nil {
		return 0, fmt.Errorf("sandbox/docker: snapshot size: %w: %s", err, strings.TrimSpace(string(out)))
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("sandbox/docker: snapshot size: unexpected output %q", strings.TrimSpace(string(out)))
	}
	if n < 0 {
		n = 0
	}
	return n, nil
}

// SnapshotSession scans the session's writable layer for forbidden values
// and captures it (minus excludes) as a content-addressed layer. The
// session keeps running.
func (db *DockerBackend) SnapshotSession(ctx context.Context, sessionID string, o sandbox.SnapshotOptions) (*sandbox.TemplateArtifact, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := db.checkLayersWhiteouts(); err != nil {
		return nil, err
	}
	if err := sandbox.ValidateSnapshotExcludes(o.Exclude); err != nil {
		return nil, err
	}
	if pats := snapshotPatterns(o.Forbidden); len(pats) > 0 {
		cmd := exec.CommandContext(ctx, db.cfg.ContainerRuntimePath, "exec", "-i", containerName(sessionID), "sh", "-c", snapshotScanScript) // #nosec G204 -- constant script
		cmd.Stdin = strings.NewReader(strings.Join(pats, "\n") + "\n")
		out, err := cmd.Output()
		code := 0
		if err != nil {
			ee, ok := err.(*exec.ExitError)
			if !ok {
				return nil, fmt.Errorf("sandbox/docker: snapshot secret scan: %w", err)
			}
			code = ee.ExitCode()
		}
		if code > 1 && len(out) == 0 {
			return nil, fmt.Errorf("sandbox/docker: snapshot secret scan failed (exit %d)", code)
		}
		if paths := parseSnapshotScan(string(out), o.Exclude); len(paths) > 0 {
			return nil, &sandbox.SnapshotSecretError{Paths: paths}
		}
	}
	return db.captureUpperAsLayerExcluding(ctx, sessionID, sessionID, nil, o.Exclude)
}
