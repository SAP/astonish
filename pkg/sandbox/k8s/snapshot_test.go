package k8s

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/remotecommand"
	k8sexec "k8s.io/client-go/util/exec"

	"github.com/SAP/astonish/pkg/sandbox"
)

func TestK8sSnapshotSizeRunsInOuterContainer(t *testing.T) {
	b, _ := newBackendWithFakeClient(t)
	seedSession(t, b, "s1", "astn-sess-s1")
	se := stubFactory(t, b, func(_ context.Context, opts remotecommand.StreamOptions) error {
		_, _ = io.WriteString(opts.Stdout, "4096\n")
		return nil
	})
	n, err := b.SnapshotSize(context.Background(), "s1", sandbox.SnapshotOptions{Exclude: sandbox.DefaultSnapshotExcludes})
	if err != nil || n != 4096 {
		t.Fatalf("size = %d, %v", n, err)
	}
	cmd := se.url.Query()["command"]
	if len(cmd) != 3 || cmd[0] != "/bin/sh" || !strings.Contains(cmd[2], "cd "+mountUpper) || !strings.Contains(cmd[2], "'./root/.cache'") {
		t.Fatalf("size argv %q", cmd)
	}
	if _, err := b.SnapshotSize(context.Background(), "s1", sandbox.SnapshotOptions{Exclude: []string{"../etc"}}); err == nil {
		t.Fatal("bad exclude accepted")
	}
	if _, err := b.SnapshotSize(context.Background(), "nope", sandbox.SnapshotOptions{}); err == nil || !strings.Contains(err.Error(), "no pod") {
		t.Fatalf("missing session: %v", err)
	}
}

// A file holding a forbidden value fails the snapshot with its path only;
// the values go over stdin, never argv, and no writer pod is created.
func TestK8sSnapshotSecretScanFailsWithPaths(t *testing.T) {
	b, cs := newBackendWithFakeClient(t)
	seedSession(t, b, "s1", "astn-sess-s1")
	const secret = "sk-live-abcdef123456"
	var stdin string
	se := stubFactory(t, b, func(_ context.Context, opts remotecommand.StreamOptions) error {
		raw, _ := io.ReadAll(opts.Stdin)
		stdin = string(raw)
		_, _ = io.WriteString(opts.Stdout, "./opt/app/.env\n./tmp/x\n")
		return nil
	})
	_, err := b.SnapshotSession(context.Background(), "s1", sandbox.SnapshotOptions{Exclude: sandbox.DefaultSnapshotExcludes, Forbidden: []string{secret}})
	var se2 *sandbox.SnapshotSecretError
	if !errors.As(err, &se2) || len(se2.Paths) != 1 || se2.Paths[0] != "/opt/app/.env" {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(strings.Join(se.url.Query()["command"], " "), secret) {
		t.Fatal("secret value leaked into the error or argv")
	}
	if !strings.Contains(stdin, secret) {
		t.Fatalf("patterns not sent on stdin: %q", stdin)
	}
	pods, _ := cs.CoreV1().Pods(b.cfg.Namespace).List(context.Background(), metav1.ListOptions{})
	for _, p := range pods.Items {
		if p.Labels[labelType] == typeLayerWriter {
			t.Fatal("writer pod created for a failed scan")
		}
	}

	stubFactory(t, b, func(context.Context, remotecommand.StreamOptions) error {
		return k8sexec.CodeExitError{Err: fmt.Errorf("exit 2"), Code: 2}
	})
	if _, err := b.SnapshotSession(context.Background(), "s1", sandbox.SnapshotOptions{Forbidden: []string{secret}}); err == nil || !strings.Contains(err.Error(), "scan failed") {
		t.Fatalf("scan failure: %v", err)
	}
}

func TestK8sSnapshotScriptsAndWriterPod(t *testing.T) {
	argv := strings.Join(snapshotTarArgv(sandbox.DefaultSnapshotExcludes), " ")
	for _, want := range []string{"tar --numeric-owner --xattrs --acls --sort=name -C " + mountUpper, "--exclude=./tmp", "--exclude=./etc/profile.d/zz-astonish-secrets.sh", "-cf - ."} {
		if !strings.Contains(argv, want) {
			t.Fatalf("tar argv missing %q: %s", want, argv)
		}
	}
	ex := layerWriterExtractScript(mountLayers + "/__staging-x")
	if !strings.Contains(ex, "-xf - -C \"$S/rootfs\"") || !strings.Contains(ex, "'/mnt/astonish-layers/__staging-x'") {
		t.Fatalf("extract script: %s", ex)
	}
	in := layerWriterInstallScript("/mnt/astonish-layers/__s", "/mnt/astonish-layers/abc")
	if !strings.Contains(in, `if [ -d "$D/rootfs" ]; then rm -rf "$S"; else`) || !strings.Contains(in, `mv "$S" "$D"`) || !strings.Contains(in, "du -sb") {
		t.Fatalf("install script: %s", in)
	}

	b, _ := newBackendWithFakeClient(t)
	pod := b.layerWriterPodManifest("abc")
	b.applyPodSecurityHardening(pod)
	if pod.Labels[labelType] != typeLayerWriter || pod.Spec.ActiveDeadlineSeconds == nil {
		t.Fatalf("writer labels/deadline: %+v", pod.ObjectMeta)
	}
	c := pod.Spec.Containers[0]
	if len(c.VolumeMounts) != 1 || c.VolumeMounts[0].MountPath != mountLayers || c.VolumeMounts[0].ReadOnly {
		t.Fatalf("writer must mount only the layers PVC read-write: %+v", c.VolumeMounts)
	}
	if len(pod.Spec.Volumes) != 1 || pod.Spec.Volumes[0].PersistentVolumeClaim == nil || pod.Spec.Volumes[0].PersistentVolumeClaim.ClaimName != b.cfg.LayersPVCName {
		t.Fatalf("writer volumes: %+v", pod.Spec.Volumes)
	}
	if strings.Join(c.Command, " ") != "/bin/sleep infinity" {
		t.Fatalf("writer command %q", c.Command)
	}
}
