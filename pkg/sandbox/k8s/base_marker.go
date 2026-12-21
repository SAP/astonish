package k8s

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/SAP/astonish/pkg/sandbox"
)

// The API pods do not mount the layers PVC, so the base-configuration
// marker of the seeded @base (sandbox.BaseImageMarkerPath, written by the
// astonish-sandbox-base image) is read by a short-lived read-only pod and
// cached: @base only changes when it is reseeded.

// baseMarkerMissingExit is the reader pod's exit code for "no marker".
const baseMarkerMissingExit = 3

// baseMarkerMissTTL re-checks a missing marker (the seed job may still run).
const baseMarkerMissTTL = time.Minute

type baseMarkerCache struct {
	mu   sync.Mutex
	data []byte
	err  error
	at   time.Time
}

// baseMarkers is keyed by namespace/layers PVC: backends are built per
// request, so a per-instance cache would never hit.
var baseMarkers sync.Map // string -> *baseMarkerCache

func (b *K8sBackend) baseMarkerKey() string { return b.cfg.Namespace + "/" + b.cfg.LayersPVCName }

// readBaseMarkerFn reads the marker (replaced in tests).
var readBaseMarkerFn = (*K8sBackend).readBaseMarker

// BaseImageMarker returns the marker of the seeded @base layer, or an error
// wrapping os.ErrNotExist when @base has none (a minimal image or not yet
// seeded): its tools must then be built.
func (b *K8sBackend) BaseImageMarker() ([]byte, error) {
	v, _ := baseMarkers.LoadOrStore(b.baseMarkerKey(), &baseMarkerCache{})
	c := v.(*baseMarkerCache)
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.at.IsZero() && (c.err == nil || time.Since(c.at) < baseMarkerMissTTL) {
		return c.data, c.err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	data, err := readBaseMarkerFn(b, ctx)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err // transient: not cached
	}
	c.data, c.err, c.at = data, err, time.Now()
	return data, err
}

func (b *K8sBackend) readBaseMarker(ctx context.Context) ([]byte, error) {
	if b.client == nil {
		return nil, fmt.Errorf("base image marker: %w", ErrNotImplementedYet)
	}
	path := mountLayers + "/" + sandbox.BaseTemplateID + "/rootfs" + sandbox.BaseImageMarkerPath
	name := "astn-base-marker-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: b.cfg.Namespace, Labels: map[string]string{labelType: "gc-list"}},
		Spec: corev1.PodSpec{
			RestartPolicy:                 corev1.RestartPolicyNever,
			TerminationGracePeriodSeconds: int64Ptr(1),
			Containers: []corev1.Container{{
				Name:            "marker",
				Image:           b.cfg.SandboxImage,
				ImagePullPolicy: imagePullPolicy(b.cfg.SandboxImage),
				Command:         []string{"/bin/sh", "-c", fmt.Sprintf("[ -f %[1]s ] || exit %[2]d; cat %[1]s", shellQuote(path), baseMarkerMissingExit)},
				VolumeMounts:    []corev1.VolumeMount{{Name: volumeLayers, MountPath: mountLayers, ReadOnly: true}},
			}},
			Volumes: []corev1.Volume{{
				Name: volumeLayers,
				VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
					ClaimName: b.cfg.LayersPVCName, ReadOnly: true,
				}},
			}},
		},
	}
	pods := b.client.CoreV1().Pods(b.cfg.Namespace)
	if _, err := pods.Create(ctx, pod, metav1.CreateOptions{}); err != nil {
		return nil, fmt.Errorf("base image marker: create pod: %w", err)
	}
	defer func() {
		cctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = pods.Delete(cctx, name, metav1.DeleteOptions{})
	}()
	for {
		p, err := pods.Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Errorf("base image marker: %w", err)
		}
		if p.Status.Phase == corev1.PodSucceeded {
			break
		}
		if p.Status.Phase == corev1.PodFailed {
			for _, cs := range p.Status.ContainerStatuses {
				if t := cs.State.Terminated; t != nil && t.ExitCode == baseMarkerMissingExit {
					return nil, fmt.Errorf("@base has no %s: %w", sandbox.BaseImageMarkerPath, os.ErrNotExist)
				}
			}
			return nil, errors.New("base image marker: reader pod failed")
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("base image marker: %w", ctx.Err())
		case <-time.After(500 * time.Millisecond):
		}
	}
	rc, err := pods.GetLogs(name, &corev1.PodLogOptions{}).Stream(ctx)
	if err != nil {
		return nil, fmt.Errorf("base image marker: read logs: %w", err)
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, 64<<10))
}
