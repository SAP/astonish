package k8s

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"strings"
	"testing"
)

func TestBotSharedWorkspaceCreateAndRecovery(t *testing.T) {
	for _, mode := range []string{"create", "existing", "missing", "start-existing", "start-missing", "already-exists"} {
		t.Run(mode, func(t *testing.T) {
			b, client := newBackendWithFakeClient(t)
			b.SetFileService(&sandbox.FileServiceClient{}, "files-test", "files", "shared-pvc", nil)
			h, err := b.botStorage.NewSessionBinding(sandbox.BotHomeScope{UserID: uuid.NewString(), BotID: uuid.NewString()}, uuid.NewString(), "")
			if err != nil {
				t.Fatal(err)
			}
			seedProvisionedBotHomeFence(t, b, h)
			ctx := context.Background()
			spec := sandbox.SessionSpec{SessionID: uuid.NewString(), BotHome: h}
			pod, err := b.buildPodManifest(spec)
			if err != nil {
				t.Fatal(err)
			}
			if mode != "create" {
				raw, _ := json.Marshal(h)
				_, err = client.CoreV1().ConfigMaps(b.cfg.Namespace).Create(ctx, &corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{Name: botHomeSessionName(spec.SessionID)},
					Immutable:  botHomeBool(true), Data: map[string]string{"session": spec.SessionID, "binding": string(raw)},
				}, metav1.CreateOptions{})
				if err != nil {
					t.Fatal(err)
				}
				if mode != "already-exists" {
					if err = b.sessions.PutSession(&store.SandboxSession{SessionID: spec.SessionID, Backend: string(sandbox.BackendKindK8s), PodName: pod.Name, TemplateID: sandbox.BaseTemplateID, UpperLayerID: encodePersistedLayerChain(pod.Annotations[annotationLayerChain]), State: store.SandboxSessionStateCreating}); err != nil {
						t.Fatal(err)
					}
				}
				if mode != "missing" && mode != "start-missing" {
					pod.Status.Phase = corev1.PodRunning
					if _, err = client.CoreV1().Pods(b.cfg.Namespace).Create(ctx, pod, metav1.CreateOptions{}); err != nil {
						t.Fatal(err)
					}
				}
			}
			if strings.HasPrefix(mode, "start-") {
				err = b.StartSession(ctx, spec.SessionID)
			} else {
				_, err = b.CreateSession(ctx, spec)
			}
			if err != nil {
				t.Fatalf("%s validated Bot public mount: %v", mode, err)
			}
			got, err := client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, pod.Name, metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if err = b.validatePodBotHome(got, h); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestBotSharedWorkspaceRejectsTamperedRecovery(t *testing.T) {
	mutations := map[string]func(*corev1.Pod){
		"root": func(p *corev1.Pod) {
			p.Spec.Containers[0].VolumeMounts[len(p.Spec.Containers[0].VolumeMounts)-1].SubPath = ""
		},
		"private": func(p *corev1.Pod) {
			p.Spec.Containers[0].VolumeMounts[len(p.Spec.Containers[0].VolumeMounts)-1].SubPath += "/../private"
		},
		"alias": func(p *corev1.Pod) {
			v := p.Spec.Volumes[len(p.Spec.Volumes)-1]
			v.Name = "private-alias"
			p.Spec.Volumes = append(p.Spec.Volumes, v)
			p.Spec.Containers[0].VolumeMounts = append(p.Spec.Containers[0].VolumeMounts, corev1.VolumeMount{Name: v.Name, MountPath: "/private"})
		},
		"duplicate-volume": func(p *corev1.Pod) { p.Spec.Volumes = append(p.Spec.Volumes, p.Spec.Volumes[len(p.Spec.Volumes)-1]) },
		"duplicate-mount": func(p *corev1.Pod) {
			p.Spec.Containers[0].VolumeMounts = append(p.Spec.Containers[0].VolumeMounts, p.Spec.Containers[0].VolumeMounts[len(p.Spec.Containers[0].VolumeMounts)-1])
		},
		"initializer": func(p *corev1.Pod) {
			p.Spec.InitContainers = append(p.Spec.InitContainers, corev1.Container{Name: "untrusted-init", VolumeMounts: []corev1.VolumeMount{p.Spec.Containers[0].VolumeMounts[len(p.Spec.Containers[0].VolumeMounts)-1]}})
		},
		"foreign-claim":  func(p *corev1.Pod) { p.Spec.Volumes[len(p.Spec.Volumes)-1].PersistentVolumeClaim.ClaimName = "foreign" },
		"readonly-claim": func(p *corev1.Pod) { p.Spec.Volumes[len(p.Spec.Volumes)-1].PersistentVolumeClaim.ReadOnly = true },
		"mixed-source": func(p *corev1.Pod) {
			p.Spec.Volumes[len(p.Spec.Volumes)-1].HostPath = &corev1.HostPathVolumeSource{Path: "/private"}
		},
		"annotation": func(p *corev1.Pod) { p.Annotations[annotationBotHome] = "{}" },
		"missing-mount": func(p *corev1.Pod) {
			p.Spec.Containers[0].VolumeMounts = p.Spec.Containers[0].VolumeMounts[:len(p.Spec.Containers[0].VolumeMounts)-1]
		},
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			b, client := newBackendWithFakeClient(t)
			b.SetFileService(&sandbox.FileServiceClient{}, "files-test", "files", "shared-pvc", nil)
			h, err := b.botStorage.NewSessionBinding(sandbox.BotHomeScope{UserID: uuid.NewString(), BotID: uuid.NewString()}, uuid.NewString(), "")
			if err != nil {
				t.Fatal(err)
			}
			seedProvisionedBotHomeFence(t, b, h)
			ctx := context.Background()
			spec := sandbox.SessionSpec{SessionID: uuid.NewString(), BotHome: h}
			if _, err = b.CreateSession(ctx, spec); err != nil {
				t.Fatal(err)
			}
			pod, err := client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, podNameForSession(spec.SessionID), metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if err = b.validatePodSessionWorkspace(pod, nil, nil); err == nil {
				t.Fatal("Bot attachment accepted without trusted retained binding")
			}
			mutate(pod)
			pod.Status.Phase = corev1.PodRunning
			if _, err = client.CoreV1().Pods(b.cfg.Namespace).Update(ctx, pod, metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			if _, err = b.CreateSession(ctx, spec); err == nil {
				t.Fatal("tampered Bot recovery accepted")
			}
			if err = b.StartSession(ctx, spec.SessionID); err == nil {
				t.Fatal("tampered Bot start accepted")
			}
		})
	}
}

func TestSessionWorkspaceMountAndRecovery(t *testing.T) {
	binding := store.FileStorageBinding{Version: 1, Adapter: store.SharedFilesV1, BackendID: "k8s", StorageInstanceID: "files", OrgID: "org", ResourceScope: store.FileResourceTeam, OwnerID: "team", ResourceID: "11111111-1111-4111-8111-111111111111", Generation: "22222222-2222-4222-8222-222222222222"}
	w := &sandbox.SessionWorkspace{Binding: binding, MountPath: "/workspace"}
	b := &K8sBackend{botStorage: &sandbox.BotFileService{Volume: "shared-files", StorageInstanceID: "files"}}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{}}, Spec: corev1.PodSpec{Containers: []corev1.Container{{}}}}
	if err := b.applySessionWorkspace(pod, sandbox.SessionSpec{SessionID: binding.ResourceID, Workspace: w}); err != nil {
		t.Fatal(err)
	}
	m := pod.Spec.Containers[0].VolumeMounts[0]
	if m.SubPath != "v1/orgs/org/teams/team/sessions/"+binding.ResourceID+"/"+binding.Generation+"/public" || m.MountPath != "/astonish/session-workspace" {
		t.Fatalf("mount: %#v", m)
	}
	if len(pod.Spec.InitContainers) != 0 {
		t.Fatal("initializer created")
	}
	if err := b.validatePodSessionWorkspace(pod, w, nil); err != nil {
		t.Fatal(err)
	}
	if err := b.validatePodSessionWorkspace(pod, nil, nil); err == nil {
		t.Fatal("downgrade accepted")
	}
	rec := &store.SandboxSession{UpperLayerID: encodeSessionWorkspaceRecipe("@base,old", w)}
	got, err := persistedSessionWorkspace(rec)
	if err != nil || got == nil || *got != *w || persistedLayerChain(rec) != "@base,old" {
		t.Fatalf("recovery %#v %v", got, err)
	}
	rec.UpperLayerID = encodePersistedLayerChain("@base,legacy")
	got, err = persistedSessionWorkspace(rec)
	if err != nil || got != nil || persistedLayerChain(rec) != "@base,legacy" {
		t.Fatal("legacy changed")
	}
	script := EntrypointScript(EntrypointScriptOptions{})
	if !strings.Contains(script, "mount --bind /astonish/session-workspace") {
		t.Fatal("missing rootfs composition")
	}
}

func TestSessionWorkspaceRejectsTamperedPod(t *testing.T) {
	binding := store.FileStorageBinding{Version: 1, Adapter: store.SharedFilesV1, BackendID: "k8s", StorageInstanceID: "files", OrgID: "org", ResourceScope: store.FileResourceTeam, OwnerID: "team", ResourceID: "11111111-1111-4111-8111-111111111111", Generation: "22222222-2222-4222-8222-222222222222"}
	w := &sandbox.SessionWorkspace{Binding: binding, MountPath: "/work/custom"}
	b := &K8sBackend{botStorage: &sandbox.BotFileService{Volume: "shared-files", StorageInstanceID: "files"}}
	pod := &corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{{}}}}
	if err := b.applySessionWorkspace(pod, sandbox.SessionSpec{SessionID: binding.ResourceID, Workspace: w}); err != nil {
		t.Fatal(err)
	}
	mutations := map[string]func(*corev1.Pod){
		"root":      func(p *corev1.Pod) { p.Spec.Containers[0].VolumeMounts[0].SubPath = "" },
		"private":   func(p *corev1.Pod) { p.Spec.Containers[0].VolumeMounts[0].SubPath += "/../private" },
		"claim":     func(p *corev1.Pod) { p.Spec.Volumes[0].PersistentVolumeClaim.ClaimName = "foreign" },
		"path":      func(p *corev1.Pod) { p.Spec.Containers[0].VolumeMounts[0].MountPath = "/foreign" },
		"env":       func(p *corev1.Pod) { p.Spec.Containers[0].Env[0].Value = "/foreign" },
		"missing":   func(p *corev1.Pod) { p.Spec.Containers[0].VolumeMounts = nil },
		"duplicate": func(p *corev1.Pod) { p.Spec.Containers = append(p.Spec.Containers, p.Spec.Containers[0]) },
		"alias": func(p *corev1.Pod) {
			v := p.Spec.Volumes[0]
			v.Name = "alias"
			p.Spec.Volumes = append(p.Spec.Volumes, v)
		},
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			p := pod.DeepCopy()
			mutate(p)
			if err := b.validatePodSessionWorkspace(p, w, nil); err == nil {
				t.Fatal("tampered pod accepted")
			}
		})
	}
}

func TestK8sManagedOuterSupervisorConfiguration(t *testing.T) {
	for _, managed := range []bool{false, true} {
		for _, runtimeClass := range []string{"", "optional-runtime"} {
			t.Run(fmt.Sprintf("managed=%v/class=%s", managed, runtimeClass), func(t *testing.T) {
				b, client := newBackendWithFakeClient(t)
				b.cfg.Privileged = true
				b.cfg.RuntimeClassName = runtimeClass
				ctx := context.Background()
				token := sandbox.ComputeRunToken{Incarnation: sandbox.ComputeIncarnation(uuid.New())}
				if managed {
					ctx = context.WithValue(ctx, computeRunLaunchKey{}, token)
				}
				id := uuid.NewString()
				if _, err := b.createSessionPod(ctx, sandbox.SessionSpec{SessionID: id}, nil); err != nil {
					t.Fatal(err)
				}
				pod, err := client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, podNameForSession(id), metav1.GetOptions{})
				if err != nil {
					t.Fatal(err)
				}
				if (pod.Spec.RuntimeClassName != nil) != (runtimeClass != "") {
					t.Fatal("runtime placement changed")
				}
				c := pod.Spec.Containers[0]
				if c.SecurityContext == nil || c.SecurityContext.Privileged == nil || !*c.SecurityContext.Privileged {
					t.Fatal("trusted outer privilege missing")
				}
				if managed {
					if pod.Spec.AutomountServiceAccountToken == nil || *pod.Spec.AutomountServiceAccountToken {
						t.Fatal("managed serviceaccount authority exposed")
					}
					if pod.Spec.HostUsers == nil || !*pod.Spec.HostUsers || pod.Spec.HostPID || pod.Spec.HostIPC || pod.Spec.HostNetwork {
						t.Fatal("unsafe managed namespaces")
					}
					if c.SecurityContext.RunAsUser == nil || *c.SecurityContext.RunAsUser != 0 {
						t.Fatal("trusted outer root not pinned")
					}
					env := map[string]string{}
					for _, e := range c.Env {
						env[e.Name] = e.Value
					}
					if env[envSupervisorIncarnation] != uuid.UUID(token.Incarnation).String() || env["ASTONISH_RUN_SUPERVISOR_UID"] != "" || env["ASTONISH_RUN_SUPERVISOR_GID"] != "" {
						t.Fatal("immutable supervisor identity missing")
					}
				} else if pod.Spec.AutomountServiceAccountToken != nil || pod.Spec.HostUsers != nil || c.SecurityContext.RunAsUser != nil {
					t.Fatal("legacy configuration changed")
				}
				for _, v := range pod.Spec.Volumes {
					if v.HostPath != nil {
						t.Fatal("host authority mounted")
					}
				}
			})
		}
	}
}

func TestK8sManagedOuterCgroupPreparation(t *testing.T) {
	script := EntrypointScript(EntrypointScriptOptions{})
	for _, guard := range []string{"supervisor requires outer root", "private pod-local cgroup namespace required", "stat -f -c %T /sys/fs/cgroup", "(umask 077; mkdir /sys/fs/cgroup/astonish-runs)", "containment-probe/cgroup.kill", "--cgroup-root=/sys/fs/cgroup/astonish-runs", "supervisor state exists; physical teardown required"} {
		if !strings.Contains(script, guard) {
			t.Fatalf("missing protected outer guard %q", guard)
		}
	}
	for _, forbidden := range []string{"mount -o remount,rw /sys/fs/cgroup", "cgroup.subtree_control", "chmod 777 /sys/fs/cgroup", "mkdir -p /sys/fs/cgroup/astonish-runs"} {
		if strings.Contains(script, forbidden) {
			t.Fatalf("unsafe outer cgroup repair %q", forbidden)
		}
	}
}
