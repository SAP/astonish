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

// maxSnapshotSecretPaths bounds the paths reported by a failed scan.
const maxSnapshotSecretPaths = 5

// snapshotSizeScript prints the byte size of the overlay upper minus the
// excluded paths. Excludes are validated, so they are safe to embed.
func snapshotSizeScript(exclude []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "cd %s || exit 1; t=$(du -sb . 2>/dev/null | cut -f1); [ -n \"$t\" ] || t=0; ", mountUpper)
	for _, e := range exclude {
		fmt.Fprintf(&b, "if [ -e './%s' ]; then x=$(du -sb './%s' 2>/dev/null | cut -f1); t=$((t-${x:-0})); fi; ", e, e)
	}
	b.WriteString("echo \"$t\"")
	return b.String()
}

// snapshotScanScript reads the fixed-string patterns from stdin into a
// private temp file and lists files of the upper that contain any of them.
// Values never appear in argv.
const snapshotScanScript = `umask 077; f=$(mktemp) || exit 2; cat > "$f"; ` +
	`cd ` + mountUpper + ` || { rm -f "$f"; exit 2; }; ` +
	`grep -rIlF -D skip --exclude-dir=.git -f "$f" . 2>/dev/null; rc=$?; rm -f "$f"; exit $rc`

// snapshotPatterns turns forbidden values into grep fixed-string patterns.
// Multi-line values (service-key JSON) are matched line by line, skipping
// short lines that would produce false positives.
func snapshotPatterns(forbidden []string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(s string, min int) {
		s = strings.TrimSpace(s)
		if len(s) < min || seen[s] {
			return
		}
		seen[s] = true
		out = append(out, s)
	}
	for _, v := range forbidden {
		if !strings.ContainsAny(v, "\r\n") {
			add(v, 4)
			continue
		}
		for _, line := range strings.FieldsFunc(v, func(r rune) bool { return r == '\n' || r == '\r' }) {
			add(line, 12)
		}
	}
	return out
}

// snapshotExcluded reports whether the root-relative path p is one of the
// excludes or lies under one.
func snapshotExcluded(p string, exclude []string) bool {
	p = strings.TrimPrefix(strings.TrimPrefix(p, "./"), "/")
	for _, e := range exclude {
		if p == e || strings.HasPrefix(p, e+"/") {
			return true
		}
	}
	return false
}

// parseSnapshotScan converts grep -l output into absolute session paths,
// dropping excluded files.
func parseSnapshotScan(out string, exclude []string) []string {
	var paths []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || snapshotExcluded(line, exclude) {
			continue
		}
		paths = append(paths, "/"+strings.TrimPrefix(strings.TrimPrefix(line, "./"), "/"))
		if len(paths) == maxSnapshotSecretPaths {
			break
		}
	}
	return paths
}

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
