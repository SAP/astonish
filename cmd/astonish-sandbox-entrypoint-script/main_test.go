package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox/k8s"
)

// TestRun_EmitsCanonicalScript locks in the shape that the host-side
// `make sandbox-entrypoint` step depends on: the emitted bytes must
// begin with the POSIX shebang and contain the well-known entrypoint
// sentinels so a broken defaults change is caught before it ships to
// the base image.
func TestRun_EmitsCanonicalScript(t *testing.T) {
	var buf bytes.Buffer
	if err := run(&buf); err != nil {
		t.Fatalf("run: %v", err)
	}
	out := buf.String()
	if !strings.HasPrefix(out, "#!/bin/sh") {
		t.Fatalf("script missing shebang, got: %q", out[:min(40, len(out))])
	}
	for _, want := range []string{
		"ASTONISH_SESSION_ID",
		"ASTONISH_LAYER_CHAIN",
		"mount -t overlay overlay",
		"exec chroot",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("script missing %q", want)
		}
	}
}

func TestRun_GeneratorEqualityAndPackaging(t *testing.T) {
	var out bytes.Buffer
	if err := run(&out); err != nil {
		t.Fatal(err)
	}
	canonical := k8s.EntrypointScript(k8s.EntrypointScriptOptions{})
	if out.String() != canonical {
		t.Fatal("generator diverges from canonical script")
	}
	// The build artifact is gitignored and absent in clean checkouts. Compare
	// generator output directly with its canonical source above; packaging below
	// verifies that image builds install the generated script.
	dockerfile, err := os.ReadFile("../../docker/sandbox-base/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"util-linux", "command -v flock", "COPY astonish-sandbox-entrypoint /usr/local/bin/astonish-sandbox-entrypoint"} {
		if !strings.Contains(string(dockerfile), want) {
			t.Errorf("packaging missing %q", want)
		}
	}
	native, err := os.ReadFile("../../docker/sandbox-openshell/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(native), "does not consume the overlay initialization marker") {
		t.Fatal("native supervisor contract undocumented")
	}
}

func TestRun_ProtectedSupervisorContract(t *testing.T) {
	var out bytes.Buffer
	if err := run(&out); err != nil {
		t.Fatal(err)
	}
	script := out.String()
	for _, want := range []string{
		`ASTONISH_RUN_SUPERVISOR_INCARNATION`,
		`SUPERVISOR_UID="${ASTONISH_RUN_SUPERVISOR_UID:-1000}"`,
		`SUPERVISOR_GID="${ASTONISH_RUN_SUPERVISOR_GID:-1000}"`,
		`(umask 077; mkdir /run/astonish-supervisor)`,
		`mkdir /sys/fs/cgroup/astonish-runs`,
		`containment-probe/cgroup.kill`,
		`--worker-binary=/usr/local/bin/astonish-host`,
		`/usr/local/bin/astonish-host run-supervisor serve`,
		`/usr/local/bin/astonish-host run-supervisor hello`,
		`/run/astonish-supervisor/ready.json`,
		`allow_other,squash_to_uid=$SUPERVISOR_UID,squash_to_gid=$SUPERVISOR_GID`,
		`mount -o remount,bind,ro,nosuid,nodev "$OVERLAY_BIN"`,
		`mount -o remount,bind,ro,nosuid,nodev "$OVERLAY_TS_LIB"`,
		`setpriv --reuid=`,
		`existing data unchanged`,
		`if [ "$SUPERVISOR_MANAGED" != 1 ]; then`,
		`exec chroot "$MOUNT_POINT" "$HANDOFF" $HANDOFF_ARGS`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, forbidden := range []string{"chown -R", "chmod -R", "mkdir -p /run/astonish-supervisor", "rm -rf /sys/fs/cgroup/astonish-runs", "mount --bind /run/astonish-supervisor"} {
		if strings.Contains(script, forbidden) {
			t.Errorf("unsafe script: %q", forbidden)
		}
	}
	if strings.Index(script, "run-supervisor serve") > strings.Index(script, "exec chroot") {
		t.Fatal("managed launch follows legacy handoff")
	}
	dockerfile, err := os.ReadFile("../../docker/sandbox-base/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"command -v setpriv", "legacy wrapper disabled", "chmod 0555 /usr/local/bin/astonish-host"} {
		if !strings.Contains(string(dockerfile), want) {
			t.Errorf("packaging missing %q", want)
		}
	}
	path := filepath.Join(t.TempDir(), "entrypoint")
	if err := os.WriteFile(path, out.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	if result, err := exec.Command("sh", "-n", path).CombinedOutput(); err != nil {
		t.Fatalf("POSIX syntax: %v: %s", err, result)
	}
}

func TestRun_ManagedUIDRejectsBeforeComposition(t *testing.T) {
	var out bytes.Buffer
	if err := run(&out); err != nil {
		t.Fatal(err)
	}
	for _, uid := range []string{"0", "-1", "abc", "4294967296"} {
		t.Run(uid, func(t *testing.T) {
			cmd := exec.Command("sh")
			cmd.Stdin = strings.NewReader(out.String())
			cmd.Env = append(os.Environ(), "ASTONISH_SESSION_ID=test", "ASTONISH_LAYER_CHAIN=@base", "ASTONISH_RUN_SUPERVISOR_INCARNATION=test", "ASTONISH_RUN_SUPERVISOR_UID="+uid)
			result, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(result), "uid/gid") {
				t.Fatalf("expected uid/gid rejection: %v %s", err, result)
			}
		})
	}
}

func TestRun_ManagedPublicSubtreeUsesIDMappedMount(t *testing.T) {
	var out bytes.Buffer
	if err := run(&out); err != nil {
		t.Fatal(err)
	}
	script := out.String()
	for _, want := range []string{
		`/usr/local/bin/astonish-host run-supervisor mount-public`,
		`--source=/astonish/session-workspace`,
		`--source=/mnt/astonish-bot-home`,
		`--target="$WORKSPACE_TARGET"`,
		`--target="$MOUNT_POINT/workspace"`,
		`--uid="$SUPERVISOR_UID" --gid="$SUPERVISOR_GID"`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("managed public ownership view missing %q", want)
		}
	}
	for _, forbidden := range []string{"upperdir=/astonish/session-workspace", "upperdir=/mnt/astonish-bot-home", "chown /astonish/session-workspace", "chmod /astonish/session-workspace"} {
		if strings.Contains(script, forbidden) {
			t.Errorf("unsafe public composition %q", forbidden)
		}
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
