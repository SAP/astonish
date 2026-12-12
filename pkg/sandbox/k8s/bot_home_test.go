package k8s

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/yaml"
)

func homeBackend(t *testing.T) (*K8sBackend, *sandbox.BotHomeBinding) {
	t.Helper()
	b, _ := newBackendWithFakeClient(t, &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "homes", Namespace: "astonish-sandboxes"}})
	b.cfg.HomesPVCName = "homes"
	// Signed file-service provisioning only; any file operation is a defect
	// for callers of this compute/metadata fixture.
	installSignedFileServiceFixture(t, b, sandbox.FileServicePublic, func(_ http.ResponseWriter, _ *http.Request, _ *bufio.Reader, grant sandbox.FileServiceGrant) {
		t.Errorf("homeBackend fixture received unexpected file operation: %s", grant.Operation)
	})
	h, err := b.EnsureBotHome(context.Background(), sandbox.BotHomeScope{OrgID: "org", TeamID: "team", UserID: "user", BotID: uuid.NewString()})
	if err != nil {
		t.Fatal(err)
	}
	return b, h
}

// seedProvisionedBotHomeFence records the attachment fence exactly as
// EnsureBotHome/EnsureBotHomeOwnedSession provisioning does. Fixtures that
// build bindings without the file service use it to represent a provisioned
// home; production recovery never creates this ledger.
func seedProvisionedBotHomeFence(t *testing.T, b *K8sBackend, h *sandbox.BotHomeBinding) {
	t.Helper()
	if err := b.mutateBotHomeFenceMode(context.Background(), h, false, func(state botHomeFenceState, _ map[string]botHomeReservation) error {
		if state != botHomeActive {
			return fmt.Errorf("terminal home cannot be provisioned")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// canonicalHomeTestBackend constructs only binding/metadata fixtures. Its empty
// client cannot provision storage or certify file-service admission.
func canonicalHomeTestBackend(t *testing.T) (*K8sBackend, *sandbox.BotHomeBinding) {
	t.Helper()
	b, _ := newBackendWithFakeClient(t, &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "homes", Namespace: "astonish-sandboxes"}})
	b.cfg.HomesPVCName = "homes"
	b.SetFileService(&sandbox.FileServiceClient{}, "files-test", "files", "homes", nil)
	h, err := b.botStorage.NewSessionBinding(sandbox.BotHomeScope{OrgID: "org", TeamID: "team", UserID: "user", BotID: uuid.NewString()}, uuid.NewString(), "")
	if err != nil {
		t.Fatal(err)
	}
	// The fixture explicitly represents a newly provisioned, history-valid home.
	// Production recovery must never infer this ledger from an existing binding.
	if err := b.mutateBotHomeFenceMode(context.Background(), h, false, func(botHomeFenceState, map[string]botHomeReservation) error { return nil }); err != nil {
		t.Fatal(err)
	}
	b.client.(*fake.Clientset).ClearActions()
	return b, h
}

func TestBotHomeEnsureScopeAndConfig(t *testing.T) {
	t.Setenv("KUBECONFIG", "")
	// Signed client/protocol evidence only, not physical ownership or PVC proof.
	b, h := sharedHomeFilesBackend(t, func(_ http.ResponseWriter, _ *http.Request, _ *bufio.Reader, grant sandbox.FileServiceGrant) {
		t.Errorf("unexpected non-ensure operation: %s", grant.Operation)
	})
	again, err := b.EnsureBotHome(context.Background(), h.Scope)
	if err != nil || !h.Equal(again) {
		t.Fatalf("idempotency: %v", err)
	}
	for _, field := range []string{"org", "team", "user", "bot"} {
		scope := h.Scope
		switch field {
		case "org":
			scope.OrgID += "2"
		case "team":
			scope.TeamID += "2"
		case "user":
			scope.UserID += "2"
		case "bot":
			scope.BotID = uuid.NewString()
		}
		other, err := b.EnsureBotHome(context.Background(), scope)
		if err != nil || other.Ref == h.Ref || other.Scope.Key() == h.Scope.Key() {
			t.Fatalf("scope collision %s: %v", field, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := b.EnsureBotHome(ctx, h.Scope); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	uncomposed, _ := newBackendWithFakeClient(t, &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "homes", Namespace: "astonish-sandboxes"}})
	uncomposed.cfg.HomesPVCName = "homes"
	if _, err := uncomposed.EnsureBotHome(context.Background(), h.Scope); !errors.Is(err, sandbox.ErrBotHomeUnsupported) {
		t.Fatalf("claim alone enabled storage: %v", err)
	}
	legacy := h.Clone()
	legacy.Ref = b.botHomeRef(h.Scope)
	if err := b.validateBotHome(legacy); err == nil {
		t.Fatal("accepted legacy k8s-home-v1 reference")
	}
	for _, claim := range []string{"../homes", "/homes", "homes:root", "astonish-layers", "astonish-uppers"} {
		if _, err := New(Config{Sessions: newRegistry(t), HomesPVCName: claim}); err == nil {
			t.Fatalf("accepted %q", claim)
		}
	}
	var cfg config.SandboxKubernetesConfig
	if err := yaml.Unmarshal([]byte("homes_pvc_name: retained\n"), &cfg); err != nil || cfg.HomesPVCName != "retained" {
		t.Fatalf("config decode: %+v %v", cfg, err)
	}
	backend, err := sandbox.NewBackend(sandbox.BackendFactoryConfig{Kind: sandbox.BackendKindK8s, Sessions: newRegistry(t), K8s: cfg})
	if err != nil {
		t.Fatal(err)
	}
	if backend.(*K8sBackend).cfg.HomesPVCName != "retained" {
		t.Fatal("factory dropped homes claim")
	}
}

func TestBotHomeManifestIsolationAndNilCompatibility(t *testing.T) {
	b, h := canonicalHomeTestBackend(t)
	binding, err := b.botStorage.Binding(h)
	if err != nil {
		t.Fatal(err)
	}
	spec := sandbox.SessionSpec{SessionID: binding.ResourceID, BotHome: h}
	pod, err := b.buildPodManifest(spec)
	if err != nil {
		t.Fatal(err)
	}
	if len(pod.Spec.InitContainers) != 0 {
		t.Fatal("public-only home launched an initializer")
	}
	expected := "v1/orgs/org/teams/team/sessions/" + binding.ResourceID + "/" + binding.Generation + "/public"
	public, err := b.botStorage.PublicSubpath(h)
	if err != nil || public != expected {
		t.Fatalf("public subpath: %q, want %q: %v", public, expected, err)
	}
	volumes, claims, mounts := 0, 0, 0
	for _, v := range pod.Spec.Volumes {
		if v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == "homes" {
			claims++
			if v.Name != volumeBotHome {
				t.Fatalf("shared claim alias: %+v", v)
			}
		}
		if v.Name == volumeBotHome {
			volumes++
			if v.PersistentVolumeClaim == nil || v.PersistentVolumeClaim.ClaimName != "homes" || v.PersistentVolumeClaim.ReadOnly || v.VolumeSource != (corev1.VolumeSource{PersistentVolumeClaim: v.PersistentVolumeClaim}) {
				t.Fatalf("incorrect home volume: %+v", v)
			}
		}
	}
	for _, c := range append(pod.Spec.InitContainers, pod.Spec.Containers...) {
		for _, m := range c.VolumeMounts {
			if m.Name != volumeBotHome {
				continue
			}
			mounts++
			if c.Name != containerName || m.SubPath != expected || m.MountPath != mountBotHome || m.ReadOnly || m.SubPathExpr != "" || m.MountPropagation != nil {
				t.Fatalf("unsafe home mount in %s: %+v", c.Name, m)
			}
		}
	}
	if volumes != 1 || claims != 1 || mounts != 1 {
		t.Fatalf("home volume/claim/mount counts: %d/%d/%d", volumes, claims, mounts)
	}
	if pod.Spec.AutomountServiceAccountToken == nil || *pod.Spec.AutomountServiceAccountToken {
		t.Fatal("workload can access control-plane metadata")
	}
	plain, err := b.buildPodManifest(sandbox.SessionSpec{SessionID: "plain"})
	if err != nil {
		t.Fatal(err)
	}
	if len(plain.Spec.Volumes) != 3 || plain.Spec.Volumes[2].EmptyDir == nil || len(plain.Spec.InitContainers) != 0 {
		t.Fatal("ordinary session changed")
	}
	disabled, _ := newBackendWithFakeClient(t)
	old, err := disabled.buildPodManifest(sandbox.SessionSpec{SessionID: "plain"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(plain.Spec, old.Spec) {
		t.Fatal("opt-in config changed ordinary pod spec")
	}
	for _, ref := range []string{"../other", "/root", "k8s-home-v1:../../", b.botHomeRef(h.Scope), "homes/other", h.Ref + "x"} {
		bad := h.Clone()
		bad.Ref = ref
		if _, err := b.buildPodManifest(sandbox.SessionSpec{SessionID: "bad", BotHome: bad}); err == nil {
			t.Fatalf("accepted unsafe reference %q", ref)
		}
	}
	bad := h.Clone()
	bad.Backend = sandbox.BackendKindDocker
	if _, err := b.buildPodManifest(sandbox.SessionSpec{SessionID: "bad", BotHome: bad}); err == nil {
		t.Fatal("accepted foreign backend")
	}
	bad = h.Clone()
	bad.Scope.TeamID = "other"
	if _, err := b.buildPodManifest(sandbox.SessionSpec{SessionID: "bad", BotHome: bad}); err == nil {
		t.Fatal("accepted foreign scope")
	}
}

func TestBotHomeSessionRecoveryConflictAndDestroy(t *testing.T) {
	b, h := canonicalHomeTestBackend(t)
	ctx := context.Background()
	original := h.Clone()
	binding, err := b.botStorage.Binding(h)
	if err != nil {
		t.Fatal(err)
	}
	spec := sandbox.SessionSpec{SessionID: binding.ResourceID, BotHome: h}
	if _, err := b.CreateSession(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if _, err := b.CreateSession(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if _, err := b.CreateSession(ctx, sandbox.SessionSpec{SessionID: spec.SessionID}); err == nil {
		t.Fatal("silently dropped retained binding")
	}
	otherScope := h.Scope
	otherScope.BotID = uuid.NewString()
	other, err := b.botStorage.NewSessionBinding(otherScope, uuid.NewString(), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.CreateSession(ctx, sandbox.SessionSpec{SessionID: spec.SessionID, BotHome: other}); err == nil {
		t.Fatal("rebound retained home")
	}
	if err := b.client.CoreV1().Pods(b.cfg.Namespace).Delete(ctx, podNameForSession(spec.SessionID), metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	// Backend reconstruction recovers stored Kubernetes session metadata using
	// the same externally composed storage identity, not process/service durability.
	restored, err := New(b.cfg)
	if err != nil {
		t.Fatal(err)
	}
	service := b.botStorage
	restored.SetFileService(service.Client, service.StorageInstanceID, service.Audience, service.Volume, service.SigningKey)
	if err := restored.StartSession(ctx, spec.SessionID); err != nil {
		t.Fatal(err)
	}
	pod, err := b.client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, podNameForSession(spec.SessionID), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.validatePodBotHome(pod, original); err != nil {
		t.Fatal(err)
	}
	expected := "v1/orgs/org/teams/team/sessions/" + binding.ResourceID + "/" + binding.Generation + "/public"
	mounts := 0
	for _, c := range pod.Spec.Containers {
		for _, m := range c.VolumeMounts {
			if m.Name == volumeBotHome {
				mounts++
				if m.SubPath != expected || m.MountPath != mountBotHome {
					t.Fatalf("recovered wrong public mount: %+v", m)
				}
			}
		}
	}
	if mounts != 1 || !h.Equal(original) {
		t.Fatal("recovery changed original home binding or mount count")
	}
	cm, err := b.client.CoreV1().ConfigMaps(b.cfg.Namespace).Get(ctx, botHomeSessionName(spec.SessionID), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	if cm.Immutable == nil || !*cm.Immutable || cm.Data["session"] != spec.SessionID || cm.Data["binding"] != string(raw) {
		t.Fatal("recovery changed immutable stored home binding")
	}
	if err := restored.DestroySession(ctx, spec.SessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := b.client.CoreV1().PersistentVolumeClaims(b.cfg.Namespace).Get(ctx, "homes", metav1.GetOptions{}); err != nil {
		t.Fatal("destroy deleted retained claim", err)
	}
	if _, err := b.client.CoreV1().ConfigMaps(b.cfg.Namespace).Get(ctx, botHomeSessionName(spec.SessionID), metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("session metadata not deleted: %v", err)
	}
	if err := restored.DestroySession(ctx, spec.SessionID); err != nil {
		t.Fatal("absent-session destroy was not idempotent", err)
	}
	// Reusing the same binding checks metadata cleanup, not fresh compute admission.
	if _, err := b.CreateSession(ctx, sandbox.SessionSpec{SessionID: "next-run", BotHome: h}); err != nil {
		t.Fatal(err)
	}
	if !h.Equal(original) {
		t.Fatal("cleanup/reuse changed original binding")
	}
	for _, action := range b.client.(*fake.Clientset).Actions() {
		if action.GetVerb() == "delete" && action.GetResource().Resource == "persistentvolumeclaims" {
			t.Fatal("session cleanup attempted PVC deletion")
		}
	}
}

func TestBotHomeExistingPodConflict(t *testing.T) {
	b, h := canonicalHomeTestBackend(t)
	ctx := context.Background()
	pod, err := b.buildPodManifest(sandbox.SessionSpec{SessionID: "collision"})
	if err != nil {
		t.Fatal(err)
	}
	existing, err := b.client.CoreV1().Pods(b.cfg.Namespace).Create(ctx, pod, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.CreateSession(ctx, sandbox.SessionSpec{SessionID: "collision", BotHome: h}); err == nil {
		t.Fatal("adopted pod with different home")
	}
	retained, err := b.client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, existing.Name, metav1.GetOptions{})
	if err != nil {
		t.Fatal("conflict removed existing pod", err)
	}
	if !reflect.DeepEqual(existing, retained) {
		t.Fatal("conflict changed existing pod")
	}
	for _, action := range b.client.(*fake.Clientset).Actions() {
		if action.GetVerb() == "delete" && action.GetResource().Resource == "pods" {
			t.Fatal("conflict attempted existing pod teardown")
		}
	}
}

func TestBotHomeOwnershipInit(t *testing.T) {
	for _, scenario := range []string{"fresh", "conflict", "unowned-data", "symlink", "unsafe-owner"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir()
			data := filepath.Join(dir, "data")
			if err := os.Mkdir(data, 0700); err != nil {
				t.Fatal(err)
			}
			wantErr := scenario != "fresh"
			switch scenario {
			case "conflict":
				os.WriteFile(filepath.Join(dir, ".owner"), []byte("other"), 0600)
			case "unowned-data":
				os.WriteFile(filepath.Join(data, "file"), []byte("valuable"), 0600)
			case "symlink":
				os.Remove(data)
				os.Symlink(t.TempDir(), data)
			case "unsafe-owner":
				os.Symlink(filepath.Join(dir, "missing"), filepath.Join(dir, ".owner"))
			}
			// Replace only the fixed mount and chown syscall: manifest owns UID 0;
			// developer unit tests run unprivileged. Other filesystem checks are real.
			script := strings.ReplaceAll(botHomeInitScript, mountBotHome, dir)
			script = strings.ReplaceAll(script, "chown 0:0 data", ": ownership")
			run := func() error {
				cmd := exec.Command("/bin/sh", "-c", script)
				cmd.Env = append(os.Environ(), "EXPECTED_OWNER=opaque-owner")
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Log(string(out))
				}
				return err
			}
			err := run()
			if (err != nil) != wantErr {
				t.Fatalf("init error %v wantErr=%v", err, wantErr)
			}
			if !wantErr {
				if err := os.WriteFile(filepath.Join(data, "keep"), []byte("persisted"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(data, 0750); err != nil {
					t.Fatal(err)
				}
				if err := run(); err != nil {
					t.Fatal("repeat init", err)
				}
				info, _ := os.Stat(data)
				if info.Mode().Perm() != 0750 {
					t.Fatal("reinitialized permissions")
				}
				got, _ := os.ReadFile(filepath.Join(data, "keep"))
				if string(got) != "persisted" {
					t.Fatal("lost data")
				}
			}
		})
	}
}

func TestBotHomeEntrypointContract(t *testing.T) {
	script := EntrypointScript(EntrypointScriptOptions{})
	if !strings.Contains(script, botHomeMountScript) {
		t.Fatal("generated entrypoint omits retained home")
	}
	if strings.Index(script, botHomeMountScript) > strings.Index(script, "# --- 3. Hand off") {
		t.Fatal("mount after chroot")
	}
	for _, script := range []string{buildCaptureScript(mountLayers, "builder"), buildPersistUpperScript(mountUppers, "")} {
		if strings.Contains(script, mountBotHome) || strings.Contains(script, "-C /sandbox/rootfs") {
			t.Fatal("home captured in upper snapshot")
		}
	}
	for _, value := range []string{"../root", "/root", "true"} {
		cmd := exec.Command("/bin/sh", "-c", botHomeMountScript)
		cmd.Env = append(os.Environ(), "ASTONISH_BOT_HOME="+value)
		if err := cmd.Run(); err == nil {
			t.Fatalf("accepted unsafe mode %q", value)
		}
	}
	cmd := exec.Command("/bin/sh", "-c", botHomeMountScript)
	cmd.Env = append(os.Environ(), "ASTONISH_BOT_HOME=")
	if err := cmd.Run(); err != nil {
		t.Fatal("ordinary entrypoint changed", err)
	}
}

func TestBotHomeOwnedSession(t *testing.T) {
	b, old := sharedHomeFilesBackend(t, func(_ http.ResponseWriter, _ *http.Request, _ *bufio.Reader, _ sandbox.FileServiceGrant) {
		t.Error("unexpected non-ensure")
	})
	client := b.client.(*fake.Clientset)
	client.ClearActions()
	for _, ownership := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		session := uuid.NewString()
		expected, err := b.botStorage.NewOwnedSessionBinding(old.Scope, ownership, session, "")
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2; i++ {
			h, err := b.EnsureBotHomeOwnedSession(t.Context(), old.Scope, ownership, session)
			if err != nil || !h.Equal(expected) {
				t.Fatal(h, err)
			}
		}
		storage, err := b.botStorage.Binding(expected)
		if err != nil {
			t.Fatal(err)
		}
		if ownership == store.BotScopePersonal && (storage.ResourceScope != store.FileResourceUser || storage.OwnerID != old.Scope.UserID) {
			t.Fatal("platform personal stored under team", storage)
		}
		// Existing-only admission must find the ledger created by owned provisioning.
		if err := b.mutateBotHomeFenceMode(t.Context(), expected, true, func(state botHomeFenceState, _ map[string]botHomeReservation) error {
			if state != botHomeActive {
				t.Fatal("owned home not active")
			}
			return nil
		}); err != nil {
			t.Fatal("owned provisioning omitted ledger", err)
		}
		sentinel := errors.New("journal failed")
		_, err = b.CreateBotHomeRestoreTargetFromSourceJournaled(t.Context(), expected, func(target *sandbox.BotHomeBinding) error {
			got, marked, err := sandbox.InspectBotHomeBindingOwnership(target)
			if err != nil || !marked || got != ownership {
				t.Fatal(got, marked, err)
			}
			source, _ := b.botStorage.Binding(expected)
			dest, err := b.botStorage.Binding(target)
			if err != nil || dest.Generation == source.Generation {
				t.Fatal(dest, err)
			}
			dest.Generation = source.Generation
			if *dest != *source {
				t.Fatal("source identity changed")
			}
			return sentinel
		})
		if !errors.Is(err, sentinel) {
			t.Fatal(err)
		}
	}
	creates := 0
	for _, action := range client.Actions() {
		if action.GetResource().Resource != "configmaps" {
			t.Fatal("compute/helper API called", action)
		}
		if action.GetVerb() == "create" {
			creates++
		}
	}
	if creates != 2 {
		t.Fatal("missing or duplicate owned ledgers", creates)
	}
	client.ClearActions()
	for _, ownership := range []store.BotScope{"", "unknown"} {
		if _, err := b.EnsureBotHomeOwnedSession(t.Context(), old.Scope, ownership, uuid.NewString()); err == nil {
			t.Fatal("invalid ownership allocated")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := b.EnsureBotHomeOwnedSession(ctx, old.Scope, store.BotScopePersonal, uuid.NewString()); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if len(client.Actions()) != 0 {
		t.Fatal("invalid/cancelled request reached Kubernetes")
	}
}
