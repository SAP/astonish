package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/remotecommand"
)

func TestBotHomeRecoveryMissingStorageDoesNotProvision(t *testing.T) {
	for _, mode := range []string{"nil", "reference", "claim", "fence", "malformed", "deleted"} {
		t.Run(mode, func(t *testing.T) {
			b, h := homeBackend(t)
			client := b.client.(*fake.Clientset)
			ctx := context.Background()
			raw, _ := json.Marshal(h)
			cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: botHomeFenceName(h)}, Data: map[string]string{"binding": string(raw), "state": string(botHomeActive), "reservations": "{}"}}
			if mode != "fence" {
				if _, err := client.CoreV1().ConfigMaps(b.cfg.Namespace).Create(ctx, cm, metav1.CreateOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			switch mode {
			case "nil":
				h = nil
			case "reference":
				h.Ref += "-invalid"
			case "claim":
				if err := client.CoreV1().PersistentVolumeClaims(b.cfg.Namespace).Delete(ctx, b.cfg.HomesPVCName, metav1.DeleteOptions{}); err != nil {
					t.Fatal(err)
				}
			case "malformed", "deleted":
				if mode == "malformed" {
					cm.Data["binding"] = "{}"
				} else {
					cm.Data["state"] = string(botHomeDeleted)
				}
				if _, err := client.CoreV1().ConfigMaps(b.cfg.Namespace).Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			client.ClearActions()
			if err := b.RecoverBotHome(ctx, h); err == nil {
				t.Fatal("recovered invalid storage")
			}
			for _, a := range client.Actions() {
				if a.GetVerb() != "get" {
					t.Fatalf("recovery mutated missing storage: %s %s", a.GetVerb(), a.GetResource().Resource)
				}
			}
		})
	}
}

func TestBotHomeRestoredGenerationExactRecovery(t *testing.T) {
	for _, mode := range []string{"success", "missing-subtree", "cleanup", "mutated-mount"} {
		t.Run(mode, func(t *testing.T) {
			b, h := homeBackend(t)
			h.Ref += botHomeRestoreSeparator + uuid.NewString()
			ctx := context.Background()
			client := b.client.(*fake.Clientset)
			raw, _ := json.Marshal(h)
			if _, err := client.CoreV1().ConfigMaps(b.cfg.Namespace).Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: botHomeFenceName(h)}, Data: map[string]string{"binding": string(raw), "state": string(botHomeActive), "reservations": "{}"}}, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
			b.restConfig = &rest.Config{Host: "https://fake.invalid"}
			client.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				p := a.(k8stesting.CreateAction).GetObject().(*corev1.Pod)
				if len(p.Spec.InitContainers) != 0 || len(p.Spec.Volumes) != 1 || !p.Spec.Volumes[0].PersistentVolumeClaim.ReadOnly || !p.Spec.Containers[0].VolumeMounts[0].ReadOnly || p.Spec.Containers[0].VolumeMounts[0].SubPath != "" || p.Spec.Containers[0].VolumeMounts[0].SubPathExpr != "" {
					t.Fatal("recovery can create a subtree")
				}
				p.Status.Phase = corev1.PodRunning
				p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: containerName, Ready: true, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}
				return false, nil, nil
			})
			if mode == "cleanup" {
				client.PrependReactor("delete", "pods", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
					return true, nil, errors.New("cleanup denied")
				})
			}
			if mode == "mutated-mount" {
				client.PrependReactor("get", "pods", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
					obj, err := client.Tracker().Get(corev1.SchemeGroupVersion.WithResource("pods"), b.cfg.Namespace, a.(k8stesting.GetAction).GetName())
					if err != nil {
						return true, nil, err
					}
					p := obj.(*corev1.Pod).DeepCopy()
					p.Spec.Containers[0].VolumeMounts[0].SubPath = h.Scope.Key()
					return true, p, nil
				})
			}
			called := false
			b.execExecutorFactory = func(_ *rest.Config, _ string, u *url.URL) (remoteExecutor, error) {
				called = true
				args := u.Query()["command"]
				if len(args) != 6 || args[2] != "--internal-home-admission" || args[3] != "check" || args[4] != botHomeStorageSubPath(h) || args[5] != botHomeStorageOwner(h) || strings.Contains(strings.Join(args, " "), "mkdir") {
					t.Fatalf("wrong check: %q", args)
				}
				return homeReadExecutor(func(_ context.Context, o remotecommand.StreamOptions) error {
					if mode == "missing-subtree" {
						return errors.New("missing subtree")
					}
					_, err := io.WriteString(o.Stdout, "{\"checked\":true}\n")
					return err
				}), nil
			}
			err := b.RecoverBotHome(ctx, h)
			if (err == nil) != (mode == "success") {
				t.Fatalf("%s: %v", mode, err)
			}
			if mode == "mutated-mount" && called {
				t.Fatal("executed mutated mount")
			}
			pods, err := client.CoreV1().Pods(b.cfg.Namespace).List(ctx, metav1.ListOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if mode != "cleanup" && len(pods.Items) != 0 {
				t.Fatal("helper not joined")
			}
			rs := homeReservations(t, b, h)
			if mode == "cleanup" && len(rs) == 0 {
				t.Fatal("released failed cleanup")
			}
			if mode != "cleanup" && len(rs) != 0 {
				t.Fatal("leaked reservation")
			}
		})
	}
}
func TestBotHomeRejectUnsafeRecoveredPod(t *testing.T) {
	mutations := map[string]func(*corev1.Pod){
		"claim-root":          func(p *corev1.Pod) { p.Spec.Containers[0].VolumeMounts[3].SubPath = "" },
		"traversal":           func(p *corev1.Pod) { p.Spec.Containers[0].VolumeMounts[3].SubPath = "../other/data" },
		"expression":          func(p *corev1.Pod) { p.Spec.Containers[0].VolumeMounts[3].SubPathExpr = "$(OTHER)" },
		"target":              func(p *corev1.Pod) { p.Spec.Containers[0].VolumeMounts[3].MountPath = "/root" },
		"initializer-root":    func(p *corev1.Pod) { p.Spec.InitContainers[0].VolumeMounts[0].SubPath = "" },
		"initializer-missing": func(p *corev1.Pod) { p.Spec.InitContainers = nil },
		"token":               func(p *corev1.Pod) { p.Spec.AutomountServiceAccountToken = botHomeBool(true) },
		"home-env": func(p *corev1.Pod) {
			p.Spec.Containers[0].Env = append(p.Spec.Containers[0].Env, corev1.EnvVar{Name: "HOME", Value: "/tmp"})
		},
		"missing-mode": func(p *corev1.Pod) {
			env := p.Spec.Containers[0].Env
			for i, e := range env {
				if e.Name == "ASTONISH_BOT_HOME" {
					p.Spec.Containers[0].Env = append(env[:i], env[i+1:]...)
					break
				}
			}
		},
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			b, h := homeBackend(t)
			ctx := context.Background()
			spec := sandbox.SessionSpec{SessionID: "unsafe", BotHome: h}
			if _, err := b.CreateSession(ctx, spec); err != nil {
				t.Fatal(err)
			}
			pods := b.client.CoreV1().Pods(b.cfg.Namespace)
			pod, err := pods.Get(ctx, podNameForSession(spec.SessionID), metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			mutate(pod)
			if _, err := pods.Update(ctx, pod, metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			if _, err := b.CreateSession(ctx, spec); err == nil {
				t.Fatal("adopted unsafe retained pod")
			}
			// A running pod must be checked on Start as well as idempotent Create.
			pod.Status.Phase = corev1.PodRunning
			if _, err := pods.UpdateStatus(ctx, pod, metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			if err := b.StartSession(ctx, spec.SessionID); err == nil {
				t.Fatal("started unsafe retained pod")
			}
		})
	}
}

func TestBotHomeCannotUpgradeOrdinarySession(t *testing.T) {
	b, h := homeBackend(t)
	ctx := context.Background()
	if _, err := b.CreateSession(ctx, sandbox.SessionSpec{SessionID: "ordinary"}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.CreateSession(ctx, sandbox.SessionSpec{SessionID: "ordinary", BotHome: h}); err == nil {
		t.Fatal("upgraded ordinary session")
	}
	if _, err := b.client.CoreV1().ConfigMaps(b.cfg.Namespace).Get(ctx, botHomeSessionName("ordinary"), metav1.GetOptions{}); err == nil {
		t.Fatal("ordinary session acquired home metadata")
	}
}

func TestBotHomeCorruptMetadataFailsClosed(t *testing.T) {
	b, h := homeBackend(t)
	ctx := context.Background()
	spec := sandbox.SessionSpec{SessionID: "corrupt", BotHome: h}
	if _, err := b.CreateSession(ctx, spec); err != nil {
		t.Fatal(err)
	}
	cms := b.client.CoreV1().ConfigMaps(b.cfg.Namespace)
	cm, err := cms.Get(ctx, botHomeSessionName(spec.SessionID), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if cm.Immutable == nil || !*cm.Immutable {
		t.Fatal("mutable binding")
	}
	// Fake API allows simulating external backup corruption of immutable metadata.
	cm.Data["binding"] = "{invalid"
	if _, err := cms.Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := b.client.CoreV1().Pods(b.cfg.Namespace).Delete(ctx, podNameForSession(spec.SessionID), metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := b.StartSession(ctx, spec.SessionID); err == nil {
		t.Fatal("recovered corrupt binding")
	}
}
