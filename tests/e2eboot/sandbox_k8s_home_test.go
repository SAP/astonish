//go:build e2e

package e2eboot

import (
	"context"
	"crypto/sha256"
	"fmt"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/sandbox"
	dockerbackend "github.com/SAP/astonish/pkg/sandbox/docker"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
	corev1 "k8s.io/api/core/v1"
	nodev1 "k8s.io/api/node/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRetainedHomeKubernetesInputs(t *testing.T) {
	valid := retainedHomeTestEnv()
	if err := ValidateRetainedHomeKubernetesInputs(func(k string) string { return valid[k] }); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"ASTONISH_E2E_DEDICATED", "ASTONISH_E2E_SANDBOX_NAMESPACE", "ASTONISH_E2E_CONTROL_PLANE_NAMESPACE", "KUBECONFIG", "ASTONISH_E2E_KUBE_CONTEXT", "ASTONISH_SANDBOX_IMAGE", "ASTONISH_E2E_HOMES_PVC"} {
		t.Run("missing-"+key, func(t *testing.T) {
			if err := ValidateRetainedHomeKubernetesInputs(func(k string) string {
				if k == key {
					return ""
				}
				return valid[k]
			}); err == nil {
				t.Fatal("missing release infrastructure accepted")
			}
		})
	}
	for _, pvc := range []string{valid["ASTONISH_E2E_LAYERS_PVC"], valid["ASTONISH_E2E_UPPERS_PVC"]} {
		t.Run(pvc, func(t *testing.T) {
			if err := ValidateRetainedHomeKubernetesInputs(func(k string) string {
				if k == "ASTONISH_E2E_HOMES_PVC" {
					return pvc
				}
				return valid[k]
			}); err == nil {
				t.Fatal("shared claim accepted")
			}
		})
	}
}

func TestRetainedHomeOwnedPodRejectsAmbientCleanup(t *testing.T) {
	id := uuid.NewString()
	home := &sandbox.BotHomeBinding{Scope: sandbox.BotHomeScope{OrgID: "test-org", TeamID: "test-team", UserID: uuid.NewString(), BotID: uuid.NewString()}, Backend: sandbox.BackendKindK8s, Ref: "test-home"}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: DerivePodName(id), Namespace: "dedicated", UID: types.UID("owned-uid")}, Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "session", VolumeMounts: []corev1.VolumeMount{{MountPath: "/mnt/astonish-bot-home", SubPath: home.Scope.Key() + "/data"}}}}}}
	if err := retainedHomeOwnedPod(pod, id, "dedicated", home); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*corev1.Pod){func(p *corev1.Pod) { p.Namespace = "ambient" }, func(p *corev1.Pod) { p.Name = "unrelated" }, func(p *corev1.Pod) { p.UID = "" }, func(p *corev1.Pod) { p.Spec.Containers[0].VolumeMounts[0].SubPath = "foreign/data" }, func(p *corev1.Pod) { p.Spec.Containers[0].VolumeMounts[0].ReadOnly = true }} {
		changed := pod.DeepCopy()
		mutate(changed)
		client := fake.NewSimpleClientset(changed)
		if err := deleteRetainedHomeOwnedPod(context.Background(), client, changed, id, "dedicated", home); err == nil {
			t.Fatal("ambient pod authorized")
		}
		for _, a := range client.Actions() {
			if a.GetVerb() == "delete" {
				t.Fatal("rejected resource reached cleanup")
			}
		}
	}
}

func TestRetainedHomeLifecycleModelRejectsMarkerOnly(t *testing.T) {
	m := &retainedHomeLifecycleModel{calls: 1}
	req := &model.LLMRequest{Contents: []*genai.Content{{Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{ID: "retained-read-1", Response: map[string]any{"content": "LOCAL_SEARCH_RESULT_42"}}}}}}}
	rejected := false
	for _, err := range m.GenerateContent(context.Background(), req, false) {
		rejected = rejected || err != nil
	}
	if !rejected {
		t.Fatal("marker-only fake result accepted")
	}
	if len(RetainedHomeFixtureBytes) != 165 {
		t.Fatal("exact fixture changed")
	}
}

func TestRetainedHomeLifecycleModelAcceptsActualCompleteRead(t *testing.T) {
	m := &retainedHomeLifecycleModel{calls: 1}
	req := &model.LLMRequest{Contents: []*genai.Content{{Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{ID: "retained-read-1", Response: map[string]any{"content": "1: " + RetainedHomeFixtureBytes}}}}}}}
	accepted := false
	for response, err := range m.GenerateContent(context.Background(), req, false) {
		if err != nil {
			t.Fatal(err)
		}
		accepted = response != nil && response.Content != nil
	}
	if !accepted {
		t.Fatal("actual complete read did not advance to typed question")
	}
}

func TestRetainedHomeLifecycleGuardMissingAuthority(t *testing.T) {
	g := retainedHomeLifecycleGuard{}
	if err := g.check(context.Background()); err != store.ErrBotForbidden {
		t.Fatalf("missing budget/authority accepted: %v", err)
	}
}

func TestRetainedHomeArchiveFixtureExactDigest(t *testing.T) {
	m := &sandbox.BotHomeArchiveManifest{Version: 1, Binding: strings.Repeat("a", 64), Entries: []sandbox.BotHomeArchiveEntry{
		{Root: sandbox.BotHomeArchiveHome, Path: "outputs", Directory: true, Mode: 0700},
		{Root: sandbox.BotHomeArchiveHome, Path: retainedHomeFixturePath, Size: int64(len(RetainedHomeFixtureBytes)), SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(RetainedHomeFixtureBytes))), Mode: 0600},
	}}
	if err := retainedHomeArchiveFixture(m); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*sandbox.BotHomeArchiveManifest){
		func(m *sandbox.BotHomeArchiveManifest) { m.Entries[1].Size-- },
		func(m *sandbox.BotHomeArchiveManifest) { m.Entries[1].SHA256 = strings.Repeat("b", 64) },
		func(m *sandbox.BotHomeArchiveManifest) { m.Entries[1].Path = "outputs/other.txt" },
	} {
		changed := *m
		changed.Entries = append([]sandbox.BotHomeArchiveEntry(nil), m.Entries...)
		mutate(&changed)
		if err := retainedHomeArchiveFixture(&changed); err == nil {
			t.Fatal("incomplete/foreign fixture accepted")
		}
	}
}

func TestRetainedHomeOwnedPodDeleteUIDPrecondition(t *testing.T) {
	id := uuid.NewString()
	home := &sandbox.BotHomeBinding{Scope: sandbox.BotHomeScope{UserID: uuid.NewString(), BotID: uuid.NewString()}, Backend: sandbox.BackendKindK8s, Ref: "owned"}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: DerivePodName(id), Namespace: "dedicated", UID: types.UID("owned-uid")}, Spec: corev1.PodSpec{Containers: []corev1.Container{{VolumeMounts: []corev1.VolumeMount{{MountPath: "/mnt/astonish-bot-home", SubPath: home.Scope.Key() + "/data"}}}}}}
	client := fake.NewSimpleClientset(pod)
	if err := deleteRetainedHomeOwnedPod(context.Background(), client, pod, id, "dedicated", home); err != nil {
		t.Fatal(err)
	}
	if len(client.Actions()) != 1 {
		t.Fatalf("unexpected cleanup actions: %+v", client.Actions())
	}
	a := client.Actions()[0].(k8stesting.DeleteAction)
	o := a.GetDeleteOptions()
	if a.GetNamespace() != "dedicated" || a.GetName() != pod.Name || o.Preconditions == nil || o.Preconditions.UID == nil || *o.Preconditions.UID != pod.UID {
		t.Fatal("delete lacked exact namespace/name/UID fencing")
	}
}

func TestRetainedHomeLifecycleNoGenerationHasNoFallback(t *testing.T) {
	for _, err := range (retainedHomeNoGeneration{}).GenerateContent(context.Background(), &model.LLMRequest{}, false) {
		if err == nil || !strings.Contains(err.Error(), "must not generate") {
			t.Fatalf("unexpected generation: %v", err)
		}
	}
}

func TestSharedKubernetesAcceptancePreflight(t *testing.T) {
	valid := map[string]string{
		"ASTONISH_E2E_DEDICATED": "1", "ASTONISH_BOTS_K8S_ISOLATED": "1", "KUBECONFIG": "/dedicated/kubeconfig", "ASTONISH_BOTS_K8S_CONTEXT": "dedicated",
		"ASTONISH_E2E_SANDBOX_NAMESPACE": "dedicated-files", "ASTONISH_E2E_CONTROL_PLANE_NAMESPACE": "dedicated-files", "ASTONISH_E2E_HOMES_PVC": "shared-files",
		"ASTONISH_E2E_LAYERS_PVC": "layers", "ASTONISH_E2E_UPPERS_PVC": "uppers", "ASTONISH_E2E_RUNTIME_CLASS": "delegated", "ASTONISH_SANDBOX_IMAGE": "candidate@sha256:abc",
		"ASTONISH_E2E_RUNTIME_CONTAINMENT": "protected-supervisor",
	}
	get := func(k string) string { return valid[k] }
	cfg, err := sharedKubernetesAcceptanceConfig(get)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.PrivilegedPods || cfg.HostUsers == nil || !*cfg.HostUsers || cfg.Context != "dedicated" {
		t.Fatal("containment/context weakened")
	}
	for key := range valid {
		if key == "ASTONISH_E2E_RUNTIME_CLASS" {
			continue
		}
		t.Run("missing-"+key, func(t *testing.T) {
			_, err := sharedKubernetesAcceptanceConfig(func(k string) string {
				if k == key {
					return ""
				}
				return valid[k]
			})
			if err == nil {
				t.Fatal("missing prerequisite accepted")
			}
		})
	}
	cfg, err = sharedKubernetesAcceptanceConfig(func(k string) string {
		if k == "ASTONISH_E2E_RUNTIME_CLASS" {
			return ""
		}
		return valid[k]
	})
	if err != nil || cfg.RuntimeClassName != "" {
		t.Fatalf("default runtime rejected: %v", err)
	}
	for key, value := range map[string]string{"ASTONISH_E2E_CONTROL_PLANE_NAMESPACE": "foreign", "ASTONISH_E2E_HOMES_PVC": "layers", "ASTONISH_E2E_RUNTIME_CONTAINMENT": "privileged", "ASTONISH_E2E_RUNTIME_CLASS": "../../ambient", "KUBECONFIG": "relative"} {
		t.Run("unsafe-"+key, func(t *testing.T) {
			_, err := sharedKubernetesAcceptanceConfig(func(k string) string {
				if k == key {
					return value
				}
				return valid[k]
			})
			if err == nil {
				t.Fatal("unsafe prerequisite accepted")
			}
		})
	}
}

func TestSharedKubernetesDriverBlocksWithoutAuthentication(t *testing.T) {
	// This verifies Python's public preflight without invoking any actual cluster.
	script := `import importlib.util, pathlib, tempfile
from unittest import mock
p=pathlib.Path('bots_acceptance_driver.py')
s=importlib.util.spec_from_file_location('driver',p); d=importlib.util.module_from_spec(s); s.loader.exec_module(d)
with mock.patch.object(d.subprocess,'run',side_effect=AssertionError('cluster call forbidden')):
 assert d.shared_kubernetes_preflight({})
with tempfile.NamedTemporaryFile() as f:
 env=dict(KUBECONFIG=f.name, PATH='/usr/bin', ASTONISH_BOTS_K8S_CONTEXT='dedicated', ASTONISH_E2E_SANDBOX_NAMESPACE='dedicated', ASTONISH_E2E_CONTROL_PLANE_NAMESPACE='dedicated', ASTONISH_E2E_HOMES_PVC='files', ASTONISH_E2E_LAYERS_PVC='layers', ASTONISH_E2E_UPPERS_PVC='uppers', ASTONISH_E2E_RUNTIME_CLASS='delegated', ASTONISH_SANDBOX_IMAGE='candidate', ASTONISH_E2E_FILE_SERVICE_IMAGE='candidate-files', ASTONISH_E2E_ARCH='amd64', ASTONISH_E2E_DEDICATED='1', ASTONISH_BOTS_K8S_ISOLATED='1', ASTONISH_E2E_RUNTIME_CONTAINMENT='protected-supervisor')
 with mock.patch.object(d.shutil,'which',return_value='/usr/bin/kubectl'), mock.patch.object(d.subprocess,'run',return_value=type('P',(),dict(returncode=1,stderr='Unauthorized',stdout=''))()) as run:
  assert 'Unauthorized' in str(d.shared_kubernetes_preflight(env))
  assert run.call_count==1
  assert run.call_args.args[0][-4:] == ['get','namespace','dedicated','-o=json']
`
	cmd := exec.CommandContext(t.Context(), "python3", "-B", "-c", script)
	cmd.Dir = filepath.Dir("bots_acceptance_driver.py")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Python preflight regression: %s %v", out, err)
	}
}

func TestSharedKubernetesAcceptanceReadOnlyClusterPreflight(t *testing.T) {
	cfg := config.SandboxKubernetesConfig{Namespace: "dedicated", HomesPVCName: "files", LayersPVCName: "layers", UppersPVCName: "uppers", RuntimeClassName: "delegated"}
	for _, scenario := range []string{"valid", "unauthorized", "unlabelled", "rwo", "unbound"} {
		t.Run(scenario, func(t *testing.T) {
			client := fake.NewSimpleClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: cfg.Namespace, Labels: map[string]string{"astonish.acceptance.dedicated": "true"}}}, &nodev1.RuntimeClass{ObjectMeta: metav1.ObjectMeta{Name: cfg.RuntimeClassName}, Handler: "delegated"})
			if scenario == "unauthorized" {
				client.PrependReactor("get", "namespaces", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, fmt.Errorf("Unauthorized") })
			}
			if scenario == "unlabelled" {
				ns, _ := client.CoreV1().Namespaces().Get(t.Context(), cfg.Namespace, metav1.GetOptions{})
				ns.Labels = nil
				_, _ = client.CoreV1().Namespaces().Update(t.Context(), ns, metav1.UpdateOptions{})
			}
			for _, name := range []string{"files", "layers", "uppers"} {
				pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: cfg.Namespace}, Spec: corev1.PersistentVolumeClaimSpec{AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany}}, Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound}}
				if scenario == "rwo" {
					pvc.Spec.AccessModes = []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}
				}
				if scenario == "unbound" {
					pvc.Status.Phase = corev1.ClaimPending
				}
				_, _ = client.CoreV1().PersistentVolumeClaims(cfg.Namespace).Create(t.Context(), pvc, metav1.CreateOptions{})
			}
			client.ClearActions()
			err := checkSharedKubernetesAcceptanceCluster(t.Context(), client, cfg)
			if (err == nil) != (scenario == "valid") {
				t.Fatalf("scenario %s: %v", scenario, err)
			}
			for _, action := range client.Actions() {
				if action.GetVerb() != "get" {
					t.Fatalf("preflight wrote to cluster: %v", action)
				}
			}
		})
	}
}

// These assertions exercise the entire common harness contract, not a fake
// runtime. Optional capabilities remain optional on production Backend.
var _ sharedAcceptanceBackend = sharedKubernetesBackend{}
var _ sharedAcceptanceBackend = (*dockerbackend.DockerBackend)(nil)

func TestSharedKubernetesAcceptanceOptionalRuntimeClass(t *testing.T) {
	for _, name := range []string{"", "optional-runtime"} {
		t.Run(name, func(t *testing.T) {
			cfg := config.SandboxKubernetesConfig{Namespace: "dedicated", HomesPVCName: "files", LayersPVCName: "layers", UppersPVCName: "uppers", RuntimeClassName: name}
			client := fake.NewSimpleClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: cfg.Namespace, Labels: map[string]string{"astonish.acceptance.dedicated": "true"}}})
			for _, claim := range []string{"files", "layers", "uppers"} {
				_, err := client.CoreV1().PersistentVolumeClaims(cfg.Namespace).Create(t.Context(), &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: claim}, Spec: corev1.PersistentVolumeClaimSpec{AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany}}, Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound}}, metav1.CreateOptions{})
				if err != nil {
					t.Fatal(err)
				}
			}
			err := checkSharedKubernetesAcceptanceCluster(t.Context(), client, cfg)
			if (err != nil) != (name != "") {
				t.Fatalf("optional RuntimeClass probe: %v", err)
			}
			count := 0
			for _, a := range client.Actions() {
				if a.GetResource().Resource == "runtimeclasses" {
					count++
				}
			}
			if count != map[bool]int{true: 1, false: 0}[name != ""] {
				t.Fatal("probed absent runtime class")
			}
		})
	}
}
