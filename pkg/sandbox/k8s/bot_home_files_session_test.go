package k8s

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
)

// Retained for compiled workspace tests outside the selected Files gate. This
// fixture creates compute explicitly; no file operation provisions it.
func warmHomeFilesFixture(t *testing.T) (*K8sBackend, *sandbox.BotHomeBinding, *fake.Clientset) {
	t.Helper()
	b, h := sharedHomeFilesBackend(t, func(http.ResponseWriter, *http.Request, *bufio.Reader, sandbox.FileServiceGrant) {
		t.Error("workspace fixture unexpectedly dispatched public storage")
	})
	client := b.client.(*fake.Clientset)
	t.Cleanup(client.ClearActions)
	if _, err := b.CreateSession(t.Context(), sandbox.SessionSpec{SessionID: "canonical", BotHome: h, TemplateID: sandbox.BaseTemplateID}); err != nil {
		t.Fatal(err)
	}
	pod, err := client.CoreV1().Pods(b.cfg.Namespace).Get(t.Context(), podNameForSession("canonical"), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	pod.UID = "physical-session"
	pod.Status.Phase = corev1.PodRunning
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: containerName, Ready: true, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}
	if _, err = client.CoreV1().Pods(b.cfg.Namespace).Update(t.Context(), pod, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err = b.BindBotHomeSession(h, "canonical"); err != nil {
		t.Fatal(err)
	}
	b.restConfig = &rest.Config{Host: "https://fake.invalid"}
	client.ClearActions()
	return b, h, client
}

func TestBotHomeSessionCancellationBeforeStorage(t *testing.T) {
	for _, configured := range []bool{false, true} {
		t.Run(map[bool]string{false: "unconfigured", true: "configured"}[configured], func(t *testing.T) {
			b := &K8sBackend{}
			var calls atomic.Int32
			if configured {
				b, _ = sharedHomeFilesBackend(t, func(http.ResponseWriter, *http.Request, *bufio.Reader, sandbox.FileServiceGrant) {
					calls.Add(1)
					t.Error("cancelled provisioning reached storage")
				})
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			scope := sandbox.BotHomeScope{UserID: "owner", BotID: "bot"}
			if h, err := b.EnsureBotHomeSession(ctx, scope, "session"); !errors.Is(err, context.Canceled) || h != nil {
				t.Fatalf("cancelled session provisioning: %v %v", h, err)
			}
			if h, err := b.EnsureBotHome(ctx, scope); !errors.Is(err, context.Canceled) || h != nil {
				t.Fatalf("cancelled home provisioning: %v %v", h, err)
			}
			if calls.Load() != 0 {
				t.Fatal("cancelled request performed storage I/O")
			}
		})
	}
}

// File requests never inspect, attach to or own canonical compute, even when it
// exists. Compute admission and its public-only storage scope are separate.
func TestBotHomeFilesWarmNoHelperOrSessionDelete(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		t.Run(map[bool]string{false: "read", true: "cancel"}[cancelled], func(t *testing.T) {
			var calls atomic.Int32
			b, h := sharedHomeFilesBackend(t, func(w http.ResponseWriter, r *http.Request, _ *bufio.Reader, g sandbox.FileServiceGrant) {
				calls.Add(1)
				sharedHomeFrame(w, 1, []byte("{\"path\":\"x\",\"size_bytes\":2}\n"))
				_ = http.NewResponseController(w).Flush()
				if cancelled {
					_, _ = io.Copy(io.Discard, r.Body)
					return
				}
				sharedHomeFrame(w, 1, []byte("ok"))
				sharedHomeTerminal(w, g, sandbox.FileServiceDurable)
			})
			if err := b.BindBotHomeSession(h, "canonical"); err != nil {
				t.Fatal(err)
			}
			client := b.client.(*fake.Clientset)
			pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: podNameForSession("canonical"), Namespace: b.cfg.Namespace, UID: "physical-session"}, Status: corev1.PodStatus{Phase: corev1.PodRunning}}
			if err := client.Tracker().Add(pod); err != nil {
				t.Fatal(err)
			}
			// Provisioning initializes the admission ledger; measure file I/O only.
			client.ClearActions()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			stream, err := b.OpenBotHomeFile(ctx, h, "x", store.BotFileRange{})
			if err != nil {
				t.Fatal(err)
			}
			if cancelled {
				cancel()
			} else {
				raw, err := io.ReadAll(stream)
				if err != nil || string(raw) != "ok" {
					t.Fatalf("%q %v", raw, err)
				}
			}
			closeErr := stream.Close()
			if cancelled && closeErr == nil {
				t.Fatal("cancelled stream lost terminal failure")
			}
			if err := stream.Close(); !errors.Is(err, closeErr) {
				t.Fatalf("close changed terminal: %v -> %v", closeErr, err)
			}
			if calls.Load() != 1 {
				t.Fatal("stream replayed")
			}
			obj, err := client.Tracker().Get(corev1.SchemeGroupVersion.WithResource("pods"), b.cfg.Namespace, pod.Name)
			if err != nil || obj.(*corev1.Pod).UID != pod.UID {
				t.Fatalf("file close changed compute: %v", err)
			}
			if value, ok := b.botFileSessions.Load(*h); !ok || value != "canonical" {
				t.Fatal("file close released session binding")
			}
			if len(client.Actions()) != 0 {
				t.Fatalf("files inspected or mutated compute: %+v", client.Actions())
			}
		})
	}
}

// Previously file reads checked executor UID/scope and fell back to helpers on
// absence. Those checks now guard executor admission only; file access is always
// scoped signed HTTP, never a fallback triggered by a compute error.
func TestBotHomeFilesWarmRejectChangedTarget(t *testing.T) {
	for _, mode := range []string{"scope", "duplicate", "missing", "scope-shadow", "private-root", "shared-root", "claim-alias", "init-mount", "metadata"} {
		t.Run(mode, func(t *testing.T) {
			b, h := sharedHomeFilesBackend(t, func(w http.ResponseWriter, _ *http.Request, _ *bufio.Reader, g sandbox.FileServiceGrant) {
				sharedHomeFrame(w, 1, []byte("{\"path\":\"x\",\"size_bytes\":2}\n"))
				sharedHomeTerminal(w, g, sandbox.FileServiceDurable)
			})
			pod, err := b.buildPodManifest(sandbox.SessionSpec{SessionID: "canonical", BotHome: h, TemplateID: sandbox.BaseTemplateID})
			if err != nil {
				t.Fatal(err)
			}
			if err := b.validatePodBotHome(pod, h); err != nil {
				t.Fatalf("valid public executor rejected: %v", err)
			}
			index := -1
			for i, m := range pod.Spec.Containers[0].VolumeMounts {
				if m.Name == volumeBotHome {
					index = i
				}
			}
			if index < 0 {
				t.Fatal("missing public executor mount")
			}
			public, err := b.botStorage.PublicSubpath(h)
			if err != nil {
				t.Fatal(err)
			}
			if pod.Spec.Containers[0].VolumeMounts[index].SubPath != public {
				t.Fatal("executor not public-scoped")
			}
			switch mode {
			case "scope":
				pod.Spec.Containers[0].VolumeMounts[index].SubPath = "foreign/public"
			case "duplicate":
				pod.Spec.Containers[0].VolumeMounts = append(pod.Spec.Containers[0].VolumeMounts, pod.Spec.Containers[0].VolumeMounts[index])
			case "missing":
				pod.Spec.Containers[0].VolumeMounts = append(pod.Spec.Containers[0].VolumeMounts[:index], pod.Spec.Containers[0].VolumeMounts[index+1:]...)
			case "scope-shadow":
				pod.Spec.Containers[0].VolumeMounts[index].SubPathExpr = "$(FOREIGN)"
			case "private-root":
				pod.Spec.Containers[0].VolumeMounts[index].SubPath = public[:len(public)-len("public")] + "private"
			case "shared-root":
				pod.Spec.Containers[0].VolumeMounts[index].SubPath = ""
			case "claim-alias":
				pod.Spec.Volumes = append(pod.Spec.Volumes, corev1.Volume{Name: "alias", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: b.botStorage.Volume}}})
			case "init-mount":
				pod.Spec.InitContainers = append(pod.Spec.InitContainers, corev1.Container{Name: "unsafe", VolumeMounts: []corev1.VolumeMount{pod.Spec.Containers[0].VolumeMounts[index]}})
			case "metadata":
				pod.Annotations[annotationBotHome] = "foreign"
			}
			if err := b.validatePodBotHome(pod, h); err == nil {
				t.Fatal("unsafe executor scope accepted")
			}
			// Unsafe or missing compute does not change storage authority or trigger exec.
			if err := b.BindBotHomeSession(h, "canonical"); err != nil {
				t.Fatal(err)
			}
			if err := b.client.(*fake.Clientset).Tracker().Add(pod); err != nil {
				t.Fatal(err)
			}
			if _, err := b.StatBotHomeFile(t.Context(), h, "x"); err != nil {
				t.Fatalf("files depended on unsafe compute: %v", err)
			}
		})
	}
}

func TestBotHomeFilesWarmBindingCapability(t *testing.T) {
	b, h := sharedHomeFilesBackend(t, func(http.ResponseWriter, *http.Request, *bufio.Reader, sandbox.FileServiceGrant) {
		t.Error("binding dispatched storage")
	})
	binder, ok := any(b).(interface {
		BindBotHomeSession(*sandbox.BotHomeBinding, string) error
	})
	if !ok {
		t.Fatal("missing trusted canonical Home session binding")
	}
	if err := binder.BindBotHomeSession(h, "canonical"); err != nil {
		t.Fatal(err)
	}
	if err := binder.BindBotHomeSession(h, "canonical"); err != nil {
		t.Fatal(err)
	}
	if err := binder.BindBotHomeSession(h, "other"); err == nil {
		t.Fatal("binding changed")
	}
	forged := h.Clone()
	forged.Scope.UserID = "foreign"
	if err := binder.BindBotHomeSession(forged, "canonical"); err == nil {
		t.Fatal("forged owner bound")
	}
	if err := binder.BindBotHomeSession(nil, "canonical"); err == nil {
		t.Fatal("nil Home bound")
	}
	if err := binder.BindBotHomeSession(h, ""); err == nil {
		t.Fatal("empty canonical ID bound")
	}
}

// Kubernetes rejects label values over 63 bytes; the full sha256 hex digest
// is 64. The Kubernetes executor labels must stay valid and deterministic.
func TestBotExecutorLabelsKubernetesValid(t *testing.T) {
	r := store.BotExecutorReservation{Generation: uuid.New(), BotID: uuid.New(), RunID: uuid.New(), Fence: 3, WorkerID: "w", CanonicalSessionID: "s"}
	labels := sandbox.BotExecutorLabelsKubernetes(r)
	for k, v := range labels {
		if errs := validation.IsValidLabelValue(v); len(errs) != 0 {
			t.Fatalf("%s=%q invalid: %v", k, v, errs)
		}
	}
	full := sandbox.BotExecutorLabels(r)["astonish.io/bot-executor-reservation"]
	if got := labels["astonish.io/bot-executor-reservation"]; got != full[:62] || got != sandbox.BotExecutorLabelsKubernetes(r)["astonish.io/bot-executor-reservation"] {
		t.Fatalf("reservation label not a deterministic digest prefix: %q", got)
	}
}
