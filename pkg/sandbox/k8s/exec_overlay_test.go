package k8s

import (
	"os/exec"
	"reflect"
	"strings"
	"testing"
)

// Ordinary Kubernetes execs land in the pod's base image; Code Cloud and
// other callers expect the session's filesystem (like Docker), so they are
// wrapped to chroot into the overlay. Wrapper-entered commands are unchanged.
func TestOverlayExecCommand(t *testing.T) {
	for _, cmd := range [][]string{
		{"/usr/local/bin/astonish-shell", "sh", "-c", "pwd"},
		{"/usr/local/bin/astonish", "node"},
		{"astonish", "node"},
		{trustedHostBinary, "run-supervisor"},
		nil,
	} {
		got, dir, err := overlayExecCommand(cmd, "/w")
		if err != nil || !reflect.DeepEqual(got, cmd) || dir != "/w" {
			t.Fatalf("%q changed: %q %q %v", cmd, got, dir, err)
		}
	}
	got, dir, err := overlayExecCommand([]string{"sh", "-c", "echo hi"}, "/root/workspace")
	if err != nil || dir != "" {
		t.Fatalf("dir=%q err=%v", dir, err)
	}
	want := []string{"/bin/sh", "-c", overlayExecScript, "overlay-exec", "/root/workspace", "sh", "-c", "echo hi"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
	if !strings.Contains(overlayExecScript, `exec chroot "$R"`) || !strings.Contains(overlayExecScript, "R=/sandbox/rootfs") {
		t.Fatalf("script does not chroot into the overlay: %s", overlayExecScript)
	}
}

// Without a composed overlay the script still runs the command (in the
// base image) with its arguments and cwd, unlike astonish-shell's bare
// shell fallback.
func TestOverlayExecScriptFallbackRunsCommand(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	argv, _, _ := overlayExecCommand([]string{"sh", "-c", `pwd; printf '%s|' "$@"`, "x", "a b", "c"}, dir)
	out, err := exec.Command(sh, argv[1:]...).CombinedOutput() // #nosec G204 -- test
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 2 || !strings.HasSuffix(lines[0], strings.TrimPrefix(dir, "/private")) || lines[1] != "a b|c|" {
		t.Fatalf("output %q", out)
	}
}
