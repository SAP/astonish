// Package k8s — session lifecycle tests.
//
// These tests use k8s.io/client-go/kubernetes/fake to stand up an in-
// memory API server and exercise the K8sBackend lifecycle methods end-
// to-end. They cover:
//
//   - CreateSession: pod manifest shape (labels, annotations, volumes,
//                    runtime class, env vars), registry persistence
//                    (backend tag, pod_name, node_name), idempotency.
//   - SessionState:  pending/running/ready/absent mapping, evicted row.
//   - StopSession:   pod deletion + state=evicted bookkeeping.
//   - DestroySession: pod deletion + registry drain; idempotent on
//                     absent sessions.
//   - ListSessions:  label-selector dispatch + filter-side state match.
//
// The fake clientset does not run admission/defaulting logic, so these
// tests deliberately assert on the shape we submit (the pod the backend
// sent to Create) rather than on any server-applied fields.

package k8s

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	clientgotesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/remotecommand"
	k8sexec "k8s.io/client-go/util/exec"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
)

func TestBotRunExecutorAdmittedTemplate(t *testing.T) {
	for _, mode := range []string{"compatible", "default-base-chain", "explicit-template-nil-chain", "template", "chain", "unknown-chain", "owner", "home", "pod-name", "reserved-env", "missing-admission"} {
		t.Run(mode, func(t *testing.T) {
			b, h := homeBackend(t)
			b.restConfig = &rest.Config{Host: "https://fake.invalid"}
			botID := uuid.New()
			h.Scope.BotID = botID.String()
			h, err := b.EnsureBotHome(t.Context(), h.Scope)
			if err != nil {
				t.Fatal(err)
			}
			r := store.BotExecutorReservation{BotID: botID, RunID: uuid.New(), Generation: uuid.New(), Fence: 1, WorkerID: "worker", CanonicalSessionID: "canonical", Home: store.BotHomeBinding{Backend: string(h.Backend), StorageKey: h.Ref}, HomeScope: store.BotExecutorHomeScope{OrgID: h.Scope.OrgID, TeamID: h.Scope.TeamID, UserID: h.Scope.UserID, BotID: h.Scope.BotID}}
			spec := sandbox.SessionSpec{SessionID: r.CanonicalSessionID, BotHome: h, UserID: h.Scope.UserID, TemplateID: "base", LayerChain: []string{"base", "team"}, Env: map[string]string{"FRESH": "authorized"}, Limits: sandbox.ResourceLimits{CPUs: 2, MemoryMiB: 1024}, Labels: map[string]string{"fresh": "yes"}}
			wantChain := "base,team"
			switch mode {
			case "default-base-chain":
				spec.TemplateID = ""
				spec.LayerChain = nil
				wantChain = sandbox.BaseTemplateID
			case "explicit-template-nil-chain":
				spec.TemplateID = "team"
				spec.LayerChain = nil
				wantChain = "team"
			}
			if _, err := b.CreateSession(t.Context(), spec); err != nil {
				t.Fatal(err)
			}
			if err := b.client.CoreV1().Pods(b.cfg.Namespace).Delete(t.Context(), podNameForSession(spec.SessionID), metav1.DeleteOptions{}); err != nil {
				t.Fatal(err)
			}
			rec, err := b.sessions.GetSession(spec.SessionID)
			if err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "template":
				spec.TemplateID = "new"
			case "chain":
				spec.LayerChain = []string{"team", "base"}
			case "unknown-chain":
				rec.UpperLayerID = ""
			case "owner":
				rec.CreatedBy = "foreign"
			case "home":
				rec.SessionID = spec.SessionID
				spec.BotHome = h.Clone()
				spec.BotHome.Ref = "foreign"
			case "reserved-env":
				spec.Env["ASTONISH_LAYER_CHAIN"] = "foreign"
			case "pod-name":
				rec.PodName = "foreign"
			}
			if err := b.sessions.PutSession(rec); err != nil {
				t.Fatal(err)
			}
			client := b.client.(*fake.Clientset)
			client.ClearActions()
			client.PrependReactor("create", "pods", func(a clientgotesting.Action) (bool, runtime.Object, error) {
				p := a.(clientgotesting.CreateAction).GetObject().(*corev1.Pod)
				p.UID = types.UID("fresh-uid")
				return false, nil, nil
			})
			ctx := sandbox.WithBotExecutorSessionSpec(t.Context(), spec)
			if mode == "missing-admission" {
				ctx = t.Context()
			}
			// Home mismatch is represented by the predecessor's metadata, not a
			// caller-supplied binding (the reservation supplies launch authority).
			if mode == "home" {
				cm, err := client.CoreV1().ConfigMaps(b.cfg.Namespace).Get(t.Context(), botHomeSessionName(spec.SessionID), metav1.GetOptions{})
				if err != nil {
					t.Fatal(err)
				}
				cm.Data["binding"] = strings.Replace(cm.Data["binding"], h.Ref, "foreign", 1)
				if _, err := client.CoreV1().ConfigMaps(b.cfg.Namespace).Update(t.Context(), cm, metav1.UpdateOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			committed := false
			identity, err := b.PrepareBotRunExecutor(ctx, r, func(submit func() (*store.BotExecutorIdentity, error)) (*store.BotExecutorIdentity, error) {
				committed = true
				return submit()
			})
			allowed := mode == "compatible" || mode == "default-base-chain" || mode == "explicit-template-nil-chain"
			if !allowed {
				// A deterministic incompatibility must fail before the durable
				// SQL Submitted commit callback runs, so no identityless
				// Submitted/Revoking barrier is left behind.
				if err == nil || identity != nil || committed {
					t.Fatalf("incompatible recipe accepted or entered SQL commit: %+v %v committed=%v", identity, err, committed)
				}
				for _, a := range client.Actions() {
					if a.GetVerb() == "create" && a.GetResource().Resource == "pods" {
						t.Fatal("rejected recipe created compute")
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !committed {
				t.Fatal("admitted recipe never entered the SQL commit callback")
			}
			p, err := client.CoreV1().Pods(b.cfg.Namespace).Get(t.Context(), identity.ResourceName, metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if p.Annotations[annotationLayerChain] != wantChain || p.Labels["fresh"] != "yes" || p.Labels["astonish.io/bot-executor-generation"] != r.Generation.String() {
				t.Fatalf("admitted recipe overwritten: chain=%q want=%q", p.Annotations[annotationLayerChain], wantChain)
			}
			found := false
			for _, env := range p.Spec.Containers[0].Env {
				if env.Name == "FRESH" && env.Value == "authorized" {
					found = true
				}
			}
			if !found || p.Spec.Containers[0].Resources.Limits.Cpu().MilliValue() != 2000 || p.Spec.Containers[0].Resources.Limits.Memory().Value() != 1024*1024*1024 {
				t.Fatalf("fresh environment or limits lost: env=%+v resources=%+v", p.Spec.Containers[0].Env, p.Spec.Containers[0].Resources)
			}
		})
	}
}

// Two sequential tool-backed generations using exactly the defaults the lazy
// pool's GetOrCreateWithTemplate produces — a template name and a nil layer
// chain — must both be admitted, with exact teardown between them. This is the
// regression where a normal second run was rejected against the predecessor's
// normalized recipe and left an identityless Submitted record behind.
func TestBotRunExecutorSequentialLazyPoolDefaults(t *testing.T) {
	for _, template := range []string{"", "team"} {
		name := template
		if name == "" {
			name = "empty-base-default"
		}
		t.Run(name, func(t *testing.T) {
			b, h := homeBackend(t)
			b.restConfig = &rest.Config{Host: "https://fake.invalid"}
			botID := uuid.New()
			h.Scope.BotID = botID.String()
			h, err := b.EnsureBotHome(t.Context(), h.Scope)
			if err != nil {
				t.Fatal(err)
			}
			client := b.client.(*fake.Clientset)
			created := 0
			client.PrependReactor("create", "pods", func(a clientgotesting.Action) (bool, runtime.Object, error) {
				p := a.(clientgotesting.CreateAction).GetObject().(*corev1.Pod)
				created++
				p.UID = types.UID(fmt.Sprintf("uid-%d", created))
				return false, nil, nil
			})
			wantChain := sandbox.BaseTemplateID
			if template != "" {
				wantChain = template
			}
			for fence := int64(1); fence <= 2; fence++ {
				r := store.BotExecutorReservation{BotID: botID, RunID: uuid.New(), Generation: uuid.New(), Fence: fence, WorkerID: "worker", CanonicalSessionID: "canonical", Home: store.BotHomeBinding{Backend: string(h.Backend), StorageKey: h.Ref}, HomeScope: store.BotExecutorHomeScope{OrgID: h.Scope.OrgID, TeamID: h.Scope.TeamID, UserID: h.Scope.UserID, BotID: h.Scope.BotID}}
				spec := sandbox.SessionSpec{TemplateID: template, Env: map[string]string{"FRESH": "authorized"}, Limits: sandbox.ResourceLimits{CPUs: 1, MemoryMiB: 512}}
				committed := false
				identity, err := b.PrepareBotRunExecutor(sandbox.WithBotExecutorSessionSpec(t.Context(), spec), r, func(submit func() (*store.BotExecutorIdentity, error)) (*store.BotExecutorIdentity, error) {
					committed = true
					return submit()
				})
				if err != nil || identity == nil || !committed {
					t.Fatalf("generation %d prepare: %+v %v committed=%v", fence, identity, err, committed)
				}
				if identity.ResourceID != fmt.Sprintf("uid-%d", fence) {
					t.Fatalf("generation %d identity: %+v", fence, identity)
				}
				pod, err := client.CoreV1().Pods(b.cfg.Namespace).Get(t.Context(), identity.ResourceName, metav1.GetOptions{})
				if err != nil {
					t.Fatal(err)
				}
				if got := pod.Annotations[annotationLayerChain]; got != wantChain {
					t.Fatalf("generation %d chain = %q, want %q", fence, got, wantChain)
				}
				if err := b.RevokeBotRunExecutor(t.Context(), *identity); err != nil {
					t.Fatalf("generation %d revoke: %v", fence, err)
				}
				if _, err := client.CoreV1().Pods(b.cfg.Namespace).Get(t.Context(), identity.ResourceName, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
					t.Fatalf("generation %d compute retained after revoke: %v", fence, err)
				}
			}
			if created != 2 {
				t.Fatalf("created %d pods, want exactly two sequential generations", created)
			}
		})
	}
}

// newBackendWithFakeClient returns a K8sBackend wired to a fresh in-
// memory API server and the standard test registry.
func newBackendWithFakeClient(t *testing.T, seed ...runtime.Object) (*K8sBackend, kubernetes.Interface) {
	t.Helper()
	cs := fake.NewSimpleClientset(seed...)
	b, err := New(Config{
		Client:   cs,
		Sessions: newRegistry(t),
	})
	if err != nil {
		t.Fatalf("k8s.New: %v", err)
	}
	return b, cs
}

// ---------------------------------------------------------------------------
// buildPodManifest
// ---------------------------------------------------------------------------

func TestBuildPodManifest_LabelsAndAnnotations(t *testing.T) {
	b, _ := newBackendWithFakeClient(t)
	pod, err := b.buildPodManifest(sandbox.SessionSpec{
		SessionID:  "sess-abc-001",
		TemplateID: "python-dev",
		OrgSlug:    "acme",
		TeamSlug:   "data",
		UserID:     "user-42",
		LayerChain: []string{"layer-a", "layer-b", "layer-c"},
		Limits:     sandbox.ResourceLimits{CPUs: 2, MemoryMiB: 1024, DiskMiB: 4096},
	})
	if err != nil {
		t.Fatalf("buildPodManifest: %v", err)
	}

	want := map[string]string{
		labelType:      typeSession,
		labelSessionID: "sess-abc-001",
		labelTemplate:  "python-dev",
		labelOrg:       "acme",
		labelTeam:      "data",
	}
	for k, v := range want {
		if got := pod.Labels[k]; got != v {
			t.Errorf("label[%s] = %q, want %q", k, got, v)
		}
	}

	if pod.Annotations[annotationCreatedBy] != "user-42" {
		t.Errorf("annotation %s = %q, want %q", annotationCreatedBy, pod.Annotations[annotationCreatedBy], "user-42")
	}
	if pod.Annotations[annotationLayerChain] != "layer-a,layer-b,layer-c" {
		t.Errorf("annotation %s = %q", annotationLayerChain, pod.Annotations[annotationLayerChain])
	}
	if pod.Annotations[annotationCreatedAt] == "" {
		t.Error("annotation created-at should not be empty")
	}
}

func TestBuildPodManifest_RuntimeClassAndVolumes(t *testing.T) {
	b, _ := newBackendWithFakeClient(t)
	pod, err := b.buildPodManifest(sandbox.SessionSpec{
		SessionID:  "s1",
		TemplateID: "t1",
	})
	if err != nil {
		t.Fatalf("buildPodManifest: %v", err)
	}

	// Phase F: default backend has RuntimeClassName=="" so the pod's
	// RuntimeClassName must be nil (cluster default). Operators who
	// need a specialised runtime set Config.RuntimeClassName
	// explicitly; see fleet_test.go / a dedicated test for that path.
	if pod.Spec.RuntimeClassName != nil {
		t.Errorf("RuntimeClassName = %v, want nil (empty config → cluster default)", pod.Spec.RuntimeClassName)
	}

	volNames := map[string]bool{}
	for _, v := range pod.Spec.Volumes {
		volNames[v.Name] = true
	}
	for _, want := range []string{volumeLayers, volumeUppers, volumeOverlay} {
		if !volNames[want] {
			t.Errorf("volume %q missing from pod spec", want)
		}
	}

	// The layers volume MUST be RO PVC-backed (§5.3 step 3).
	for _, v := range pod.Spec.Volumes {
		if v.Name == volumeLayers {
			if v.PersistentVolumeClaim == nil {
				t.Errorf("volume %q should be PVC-backed", volumeLayers)
				break
			}
			if !v.PersistentVolumeClaim.ReadOnly {
				t.Errorf("volume %q should be read-only", volumeLayers)
			}
			if v.PersistentVolumeClaim.ClaimName != "astonish-layers" {
				t.Errorf("volume %q ClaimName = %q, want %q", volumeLayers, v.PersistentVolumeClaim.ClaimName, "astonish-layers")
			}
		}
	}
}

func TestBuildPodManifest_EnvAndMounts(t *testing.T) {
	b, _ := newBackendWithFakeClient(t)
	pod, err := b.buildPodManifest(sandbox.SessionSpec{
		SessionID:  "s1",
		TemplateID: "t1",
		LayerChain: []string{"a", "b"},
	})
	if err != nil {
		t.Fatalf("buildPodManifest: %v", err)
	}
	if len(pod.Spec.Containers) != 1 {
		t.Fatalf("expected 1 container, got %d", len(pod.Spec.Containers))
	}
	c := pod.Spec.Containers[0]

	// ASTONISH_LAYER_CHAIN env var must match the annotation.
	env := map[string]string{}
	for _, e := range c.Env {
		env[e.Name] = e.Value
	}
	if env["ASTONISH_SESSION_ID"] != "s1" {
		t.Errorf("env ASTONISH_SESSION_ID = %q, want s1", env["ASTONISH_SESSION_ID"])
	}
	if env["ASTONISH_LAYER_CHAIN"] != "a,b" {
		t.Errorf("env ASTONISH_LAYER_CHAIN = %q", env["ASTONISH_LAYER_CHAIN"])
	}
	if env["ASTONISH_UPPER_DIR"] != mountUpper {
		t.Errorf("env ASTONISH_UPPER_DIR = %q", env["ASTONISH_UPPER_DIR"])
	}

	// All four volume mounts must be present on the container.
	mounts := map[string]corev1.VolumeMount{}
	for _, m := range c.VolumeMounts {
		mounts[m.Name] = m
	}
	for _, want := range []string{volumeLayers, volumeUppers, volumeOverlay} {
		if _, ok := mounts[want]; !ok {
			t.Errorf("VolumeMount %q missing", want)
		}
	}
	if !mounts[volumeLayers].ReadOnly {
		t.Errorf("VolumeMount %q should be read-only", volumeLayers)
	}
	if mounts[volumeUppers].SubPath != "s1" {
		t.Errorf("VolumeMount %q SubPath = %q, want session-specific subpath", volumeUppers, mounts[volumeUppers].SubPath)
	}
	if c.Lifecycle == nil || c.Lifecycle.PreStop == nil || c.Lifecycle.PreStop.Exec == nil {
		t.Fatalf("container must have a preStop exec hook to persist the upper on manual pod deletion")
	}
	preStop := strings.Join(c.Lifecycle.PreStop.Exec.Command, " ")
	for _, want := range []string{"[ ! -e \"" + upperPersistedMarker + "\" ] || exit 0", "/var/astonish/overlay/upper", "SESSION_DIR=\"/mnt/astonish-uppers\"", "upper.tar.zst", "mv \"$TMP\" \"$FINAL\""} {
		if !strings.Contains(preStop, want) {
			t.Errorf("preStop hook missing %q: %s", want, preStop)
		}
	}
	if pod.Spec.TerminationGracePeriodSeconds == nil || *pod.Spec.TerminationGracePeriodSeconds < 90 {
		t.Errorf("TerminationGracePeriodSeconds = %v, want at least 90s", pod.Spec.TerminationGracePeriodSeconds)
	}
}

func TestBuildPodManifest_Rejects(t *testing.T) {
	b, _ := newBackendWithFakeClient(t)

	if _, err := b.buildPodManifest(sandbox.SessionSpec{}); err == nil {
		t.Error("empty SessionID should error")
	}
	// Empty TemplateID now defaults to BaseTemplateID ("@base") — verify
	// it succeeds and applies the default rather than erroring.
	pod, err := b.buildPodManifest(sandbox.SessionSpec{SessionID: "s"})
	if err != nil {
		t.Fatalf("empty TemplateID should default to @base, got error: %v", err)
	}
	// Verify the default was applied in the pod's env/labels.
	found := false
	for _, env := range pod.Spec.Containers[0].Env {
		if env.Name == "ASTONISH_LAYER_CHAIN" && env.Value == sandbox.BaseTemplateID {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected ASTONISH_LAYER_CHAIN=%q in pod env", sandbox.BaseTemplateID)
	}

	// Chain depth exceeds MaxChainDepth (default 20).
	chain := make([]string, 25)
	for i := range chain {
		chain[i] = "l"
	}
	if _, err := b.buildPodManifest(sandbox.SessionSpec{SessionID: "s", TemplateID: "t", LayerChain: chain}); err == nil {
		t.Error("over-deep chain should error")
	}
}

// TestBuildPodManifest_TeamTemplateEditorMountsLayersRW verifies that when a
// session spec has the team-template-editor purpose label, the layers PVC is
// mounted read-write (required for SaveSessionAsTemplate to stage artifacts).
func TestBuildPodManifest_TeamTemplateEditorMountsLayersRW(t *testing.T) {
	b, _ := newBackendWithFakeClient(t)
	pod, err := b.buildPodManifest(sandbox.SessionSpec{
		SessionID:  "team-template-general",
		TemplateID: "@base",
		Labels: map[string]string{
			"astonish.io/purpose": "team-template-editor",
			"astonish.io/team":    "general",
		},
	})
	if err != nil {
		t.Fatalf("buildPodManifest: %v", err)
	}

	// Volume source should be RW (ReadOnly=false).
	for _, v := range pod.Spec.Volumes {
		if v.Name == volumeLayers {
			if v.PersistentVolumeClaim == nil {
				t.Fatalf("volume %q should be PVC-backed", volumeLayers)
			}
			if v.PersistentVolumeClaim.ReadOnly {
				t.Errorf("team-template-editor volume %q should be read-write, got read-only", volumeLayers)
			}
			break
		}
	}

	// VolumeMount should be RW (ReadOnly=false).
	c := pod.Spec.Containers[0]
	for _, vm := range c.VolumeMounts {
		if vm.Name == volumeLayers {
			if vm.ReadOnly {
				t.Errorf("team-template-editor mount %q should be read-write, got read-only", volumeLayers)
			}
			break
		}
	}
}

// ---------------------------------------------------------------------------
// buildResourceRequirements
// ---------------------------------------------------------------------------

func TestBuildResourceRequirements_ExplicitRequests(t *testing.T) {
	// When RequestCPUMillis and RequestMemoryMiB are explicitly set, they
	// should appear as-is in the pod spec Requests.
	lim := sandbox.ResourceLimits{
		CPUs:             2,
		MemoryMiB:        2048,
		DiskMiB:          4096,
		RequestCPUMillis: 200,
		RequestMemoryMiB: 512,
	}
	reqs := buildResourceRequirements(lim)

	// Limits should be unchanged.
	if got := reqs.Limits.Cpu().Value(); got != 2 {
		t.Errorf("Limits.CPU = %d, want 2", got)
	}
	if got := reqs.Limits.Memory().Value(); got != 2048*1024*1024 {
		t.Errorf("Limits.Memory = %d, want %d", got, 2048*1024*1024)
	}

	// Requests should reflect the explicit values.
	if got := reqs.Requests.Cpu().MilliValue(); got != 200 {
		t.Errorf("Requests.CPU = %dm, want 200m", got)
	}
	if got := reqs.Requests.Memory().Value(); got != 512*1024*1024 {
		t.Errorf("Requests.Memory = %d, want %d", got, 512*1024*1024)
	}
}

func TestBuildResourceRequirements_AutoDerive(t *testing.T) {
	// When request fields are zero, auto-derive from limits.
	lim := sandbox.ResourceLimits{
		CPUs:      2,
		MemoryMiB: 2048,
	}
	reqs := buildResourceRequirements(lim)

	// Auto-derived: CPU = max(50, 2*1000/20) = max(50, 100) = 100m
	if got := reqs.Requests.Cpu().MilliValue(); got != 100 {
		t.Errorf("Requests.CPU = %dm, want 100m (auto-derived)", got)
	}
	// Auto-derived: Memory = max(128, 2048/8) = max(128, 256) = 256 MiB
	if got := reqs.Requests.Memory().Value(); got != 256*1024*1024 {
		t.Errorf("Requests.Memory = %d, want %d (auto-derived)", got, 256*1024*1024)
	}
}

func TestBuildResourceRequirements_AutoDeriveMinimums(t *testing.T) {
	// When limits are tiny, auto-derivation applies minimums.
	lim := sandbox.ResourceLimits{
		CPUs:      1,   // 1*1000/20 = 50 → exactly the min
		MemoryMiB: 512, // 512/8 = 64 → below min 128
	}
	reqs := buildResourceRequirements(lim)

	// CPU: max(50, 50) = 50m
	if got := reqs.Requests.Cpu().MilliValue(); got != 50 {
		t.Errorf("Requests.CPU = %dm, want 50m (min)", got)
	}
	// Memory: max(128, 64) = 128 MiB
	if got := reqs.Requests.Memory().Value(); got != 128*1024*1024 {
		t.Errorf("Requests.Memory = %d, want %d (min 128Mi)", got, 128*1024*1024)
	}
}

func TestBuildResourceRequirements_ZeroLimits(t *testing.T) {
	// When limits are all zero, no requests should be set (no resource
	// requirements means the pod is BestEffort QoS — not typical, but
	// should not panic).
	reqs := buildResourceRequirements(sandbox.ResourceLimits{})
	if reqs.Limits != nil {
		t.Errorf("expected nil Limits, got %v", reqs.Limits)
	}
	if reqs.Requests != nil {
		t.Errorf("expected nil Requests, got %v", reqs.Requests)
	}
}

// ---------------------------------------------------------------------------
// CreateSession
// ---------------------------------------------------------------------------

func TestCreateSession_CreatesPodAndPersistsRegistry(t *testing.T) {
	b, cs := newBackendWithFakeClient(t)
	ctx := context.Background()

	sess, err := b.CreateSession(ctx, sandbox.SessionSpec{
		SessionID:  "sess-create-1",
		TemplateID: "python-dev",
		UserID:     "u1",
		OrgSlug:    "acme",
		Type:       sandbox.SessionTypeChat,
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if sess.SessionID != "sess-create-1" {
		t.Errorf("Session.SessionID = %q", sess.SessionID)
	}
	if sess.Type != sandbox.SessionTypeChat {
		t.Errorf("Session.Type = %q, want chat", sess.Type)
	}
	if sess.BackendRef == "" {
		t.Error("Session.BackendRef should be populated with pod name")
	}

	// Pod must exist.
	pod, err := cs.CoreV1().Pods("astonish-sandboxes").Get(ctx, podNameForSession("sess-create-1"), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("pod not created: %v", err)
	}
	if pod.Labels[labelSessionID] != "sess-create-1" {
		t.Errorf("pod label session-id = %q", pod.Labels[labelSessionID])
	}

	// Registry must record the k8s backend tag and pod name.
	rec, err := b.sessions.GetSession("sess-create-1")
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if rec == nil {
		t.Fatal("registry record not found")
	}
	if rec.Backend != string(sandbox.BackendKindK8s) {
		t.Errorf("registry Backend = %q, want %q", rec.Backend, sandbox.BackendKindK8s)
	}
	if rec.PodName != pod.Name {
		t.Errorf("registry PodName = %q, want %q", rec.PodName, pod.Name)
	}
	if rec.CreatedBy != "u1" {
		t.Errorf("registry CreatedBy = %q", rec.CreatedBy)
	}
	if rec.UpperLayerID != encodePersistedLayerChain("python-dev") {
		t.Errorf("registry UpperLayerID = %q, want persisted layer chain", rec.UpperLayerID)
	}
}

func TestCreateSession_IdempotentOnSessionID(t *testing.T) {
	b, cs := newBackendWithFakeClient(t)
	ctx := context.Background()

	spec := sandbox.SessionSpec{SessionID: "s1", TemplateID: "t1"}
	if _, err := b.CreateSession(ctx, spec); err != nil {
		t.Fatalf("first CreateSession: %v", err)
	}
	// Second call with same ID must succeed (registry hit) and not
	// error out.
	sess, err := b.CreateSession(ctx, spec)
	if err != nil {
		t.Fatalf("second CreateSession: %v", err)
	}
	if sess.SessionID != "s1" {
		t.Errorf("Session.SessionID = %q", sess.SessionID)
	}

	// Exactly one pod should exist.
	list, _ := cs.CoreV1().Pods("astonish-sandboxes").List(ctx, metav1.ListOptions{})
	if len(list.Items) != 1 {
		t.Errorf("expected 1 pod, got %d", len(list.Items))
	}
}

// TestCreateSession_ResumesAfterManualPodDelete verifies that when the
// registry holds a stale record (pod was deleted out-of-band) a subsequent
// CreateSession call recreates the pod without deleting the registry metadata.
func TestCreateSession_ResumesAfterManualPodDelete(t *testing.T) {
	b, cs := newBackendWithFakeClient(t)
	ctx := context.Background()

	spec := sandbox.SessionSpec{SessionID: "s-stale", TemplateID: "t1", LayerChain: []string{"@base", "old-layer"}}

	// First create — pod is created, registry populated.
	sess1, err := b.CreateSession(ctx, spec)
	if err != nil {
		t.Fatalf("first CreateSession: %v", err)
	}
	podName := podNameForSession("s-stale")
	if _, getErr := cs.CoreV1().Pods("astonish-sandboxes").Get(ctx, podName, metav1.GetOptions{}); getErr != nil {
		t.Fatalf("pod should exist after first create: %v", getErr)
	}

	rec, err := b.sessions.GetSession("s-stale")
	if err != nil || rec == nil {
		t.Fatalf("GetSession: rec=%+v err=%v", rec, err)
	}
	rec.UpperLayerID = encodePersistedLayerChain("@base,old-layer")
	if err := b.sessions.PutSession(rec); err != nil {
		t.Fatalf("PutSession: %v", err)
	}

	// Delete the pod out-of-band (simulates kubectl delete or node eviction).
	if err := cs.CoreV1().Pods("astonish-sandboxes").Delete(ctx, podName, metav1.DeleteOptions{}); err != nil {
		t.Fatalf("delete pod: %v", err)
	}
	// Verify pod is gone from API server.
	_, getErr := cs.CoreV1().Pods("astonish-sandboxes").Get(ctx, podName, metav1.GetOptions{})
	if !apierrors.IsNotFound(getErr) {
		t.Fatalf("expected NotFound after delete, got: %v", getErr)
	}

	// Second CreateSession with same ID but a newer caller-supplied layer chain
	// should still resume against the original chain recorded for this session.
	sess2, err := b.CreateSession(ctx, sandbox.SessionSpec{SessionID: "s-stale", TemplateID: "t1", LayerChain: []string{"@base", "new-layer"}})
	if err != nil {
		t.Fatalf("second CreateSession after pod-deleted: %v", err)
	}
	if sess2.SessionID != sess1.SessionID {
		t.Errorf("session ID mismatch: %q vs %q", sess2.SessionID, sess1.SessionID)
	}

	// Pod must exist again.
	pod, getErr := cs.CoreV1().Pods("astonish-sandboxes").Get(ctx, podName, metav1.GetOptions{})
	if getErr != nil {
		t.Fatalf("pod should be recreated: %v", getErr)
	}
	if pod.Name != podName {
		t.Errorf("recreated pod name = %q, want %q", pod.Name, podName)
	}
	if got := pod.Annotations[annotationLayerChain]; got != "@base,old-layer" {
		t.Errorf("resumed pod layer chain = %q, want original chain", got)
	}

	// Registry should reflect the new record.
	rec, _ = b.sessions.GetSession("s-stale")
	if rec == nil {
		t.Fatal("registry record missing after recreate")
	}
	if rec.State != store.SandboxSessionStateCreating {
		t.Errorf("registry state = %q, want %q", rec.State, store.SandboxSessionStateCreating)
	}
}

// ---------------------------------------------------------------------------
// SessionState
// ---------------------------------------------------------------------------

func TestSessionState_Absent(t *testing.T) {
	b, _ := newBackendWithFakeClient(t)
	st, err := b.SessionState(context.Background(), "nope")
	if err != nil {
		t.Fatalf("SessionState: %v", err)
	}
	if st != sandbox.SessionStateGone {
		t.Errorf("state for absent session = %q, want %q", st, sandbox.SessionStateGone)
	}
}

func TestSessionState_PodPhaseMapping(t *testing.T) {
	b, cs := newBackendWithFakeClient(t)
	ctx := context.Background()

	if _, err := b.CreateSession(ctx, sandbox.SessionSpec{SessionID: "s1", TemplateID: "t1"}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// Patch the pod phase to Running+Ready and verify mapping.
	name := podNameForSession("s1")
	pod, _ := cs.CoreV1().Pods("astonish-sandboxes").Get(ctx, name, metav1.GetOptions{})
	pod.Status.Phase = corev1.PodRunning
	pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	if _, err := cs.CoreV1().Pods("astonish-sandboxes").UpdateStatus(ctx, pod, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
	if st, _ := b.SessionState(ctx, "s1"); st != sandbox.SessionStateRunning {
		t.Errorf("running+ready pod = %q, want running", st)
	}

	// Flip to Pending and verify it maps to creating.
	pod, _ = cs.CoreV1().Pods("astonish-sandboxes").Get(ctx, name, metav1.GetOptions{})
	pod.Status.Phase = corev1.PodPending
	pod.Status.Conditions = nil
	if _, err := cs.CoreV1().Pods("astonish-sandboxes").UpdateStatus(ctx, pod, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
	if st, _ := b.SessionState(ctx, "s1"); st != sandbox.SessionStateCreating {
		t.Errorf("pending pod = %q, want creating", st)
	}
}

func TestSessionState_EvictedRecord(t *testing.T) {
	b, _ := newBackendWithFakeClient(t)
	_ = b.sessions.PutSession(&store.SandboxSession{
		SessionID: "s-evict",
		Backend:   string(sandbox.BackendKindK8s),
		State:     store.SandboxSessionStateEvicted,
	})
	st, err := b.SessionState(context.Background(), "s-evict")
	if err != nil {
		t.Fatalf("SessionState: %v", err)
	}
	if st != sandbox.SessionStateStopped {
		t.Errorf("evicted record = %q, want stopped", st)
	}
}

// ---------------------------------------------------------------------------
// StartSession
// ---------------------------------------------------------------------------

func TestStartSession_IdempotentOnPendingPod(t *testing.T) {
	b, _ := newBackendWithFakeClient(t)
	ctx := context.Background()

	// Create a session. The fake client creates the pod in Pending phase
	// by default (no status update from kubelet).
	_, err := b.CreateSession(ctx, sandbox.SessionSpec{SessionID: "s1", TemplateID: "t1"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// StartSession on a Pending pod (SessionStateCreating) should succeed
	// — it's idempotent, meaning "ensure the session is running or will be".
	if err := b.StartSession(ctx, "s1"); err != nil {
		t.Errorf("StartSession on pending pod: got %v, want nil", err)
	}
}

func TestStartSession_IdempotentOnRunningPod(t *testing.T) {
	b, cs := newBackendWithFakeClient(t)
	ctx := context.Background()

	_, err := b.CreateSession(ctx, sandbox.SessionSpec{SessionID: "s1", TemplateID: "t1"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// Simulate kubelet marking the pod as Running+Ready.
	pod, _ := cs.CoreV1().Pods(b.cfg.Namespace).Get(ctx, podNameForSession("s1"), metav1.GetOptions{})
	pod.Status.Phase = corev1.PodRunning
	pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	cs.CoreV1().Pods(b.cfg.Namespace).Update(ctx, pod, metav1.UpdateOptions{})

	if err := b.StartSession(ctx, "s1"); err != nil {
		t.Errorf("StartSession on running pod: got %v, want nil", err)
	}
}

func TestCreateSessionResumesEvictedSessionWithOriginalLayerChain(t *testing.T) {
	b, cs := newBackendWithFakeClient(t)
	ctx := context.Background()

	if _, err := b.CreateSession(ctx, sandbox.SessionSpec{SessionID: "s-evicted", TemplateID: "old-template", LayerChain: []string{"@base", "old-layer"}}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := cs.CoreV1().Pods(b.cfg.Namespace).Delete(ctx, podNameForSession("s-evicted"), metav1.DeleteOptions{}); err != nil {
		t.Fatalf("delete pod: %v", err)
	}
	rec, err := b.sessions.GetSession("s-evicted")
	if err != nil || rec == nil {
		t.Fatalf("GetSession: rec=%+v err=%v", rec, err)
	}
	rec.State = store.SandboxSessionStateEvicted
	rec.PodName = ""
	rec.UpperLayerID = encodePersistedLayerChain("@base,old-layer")
	if err := b.sessions.PutSession(rec); err != nil {
		t.Fatalf("PutSession: %v", err)
	}

	if _, err := b.CreateSession(ctx, sandbox.SessionSpec{SessionID: "s-evicted", TemplateID: "new-template", LayerChain: []string{"@base", "new-layer"}}); err != nil {
		t.Fatalf("CreateSession resume: %v", err)
	}
	pod, err := cs.CoreV1().Pods(b.cfg.Namespace).Get(ctx, podNameForSession("s-evicted"), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("pod should be recreated: %v", err)
	}
	if got := pod.Annotations[annotationLayerChain]; got != "@base,old-layer" {
		t.Fatalf("resumed pod layer chain = %q, want original chain", got)
	}
}

func TestStartSession_RecreatesCompletedPod(t *testing.T) {
	b, cs := newBackendWithFakeClient(t)
	ctx := context.Background()

	_, err := b.CreateSession(ctx, sandbox.SessionSpec{SessionID: "s1", TemplateID: "t1", LayerChain: []string{"@base", "team-layer"}})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	podName := podNameForSession("s1")
	pod, _ := cs.CoreV1().Pods(b.cfg.Namespace).Get(ctx, podName, metav1.GetOptions{})
	pod.Status.Phase = corev1.PodSucceeded
	if _, err := cs.CoreV1().Pods(b.cfg.Namespace).UpdateStatus(ctx, pod, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
	rec, err := b.sessions.GetSession("s1")
	if err != nil || rec == nil {
		t.Fatalf("GetSession: rec=%+v err=%v", rec, err)
	}
	rec.UpperLayerID = encodePersistedLayerChain("@base,team-layer")
	if err := b.sessions.PutSession(rec); err != nil {
		t.Fatalf("PutSession: %v", err)
	}

	if err := b.StartSession(ctx, "s1"); err != nil {
		t.Fatalf("StartSession on completed/gone pod: %v", err)
	}
	resumedPod, err := cs.CoreV1().Pods(b.cfg.Namespace).Get(ctx, podName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("pod should be recreated: %v", err)
	}
	if got := resumedPod.Annotations[annotationLayerChain]; got != "@base,team-layer" {
		t.Fatalf("resumed pod layer chain = %q, want original chain", got)
	}
	rec, _ = b.sessions.GetSession("s1")
	if rec == nil || rec.PodName != podName || rec.State != store.SandboxSessionStateCreating {
		t.Fatalf("registry after resume = %+v, want pod %q creating", rec, podName)
	}
}

// ---------------------------------------------------------------------------
// StopSession
// ---------------------------------------------------------------------------

func TestStopSession_DeletesPodAndMarksEvicted(t *testing.T) {
	b, cs := newBackendWithFakeClient(t)
	ctx := context.Background()
	if _, err := b.CreateSession(ctx, sandbox.SessionSpec{SessionID: "s1", TemplateID: "t1"}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	se := stubFactory(t, b, func(_ context.Context, opts remotecommand.StreamOptions) error {
		_, _ = opts.Stdout.Write([]byte("persisted"))
		return nil
	})

	if err := b.StopSession(ctx, "s1"); err != nil {
		t.Fatalf("StopSession: %v", err)
	}
	cmds := se.url.Query()["command"]
	if len(cmds) < 3 || cmds[0] != "/bin/sh" || cmds[1] != "-c" {
		t.Fatalf("persist command = %v, want /bin/sh -c script", cmds)
	}
	script := cmds[2]
	for _, want := range []string{"/var/astonish/overlay/upper", "SESSION_DIR=\"/mnt/astonish-uppers\"", "FINAL=\"$SESSION_DIR/upper.tar.zst\"", "upper.tar.zst.tmp", "--exclude=/var/astonish/overlay/upper/mnt/astonish-uppers", "mv \"$TMP\" \"$FINAL\""} {
		if !strings.Contains(script, want) {
			t.Errorf("persist script missing %q:\n%s", want, script)
		}
	}

	if !strings.Contains(script, "touch \""+upperPersistedMarker+"\"") {
		t.Errorf("persist script does not mark the upper persisted:\n%s", script)
	}
	// The pod is deleted with a short positive grace period, never a force
	// delete (grace 0), so the kubelet stops the old containers before the
	// API object disappears and a resume cannot overlap it.
	var grace *int64
	for _, a := range cs.(interface {
		Actions() []clientgotesting.Action
	}).Actions() {
		if d, ok := a.(clientgotesting.DeleteActionImpl); ok && d.GetResource().Resource == "pods" && d.GetName() == podNameForSession("s1") {
			grace = d.GetDeleteOptions().GracePeriodSeconds
		}
	}
	if grace == nil || *grace <= 0 {
		t.Errorf("pod delete grace = %v, want a positive grace period", grace)
	}

	// Pod should be gone.
	if _, err := cs.CoreV1().Pods("astonish-sandboxes").Get(ctx, podNameForSession("s1"), metav1.GetOptions{}); err == nil {
		t.Error("pod should have been deleted")
	} else if !apierrors.IsNotFound(err) {
		t.Errorf("unexpected error checking deleted pod: %v", err)
	}

	// Registry row should remain with state=evicted and no PodName.
	rec, _ := b.sessions.GetSession("s1")
	if rec == nil {
		t.Fatal("registry record should persist after stop")
	}
	if rec.State != store.SandboxSessionStateEvicted {
		t.Errorf("registry State = %q, want evicted", rec.State)
	}
	if rec.PodName != "" {
		t.Errorf("registry PodName should be cleared, got %q", rec.PodName)
	}
}

func TestStopSession_DoesNotDeletePodWhenPersistFails(t *testing.T) {
	b, cs := newBackendWithFakeClient(t)
	ctx := context.Background()
	if _, err := b.CreateSession(ctx, sandbox.SessionSpec{SessionID: "s-persist-fail", TemplateID: "t1"}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	stubFactory(t, b, func(_ context.Context, opts remotecommand.StreamOptions) error {
		_, _ = opts.Stderr.Write([]byte("tar failed"))
		return k8sexec.CodeExitError{Err: fmt.Errorf("exit 2"), Code: 2}
	})

	err := b.StopSession(ctx, "s-persist-fail")
	if err == nil || !strings.Contains(err.Error(), "persist upper exited") {
		t.Fatalf("StopSession error = %v, want persist failure", err)
	}
	if _, err := cs.CoreV1().Pods(b.cfg.Namespace).Get(ctx, podNameForSession("s-persist-fail"), metav1.GetOptions{}); err != nil {
		t.Fatalf("pod should remain after failed persist: %v", err)
	}
	rec, _ := b.sessions.GetSession("s-persist-fail")
	if rec == nil || rec.State == store.SandboxSessionStateEvicted {
		t.Fatalf("session should not be final evicted after failed persist: %+v", rec)
	}
}

func TestUpperDirNameForSessionRejectsPathTraversalIDs(t *testing.T) {
	bad := []string{"", ".", "..", "../other", "abc/def"}
	for _, id := range bad {
		if got, err := upperDirNameForSession(id); err == nil {
			t.Fatalf("upperDirNameForSession(%q) = %q, want error", id, got)
		}
	}
	if got, err := upperDirNameForSession("aa4a9422-75d1-4073-b238-b0e9f4e94462"); err != nil || got == "" {
		t.Fatalf("valid session ID rejected: got=%q err=%v", got, err)
	}
}

func TestUpperDirNameForSessionHashesChannelIDs(t *testing.T) {
	sessionID := "email:direct:rafael@example.com-a1b2c3d4"
	got, err := upperDirNameForSession(sessionID)
	if err != nil {
		t.Fatalf("upperDirNameForSession(%q): %v", sessionID, err)
	}
	if got == sessionID || !strings.HasPrefix(got, "sid-") || !safeSessionPathRE.MatchString(got) {
		t.Fatalf("upperDirNameForSession(%q) = %q, want safe hashed directory", sessionID, got)
	}
}

func TestCreateSessionRejectsPathTraversalSessionIDForUpperIsolation(t *testing.T) {
	b, _ := newBackendWithFakeClient(t)
	_, err := b.CreateSession(context.Background(), sandbox.SessionSpec{SessionID: "../other", TemplateID: "t1"})
	if err == nil || !strings.Contains(err.Error(), "not safe for upper persistence") {
		t.Fatalf("CreateSession unsafe ID error = %v, want upper isolation validation", err)
	}
}

func TestCreateSessionAcceptsEmailThreadSessionID(t *testing.T) {
	b, cs := newBackendWithFakeClient(t)
	ctx := context.Background()
	sessionID := "email:direct:rafael@example.com-a1b2c3d4"
	if _, err := b.CreateSession(ctx, sandbox.SessionSpec{SessionID: sessionID, TemplateID: "t1"}); err != nil {
		t.Fatalf("CreateSession email session ID: %v", err)
	}
	pod, err := cs.CoreV1().Pods(b.cfg.Namespace).Get(ctx, podNameForSession(sessionID), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get pod: %v", err)
	}
	upperDir, err := upperDirNameForSession(sessionID)
	if err != nil {
		t.Fatalf("upper dir: %v", err)
	}
	if got := pod.Spec.Containers[0].VolumeMounts[1].SubPath; got != upperDir {
		t.Fatalf("uppers subPath = %q, want %q", got, upperDir)
	}
	if got := pod.Annotations[annotationSessionID]; got != sessionID {
		t.Fatalf("session annotation = %q, want %q", got, sessionID)
	}
}

func TestStopSession_AbsentIsNoOp(t *testing.T) {
	b, _ := newBackendWithFakeClient(t)
	if err := b.StopSession(context.Background(), "never-existed"); err != nil {
		t.Errorf("StopSession on absent session should be no-op, got %v", err)
	}
}

// ---------------------------------------------------------------------------
// DestroySession
// ---------------------------------------------------------------------------

func TestDestroySession_DeletesPodAndRegistry(t *testing.T) {
	b, cs := newBackendWithFakeClient(t)
	ctx := context.Background()
	if _, err := b.CreateSession(ctx, sandbox.SessionSpec{SessionID: "s1", TemplateID: "t1"}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	if err := b.DestroySession(ctx, "s1"); err != nil {
		t.Fatalf("DestroySession: %v", err)
	}

	if _, err := cs.CoreV1().Pods("astonish-sandboxes").Get(ctx, podNameForSession("s1"), metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("pod not deleted: err=%v", err)
	}
	if rec, _ := b.sessions.GetSession("s1"); rec != nil {
		t.Errorf("registry record should be gone, still present: %+v", rec)
	}
}

func TestDestroySession_Idempotent(t *testing.T) {
	b, _ := newBackendWithFakeClient(t)
	if err := b.DestroySession(context.Background(), "never-existed"); err != nil {
		t.Errorf("DestroySession on absent session should succeed, got %v", err)
	}
}

func TestDestroySession_CleansUpEvictedUpper(t *testing.T) {
	b, _ := newBackendWithFakeClient(t)
	ctx := context.Background()

	// Install reactor to auto-complete upper-gc pods.
	autoCompleteUpperGCPods(t, b)

	// Create and then stop (evict) a session.
	if _, err := b.CreateSession(ctx, sandbox.SessionSpec{SessionID: "s-evict", TemplateID: "t1"}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	stubFactory(t, b, func(_ context.Context, _ remotecommand.StreamOptions) error { return nil })
	if err := b.StopSession(ctx, "s-evict"); err != nil {
		t.Fatalf("StopSession: %v", err)
	}

	// Verify session is evicted.
	rec, _ := b.sessions.GetSession("s-evict")
	if rec == nil || rec.State != store.SandboxSessionStateEvicted {
		t.Fatalf("expected evicted state, got %+v", rec)
	}

	// DestroySession should spawn an upper-gc pod.
	if err := b.DestroySession(ctx, "s-evict"); err != nil {
		t.Fatalf("DestroySession: %v", err)
	}

	// Verify registry row is gone.
	if rec, _ := b.sessions.GetSession("s-evict"); rec != nil {
		t.Errorf("registry record should be gone, still present: %+v", rec)
	}
}

// autoCompleteUpperGCPods installs a reactor that transitions upper-gc pods
// to Succeeded on create.
func autoCompleteUpperGCPods(t *testing.T, b *K8sBackend) {
	t.Helper()
	fakeCS, ok := b.client.(interface {
		PrependReactor(verb, resource string, r clientgotesting.ReactionFunc)
	})
	if !ok {
		t.Fatalf("client does not support PrependReactor")
	}
	fakeCS.PrependReactor("create", "pods", func(action clientgotesting.Action) (bool, runtime.Object, error) {
		ca, ok := action.(clientgotesting.CreateAction)
		if !ok {
			return false, nil, nil
		}
		pod, ok := ca.GetObject().(*corev1.Pod)
		if !ok {
			return false, nil, nil
		}
		if pod.Labels[labelType] != "upper-gc" {
			return false, nil, nil
		}
		pod.Status.Phase = corev1.PodSucceeded
		return false, nil, nil
	})
}

// ---------------------------------------------------------------------------
// ListSessions
// ---------------------------------------------------------------------------

func TestListSessions_FiltersByLabelAndState(t *testing.T) {
	b, _ := newBackendWithFakeClient(t)
	ctx := context.Background()

	// Seed three sessions: one running (acme), one pending (acme),
	// and one in another org.
	create := func(id, org string, phase corev1.PodPhase, ready bool) {
		if _, err := b.CreateSession(ctx, sandbox.SessionSpec{
			SessionID:  id,
			TemplateID: "t1",
			OrgSlug:    org,
		}); err != nil {
			t.Fatalf("CreateSession %s: %v", id, err)
		}
		pod, _ := b.client.CoreV1().Pods("astonish-sandboxes").Get(ctx, podNameForSession(id), metav1.GetOptions{})
		pod.Status.Phase = phase
		if ready {
			pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
		}
		if _, err := b.client.CoreV1().Pods("astonish-sandboxes").UpdateStatus(ctx, pod, metav1.UpdateOptions{}); err != nil {
			t.Fatalf("UpdateStatus %s: %v", id, err)
		}
	}
	create("run-a", "acme", corev1.PodRunning, true)
	create("pending-a", "acme", corev1.PodPending, false)
	create("run-b", "other", corev1.PodRunning, true)

	// No filter: all three session-typed pods.
	got, err := b.ListSessions(ctx, sandbox.SessionFilter{})
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(got) != 3 {
		t.Errorf("ListSessions all = %d, want 3", len(got))
	}

	// Org filter: only acme sessions.
	got, err = b.ListSessions(ctx, sandbox.SessionFilter{OrgSlug: "acme"})
	if err != nil {
		t.Fatalf("ListSessions acme: %v", err)
	}
	if len(got) != 2 {
		t.Errorf("ListSessions acme = %d, want 2", len(got))
	}

	// State filter: only running.
	got, err = b.ListSessions(ctx, sandbox.SessionFilter{State: sandbox.SessionStateRunning})
	if err != nil {
		t.Fatalf("ListSessions running: %v", err)
	}
	if len(got) != 2 {
		t.Errorf("ListSessions running = %d, want 2", len(got))
	}
}

// ---------------------------------------------------------------------------
// Start/Stop when no Client configured — legacy skeleton paths.
// ---------------------------------------------------------------------------

func TestLifecycle_NoClient_StubsStillApply(t *testing.T) {
	// Without a Client, the real lifecycle paths fall back to
	// ErrNotImplementedYet (except DestroySession which must drain the
	// registry idempotently). This matches the skeleton behaviour.
	b, err := New(Config{Sessions: newRegistry(t)})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()

	if _, err := b.CreateSession(ctx, sandbox.SessionSpec{SessionID: "s", TemplateID: "t"}); !errors.Is(err, ErrNotImplementedYet) {
		t.Errorf("CreateSession without Client: got %v, want ErrNotImplementedYet", err)
	}
	if err := b.StartSession(ctx, "s"); !errors.Is(err, ErrNotImplementedYet) {
		t.Errorf("StartSession without Client: got %v, want ErrNotImplementedYet", err)
	}
	if err := b.StopSession(ctx, "s"); !errors.Is(err, ErrNotImplementedYet) {
		t.Errorf("StopSession without Client: got %v, want ErrNotImplementedYet", err)
	}
	if _, err := b.SessionState(ctx, "s"); !errors.Is(err, ErrNotImplementedYet) {
		t.Errorf("SessionState without Client: got %v, want ErrNotImplementedYet", err)
	}
	if _, err := b.ListSessions(ctx, sandbox.SessionFilter{}); !errors.Is(err, ErrNotImplementedYet) {
		t.Errorf("ListSessions without Client: got %v, want ErrNotImplementedYet", err)
	}
	// DestroySession must still succeed on an absent session.
	if err := b.DestroySession(ctx, "never-existed"); err != nil {
		t.Errorf("DestroySession without Client on absent session: got %v, want nil", err)
	}
}

func TestWaitForSessionReady_RequiresPodReady(t *testing.T) {
	reg := newRegistry(t)
	sessionID := "wait-ready"
	podName := podNameForSession(sessionID)
	if err := reg.PutSession(&store.SandboxSession{SessionID: sessionID, Backend: "k8s", PodName: podName}); err != nil {
		t.Fatalf("PutSession: %v", err)
	}
	client := fake.NewSimpleClientset(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: podName, Namespace: "default"},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	})
	b, err := New(Config{Client: client, Namespace: "default", Sessions: reg})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := b.WaitForSessionReady(ctx, sessionID); err == nil {
		t.Fatal("WaitForSessionReady returned before PodReady=True")
	}
}

func TestWaitForSessionReady_AcceptsReadyPod(t *testing.T) {
	reg := newRegistry(t)
	sessionID := "already-ready"
	podName := podNameForSession(sessionID)
	if err := reg.PutSession(&store.SandboxSession{SessionID: sessionID, Backend: "k8s", PodName: podName}); err != nil {
		t.Fatalf("PutSession: %v", err)
	}
	client := fake.NewSimpleClientset(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: podName, Namespace: "default"},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			Conditions: []corev1.PodCondition{{
				Type: corev1.PodReady, Status: corev1.ConditionTrue,
			}},
		},
	})
	b, err := New(Config{Client: client, Namespace: "default", Sessions: reg})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := b.WaitForSessionReady(context.Background(), sessionID); err != nil {
		t.Fatalf("WaitForSessionReady: %v", err)
	}
}

// TestStateMapping isolates the helpers (no client required).
func TestStateMapping(t *testing.T) {
	cases := []struct {
		phase corev1.PodPhase
		ready bool
		want  sandbox.SessionState
	}{
		{corev1.PodPending, false, sandbox.SessionStateCreating},
		{corev1.PodRunning, false, sandbox.SessionStateCreating},
		{corev1.PodRunning, true, sandbox.SessionStateRunning},
		{corev1.PodSucceeded, false, sandbox.SessionStateStopped},
		{corev1.PodFailed, false, sandbox.SessionStateStopped},
	}
	for _, c := range cases {
		pod := &corev1.Pod{Status: corev1.PodStatus{Phase: c.phase}}
		if c.ready {
			pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
		}
		if got := podPhaseToSessionState(pod); got != c.want {
			t.Errorf("phase=%v ready=%v -> %q, want %q", c.phase, c.ready, got, c.want)
		}
	}
}

// TestLabelSelector is a targeted unit check of the selector helper.
func TestLabelSelector(t *testing.T) {
	cases := []struct {
		in   sandbox.SessionFilter
		want string
	}{
		{sandbox.SessionFilter{}, "astonish.io/type=session"},
		{sandbox.SessionFilter{Type: sandbox.SessionTypeFleet}, "astonish.io/type=fleet"},
		{sandbox.SessionFilter{OrgSlug: "acme"}, "astonish.io/type=session,astonish.io/org=acme"},
		{sandbox.SessionFilter{TeamSlug: "data"}, "astonish.io/type=session,astonish.io/team=data"},
	}
	for _, c := range cases {
		if got := labelSelectorFor(c.in); got != c.want {
			t.Errorf("labelSelectorFor(%+v) = %q, want %q", c.in, got, c.want)
		}
	}
}

// A Chat recorded before shared storage resumes on its original chain (its
// retained upper) and gains the shared /workspace mount on its next message.
func TestCreateSessionPreSharedChatAdoptsWorkspaceOverRetainedUpper(t *testing.T) {
	cs := fake.NewSimpleClientset()
	b, err := New(Config{Client: cs, Sessions: newRegistry(t)})
	if err != nil {
		t.Fatal(err)
	}
	b.botStorage = &sandbox.BotFileService{Volume: "shared-files", StorageInstanceID: "files"}
	ctx := context.Background()
	id := "11111111-1111-4111-8111-111111111111"
	if _, err := b.CreateSession(ctx, sandbox.SessionSpec{SessionID: id, Type: sandbox.SessionTypeChat, TemplateID: "old-template", LayerChain: []string{"@base", "old-layer"}}); err != nil {
		t.Fatal(err)
	}
	if err := cs.CoreV1().Pods(b.cfg.Namespace).Delete(ctx, podNameForSession(id), metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	rec, _ := b.sessions.GetSession(id)
	rec.State, rec.PodName, rec.UpperLayerID = store.SandboxSessionStateEvicted, "", encodePersistedLayerChain("@base,old-layer")
	if err := b.sessions.PutSession(rec); err != nil {
		t.Fatal(err)
	}
	w := &sandbox.SessionWorkspace{Binding: store.FileStorageBinding{Version: 1, Adapter: store.SharedFilesV1, BackendID: "k8s", StorageInstanceID: "files", OrgID: "org", ResourceScope: store.FileResourceUser, OwnerID: "alice", ResourceID: id, Generation: "22222222-2222-4222-8222-222222222222"}, MountPath: "/workspace"}
	if _, err := b.CreateSession(ctx, sandbox.SessionSpec{SessionID: id, Type: sandbox.SessionTypeChat, TemplateID: "new-template", LayerChain: []string{"@base", "new-layer"}, Workspace: w}); err != nil {
		t.Fatalf("pre-shared Chat refused: %v", err)
	}
	pod, err := cs.CoreV1().Pods(b.cfg.Namespace).Get(ctx, podNameForSession(id), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := pod.Annotations[annotationLayerChain]; got != "@base,old-layer" {
		t.Fatalf("retained upper resumed on chain %q", got)
	}
	if err := b.validatePodSessionWorkspace(pod, w, nil); err != nil {
		t.Fatalf("workspace not mounted over retained upper: %v", err)
	}
	rec, _ = b.sessions.GetSession(id)
	if saved, err := persistedSessionWorkspace(rec); err != nil || saved == nil || *saved != *w {
		t.Fatalf("workspace not persisted: %v %v", saved, err)
	}
}

// A registry row created by another user, or owned by a Bot home, never adopts
// a shared workspace; its retained upper stays and the launch fails closed.
func TestCreateSessionPreSharedChatAdoptionRequiresOwner(t *testing.T) {
	for name, mutate := range map[string]func(*store.SandboxSession){
		"other creator": func(r *store.SandboxSession) { r.CreatedBy = "mallory" },
		"bot home row":  func(r *store.SandboxSession) { r.BotHomeBinding = &store.BotHomeBinding{StorageKey: "home"} },
	} {
		t.Run(name, func(t *testing.T) {
			cs := fake.NewSimpleClientset()
			b, err := New(Config{Client: cs, Sessions: newRegistry(t)})
			if err != nil {
				t.Fatal(err)
			}
			b.botStorage = &sandbox.BotFileService{Volume: "shared-files", StorageInstanceID: "files"}
			ctx := context.Background()
			id := "11111111-1111-4111-8111-111111111111"
			if _, err := b.CreateSession(ctx, sandbox.SessionSpec{SessionID: id, Type: sandbox.SessionTypeChat, TemplateID: "old-template", LayerChain: []string{"@base", "old-layer"}}); err != nil {
				t.Fatal(err)
			}
			if err := cs.CoreV1().Pods(b.cfg.Namespace).Delete(ctx, podNameForSession(id), metav1.DeleteOptions{}); err != nil {
				t.Fatal(err)
			}
			rec, _ := b.sessions.GetSession(id)
			rec.State, rec.PodName, rec.UpperLayerID = store.SandboxSessionStateEvicted, "", encodePersistedLayerChain("@base,old-layer")
			mutate(rec)
			if err := b.sessions.PutSession(rec); err != nil {
				t.Fatal(err)
			}
			w := &sandbox.SessionWorkspace{Binding: store.FileStorageBinding{Version: 1, Adapter: store.SharedFilesV1, BackendID: "k8s", StorageInstanceID: "files", OrgID: "org", ResourceScope: store.FileResourceUser, OwnerID: "alice", ResourceID: id, Generation: "22222222-2222-4222-8222-222222222222"}, MountPath: "/workspace"}
			if _, err := b.CreateSession(ctx, sandbox.SessionSpec{SessionID: id, Type: sandbox.SessionTypeChat, TemplateID: "new-template", Workspace: w}); err == nil {
				t.Fatal("foreign or Bot-home row adopted the shared workspace")
			}
			if got, _ := b.sessions.GetSession(id); got == nil || got.UpperLayerID == "" {
				t.Fatal("retained upper reference lost")
			}
		})
	}
}
