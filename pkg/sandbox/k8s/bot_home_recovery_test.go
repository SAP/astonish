package k8s

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

type recoveryHTTPAudit struct {
	base   http.RoundTripper
	key    []byte
	mu     sync.Mutex
	grants []sandbox.FileServiceGrant
	fail   bool
}

func (a *recoveryHTTPAudit) RoundTrip(r *http.Request) (*http.Response, error) {
	reader := bufio.NewReader(r.Body)
	line, err := reader.ReadBytes('\n')
	if err != nil {
		return nil, err
	}
	var envelope sandbox.FileServiceRequest
	if err = json.Unmarshal(line, &envelope); err != nil {
		return nil, err
	}
	payload, signature, ok := strings.Cut(envelope.Capability, ".")
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil || !ok {
		return nil, errors.New("invalid recovery capability")
	}
	sig, err := base64.RawURLEncoding.DecodeString(signature)
	mac := hmac.New(sha256.New, a.key)
	_, _ = mac.Write(raw)
	if err != nil || !hmac.Equal(sig, mac.Sum(nil)) {
		return nil, errors.New("unsigned recovery capability")
	}
	var grant sandbox.FileServiceGrant
	if err = json.Unmarshal(raw, &grant); err != nil {
		return nil, err
	}
	if grant.RequestDigest != sandbox.FileServiceRequestDigest(envelope.Request) {
		return nil, errors.New("wrong recovery request digest")
	}
	a.mu.Lock()
	a.grants = append(a.grants, grant)
	fail := a.fail
	a.mu.Unlock()
	if fail {
		return nil, errors.New("recovery transport unavailable")
	}
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(line), reader), r.Body}
	return a.base.RoundTrip(r)
}

func (a *recoveryHTTPAudit) snapshot() []sandbox.FileServiceGrant {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]sandbox.FileServiceGrant(nil), a.grants...)
}

func recoveryDirectories(t *testing.T, root string) []string {
	t.Helper()
	var dirs []string
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			dirs = append(dirs, path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return dirs
}

func TestBotHomeRecoveryMissingStorageDoesNotProvision(t *testing.T) {
	for _, mode := range []string{"nil", "invalid-ref", "missing-generation", "missing-public", "malformed-owner", "purged"} {
		t.Run(mode, func(t *testing.T) {
			b, h, generation := localHomeFilesBackend(t)
			transport := &http.Transport{DisableKeepAlives: true}
			t.Cleanup(transport.CloseIdleConnections)
			b.botStorage.Client.HTTP = &http.Client{Transport: transport}
			ctx := t.Context()
			sibling, err := b.CreateBotHomeRestoreTargetFromSourceJournaled(ctx, h, func(*sandbox.BotHomeBinding) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			siblingPublic, err := b.botStorage.PublicSubpath(sibling)
			if err != nil {
				t.Fatal(err)
			}
			siblingDir := filepath.Join(filepath.Dir(generation), filepath.Base(filepath.Dir(siblingPublic)))
			marker := filepath.Join(siblingDir, "public", "sibling.txt")
			if err := os.WriteFile(marker, []byte("untouched sibling"), 0600); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "nil":
				h = nil
			case "invalid-ref":
				h.Ref += "-invalid"
			case "missing-generation":
				h, err = b.botStorage.NewRestoreBinding(h)
				if err != nil {
					t.Fatal(err)
				}
				public, err := b.botStorage.PublicSubpath(h)
				if err != nil {
					t.Fatal(err)
				}
				missing := filepath.Join(filepath.Dir(generation), filepath.Base(filepath.Dir(public)))
				if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("missing generation exists: %v", err)
				}
			case "missing-public":
				if err := os.RemoveAll(filepath.Join(generation, "public")); err != nil {
					t.Fatal(err)
				}
			case "malformed-owner":
				if err := os.WriteFile(filepath.Join(generation, "control", "public-ownership-v1"), []byte("invalid owner policy\n"), 0600); err != nil {
					t.Fatal(err)
				}
			case "purged":
				// Production purge: retire admission first, then purge.
				if err := b.ReconcileBotHomeSessions(ctx, h, func(context.Context) error { return nil }); err != nil {
					t.Fatal(err)
				}
				if err := b.DeleteBotHome(ctx, h); err != nil {
					t.Fatal(err)
				}
			}
			// Sibling provisioning and purge retirement own admission metadata;
			// only the recovery below must be Kubernetes-API free.
			b.client.(*fake.Clientset).ClearActions()
			audit := &recoveryHTTPAudit{base: http.DefaultTransport, key: b.botStorage.SigningKey}
			b.botStorage.Client.HTTP = &http.Client{Transport: audit}
			before := recoveryDirectories(t, filepath.Dir(generation))
			if err := b.RecoverBotHome(ctx, h); err == nil {
				t.Fatal("recovered unavailable exact generation")
			}
			if after := recoveryDirectories(t, filepath.Dir(generation)); !reflect.DeepEqual(before, after) {
				t.Fatalf("recovery created directories: %v -> %v", before, after)
			}
			for _, grant := range audit.snapshot() {
				if grant.Operation != "list" || grant.Domain != sandbox.FileServicePublic {
					t.Fatalf("recovery provisioned/fell back: %+v", grant)
				}
				binding, err := b.botStorage.Binding(h)
				if err != nil || grant.Binding != *binding {
					t.Fatalf("recovery selected sibling: %+v %v", grant, err)
				}
			}
			if data, err := os.ReadFile(marker); err != nil || string(data) != "untouched sibling" {
				t.Fatalf("sibling changed: %q %v", data, err)
			}
			if actions := b.client.(*fake.Clientset).Actions(); len(actions) != 0 {
				t.Fatalf("recovery used compute/helpers: %v", actions)
			}
		})
	}
}

// File recovery is independent of compute fences; existing-only compute
// admission must still reject absent, malformed and terminal fences.
func TestBotHomeRecoveryComputeFenceExistingOnly(t *testing.T) {
	for _, mode := range []string{"missing", "malformed", "deleted"} {
		t.Run(mode, func(t *testing.T) {
			b, h := canonicalHomeTestBackend(t)
			client := b.client.(*fake.Clientset)
			if mode != "missing" {
				raw, _ := json.Marshal(h)
				cms := client.CoreV1().ConfigMaps(b.cfg.Namespace)
				cm, err := cms.Get(t.Context(), botHomeFenceName(h), metav1.GetOptions{})
				if err != nil {
					t.Fatal(err)
				}
				cm.Data = map[string]string{"binding": string(raw), "state": string(botHomeActive), "reservations": `{"attempt":{"pod":"retained","pending":true}}`}
				if mode == "malformed" {
					cm.Data["binding"] = "{}"
				} else {
					cm.Data["state"] = string(botHomeDeleted)
				}
				if _, err := cms.Update(t.Context(), cm, metav1.UpdateOptions{}); err != nil {
					t.Fatal(err)
				}
			} else if err := client.CoreV1().ConfigMaps(b.cfg.Namespace).Delete(t.Context(), botHomeFenceName(h), metav1.DeleteOptions{}); err != nil {
				// canonicalHomeTestBackend provisions the fence; "missing"
				// represents its later loss.
				t.Fatal(err)
			}
			client.ClearActions()
			if err := b.settleBotHomeMode(t.Context(), h, "attempt", true); err == nil {
				t.Fatal("admitted invalid existing-only compute fence")
			}
			for _, action := range client.Actions() {
				if action.GetVerb() != "get" {
					t.Fatalf("reconstructed fence: %v", action)
				}
			}
		})
	}
}

func TestBotHomeRestoredGenerationExactRecovery(t *testing.T) {
	for _, mode := range []string{"success", "missing-public", "malformed-owner", "transport"} {
		t.Run(mode, func(t *testing.T) {
			b, source, sourceDir := localHomeFilesBackend(t)
			ctx := t.Context()
			var journaled *sandbox.BotHomeBinding
			target, err := b.CreateBotHomeRestoreTargetFromSourceJournaled(ctx, source, func(h *sandbox.BotHomeBinding) error { journaled = h.Clone(); return nil })
			if err != nil || !target.Equal(journaled) {
				t.Fatalf("journaled target: %v %v", target, err)
			}
			// Target provisioning creates its own admission fence (metadata only).
			b.client.(*fake.Clientset).ClearActions()
			sourceBinding, err := b.botStorage.Binding(source)
			if err != nil {
				t.Fatal(err)
			}
			targetBinding, err := b.botStorage.Binding(target)
			if err != nil {
				t.Fatal(err)
			}
			if sourceBinding.ResourceID != targetBinding.ResourceID || sourceBinding.Generation == targetBinding.Generation {
				t.Fatal("restore changed session or reused source generation")
			}
			targetPublic, err := b.botStorage.PublicSubpath(target)
			if err != nil {
				t.Fatal(err)
			}
			targetDir := filepath.Join(filepath.Dir(sourceDir), filepath.Base(filepath.Dir(targetPublic)))
			for path, data := range map[string]string{filepath.Join(sourceDir, "public", "source-only.txt"): "source bytes", filepath.Join(targetDir, "public", "target-only.txt"): "target bytes"} {
				if err := os.WriteFile(path, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			switch mode {
			case "missing-public":
				if err := os.RemoveAll(filepath.Join(targetDir, "public")); err != nil {
					t.Fatal(err)
				}
			case "malformed-owner":
				if err := os.WriteFile(filepath.Join(targetDir, "control", "public-ownership-v1"), []byte("invalid owner policy\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			audit := &recoveryHTTPAudit{base: http.DefaultTransport, key: b.botStorage.SigningKey, fail: mode == "transport"}
			b.botStorage.Client.HTTP = &http.Client{Transport: audit}
			before := recoveryDirectories(t, filepath.Dir(sourceDir))
			original := target.Clone()
			err = b.RecoverBotHome(ctx, target)
			if (err == nil) != (mode == "success") {
				t.Fatalf("%s recovery: %v", mode, err)
			}
			if !target.Equal(original) {
				t.Fatal("recovery rewrote target")
			}
			grants := audit.snapshot()
			if len(grants) != 1 || grants[0].Binding != *targetBinding || grants[0].Domain != sandbox.FileServicePublic || grants[0].Namespace != sandbox.FileServiceSessions || grants[0].Operation != "list" {
				t.Fatalf("not exact signed target list/no ensure: %+v", grants)
			}
			if mode == "success" {
				page, err := b.ListBotHomeFiles(ctx, target, ".", "", 10)
				if err != nil || page == nil {
					t.Fatalf("target list: %v %v", page, err)
				}
				raw, _ := json.Marshal(page)
				if !bytes.Contains(raw, []byte("target-only.txt")) || bytes.Contains(raw, []byte("source-only.txt")) {
					t.Fatalf("source fallback: %s", raw)
				}
				if data, err := os.ReadFile(filepath.Join(targetDir, "public", "target-only.txt")); err != nil || string(data) != "target bytes" {
					t.Fatalf("target bytes: %q %v", data, err)
				}
			}
			if data, err := os.ReadFile(filepath.Join(sourceDir, "public", "source-only.txt")); err != nil || string(data) != "source bytes" {
				t.Fatalf("source changed: %q %v", data, err)
			}
			if after := recoveryDirectories(t, filepath.Dir(sourceDir)); !reflect.DeepEqual(before, after) {
				t.Fatal("recovery provisioned directories")
			}
			if actions := b.client.(*fake.Clientset).Actions(); len(actions) != 0 {
				t.Fatalf("compute/helpers/exec used: %v", actions)
			}
		})
	}
}

func TestBotHomeRejectUnsafeRecoveredPod(t *testing.T) {
	for _, mode := range []string{"claim-root", "traversal", "expression", "target", "private", "sibling", "source", "pvc-alias", "initializer-root", "token", "home-env", "missing-mode"} {
		t.Run(mode, func(t *testing.T) {
			b, h := canonicalHomeTestBackend(t)
			source := h.Clone()
			if mode == "source" {
				var err error
				h, err = b.botStorage.NewRestoreBinding(source)
				if err != nil {
					t.Fatal(err)
				}
				// Restore-target provisioning allocates the target's own fence.
				if err := b.createRestoreTargetFence(t.Context(), h); err != nil {
					t.Fatal(err)
				}
			}
			binding, err := b.botStorage.Binding(h)
			if err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			spec := sandbox.SessionSpec{SessionID: binding.ResourceID, BotHome: h}
			if _, err := b.CreateSession(ctx, spec); err != nil {
				t.Fatal(err)
			}
			client := b.client.(*fake.Clientset)
			pods := client.CoreV1().Pods(b.cfg.Namespace)
			pod, err := pods.Get(ctx, podNameForSession(spec.SessionID), metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if len(pod.Spec.InitContainers) != 0 {
				t.Fatal("valid public baseline has initializer")
			}
			var mount *corev1.VolumeMount
			for i := range pod.Spec.Containers[0].VolumeMounts {
				if pod.Spec.Containers[0].VolumeMounts[i].Name == volumeBotHome {
					mount = &pod.Spec.Containers[0].VolumeMounts[i]
				}
			}
			if mount == nil {
				t.Fatal("missing named public mount")
			}
			switch mode {
			case "claim-root":
				mount.SubPath = ""
			case "traversal":
				mount.SubPath = "../other/public"
			case "expression":
				mount.SubPathExpr = "$(OTHER)"
			case "target":
				mount.MountPath = "/root"
			case "private":
				mount.SubPath = filepath.ToSlash(filepath.Join(filepath.Dir(mount.SubPath), "private"))
			case "source", "sibling":
				other := source
				if mode == "sibling" {
					other, err = b.botStorage.NewRestoreBinding(h)
					if err != nil {
						t.Fatal(err)
					}
				}
				mount.SubPath, err = b.botStorage.PublicSubpath(other)
				if err != nil {
					t.Fatal(err)
				}
			case "pvc-alias":
				pod.Spec.Volumes = append(pod.Spec.Volumes, corev1.Volume{Name: "shared-alias", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: b.botStorage.Volume}}})
			case "initializer-root":
				pod.Spec.InitContainers = []corev1.Container{{Name: "unsafe-initializer", Image: "fixture", VolumeMounts: []corev1.VolumeMount{{Name: volumeBotHome, MountPath: "/shared"}}}}
			case "token":
				pod.Spec.AutomountServiceAccountToken = botHomeBool(true)
			case "home-env":
				pod.Spec.Containers[0].Env = append(pod.Spec.Containers[0].Env, corev1.EnvVar{Name: "HOME", Value: "/tmp"})
			case "missing-mode":
				env := pod.Spec.Containers[0].Env
				for i, e := range env {
					if e.Name == "ASTONISH_BOT_HOME" {
						pod.Spec.Containers[0].Env = append(env[:i], env[i+1:]...)
						break
					}
				}
			}
			pod.Status.Phase = corev1.PodRunning
			if _, err := pods.Update(ctx, pod, metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			rec, err := b.sessions.GetSession(spec.SessionID)
			if err != nil || rec == nil {
				t.Fatalf("registry: %v %v", rec, err)
			}
			recipe, template := rec.UpperLayerID, rec.TemplateID
			client.ClearActions()
			if _, err := b.CreateSession(ctx, spec); err == nil {
				t.Fatal("adopted unsafe retained pod")
			}
			if err := b.StartSession(ctx, spec.SessionID); err == nil {
				t.Fatal("started unsafe retained pod")
			}
			current, err := pods.Get(ctx, pod.Name, metav1.GetOptions{})
			if err != nil || !reflect.DeepEqual(pod.Spec, current.Spec) || !reflect.DeepEqual(pod.Annotations, current.Annotations) {
				t.Fatalf("unsafe pod replaced/changed: %v", err)
			}
			rec, err = b.sessions.GetSession(spec.SessionID)
			if err != nil || rec == nil || rec.UpperLayerID != recipe || rec.TemplateID != template {
				t.Fatal("denial changed registry recipe")
			}
			for _, action := range client.Actions() {
				// Failed idempotent Create owns admission bookkeeping on the
				// existing fence, but may not replace/adopt compute or metadata.
				if action.GetVerb() == "update" && action.GetResource().Resource == "configmaps" {
					cm := action.(k8stesting.UpdateAction).GetObject().(*corev1.ConfigMap)
					if cm.Name == botHomeFenceName(h) {
						continue
					}
				}
				if action.GetVerb() != "get" {
					t.Fatalf("unsafe recovery replaced compute/metadata: %v", action)
				}
			}
		})
	}
}

func TestBotHomeCannotUpgradeOrdinarySession(t *testing.T) {
	b, h := canonicalHomeTestBackend(t)
	ctx := context.Background()
	if _, err := b.CreateSession(ctx, sandbox.SessionSpec{SessionID: "ordinary"}); err != nil {
		t.Fatal(err)
	}
	client := b.client.(*fake.Clientset)
	pods := client.CoreV1().Pods(b.cfg.Namespace)
	original, err := pods.Get(ctx, podNameForSession("ordinary"), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	original = original.DeepCopy()
	rec, err := b.sessions.GetSession("ordinary")
	if err != nil || rec == nil {
		t.Fatalf("ordinary registry: %v, %v", rec, err)
	}
	recipe, template := rec.UpperLayerID, rec.TemplateID
	client.ClearActions()
	if _, err := b.CreateSession(ctx, sandbox.SessionSpec{SessionID: "ordinary", BotHome: h}); err == nil || err.Error() != "sandbox/k8s: cannot attach retained home to existing unbound session" {
		t.Fatalf("upgraded ordinary session or wrong guard: %v", err)
	}
	if _, err := client.CoreV1().ConfigMaps(b.cfg.Namespace).Get(ctx, botHomeSessionName("ordinary"), metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("ordinary session acquired home metadata: %v", err)
	}
	current, err := pods.Get(ctx, podNameForSession("ordinary"), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(original.Spec, current.Spec) || !reflect.DeepEqual(original.Annotations, current.Annotations) {
		t.Fatal("denied upgrade changed ordinary pod")
	}
	rec, err = b.sessions.GetSession("ordinary")
	if err != nil || rec == nil || rec.UpperLayerID != recipe || rec.TemplateID != template {
		t.Fatalf("denied upgrade changed ordinary recipe: %v, %v", rec, err)
	}
	for _, action := range client.Actions() {
		if action.GetVerb() != "get" {
			t.Fatalf("denied upgrade mutated Kubernetes: %s %s", action.GetVerb(), action.GetResource().Resource)
		}
	}
}

func TestBotHomeCorruptMetadataFailsClosed(t *testing.T) {
	b, h := canonicalHomeTestBackend(t)
	ctx := context.Background()
	binding, err := b.botStorage.Binding(h)
	if err != nil {
		t.Fatal(err)
	}
	spec := sandbox.SessionSpec{SessionID: binding.ResourceID, BotHome: h}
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
	raw, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	if cm.Data["session"] != spec.SessionID || cm.Data["binding"] != string(raw) {
		t.Fatal("original immutable metadata does not match canonical binding")
	}
	rec, err := b.sessions.GetSession(spec.SessionID)
	if err != nil || rec == nil {
		t.Fatalf("canonical registry: %v, %v", rec, err)
	}
	recipe, template := rec.UpperLayerID, rec.TemplateID
	// Fake API allows simulating external backup corruption of immutable metadata.
	cm.Data["binding"] = "{invalid"
	if _, err := cms.Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := b.client.CoreV1().Pods(b.cfg.Namespace).Delete(ctx, podNameForSession(spec.SessionID), metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	client := b.client.(*fake.Clientset)
	client.ClearActions()
	if err := b.StartSession(ctx, spec.SessionID); err == nil || err.Error() != "StartSession: recreate pod: sandbox/k8s: invalid session home metadata" {
		t.Fatalf("recovered corrupt binding or wrong guard: %v", err)
	}
	if _, err := client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, podNameForSession(spec.SessionID), metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("corrupt recovery recreated pod: %v", err)
	}
	cm, err = cms.Get(ctx, botHomeSessionName(spec.SessionID), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if cm.Immutable == nil || !*cm.Immutable || cm.Data["session"] != spec.SessionID || cm.Data["binding"] != "{invalid" {
		t.Fatal("corrupt recovery changed immutable metadata")
	}
	rec, err = b.sessions.GetSession(spec.SessionID)
	if err != nil || rec == nil || rec.UpperLayerID != recipe || rec.TemplateID != template {
		t.Fatalf("corrupt recovery changed saved recipe: %v, %v", rec, err)
	}
	for _, action := range client.Actions() {
		if action.GetVerb() != "get" {
			t.Fatalf("corrupt recovery mutated Kubernetes: %s %s", action.GetVerb(), action.GetResource().Resource)
		}
	}
}
