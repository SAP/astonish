package sandbox

import (
	"fmt"
	"strings"
)

// Snapshot helpers shared by the Docker and Kubernetes SessionSnapshotter
// implementations. Excludes must pass ValidateSnapshotExcludes first; they
// are then safe to embed in shell scripts and tar argv.

// MaxSnapshotSecretPaths bounds the paths reported by a failed scan.
const MaxSnapshotSecretPaths = 5

// SnapshotSizeScript prints the byte size of upper minus the excluded paths.
func SnapshotSizeScript(upper string, exclude []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "cd %s || exit 1; t=$(du -sb . 2>/dev/null | cut -f1); [ -n \"$t\" ] || t=0; ", upper)
	for _, e := range exclude {
		fmt.Fprintf(&b, "if [ -e './%s' ]; then x=$(du -sb './%s' 2>/dev/null | cut -f1); t=$((t-${x:-0})); fi; ", e, e)
	}
	b.WriteString("echo \"$t\"")
	return b.String()
}

// SnapshotScanScript reads fixed-string patterns from stdin into a private
// temp file and lists files of upper that contain any of them. Values never
// appear in argv. Exit 1 means no match; above 1 is a scan failure.
func SnapshotScanScript(upper string) string {
	return `umask 077; f=$(mktemp) || exit 2; cat > "$f"; ` +
		`cd ` + upper + ` || { rm -f "$f"; exit 2; }; ` +
		`grep -rIlF -D skip --exclude-dir=.git -f "$f" . 2>/dev/null; rc=$?; rm -f "$f"; exit $rc`
}

// SnapshotPatterns turns forbidden values into grep fixed-string patterns.
// Multi-line values (service-key JSON) are matched line by line, skipping
// short lines that would produce false positives.
func SnapshotPatterns(forbidden []string) []string {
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

// SnapshotExcluded reports whether the root-relative path p is one of the
// excludes or lies under one.
func SnapshotExcluded(p string, exclude []string) bool {
	p = strings.TrimPrefix(strings.TrimPrefix(p, "./"), "/")
	for _, e := range exclude {
		if p == e || strings.HasPrefix(p, e+"/") {
			return true
		}
	}
	return false
}

// ParseSnapshotScan converts grep -l output into absolute session paths,
// dropping excluded files.
func ParseSnapshotScan(out string, exclude []string) []string {
	var paths []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || SnapshotExcluded(line, exclude) {
			continue
		}
		paths = append(paths, "/"+strings.TrimPrefix(strings.TrimPrefix(line, "./"), "/"))
		if len(paths) == MaxSnapshotSecretPaths {
			break
		}
	}
	return paths
}
