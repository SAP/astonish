package k8s

// Save as environment (sandbox.SessionSnapshotter) on Kubernetes.
//
// Session pods mount the layers PVC read-only, so a session can never write
// (or tamper with) shared layers. A snapshot therefore streams the session's
// overlay upper out of its pod (tar on stdout, outside the overlay chroot)
// through the API, hashing it on the way, into a short-lived layer-writer
// pod that mounts the layers PVC read-write and extracts it into a staging
// directory. The staging directory is then renamed to /mnt/astonish-layers/
// <sha256>; an existing layer with that hash is reused. The session keeps
// running.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/SAP/astonish/pkg/sandbox"
)

var _ sandbox.SessionSnapshotter = (*K8sBackend)(nil)

// typeLayerWriter labels the short-lived pods that store snapshot layers.
const typeLayerWriter = "layer-writer"

// snapshotPod returns the running pod of a session.
func (b *K8sBackend) snapshotPod(sessionID string) (string, error) {
	if b.client == nil {
		return "", fmt.Errorf("snapshot: %w", ErrNotImplementedYet)
	}
	rec, err := b.sessions.GetSession(sessionID)
	if err != nil {
		return "", fmt.Errorf("sandbox/k8s: snapshot(%s): lookup session: %w", sessionID, err)
	}
	if rec == nil || rec.PodName == "" {
		return "", fmt.Errorf("sandbox/k8s: snapshot: session %q has no pod", sessionID)
	}
	return rec.PodName, nil
}

// SnapshotSize estimates the layer a snapshot would produce.
func (b *K8sBackend) SnapshotSize(ctx context.Context, sessionID string, o sandbox.SnapshotOptions) (int64, error) {
	if err := sandbox.ValidateSnapshotExcludes(o.Exclude); err != nil {
		return 0, err
	}
	pod, err := b.snapshotPod(sessionID)
	if err != nil {
		return 0, err
	}
	res, err := b.execInPod(ctx, pod, sandbox.ExecSpec{Command: []string{"/bin/sh", "-c", sandbox.SnapshotSizeScript(mountUpper, o.Exclude)}})
	if err != nil {
		return 0, fmt.Errorf("sandbox/k8s: snapshot size: %w", err)
	}
	out := strings.TrimSpace(string(res.Stdout))
	if res.ExitCode != 0 {
		return 0, fmt.Errorf("sandbox/k8s: snapshot size exited %d: %s", res.ExitCode, truncate(string(res.Stderr), 512))
	}
	n, err := strconv.ParseInt(out, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("sandbox/k8s: snapshot size: unexpected output %q", out)
	}
	return max(n, 0), nil
}

// SnapshotSession scans the session's writable layer for forbidden values
// and captures it (minus excludes) as a content-addressed layer.
func (b *K8sBackend) SnapshotSession(ctx context.Context, sessionID string, o sandbox.SnapshotOptions) (*sandbox.TemplateArtifact, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := sandbox.ValidateSnapshotExcludes(o.Exclude); err != nil {
		return nil, err
	}
	pod, err := b.snapshotPod(sessionID)
	if err != nil {
		return nil, err
	}
	if pats := sandbox.SnapshotPatterns(o.Forbidden); len(pats) > 0 {
		res, err := b.execInPod(ctx, pod, sandbox.ExecSpec{
			Command: []string{"/bin/sh", "-c", sandbox.SnapshotScanScript(mountUpper)},
			Stdin:   strings.NewReader(strings.Join(pats, "\n") + "\n"),
		})
		if err != nil {
			return nil, fmt.Errorf("sandbox/k8s: snapshot secret scan: %w", err)
		}
		if res.ExitCode > 1 && len(res.Stdout) == 0 {
			return nil, fmt.Errorf("sandbox/k8s: snapshot secret scan failed (exit %d): %s", res.ExitCode, truncate(string(res.Stderr), 512))
		}
		if paths := sandbox.ParseSnapshotScan(string(res.Stdout), o.Exclude); len(paths) > 0 {
			return nil, &sandbox.SnapshotSecretError{Paths: paths}
		}
	}
	return b.captureUpperViaWriter(ctx, pod, o.Exclude)
}

// snapshotTarArgv is the in-pod tar of the overlay upper (outer container,
// not the overlay chroot), skipping the excludes.
func snapshotTarArgv(exclude []string) []string {
	argv := []string{"tar", "--numeric-owner", "--xattrs", "--acls", "--sort=name", "-C", mountUpper}
	for _, e := range exclude {
		argv = append(argv, "--exclude=./"+e)
	}
	return append(argv, "-cf", "-", ".")
}

// layerWriterExtractScript extracts stdin into the staging directory.
func layerWriterExtractScript(staging string) string {
	return fmt.Sprintf("set -eu\nS=%s\nrm -rf \"$S\"\nmkdir -p \"$S/rootfs\"\ntar --numeric-owner --xattrs --acls -xf - -C \"$S/rootfs\"\n", shellQuote(staging))
}

// layerWriterInstallScript moves staging to its content address (or drops
// it when that layer exists) and prints the layer's size in bytes.
func layerWriterInstallScript(staging, dest string) string {
	return fmt.Sprintf("set -eu\nS=%s\nD=%s\nif [ -d \"$D/rootfs\" ]; then rm -rf \"$S\"; else rm -rf \"$D\"; mv \"$S\" \"$D\"; fi\ndu -sb \"$D/rootfs\" | cut -f1\n", shellQuote(staging), shellQuote(dest))
}

// captureUpperViaWriter streams the session pod's upper into a new layer.
func (b *K8sBackend) captureUpperViaWriter(ctx context.Context, sessionPod string, exclude []string) (*sandbox.TemplateArtifact, error) {
	id := strconv.FormatInt(time.Now().UTC().UnixNano(), 36)
	writer, err := b.startLayerWriter(ctx, id)
	if err != nil {
		return nil, err
	}
	defer func() {
		cctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = b.client.CoreV1().Pods(b.cfg.Namespace).Delete(cctx, writer, metav1.DeleteOptions{})
	}()

	// "__staging-<writer pod>-<n>": the GC reconciler skips staging dirs of
	// running builder and layer-writer pods (gcReclaimStaging).
	staging := mountLayers + "/__staging-" + writer + "-1"
	src, err := b.execStreamInPod(ctx, sessionPod, snapshotTarArgv(exclude))
	if err != nil {
		return nil, fmt.Errorf("sandbox/k8s: snapshot: start tar: %w", err)
	}
	defer src.Close()
	h := sha256.New()
	pr, pw := io.Pipe()
	copyErr := make(chan error, 1)
	go func() {
		_, err := io.Copy(pw, io.TeeReader(src, h))
		_ = pw.CloseWithError(err)
		copyErr <- err
	}()
	res, err := b.execInPod(ctx, writer, sandbox.ExecSpec{Command: []string{"/bin/sh", "-c", layerWriterExtractScript(staging)}, Stdin: pr})
	_ = pr.Close()
	if err != nil {
		return nil, fmt.Errorf("sandbox/k8s: snapshot: extract: %w", err)
	}
	if res.ExitCode != 0 {
		return nil, fmt.Errorf("sandbox/k8s: snapshot: extract exited %d: %s", res.ExitCode, truncate(string(res.Stderr), 512))
	}
	if err := <-copyErr; err != nil {
		return nil, fmt.Errorf("sandbox/k8s: snapshot: stream upper: %w", err)
	}
	if code, err := src.Wait(); err != nil || code != 0 {
		return nil, fmt.Errorf("sandbox/k8s: snapshot: tar of the session upper failed (exit %d): %v", code, err)
	}

	sha := hex.EncodeToString(h.Sum(nil))
	res, err = b.execInPod(ctx, writer, sandbox.ExecSpec{Command: []string{"/bin/sh", "-c", layerWriterInstallScript(staging, mountLayers+"/"+sha)}})
	if err != nil {
		return nil, fmt.Errorf("sandbox/k8s: snapshot: install layer: %w", err)
	}
	if res.ExitCode != 0 {
		return nil, fmt.Errorf("sandbox/k8s: snapshot: install layer exited %d: %s", res.ExitCode, truncate(string(res.Stderr), 512))
	}
	size, err := strconv.ParseInt(strings.TrimSpace(string(res.Stdout)), 10, 64)
	if err != nil {
		return nil, fmt.Errorf("sandbox/k8s: snapshot: layer size %q: %w", strings.TrimSpace(string(res.Stdout)), err)
	}
	return &sandbox.TemplateArtifact{
		LayerID:    sha,
		SizeBytes:  size,
		CephFSPath: fmt.Sprintf("%s/%s/rootfs", b.cfg.LayersPath, sha),
		CreatedAt:  time.Now().UTC(),
	}, nil
}

// layerWriterPodManifest is a sleeping pod with the layers PVC read-write
// (the sandbox image has tar). It runs no session code.
func (b *K8sBackend) layerWriterPodManifest(id string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "astn-layer-writer-" + id,
			Namespace: b.cfg.Namespace,
			Labels:    map[string]string{labelType: typeLayerWriter},
			Annotations: map[string]string{
				annotationCreatedAt: time.Now().UTC().Format(time.RFC3339),
			},
		},
		Spec: corev1.PodSpec{
			RestartPolicy:                 corev1.RestartPolicyNever,
			TerminationGracePeriodSeconds: int64Ptr(5),
			// Bounded lifetime even if the API dies mid-snapshot.
			ActiveDeadlineSeconds: int64Ptr(int64((2 * time.Hour).Seconds())),
			Containers: []corev1.Container{{
				Name:            containerName,
				Image:           b.cfg.SandboxImage,
				ImagePullPolicy: imagePullPolicy(b.cfg.SandboxImage),
				Command:         []string{"/bin/sleep", "infinity"},
				VolumeMounts:    []corev1.VolumeMount{{Name: volumeLayers, MountPath: mountLayers}},
			}},
			Volumes: []corev1.Volume{{
				Name: volumeLayers,
				VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
					ClaimName: b.cfg.LayersPVCName,
				}},
			}},
		},
	}
}

// startLayerWriter creates the writer pod and waits until it runs.
func (b *K8sBackend) startLayerWriter(ctx context.Context, id string) (string, error) {
	pod := b.layerWriterPodManifest(id)
	// Same security shape as builder pods (they also extract layers,
	// including overlay whiteout device nodes).
	b.applyPodSecurityHardening(pod)
	if _, err := b.client.CoreV1().Pods(b.cfg.Namespace).Create(ctx, pod, metav1.CreateOptions{}); err != nil {
		return "", fmt.Errorf("sandbox/k8s: snapshot: create layer writer: %w", err)
	}
	if err := b.waitForBuilderPodRunning(ctx, pod.Name); err != nil {
		cctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = b.client.CoreV1().Pods(b.cfg.Namespace).Delete(cctx, pod.Name, metav1.DeleteOptions{})
		return "", errors.Join(errors.New("sandbox/k8s: snapshot: layer writer not running"), err)
	}
	return pod.Name, nil
}
