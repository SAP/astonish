package k8s_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/sandbox/k8s"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	kt "k8s.io/client-go/testing"
)

func TestK8sAuthorizedHomeDeleteRetiresReleasedComputeBeforePurge(t *testing.T) {
	for _, mode := range []string{"released", "missing-ledger", "pending", "delete-error", "finalizer", "foreign-mount", "replacement", "changed-epoch", "init-mount", "ephemeral-mount", "device-mount", "subpath-expr", "authorization-lost", "restart-retry", "changed-epoch-before-delete", "registry-error", "target-generation-only", "dot-root", "absolute-root"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			r, err := sandbox.NewSessionRegistry()
			if err != nil {
				t.Fatal(err)
			}
			c := fake.NewSimpleClientset()
			b, err := k8s.New(k8s.Config{Sessions: r, Client: c})
			if err != nil {
				t.Fatal(err)
			}
			key := []byte(strings.Repeat("k", 32))
			var purges atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				_ = http.NewResponseController(w).EnableFullDuplex()
				reader := bufio.NewReader(req.Body)
				line, _ := reader.ReadBytes('\n')
				var envelope sandbox.FileServiceRequest
				_ = json.Unmarshal(line, &envelope)
				part, _, _ := strings.Cut(envelope.Capability, ".")
				raw, _ := base64.RawURLEncoding.DecodeString(part)
				var grant sandbox.FileServiceGrant
				_ = json.Unmarshal(raw, &grant)
				if grant.Operation == "receipt" {
					var q struct {
						OriginalDigest string `json:"original_digest"`
					}
					_ = json.Unmarshal(envelope.Request, &q)
					_ = json.NewEncoder(w).Encode(sandbox.FileServiceReceipt{OperationID: grant.OperationID, RequestDigest: q.OriginalDigest, State: sandbox.FileServiceNotSubmitted})
					return
				}
				if grant.Operation == "purge" {
					purges.Add(1)
					if _, err := c.CoreV1().Pods("astonish-sandboxes").Get(context.Background(), retiredPodName(), metav1.GetOptions{}); !apierrors.IsNotFound(err) {
						t.Error("purge occurred before exact pod death")
					}
				}
				if grant.Operation == "purge" {
					var header [5]byte
					header[0] = 2
					body := []byte{}
					binary.BigEndian.PutUint32(header[1:], uint32(len(body)))
					_, _ = w.Write(header[:])
					_, _ = w.Write(body)
					_ = http.NewResponseController(w).Flush()
					_, _ = reader.ReadBytes('\n')
				}
				body, _ := json.Marshal(sandbox.FileServiceReceipt{State: sandbox.FileServiceDurable, OperationID: grant.OperationID, RequestDigest: grant.RequestDigest})
				var header [5]byte
				header[0] = 3
				binary.BigEndian.PutUint32(header[1:], uint32(len(body)))
				_, _ = w.Write(header[:])
				_, _ = w.Write(body)
			}))
			defer server.Close()
			b.SetFileService(&sandbox.FileServiceClient{URL: server.URL}, "files-test", "files", "homes", key)
			fs := &sandbox.BotFileService{Client: &sandbox.FileServiceClient{URL: server.URL}, StorageInstanceID: "files-test", Audience: "files", Volume: "homes", SigningKey: key, Backend: sandbox.BackendKindK8s}
			id := uuid.New()
			h, err := fs.NewSessionBinding(sandbox.BotHomeScope{UserID: "user", BotID: id.String()}, id.String(), "")
			if err != nil {
				t.Fatal(err)
			}
			if mode != "missing-ledger" {
				if _, err = b.EnsureBotHome(context.Background(), h.Scope); err != nil {
					t.Fatal(err)
				}
			}
			// Canonical session name in production is astn-s-<session>.
			session := "retired"
			podName := retiredPodName()
			if err = r.PutSession(&store.SandboxSession{SessionID: session, Backend: "k8s", PodName: podName, CreatedBy: "user"}); err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(h)
			// Derive the metadata name by the same documented SHA256 identifier.
			cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: metadataName(session), Namespace: "astonish-sandboxes", UID: "meta-uid", ResourceVersion: "1"}, Immutable: ptr(true), Data: map[string]string{"session": session, "binding": string(raw)}}
			_, _ = c.CoreV1().ConfigMaps("astonish-sandboxes").Create(context.Background(), cm, metav1.CreateOptions{})
			public, _ := fs.PublicSubpath(h)
			pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: podName, Namespace: "astonish-sandboxes", UID: "physical-uid", ResourceVersion: "9", Annotations: map[string]string{"astonish.io/bot-home": string(raw)}}, Spec: corev1.PodSpec{AutomountServiceAccountToken: ptr(false), Volumes: []corev1.Volume{{Name: "bot-home", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "homes"}}}}, Containers: []corev1.Container{{Name: "sandbox", Env: []corev1.EnvVar{{Name: "ASTONISH_BOT_HOME", Value: "1"}, {Name: "HOME", Value: "/root"}}, VolumeMounts: []corev1.VolumeMount{{Name: "bot-home", MountPath: "/mnt/astonish-bot-home", SubPath: public}}}}}}

			token := sandbox.ComputeRunToken{Owner: sandbox.ComputeOwner{Kind: sandbox.ComputeOwnerBot, OrgID: "local", Scope: store.FileResourceUser, OwnerID: "user", ResourceID: id.String()}, Recipe: sandbox.RecipeDigest(strings.Repeat("a", 64)), Incarnation: sandbox.ComputeIncarnation(uuid.New()), Epoch: 1, RunID: uuid.New()}
			tokenRaw, _ := json.Marshal(token)
			pod.Annotations["astonish.io/compute-run-token"] = string(tokenRaw)
			if mode == "foreign-mount" {
				pod.Spec.Containers[0].VolumeMounts[0].SubPath = ""
			}
			switch mode {
			case "dot-root":
				pod.Spec.Containers[0].VolumeMounts[0].SubPath = "."
			case "absolute-root":
				pod.Spec.Containers[0].VolumeMounts[0].SubPath = "/"
			case "init-mount":
				pod.Spec.InitContainers = []corev1.Container{{Name: "foreign", VolumeMounts: []corev1.VolumeMount{{Name: "bot-home", MountPath: "/foreign"}}}}
			case "ephemeral-mount":
				pod.Spec.EphemeralContainers = []corev1.EphemeralContainer{{EphemeralContainerCommon: corev1.EphemeralContainerCommon{Name: "foreign", VolumeMounts: []corev1.VolumeMount{{Name: "bot-home", MountPath: "/foreign"}}}}}
			case "device-mount":
				pod.Spec.Containers[0].VolumeDevices = []corev1.VolumeDevice{{Name: "bot-home", DevicePath: "/dev/home"}}
			case "subpath-expr":
				pod.Spec.Containers[0].VolumeMounts[0].SubPathExpr = "$(HOME)"
			}
			_, _ = c.CoreV1().Pods("astonish-sandboxes").Create(context.Background(), pod, metav1.CreateOptions{})
			gets := 0
			if mode == "changed-epoch-before-delete" {
				c.PrependReactor("get", "pods", func(a kt.Action) (bool, runtime.Object, error) {
					if a.(kt.GetAction).GetName() != podName {
						return false, nil, nil
					}
					gets++
					// preflight and retirement check both read the old epoch;
					// the third GET is the one supplying DELETE's RV.
					if gets == 3 {
						changed := pod.DeepCopy()
						successor := token
						successor.Epoch++
						raw, _ := json.Marshal(successor)
						changed.Annotations["astonish.io/compute-run-token"] = string(raw)
						changed.ResourceVersion = "10"
						_ = c.Tracker().Update(corev1.SchemeGroupVersion.WithResource("pods"), changed, "astonish-sandboxes")
					}
					return false, nil, nil
				})
			}
			if mode == "target-generation-only" {
				for _, sibling := range []string{"source", "sibling"} {
					home, e := fs.NewSessionBinding(h.Scope, id.String(), uuid.NewString())
					if e != nil {
						t.Fatal(e)
					}
					copy := pod.DeepCopy()
					copy.Name = sibling
					copy.UID = types.UID(sibling)
					copy.Spec.Containers[0].VolumeMounts[0].SubPath, _ = fs.PublicSubpath(home)
					if _, e = c.CoreV1().Pods("astonish-sandboxes").Create(context.Background(), copy, metav1.CreateOptions{}); e != nil {
						t.Fatal(e)
					}
				}
			}
			deletes := 0
			c.PrependReactor("delete", "pods", func(a kt.Action) (bool, runtime.Object, error) {
				deletes++
				objects, listErr := c.Tracker().List(corev1.SchemeGroupVersion.WithResource("configmaps"), corev1.SchemeGroupVersion.WithKind("ConfigMap"), "astonish-sandboxes")
				if listErr != nil {
					return true, nil, listErr
				}
				cms := objects.(*corev1.ConfigMapList)
				closed, frozen := false, false
				for _, ledger := range cms.Items {
					if ledger.Data["state"] == "deleting" {
						closed = true
						frozen = strings.Contains(ledger.Data["cleanup"], "physical-uid") && strings.Contains(ledger.Data["cleanup"], "meta-uid")
					}
				}
				if !closed || !frozen {
					t.Error("destructive effect before durable closure/frozen identity")
				}
				current, e := c.Tracker().Get(corev1.SchemeGroupVersion.WithResource("pods"), "astonish-sandboxes", podName)
				if e != nil {
					return true, nil, e
				}
				opts := a.(kt.DeleteAction).GetDeleteOptions()
				if opts.Preconditions == nil || opts.Preconditions.UID == nil || *opts.Preconditions.UID != "physical-uid" || opts.Preconditions.ResourceVersion == nil || *opts.Preconditions.ResourceVersion != "9" {
					t.Fatal("missing exact UID/RV preconditions")
				}
				if mode == "restart-retry" && deletes == 1 {
					return true, nil, context.Canceled
				}
				if mode == "replacement" || mode == "changed-epoch" {
					changed := current.(*corev1.Pod).DeepCopy()
					if mode == "replacement" {
						changed.UID = "replacement-uid"
					} else {
						successor := token
						successor.Epoch++
						changed.Annotations["astonish.io/compute-run-token"] = func() string { raw, _ := json.Marshal(successor); return string(raw) }()
					}
					_ = c.Tracker().Update(corev1.SchemeGroupVersion.WithResource("pods"), changed, "astonish-sandboxes")
					return true, nil, nil
				}
				if *opts.Preconditions.UID != current.(*corev1.Pod).UID || *opts.Preconditions.ResourceVersion != current.(*corev1.Pod).ResourceVersion {
					return true, nil, fmt.Errorf("precondition conflict")
				}
				if mode == "delete-error" {
					return true, nil, context.Canceled
				}
				if mode == "finalizer" {
					return true, nil, nil
				}
				return false, nil, nil
			})
			if mode == "pending" {
				cms, _ := c.CoreV1().ConfigMaps("astonish-sandboxes").List(context.Background(), metav1.ListOptions{})
				for _, cm := range cms.Items {
					if cm.Data["state"] == "active" {
						cm.Data["reservations"] = `{"paused":{"pod":"` + retiredPodName() + `","pending":true}}`
						_, _ = c.CoreV1().ConfigMaps("astonish-sandboxes").Update(context.Background(), &cm, metav1.UpdateOptions{})
					}
				}
			}
			if mode == "registry-error" {
				// Exercise scoped registry failure only after exact physical absence.
				st := &retirementRegistryStore{record: &store.SandboxSession{SessionID: session, Backend: "k8s", PodName: podName, CreatedBy: "user"}, failDelete: true}
				r.SetStoreResolver(func(string, string) store.SandboxSessionStore { return st })
				r.SetSessionScope(session, "org", "team")
			}
			authCalls := 0
			m := &launcher.BotHomeManager{Backend: b, AuthorizeDelete: func(context.Context, store.BotHomeBinding) (*sandbox.BotHomeBinding, error) {
				authCalls++
				if mode == "authorization-lost" && authCalls >= 3 {
					return nil, context.Canceled
				}
				return h.Clone(), nil
			}}
			ctx, cancel := context.WithTimeout(context.Background(), 200000000)
			defer cancel()
			err = m.Delete(ctx, store.BotHomeBinding{ID: uuid.New(), BotID: id, Revision: 1, Backend: "k8s", StorageKey: h.Ref})
			if mode == "restart-retry" {
				if err == nil || purges.Load() != 0 {
					t.Fatal("missing failed first retirement")
				}
				next, e := k8s.New(k8s.Config{Sessions: r, Client: c})
				if e != nil {
					t.Fatal(e)
				}
				next.SetFileService(&sandbox.FileServiceClient{URL: server.URL}, "files-test", "files", "homes", key)
				m.Backend = next
				err = m.Delete(ctx, store.BotHomeBinding{ID: uuid.New(), BotID: id, Revision: 1, Backend: "k8s", StorageKey: h.Ref})
			}
			if mode == "changed-epoch-before-delete" && deletes != 0 {
				t.Fatal("changed epoch reached destructive submission")
			}
			if mode == "registry-error" {
				if deletes != 1 {
					t.Fatal("registry error did not follow exact removal")
				}
				cms, _ := c.CoreV1().ConfigMaps("astonish-sandboxes").List(context.Background(), metav1.ListOptions{})
				retained := false
				for _, cm := range cms.Items {
					if strings.Contains(cm.Data["cleanup"], "physical-uid") {
						retained = true
					}
				}
				if !retained {
					t.Fatal("registry failure discarded frozen identity")
				}
			}
			if mode == "target-generation-only" {
				for _, sibling := range []string{"source", "sibling"} {
					p, e := c.CoreV1().Pods("astonish-sandboxes").Get(context.Background(), sibling, metav1.GetOptions{})
					if e != nil || p.UID != types.UID(sibling) {
						t.Fatal("sibling changed", e)
					}
				}
			}
			if mode == "released" || mode == "restart-retry" || mode == "target-generation-only" {
				if err != nil {
					t.Fatal(err)
				}
				if purges.Load() != 1 || deletes != func() int {
					if mode == "restart-retry" {
						return 2
					}
					return 1
				}() {
					t.Fatalf("purges=%d deletes=%d", purges.Load(), deletes)
				}
			} else {
				if err == nil || purges.Load() != 0 {
					t.Fatalf("unsafe success: %v purges=%d", err, purges.Load())
				}
			}
		})
	}
}

// TestK8sAuthorizedHomeDeleteLinuxPayload proves physical payload effects with
// the production Linux file service; the API tracker is not kubelet/PVC proof.
// Selecting this strict root on an unsupported host fails rather than skips.
func TestK8sAuthorizedHomeDeleteLinuxPayload(t *testing.T) {
	if goruntime.GOOS != "linux" {
		t.Fatal("BLOCKED: select this strict payload root in an isolated Linux runner")
	}
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			root := t.TempDir()
			rootBefore, err := os.Stat(root)
			if err != nil {
				t.Fatal(err)
			}
			registry, err := sandbox.NewSessionRegistry()
			if err != nil {
				t.Fatal(err)
			}
			client := fake.NewSimpleClientset()
			backend, err := k8s.New(k8s.Config{Sessions: registry, Client: client})
			if err != nil {
				t.Fatal(err)
			}
			key := []byte(strings.Repeat("k", 32))
			service, err := sandbox.NewFileService(sandbox.FileServiceConfig{Root: root, StorageInstanceID: "files-test", Audience: "files", SigningKey: key})
			if err != nil {
				t.Fatalf("mandatory real Linux file service: %v", err)
			}
			t.Cleanup(func() {
				if err := service.Close(); err != nil {
					t.Error(err)
				}
			})
			var purges, deletes atomic.Int32
			var target *sandbox.BotHomeBinding
			// Observe signed requests, then restore the untouched stream and let the
			// real service authenticate and perform every operation (no fake receipts).
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				reader := bufio.NewReader(req.Body)
				line, err := reader.ReadBytes('\n')
				if err != nil {
					t.Error(err)
					http.Error(w, "request", 400)
					return
				}
				var envelope sandbox.FileServiceRequest
				if err := json.Unmarshal(line, &envelope); err != nil {
					t.Error(err)
					http.Error(w, "envelope", 400)
					return
				}
				part, _, _ := strings.Cut(envelope.Capability, ".")
				raw, err := base64.RawURLEncoding.DecodeString(part)
				var grant sandbox.FileServiceGrant
				if err != nil || json.Unmarshal(raw, &grant) != nil {
					t.Error("invalid grant")
					http.Error(w, "grant", 400)
					return
				}
				signed, err := sandbox.SignFileServiceGrant(key, grant)
				if err != nil || signed != envelope.Capability || grant.RequestDigest != sandbox.FileServiceRequestDigest(envelope.Request) {
					t.Error("request not signed over exact digest")
					http.Error(w, "signature", 403)
					return
				}
				if grant.Operation == "purge" {
					purges.Add(1)
					if deletes.Load() != 1 {
						t.Error("purge before exact physical DELETE")
					}
					if _, err := client.CoreV1().Pods("astonish-sandboxes").Get(ctx, retiredPodName(), metav1.GetOptions{}); !apierrors.IsNotFound(err) {
						t.Error("purge before physical absence", err)
					}
					if record, err := registry.GetSession("retired"); err != nil || record != nil {
						t.Error("purge before registry absence", err)
					}
					if _, err := client.CoreV1().ConfigMaps("astonish-sandboxes").Get(ctx, metadataName("retired"), metav1.GetOptions{}); !apierrors.IsNotFound(err) {
						t.Error("purge before immutable metadata cleanup", err)
					}
				}
				req.Body = io.NopCloser(io.MultiReader(bytes.NewReader(line), reader))
				service.ServeHTTP(w, req)
			}))
			t.Cleanup(server.Close)
			httpClient := server.Client()
			httpClient.Timeout = 20 * time.Second
			transport := &sandbox.FileServiceClient{URL: server.URL, HTTP: httpClient}
			backend.SetFileService(transport, "files-test", "files", "homes", key)
			files := &sandbox.BotFileService{Client: transport, StorageInstanceID: "files-test", Audience: "files", Volume: "homes", SigningKey: key, Backend: sandbox.BackendKindK8s}
			id := uuid.New()
			// Both cases retain authenticated tenant context. Personal cleanup must
			// project user ownership without erasing OrgID/TeamID or rewriting tokens.
			homeScope := sandbox.BotHomeScope{OrgID: "org", TeamID: "team", UserID: "user", BotID: id.String()}
			target, err = backend.EnsureBotHome(ctx, homeScope)
			if err != nil {
				t.Fatal(err)
			}
			sibling, err := files.NewRestoreBinding(target)
			if err != nil {
				t.Fatal(err)
			}
			if err := files.Ensure(ctx, sibling); err != nil {
				t.Fatal(err)
			}
			targetPublic, err := files.PublicSubpath(target)
			if err != nil {
				t.Fatal(err)
			}
			siblingPublic, err := files.PublicSubpath(sibling)
			if err != nil {
				t.Fatal(err)
			}
			if targetPublic == siblingPublic {
				t.Fatal("sibling must be another exact generation")
			}
			payload := []byte("real-payload\x00\xff\n" + string(scope))
			siblingPayload := []byte("sibling-preserved\x00\xfe\n" + string(scope))
			for _, entry := range []struct {
				home   *sandbox.BotHomeBinding
				public string
				data   []byte
			}{{target, targetPublic, payload}, {sibling, siblingPublic, siblingPayload}} {
				if _, err := backend.WriteBotHomeFile(ctx, entry.home, store.BotFileWrite{Path: "marker.bin", SizeBytes: int64(len(entry.data)), Body: bytes.NewReader(entry.data), CreateOnly: true, BeforeCommit: func(commit func() error) error { return commit() }}); err != nil {
					t.Fatal(err)
				}
				private := filepath.Join(root, filepath.Dir(entry.public), "private", "payload.bin")
				if err := os.WriteFile(private, entry.data, 0600); err != nil {
					t.Fatal(err)
				}
				for _, path := range []string{filepath.Join(root, entry.public, "marker.bin"), private} {
					actual, err := os.ReadFile(path)
					if err != nil || !bytes.Equal(actual, entry.data) {
						t.Fatalf("initial physical bytes %s: %x %v", path, actual, err)
					}
				}
			}
			if err := registry.PutSession(&store.SandboxSession{SessionID: "retired", Backend: "k8s", PodName: retiredPodName(), CreatedBy: "user"}); err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(target)
			if err != nil {
				t.Fatal(err)
			}
			cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: metadataName("retired"), Namespace: "astonish-sandboxes", UID: "meta-uid", ResourceVersion: "1"}, Immutable: ptr(true), Data: map[string]string{"session": "retired", "binding": string(raw)}}
			if _, err := client.CoreV1().ConfigMaps("astonish-sandboxes").Create(ctx, cm, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
			ownerScope, ownerID := store.FileResourceTeam, "team"
			if scope == store.BotScopePersonal {
				ownerScope, ownerID = store.FileResourceUser, "user"
			}
			token := sandbox.ComputeRunToken{Owner: sandbox.ComputeOwner{Kind: sandbox.ComputeOwnerBot, OrgID: "org", Scope: ownerScope, OwnerID: ownerID, ResourceID: id.String()}, Recipe: sandbox.RecipeDigest(strings.Repeat("a", 64)), Incarnation: sandbox.ComputeIncarnation(uuid.New()), Epoch: 1, RunID: uuid.New()}
			tokenRaw, err := json.Marshal(token)
			if err != nil {
				t.Fatal(err)
			}
			pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: retiredPodName(), Namespace: "astonish-sandboxes", UID: "physical-uid", ResourceVersion: "9", Annotations: map[string]string{"astonish.io/bot-home": string(raw), "astonish.io/compute-run-token": string(tokenRaw)}}, Spec: corev1.PodSpec{AutomountServiceAccountToken: ptr(false), Volumes: []corev1.Volume{{Name: "bot-home", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "homes"}}}}, Containers: []corev1.Container{{Name: "sandbox", Env: []corev1.EnvVar{{Name: "ASTONISH_BOT_HOME", Value: "1"}, {Name: "HOME", Value: "/root"}}, VolumeMounts: []corev1.VolumeMount{{Name: "bot-home", MountPath: "/mnt/astonish-bot-home", SubPath: targetPublic}}}}}}
			if _, err := client.CoreV1().Pods("astonish-sandboxes").Create(ctx, pod, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
			// Fixture setup is over: every subsequent CREATE/exec/helper is forbidden.
			client.ClearActions()
			client.PrependReactor("delete", "pods", func(action kt.Action) (bool, runtime.Object, error) {
				deletes.Add(1)
				options := action.(kt.DeleteAction).GetDeleteOptions()
				if action.(kt.DeleteAction).GetName() != pod.Name || options.Preconditions == nil || options.Preconditions.UID == nil || *options.Preconditions.UID != pod.UID || options.Preconditions.ResourceVersion == nil || *options.Preconditions.ResourceVersion != pod.ResourceVersion {
					t.Error("DELETE missing exact name/UID/RV")
					return true, nil, fmt.Errorf("identity missing")
				}
				current, err := client.Tracker().Get(corev1.SchemeGroupVersion.WithResource("pods"), "astonish-sandboxes", pod.Name)
				if err != nil {
					return true, nil, err
				}
				physical := current.(*corev1.Pod)
				if physical.UID != pod.UID || physical.ResourceVersion != pod.ResourceVersion || physical.Annotations["astonish.io/compute-run-token"] != string(tokenRaw) || physical.Annotations["astonish.io/bot-home"] != string(raw) {
					t.Error("physical identity/token/binding changed before DELETE")
					return true, nil, fmt.Errorf("physical identity changed")
				}
				objects, err := client.Tracker().List(corev1.SchemeGroupVersion.WithResource("configmaps"), corev1.SchemeGroupVersion.WithKind("ConfigMap"), "astonish-sandboxes")
				if err != nil {
					return true, nil, err
				}
				maps := objects.(*corev1.ConfigMapList)
				frozen := false
				for _, ledger := range maps.Items {
					if ledger.Data["state"] == "deleting" && strings.Contains(ledger.Data["cleanup"], string(pod.UID)) && strings.Contains(ledger.Data["cleanup"], string(cm.UID)) && strings.Contains(ledger.Data["cleanup"], token.RunID.String()) {
						frozen = true
					}
				}
				if !frozen || purges.Load() != 0 {
					t.Error("DELETE before durable closed/frozen exact identity")
				}
				return false, nil, nil
			})
			manager := &launcher.BotHomeManager{Backend: backend, AuthorizeDelete: func(context.Context, store.BotHomeBinding) (*sandbox.BotHomeBinding, error) {
				return target.Clone(), nil
			}}
			if err := manager.Delete(ctx, store.BotHomeBinding{ID: uuid.New(), BotID: id, Scope: scope, Revision: 1, Backend: "k8s", StorageKey: target.Ref}); err != nil {
				t.Fatal(err)
			}
			if purges.Load() != 1 || deletes.Load() != 1 {
				t.Fatalf("purges=%d exact deletes=%d", purges.Load(), deletes.Load())
			}
			for _, path := range []string{filepath.Join(root, targetPublic, "marker.bin"), filepath.Join(root, filepath.Dir(targetPublic), "private", "payload.bin")} {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("target physical payload remains: %s: %v", path, err)
				}
			}
			for _, domain := range []string{"public", "private"} {
				entries, err := os.ReadDir(filepath.Join(root, filepath.Dir(targetPublic), domain))
				if err != nil || len(entries) != 0 {
					t.Fatalf("target %s not empty: %v %v", domain, entries, err)
				}
			}
			for _, path := range []string{filepath.Join(root, siblingPublic, "marker.bin"), filepath.Join(root, filepath.Dir(siblingPublic), "private", "payload.bin")} {
				actual, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(actual, siblingPayload) {
					t.Fatalf("sibling exact physical bytes changed: %s: %x %v", path, actual, err)
				}
			}
			stream, err := backend.OpenBotHomeFile(ctx, sibling, "marker.bin", store.BotFileRange{})
			if err != nil {
				t.Fatal(err)
			}
			actual, readErr := io.ReadAll(stream)
			closeErr := stream.Close()
			if readErr != nil || closeErr != nil || !bytes.Equal(actual, siblingPayload) {
				t.Fatalf("same service cannot read sibling: %x %v %v", actual, readErr, closeErr)
			}
			rootAfter, err := os.Stat(root)
			if err != nil || !os.SameFile(rootBefore, rootAfter) || files.Client != transport || files.Client.URL != server.URL {
				t.Fatal("persistent file service/root identity changed", err)
			}
			for _, action := range client.Actions() {
				if action.GetVerb() == "create" || action.GetVerb() == "patch" || action.GetResource().Resource != "pods" && action.GetResource().Resource != "configmaps" || action.GetSubresource() != "" {
					t.Errorf("retirement/file read created compute/helper or exec: %+v", action)
				}
			}
			t.Logf("REAL_LINUX_PAYLOAD scope=%s exactUID=%s exactRV=%s deletes=%d purges=%d target_public_private_empty=true sibling_sha256=%x persistent_service=%s root_same_inode=true helpers=0", scope, pod.UID, pod.ResourceVersion, deletes.Load(), purges.Load(), sha256.Sum256(siblingPayload), server.URL)
		})
	}
}

func ptr(v bool) *bool { return &v }

func metadataName(id string) string {
	return fmt.Sprintf("astn-home-session-%x", sha256.Sum256([]byte(id)))[:63]
}
func retiredPodName() string {
	sum := sha256.Sum256([]byte("retired"))
	return fmt.Sprintf("astn-sess-retired-%x", sum[:6])
}

// Embedded methods are deliberately unreachable: retirement only reads/deletes.
type retirementRegistryStore struct {
	store.SandboxSessionStore
	record     *store.SandboxSession
	failDelete bool
}

func (s *retirementRegistryStore) Get(context.Context, string) (*store.SandboxSession, error) {
	return s.record, nil
}
func (s *retirementRegistryStore) Delete(context.Context, string) error {
	if s.failDelete {
		return fmt.Errorf("registry unavailable after physical absence")
	}
	s.record = nil
	return nil
}
