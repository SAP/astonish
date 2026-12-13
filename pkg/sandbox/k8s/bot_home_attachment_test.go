package k8s

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	goruntime "runtime"
	"strings"
	"sync"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	ktesting "k8s.io/client-go/testing"
)

func homeReservations(t *testing.T, b *K8sBackend, h *sandbox.BotHomeBinding) map[string]botHomeReservation {
	t.Helper()
	cm, err := b.client.CoreV1().ConfigMaps(b.cfg.Namespace).Get(context.Background(), botHomeFenceName(h), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var rs map[string]botHomeReservation
	if err = json.Unmarshal([]byte(cm.Data["reservations"]), &rs); err != nil {
		t.Fatal(err)
	}
	return rs
}

// mutatingActions counts Kubernetes writes. Signed purge performs only the
// read-only retirement guard (closed fence, no attachments) before the file
// service operation; it must never create, update or delete API objects.
func mutatingActions(client *fake.Clientset) int {
	n := 0
	for _, a := range client.Actions() {
		if v := a.GetVerb(); v != "get" && v != "list" && v != "watch" {
			n++
		}
	}
	return n
}

func sharedHomeBackend(t *testing.T, b *K8sBackend) *K8sBackend {
	t.Helper()
	other, _ := newBackendWithFakeClient(t)
	other.client = b.client
	other.cfg.HomesPVCName = "homes"
	other.sessions = b.sessions
	return other
}

// The default fake tracker does not implement resourceVersion CAS. These
// reactors model that API guarantee, including conflicts on stale updates.
func enforceHomeCAS(b *K8sBackend) {
	client := b.client.(*fake.Clientset)
	var version int
	client.PrependReactor("create", "configmaps", func(a ktesting.Action) (bool, runtime.Object, error) {
		cm := a.(ktesting.CreateAction).GetObject().(*corev1.ConfigMap)
		version++
		cm.ResourceVersion = fmt.Sprint(version)
		return false, nil, nil
	})
	client.PrependReactor("update", "configmaps", func(a ktesting.Action) (bool, runtime.Object, error) {
		cm := a.(ktesting.UpdateAction).GetObject().(*corev1.ConfigMap)
		obj, err := client.Tracker().Get(corev1.SchemeGroupVersion.WithResource("configmaps"), cm.Namespace, cm.Name)
		if err != nil {
			return true, nil, err
		}
		if obj.(*corev1.ConfigMap).ResourceVersion != cm.ResourceVersion {
			return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, cm.Name, errors.New("stale revision"))
		}
		version++
		cm.ResourceVersion = fmt.Sprint(version)
		return false, nil, nil
	})
}

func TestBotHomeAttachmentCASRetryBeforeMount(t *testing.T) {
	b, h := canonicalHomeTestBackend(t)
	ctx := context.Background()
	original := h.Clone()
	binding, err := b.botStorage.Binding(h)
	if err != nil {
		t.Fatal(err)
	}
	expected := "v1/orgs/org/teams/team/sessions/" + binding.ResourceID + "/" + binding.Generation + "/public"
	client := b.client.(*fake.Clientset)
	submitted := make(map[string]string)
	client.PrependReactor("create", "pods", func(a ktesting.Action) (bool, runtime.Object, error) {
		p := a.(ktesting.CreateAction).GetObject().(*corev1.Pod)
		obj, err := client.Tracker().Get(corev1.SchemeGroupVersion.WithResource("configmaps"), b.cfg.Namespace, botHomeFenceName(h))
		if err != nil {
			t.Fatal(err)
		}
		cm := obj.(*corev1.ConfigMap)
		var stored sandbox.BotHomeBinding
		if json.Unmarshal([]byte(cm.Data["binding"]), &stored) != nil || !stored.Equal(original) || cm.Data["state"] != string(botHomeActive) {
			t.Fatal("pod submitted with changed binding or inactive fence")
		}
		var rs map[string]botHomeReservation
		if err = json.Unmarshal([]byte(cm.Data["reservations"]), &rs); err != nil {
			t.Fatal(err)
		}
		found := 0
		for token, r := range rs {
			if r.Pod == p.Name && r.Pending && token != "" {
				found++
				submitted[p.Name] = token
			}
		}
		if found != 1 {
			t.Fatal("pod submitted before durable reservation")
		}
		if err := b.validatePodBotHome(p, original); err != nil {
			t.Fatal(err)
		}
		for _, v := range p.Spec.Volumes {
			if v.Name == volumeBotHome && (v.PersistentVolumeClaim == nil || v.PersistentVolumeClaim.ClaimName != "homes") {
				t.Fatal("wrong retained claim")
			}
		}
		for _, c := range p.Spec.Containers {
			for _, m := range c.VolumeMounts {
				if m.Name == volumeBotHome && m.SubPath != expected {
					t.Fatalf("noncanonical public mount: %+v", m)
				}
			}
		}
		return false, nil, nil
	})
	if _, err := b.CreateSession(ctx, sandbox.SessionSpec{SessionID: "seed", BotHome: h}); err != nil {
		t.Fatal(err)
	}
	seedToken := submitted[podNameForSession("seed")]
	conflicted := false
	client.PrependReactor("update", "configmaps", func(a ktesting.Action) (bool, runtime.Object, error) {
		cm := a.(ktesting.UpdateAction).GetObject().(*corev1.ConfigMap)
		if cm.Name == botHomeFenceName(h) && !conflicted {
			conflicted = true
			return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, cm.Name, errors.New("racing attachment"))
		}
		return false, nil, nil
	})
	other := sharedHomeBackend(t, b)
	service := b.botStorage
	other.SetFileService(service.Client, service.StorageInstanceID, service.Audience, service.Volume, service.SigningKey)
	if _, err := other.CreateSession(ctx, sandbox.SessionSpec{SessionID: "retry", BotHome: h}); err != nil {
		t.Fatal(err)
	}
	rs := homeReservations(t, b, h)
	if !conflicted || len(rs) != 2 || len(submitted) != 2 {
		t.Fatal("CAS retry lost reservations")
	}
	retryToken := submitted[podNameForSession("retry")]
	if seedToken == "" || retryToken == "" || seedToken == retryToken {
		t.Fatal("attachment admissions did not have distinct tokens")
	}
	for pod, token := range submitted {
		if r, ok := rs[token]; !ok || r.Pod != pod || r.Pending {
			t.Fatalf("admission not settled with exact token: %s %s %+v", pod, token, rs)
		}
	}
	after, err := other.botStorage.Binding(h)
	if err != nil || !reflect.DeepEqual(binding, after) || !h.Equal(original) {
		t.Fatal("CAS retry changed original binding/generation", err)
	}
}

func TestBotHomeAttachmentReaderAmbiguityAndDeniedReservation(t *testing.T) {
	// Historical mode names remain selectable. Submitted attachment uncertainty
	// now belongs to compute; authorized readers never acquire helper admissions.
	if goruntime.GOOS != "linux" {
		dir, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		for {
			if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
				break
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				t.Fatal("BLOCKED: repository go.mod not found")
			}
			dir = parent
		}
		cmd := exec.Command("python3", "-B", "-c", `import importlib.util, os, tempfile
from pathlib import Path
p = Path('tests/e2eboot/bots_acceptance_driver.py').resolve()
spec = importlib.util.spec_from_file_location('k8s_purge_driver', p)
d = importlib.util.module_from_spec(spec)
spec.loader.exec_module(d)
source = dict(os.environ)
env = {k:v for k,v in d.file_first_env(source).items() if not k.startswith('ASTONISH_')}
tier = 'k8s-preflight-purge-fixture'
package = './pkg/sandbox/k8s'
root = 'TestBotHomeAttachmentReaderAmbiguityAndDeniedReservation'
required = [root] + [root+'/'+case for case in ('ambiguous-helper','denied-reservation')]
runner, issues = d.consolidation_linux_fixture_prerequisites(source, tier, env)
if issues:
    raise SystemExit('BLOCKED: '+'; '.join(issues))
directory = Path(tempfile.mkdtemp(prefix='astonish-k8s-preflight-purge-'))
with (directory/'preflight-purge.jsonl').open('w') as log:
    evidence = d.ConsolidationEvidence(required, log, env)
    ok = d.consolidation_linux_fixture_run(tier, package, [root], runner, env, directory, evidence)
issues = d.consolidation_exact_errors(evidence, package, required)
print('K8S_PREFLIGHT_PURGE_LOG', directory/'preflight-purge.jsonl', flush=True)
print('K8S_PREFLIGHT_PURGE_RUNNER', runner, flush=True)
if not ok or issues:
    raise SystemExit('FAIL: '+'; '.join(issues or ['subprocess failed']))
print('K8S_PREFLIGHT_PURGE_PASS', flush=True)
`)
		cmd.Dir = dir
		output, err := cmd.CombinedOutput()
		fmt.Print(string(output))
		if err != nil {
			t.Fatalf("Linux preflight/purge proof failed: %v\n%s", err, output)
		}
		return
	}
	for _, mode := range []string{"ambiguous-helper", "denied-reservation"} {
		t.Run(mode, func(t *testing.T) {
			b, h := canonicalHomeTestBackend(t)
			ctx := context.Background()
			original := h.Clone()
			client := b.client.(*fake.Clientset)
			created, fenceDenied := 0, false
			unknown := errors.New("create outcome unknown")
			forbidden := errors.New("forbidden")
			client.PrependReactor("create", "pods", func(a ktesting.Action) (bool, runtime.Object, error) {
				created++
				if a.(ktesting.CreateAction).GetObject().(*corev1.Pod).Name != podNameForSession(mode) {
					t.Fatal("submitted unexpected compute pod")
				}
				return true, nil, unknown
			})
			if mode == "denied-reservation" {
				// The provisioned fence exists; the reservation is its CAS update.
				client.PrependReactor("update", "configmaps", func(a ktesting.Action) (bool, runtime.Object, error) {
					if a.(ktesting.UpdateAction).GetObject().(*corev1.ConfigMap).Name != botHomeFenceName(h) {
						return false, nil, nil
					}
					fenceDenied = true
					return true, nil, forbidden
				})
			}
			_, err := b.CreateSession(ctx, sandbox.SessionSpec{SessionID: mode, BotHome: h})
			other := sharedHomeBackend(t, b)
			service := b.botStorage
			other.SetFileService(service.Client, service.StorageInstanceID, service.Audience, service.Volume, service.SigningKey)
			if mode == "denied-reservation" {
				if !errors.Is(err, forbidden) || !fenceDenied || created != 0 {
					t.Fatalf("missing exact fence denial before submission: %v denied=%v creates=%d", err, fenceDenied, created)
				}
				if rs := homeReservations(t, b, h); len(rs) != 0 {
					t.Fatalf("denied reservation recorded an admission: %+v", rs)
				}
			} else {
				if !errors.Is(err, unknown) || created != 1 {
					t.Fatalf("missing exact submitted create error: %v creates=%d", err, created)
				}
				rs := homeReservations(t, other, h)
				if len(rs) != 1 {
					t.Fatalf("ambiguous compute reservation lost: %+v", rs)
				}
				for token, r := range rs {
					if token == "" || !r.Pending || r.Pod != podNameForSession(mode) {
						t.Fatalf("ambiguous reservation changed: %+v", rs)
					}
				}
				if !reflect.DeepEqual(rs, homeReservations(t, b, h)) {
					t.Fatal("cross-backend observation changed pending admission")
				}
			}
			if _, err := client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, podNameForSession(mode), metav1.GetOptions{}); !apierrors.IsNotFound(err) {
				t.Fatalf("failed attachment unexpectedly created pod: %v", err)
			}
			if !h.Equal(original) {
				t.Fatal("attachment failure changed immutable binding")
			}

			// Separate real signed Linux reader proof, not a canned response or
			// a purge of the unresolved compute admission above.
			files, home, generation := localHomeFilesBackend(t)
			fileClient := files.client.(*fake.Clientset)
			execCalls := 0
			files.execExecutorFactory = func(_ *rest.Config, _ string, _ *url.URL) (remoteExecutor, error) {
				execCalls++
				t.Error("reader invoked an executor")
				return nil, errors.New("exec forbidden in reader fixture")
			}
			for _, resource := range []string{"pods", "configmaps"} {
				fileClient.PrependReactor("create", resource, func(ktesting.Action) (bool, runtime.Object, error) {
					t.Error("reader attempted Kubernetes creation")
					return true, nil, forbidden
				})
			}
			want := []byte("authorized reader bytes\x00\n")
			if err := os.WriteFile(filepath.Join(generation, "public", "file"), want, 0600); err != nil {
				t.Fatal(err)
			}
			got, err := files.ReadBotHomeArtifact(ctx, home, "file", 1024)
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("real reader bytes differ: %q %v", got, err)
			}
			if len(fileClient.Actions()) != 0 || execCalls != 0 {
				t.Fatal("reader acquired API/helper/reservation or exec")
			}
		})
	}
}

func TestBotHomeAttachmentTerminalRejectsLifecycle(t *testing.T) {
	// A terminal Kubernetes fence excludes compute, not authorized files.
	// Only actual signed storage deletion below changes the reader contract.
	if goruntime.GOOS != "linux" {
		dir, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		for {
			if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
				break
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				t.Fatal("BLOCKED: repository go.mod not found")
			}
			dir = parent
		}
		cmd := exec.Command("python3", "-B", "-c", `import importlib.util, os, tempfile
from pathlib import Path
p = Path('tests/e2eboot/bots_acceptance_driver.py').resolve()
spec = importlib.util.spec_from_file_location('k8s_purge_driver', p)
d = importlib.util.module_from_spec(spec)
spec.loader.exec_module(d)
source = dict(os.environ)
env = {k:v for k,v in d.file_first_env(source).items() if not k.startswith('ASTONISH_')}
tier = 'k8s-preflight-purge-fixture'
package = './pkg/sandbox/k8s'
root = 'TestBotHomeAttachmentTerminalRejectsLifecycle'
required = [root] + [root+'/'+case for case in ('deleting','deleted')]
runner, issues = d.consolidation_linux_fixture_prerequisites(source, tier, env)
if issues:
    raise SystemExit('BLOCKED: '+'; '.join(issues))
directory = Path(tempfile.mkdtemp(prefix='astonish-k8s-preflight-purge-'))
with (directory/'preflight-purge.jsonl').open('w') as log:
    evidence = d.ConsolidationEvidence(required, log, env)
    ok = d.consolidation_linux_fixture_run(tier, package, [root], runner, env, directory, evidence)
issues = d.consolidation_exact_errors(evidence, package, required)
print('K8S_PREFLIGHT_PURGE_LOG', directory/'preflight-purge.jsonl', flush=True)
print('K8S_PREFLIGHT_PURGE_RUNNER', runner, flush=True)
if not ok or issues:
    raise SystemExit('FAIL: '+'; '.join(issues or ['subprocess failed']))
print('K8S_PREFLIGHT_PURGE_PASS', flush=True)
`)
		cmd.Dir = dir
		output, err := cmd.CombinedOutput()
		fmt.Print(string(output))
		if err != nil {
			t.Fatalf("Linux preflight/purge proof failed: %v\n%s", err, output)
		}
		return
	}
	for _, state := range []botHomeFenceState{botHomeDeleting, botHomeDeleted} {
		t.Run(string(state), func(t *testing.T) {
			b, h, generation := localHomeFilesBackend(t)
			client := b.client.(*fake.Clientset)
			t.Cleanup(client.ClearActions)
			ctx := context.Background()
			original := h.Clone()
			service := b.botStorage
			binding, err := service.Binding(h)
			if err != nil {
				t.Fatal(err)
			}
			other := sharedHomeBackend(t, b)
			other.SetFileService(service.Client, service.StorageInstanceID, service.Audience, service.Volume, service.SigningKey)
			execCalls := 0
			denyExec := func(_ *rest.Config, _ string, _ *url.URL) (remoteExecutor, error) {
				execCalls++
				t.Error("terminal fixture invoked an executor")
				return nil, errors.New("exec forbidden in terminal fixture")
			}
			b.execExecutorFactory, other.execExecutorFactory = denyExec, denyExec
			want := []byte("terminal fence still readable\x00\n")
			target := filepath.Join(generation, "public", "file")
			if err := os.WriteFile(target, want, 0600); err != nil {
				t.Fatal(err)
			}
			got, err := b.ReadBotHomeArtifact(ctx, h, "file", 1024)
			if err != nil || !bytes.Equal(got, want) || len(client.Actions()) != 0 || execCalls != 0 {
				t.Fatalf("initial real read failed or used compute: %q %v", got, err)
			}
			if _, err := b.CreateSession(ctx, sandbox.SessionSpec{SessionID: "first", BotHome: h}); err != nil {
				t.Fatal(err)
			}
			pod, err := client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, podNameForSession("first"), metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if err := b.validatePodBotHome(pod, original); err != nil {
				t.Fatal(err)
			}
			before := homeReservations(t, b, h)
			if len(before) != 1 {
				t.Fatalf("missing admitted compute reservation: %+v", before)
			}
			for token, r := range before {
				if token == "" || r.Pending || r.Pod != pod.Name {
					t.Fatalf("incorrect settled reservation: %+v", before)
				}
			}
			cms := client.CoreV1().ConfigMaps(b.cfg.Namespace)
			cm, err := cms.Get(ctx, botHomeFenceName(h), metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			cm.Data["state"] = string(state)
			if _, err = cms.Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			fenced := "home attachment fenced (" + string(state) + ")"
			if _, err := other.CreateSession(ctx, sandbox.SessionSpec{SessionID: "second", BotHome: h}); err == nil || !strings.Contains(err.Error(), fenced) {
				t.Fatalf("missing exact terminal create denial: %v", err)
			}
			if err := other.StartSession(ctx, "first"); err == nil || !strings.Contains(err.Error(), fenced) {
				t.Fatalf("missing exact terminal start denial: %v", err)
			}
			if !reflect.DeepEqual(before, homeReservations(t, other, h)) {
				t.Fatal("terminal rejection changed exact admission")
			}
			cm, err = cms.Get(ctx, botHomeFenceName(h), metav1.GetOptions{})
			if err != nil || cm.Data["state"] != string(state) {
				t.Fatal("terminal rejection changed fence", err)
			}
			var stored sandbox.BotHomeBinding
			if err := json.Unmarshal([]byte(cm.Data["binding"]), &stored); err != nil || !stored.Equal(original) {
				t.Fatal("terminal rejection changed fence binding", err)
			}
			saved, err := other.sessionBotHome(ctx, "first", original, true)
			if err != nil || !saved.Equal(original) || !h.Equal(original) {
				t.Fatal("terminal rejection changed saved binding", err)
			}
			creates := 0
			for _, a := range client.Actions() {
				if a.Matches("create", "pods") {
					creates++
				}
			}
			if creates != 1 {
				t.Fatalf("terminal rejection submitted compute: creates=%d", creates)
			}
			// All lifecycle evidence is asserted before this file-only interval.
			client.ClearActions()
			got, err = other.ReadBotHomeArtifact(ctx, h, "file", 1024)
			if err != nil || !bytes.Equal(got, want) || len(client.Actions()) != 0 || execCalls != 0 {
				t.Fatalf("compute fence blocked authorized read or used API/exec: %q %v", got, err)
			}
			if err := other.DestroySession(ctx, "first"); err != nil {
				t.Fatal(err)
			}
			if _, err := client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, pod.Name, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
				t.Fatalf("destroy did not prove exact pod absence: %v", err)
			}
			if _, err := cms.Get(ctx, botHomeSessionName("first"), metav1.GetOptions{}); !apierrors.IsNotFound(err) {
				t.Fatalf("destroy retained exact session metadata: %v", err)
			}
			if row, err := b.sessions.GetSession("first"); err != nil || row != nil {
				t.Fatalf("destroy retained registry: %+v %v", row, err)
			}
			if rs := homeReservations(t, b, h); len(rs) != 0 {
				t.Fatalf("unsafe purge: admissions remain %+v", rs)
			}
			deletes := 0
			for _, a := range client.Actions() {
				if a.Matches("delete", "pods") {
					if a.(ktesting.DeleteAction).GetName() != pod.Name {
						t.Fatal("destroy targeted foreign pod")
					}
					deletes++
				}
				if a.Matches("create", "pods") || a.Matches("delete", "persistentvolumeclaims") {
					t.Fatal("destroy created helper or deleted shared claim")
				}
			}
			if deletes != 1 {
				t.Fatal("missing exact compute deletion evidence")
			}
			if got, err := os.ReadFile(target); err != nil || !bytes.Equal(got, want) {
				t.Fatal("compute teardown changed authorized files", err)
			}
			client.ClearActions()
			// The denied create left exact immutable session metadata; production
			// retirement reconciles it before purge (purge never bypasses cleanup).
			if err := other.ReconcileBotHomeSessions(ctx, h, func(context.Context) error { return nil }); err != nil {
				t.Fatal("retirement cleanup failed", err)
			}
			for _, a := range client.Actions() {
				if a.Matches("create", "pods") || a.Matches("delete", "persistentvolumeclaims") {
					t.Fatal("retirement cleanup created compute or deleted shared claim")
				}
			}
			client.ClearActions()
			if err := other.DeleteBotHome(ctx, h); err != nil {
				t.Fatal("safe signed storage deletion failed", err)
			}
			if info, err := os.Lstat(filepath.Join(generation, "control", "deleted")); err != nil || !info.Mode().IsRegular() {
				t.Fatal("missing physical storage tombstone", err)
			}
			if _, err := os.Lstat(target); !os.IsNotExist(err) {
				t.Fatalf("signed deletion retained public target: %v", err)
			}
			if got, err := other.ReadBotHomeArtifact(ctx, h, "file", 1024); !errors.Is(err, sandbox.ErrFileServiceDenied) || len(got) != 0 {
				t.Fatalf("actual storage deletion did not deny real read: %q %v", got, err)
			}
			if mutatingActions(client) != 0 || execCalls != 0 {
				t.Fatal("storage deletion/denied read mutated Kubernetes API or used exec")
			}
			after, err := other.botStorage.Binding(h)
			if err != nil || !reflect.DeepEqual(binding, after) || !h.Equal(original) {
				t.Fatal("storage deletion changed immutable binding/generation", err)
			}
		})
	}
}

func TestBotHomeAttachmentConcurrentBackends(t *testing.T) {
	b, h := canonicalHomeTestBackend(t)
	enforceHomeCAS(b)
	other := sharedHomeBackend(t, b)
	service := b.botStorage
	other.SetFileService(service.Client, service.StorageInstanceID, service.Audience, service.Volume, service.SigningKey)
	ctx := context.Background()
	original := h.Clone()
	binding, err := service.Binding(h)
	if err != nil {
		t.Fatal(err)
	}
	expected := "v1/orgs/org/teams/team/sessions/" + binding.ResourceID + "/" + binding.Generation + "/public"
	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for i, backend := range []*K8sBackend{b, other} {
		wg.Add(1)
		go func(i int, backend *K8sBackend) {
			defer wg.Done()
			<-start
			_, err := backend.CreateSession(ctx, sandbox.SessionSpec{SessionID: fmt.Sprintf("concurrent-%d", i), BotHome: h})
			errs <- err
		}(i, backend)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	rs := homeReservations(t, b, h)
	if len(rs) != 2 {
		t.Fatalf("lost cross-instance reservation: %+v", rs)
	}
	tokens := make(map[string]string)
	for token, r := range rs {
		if token == "" || r.Pending || tokens[r.Pod] != "" {
			t.Fatalf("successful admissions not distinct and settled: %+v", rs)
		}
		tokens[r.Pod] = token
	}
	for i := 0; i < 2; i++ {
		id := fmt.Sprintf("concurrent-%d", i)
		name := podNameForSession(id)
		if tokens[name] == "" {
			t.Fatalf("missing exact admission for %s: %+v", name, rs)
		}
		pod, err := b.client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if err := b.validatePodBotHome(pod, original); err != nil {
			t.Fatal(err)
		}
		claims, mounts := 0, 0
		for _, v := range pod.Spec.Volumes {
			if v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == "homes" {
				claims++
				if v.Name != volumeBotHome {
					t.Fatal("shared claim mounted through an alias")
				}
			}
			if v.Name == volumeBotHome && (v.PersistentVolumeClaim == nil || v.PersistentVolumeClaim.ClaimName != "homes") {
				t.Fatal("incorrect home claim")
			}
		}
		for _, c := range append(pod.Spec.InitContainers, pod.Spec.Containers...) {
			for _, m := range c.VolumeMounts {
				if m.Name == volumeBotHome {
					mounts++
					if c.Name != containerName || m.SubPath != expected || m.MountPath != mountBotHome || m.SubPathExpr != "" || m.MountPropagation != nil {
						t.Fatalf("noncanonical public-only mount: %+v", m)
					}
				}
			}
		}
		if claims != 1 || mounts != 1 || len(pod.Spec.InitContainers) != 0 {
			t.Fatalf("unexpected home claims/mounts/initializers: %d/%d/%d", claims, mounts, len(pod.Spec.InitContainers))
		}
		cm, err := b.client.CoreV1().ConfigMaps(b.cfg.Namespace).Get(ctx, botHomeSessionName(id), metav1.GetOptions{})
		var stored sandbox.BotHomeBinding
		if err != nil || json.Unmarshal([]byte(cm.Data["binding"]), &stored) != nil || !stored.Equal(original) {
			t.Fatal("admission changed saved binding", err)
		}
	}
	after, err := other.botStorage.Binding(h)
	if err != nil || !reflect.DeepEqual(binding, after) || !h.Equal(original) {
		t.Fatal("concurrent admission changed binding/generation", err)
	}
	for i, destroyer := range []*K8sBackend{other, b} {
		id := fmt.Sprintf("concurrent-%d", i)
		name := podNameForSession(id)
		if err := destroyer.DestroySession(ctx, id); err != nil {
			t.Fatal(err)
		}
		if _, err := b.client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, name, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			t.Fatalf("destroy did not prove exact pod absence: %v", err)
		}
		if _, err := b.client.CoreV1().ConfigMaps(b.cfg.Namespace).Get(ctx, botHomeSessionName(id), metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			t.Fatalf("destroy retained session metadata: %v", err)
		}
		if row, err := b.sessions.GetSession(id); err != nil || row != nil {
			t.Fatalf("destroy retained registry row: %+v %v", row, err)
		}
		delete(rs, tokens[name])
		if got := homeReservations(t, b, h); !reflect.DeepEqual(got, rs) {
			t.Fatalf("destroy changed sibling reservation: want=%+v got=%+v", rs, got)
		}
	}
	if len(homeReservations(t, b, h)) != 0 {
		t.Fatal("destroy failed to release observed-absent pods")
	}
}

func TestBotHomeAttachmentAmbiguousCreateSurvivesRecovery(t *testing.T) {
	b, h := canonicalHomeTestBackend(t)
	ctx := context.Background()
	original := h.Clone()
	binding, err := b.botStorage.Binding(h)
	if err != nil {
		t.Fatal(err)
	}
	expected := "v1/orgs/org/teams/team/sessions/" + binding.ResourceID + "/" + binding.Generation + "/public"
	client := b.client.(*fake.Clientset)
	injected := errors.New("transport lost; server outcome unknown")
	submissions := 0
	client.PrependReactor("create", "pods", func(a ktesting.Action) (bool, runtime.Object, error) {
		submissions++
		if submissions == 1 {
			return true, nil, injected
		}
		return false, nil, nil
	})
	spec := sandbox.SessionSpec{SessionID: "ambiguous", BotHome: h}
	name := podNameForSession(spec.SessionID)
	if _, err := b.CreateSession(ctx, spec); !errors.Is(err, injected) || submissions != 1 {
		t.Fatalf("expected actual submitted transport failure: %v (submissions=%d)", err, submissions)
	}
	if _, err := client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, name, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("first attempt pod not absent: %v", err)
	}
	first := homeReservations(t, b, h)
	if len(first) != 1 {
		t.Fatalf("missing original pending admission: %+v", first)
	}
	var pendingToken string
	for token, r := range first {
		if token == "" || r.Pod != name || !r.Pending {
			t.Fatalf("incorrect original pending admission: %+v", first)
		}
		pendingToken = token
	}
	other := sharedHomeBackend(t, b)
	service := b.botStorage
	other.SetFileService(service.Client, service.StorageInstanceID, service.Audience, service.Volume, service.SigningKey)
	if _, err := other.CreateSession(ctx, spec); err != nil {
		t.Fatal(err)
	}
	rs := homeReservations(t, b, h)
	if submissions != 2 || len(rs) != 2 || rs[pendingToken] != first[pendingToken] {
		t.Fatalf("recovery stole paused worker reservation: %+v", rs)
	}
	for token, r := range rs {
		if token != pendingToken && (token == "" || r.Pod != name || r.Pending) {
			t.Fatalf("second admission not distinct and settled: %+v", rs)
		}
	}
	pod, err := client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := other.validatePodBotHome(pod, original); err != nil {
		t.Fatal(err)
	}
	claims, mounts := 0, 0
	for _, v := range pod.Spec.Volumes {
		if v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == "homes" {
			claims++
			if v.Name != volumeBotHome {
				t.Fatal("shared claim mounted through an alias")
			}
		}
		if v.Name == volumeBotHome && (v.PersistentVolumeClaim == nil || v.PersistentVolumeClaim.ClaimName != "homes") {
			t.Fatal("incorrect retained home claim")
		}
	}
	for _, c := range append(pod.Spec.InitContainers, pod.Spec.Containers...) {
		for _, m := range c.VolumeMounts {
			if m.Name == volumeBotHome {
				mounts++
				if c.Name != containerName || m.SubPath != expected || m.MountPath != mountBotHome || m.SubPathExpr != "" || m.MountPropagation != nil {
					t.Fatalf("noncanonical public-only mount: %+v", m)
				}
			}
		}
	}
	if claims != 1 || mounts != 1 || len(pod.Spec.InitContainers) != 0 {
		t.Fatal("unexpected home mount or initializer")
	}
	metadata, err := client.CoreV1().ConfigMaps(b.cfg.Namespace).Get(ctx, botHomeSessionName(spec.SessionID), metav1.GetOptions{})
	var stored sandbox.BotHomeBinding
	if err != nil || json.Unmarshal([]byte(metadata.Data["binding"]), &stored) != nil || !stored.Equal(original) {
		t.Fatal("recovery changed saved binding", err)
	}
	row, err := b.sessions.GetSession(spec.SessionID)
	if err != nil || row == nil {
		t.Fatal("successful retry missing registry authority", err)
	}
	if err := other.DestroySession(ctx, spec.SessionID); err == nil || !strings.Contains(err.Error(), "unresolved home attachment reservation") {
		t.Fatalf("expected unresolved admission denial: %v", err)
	}
	if _, err := client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, name, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("destroy did not remove exact pod: %v", err)
	}
	if got := homeReservations(t, b, h); !reflect.DeepEqual(got, rs) {
		t.Fatalf("lost ambiguous exclusion: want=%+v got=%+v", rs, got)
	}
	retained, err := client.CoreV1().ConfigMaps(b.cfg.Namespace).Get(ctx, metadata.Name, metav1.GetOptions{})
	if err != nil || !reflect.DeepEqual(metadata, retained) {
		t.Fatal("denied destroy changed retained session metadata", err)
	}
	retainedRow, err := b.sessions.GetSession(spec.SessionID)
	if err != nil || !reflect.DeepEqual(row, retainedRow) {
		t.Fatal("denied destroy changed registry authority", err)
	}
	after, err := other.botStorage.Binding(h)
	if err != nil || !reflect.DeepEqual(binding, after) || !h.Equal(original) {
		t.Fatal("recovery changed original binding/generation", err)
	}
}

func TestBotHomeAttachmentDestroyWaitsForAbsence(t *testing.T) {
	b, h := canonicalHomeTestBackend(t)
	ctx := context.Background()
	spec := sandbox.SessionSpec{SessionID: "finalizer", BotHome: h}
	if _, err := b.CreateSession(ctx, spec); err != nil {
		t.Fatal(err)
	}
	before := homeReservations(t, b, h)
	if len(before) != 1 {
		t.Fatalf("missing exact settled admission: %+v", before)
	}
	for token, r := range before {
		if token == "" || r.Pod != podNameForSession(spec.SessionID) || r.Pending {
			t.Fatalf("incorrect settled admission: %+v", before)
		}
	}
	metadata, err := b.client.CoreV1().ConfigMaps(b.cfg.Namespace).Get(ctx, botHomeSessionName(spec.SessionID), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var stored sandbox.BotHomeBinding
	if json.Unmarshal([]byte(metadata.Data["binding"]), &stored) != nil || !stored.Equal(h) {
		t.Fatal("incorrect retained session binding")
	}
	row, err := b.sessions.GetSession(spec.SessionID)
	if err != nil || row == nil {
		t.Fatal("missing registry authority", err)
	}
	deleteAcknowledged := false
	b.client.(*fake.Clientset).PrependReactor("delete", "pods", func(a ktesting.Action) (bool, runtime.Object, error) {
		if a.(ktesting.DeleteAction).GetName() != podNameForSession(spec.SessionID) {
			t.Fatal("delete targeted a different pod")
		}
		deleteAcknowledged = true
		return true, nil, nil
	})
	other := sharedHomeBackend(t, b)
	service := b.botStorage
	other.SetFileService(service.Client, service.StorageInstanceID, service.Audience, service.Volume, service.SigningKey)
	if err := other.DestroySession(ctx, spec.SessionID); err == nil || !strings.Contains(err.Error(), "home attachment pod still exists") || !deleteAcknowledged {
		t.Fatalf("expected acknowledged-delete/present-pod denial: %v", err)
	}
	pod, err := b.client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, podNameForSession(spec.SessionID), metav1.GetOptions{})
	if err != nil {
		t.Fatal("acknowledged delete did not retain actual pod", err)
	}
	if err := other.validatePodBotHome(pod, h); err != nil {
		t.Fatal(err)
	}
	if got := homeReservations(t, b, h); !reflect.DeepEqual(before, got) {
		t.Fatalf("released existing pod: before=%+v after=%+v", before, got)
	}
	retained, err := b.client.CoreV1().ConfigMaps(b.cfg.Namespace).Get(ctx, metadata.Name, metav1.GetOptions{})
	if err != nil || !reflect.DeepEqual(metadata, retained) {
		t.Fatal("denied destroy changed session binding metadata", err)
	}
	retainedRow, err := b.sessions.GetSession(spec.SessionID)
	if err != nil || !reflect.DeepEqual(row, retainedRow) {
		t.Fatal("denied destroy changed registry authority", err)
	}
}

func TestBotHomeCancelUnsubmittedReservation(t *testing.T) {
	b, h := canonicalHomeTestBackend(t)
	ctx := context.Background()
	reserve := func() string {
		token, err := b.reserveBotHome(ctx, h, "same-pod")
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	foreign, settled, own := reserve(), reserve(), reserve()
	if foreign == "" || settled == "" || own == "" || foreign == settled || foreign == own || settled == own {
		t.Fatal("issued reservation tokens not nonempty and distinct")
	}
	pending := botHomeReservation{Pod: "same-pod", Pending: true}
	issued := map[string]botHomeReservation{foreign: pending, settled: pending, own: pending}
	if got := homeReservations(t, b, h); !reflect.DeepEqual(got, issued) {
		t.Fatalf("incorrect issued reservations: %+v", got)
	}
	if err := b.settleBotHome(ctx, h, settled); err != nil {
		t.Fatal(err)
	}
	issued[settled] = botHomeReservation{Pod: "same-pod", Pending: false}
	if got := homeReservations(t, b, h); !reflect.DeepEqual(got, issued) {
		t.Fatalf("settlement changed other owners: %+v", got)
	}
	if err := b.cancelUnsubmittedBotHome(ctx, h, own); err != nil {
		t.Fatal(err)
	}
	delete(issued, own)
	if got := homeReservations(t, b, h); !reflect.DeepEqual(got, issued) {
		t.Fatalf("cancellation changed other owners: %+v", got)
	}
	for _, token := range []string{own, settled, "unknown"} {
		if err := b.cancelUnsubmittedBotHome(ctx, h, token); err == nil || !strings.Contains(err.Error(), "cannot cancel unsubmitted home reservation") {
			t.Fatalf("expected missing or settled token cancellation denial: %v", err)
		}
		if got := homeReservations(t, b, h); !reflect.DeepEqual(got, issued) {
			t.Fatalf("failed cancellation changed reservations: %+v", got)
		}
	}
	if len(homeReservations(t, b, h)) != 2 {
		t.Fatal("failed cancellation changed reservations")
	}
	for _, a := range b.client.(*fake.Clientset).Actions() {
		if a.GetVerb() == "create" && a.GetResource().Resource == "pods" {
			t.Fatal("never-submitted reservation fixture created a pod")
		}
	}
	pods, err := b.client.CoreV1().Pods(b.cfg.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil || len(pods.Items) != 0 {
		t.Fatal("never-submitted reservation fixture has pods", err)
	}
}

func TestBotHomeAttachmentLocalPreflightCleanupFailure(t *testing.T) {
	b, h := canonicalHomeTestBackend(t)
	ctx := context.Background()
	original := h.Clone()
	b.cfg.MaxChainDepth = 1
	client := b.client.(*fake.Clientset)
	denied := errors.New("fence update denied")
	updates, creates := 0, 0
	client.PrependReactor("update", "configmaps", func(a ktesting.Action) (bool, runtime.Object, error) {
		if a.(ktesting.UpdateAction).GetObject().(*corev1.ConfigMap).Name != botHomeFenceName(h) {
			return false, nil, nil
		}
		updates++
		if updates == 1 {
			return false, nil, nil
		} // admission succeeds; withdrawal fails
		return true, nil, denied
	})
	client.PrependReactor("create", "pods", func(ktesting.Action) (bool, runtime.Object, error) {
		creates++
		return false, nil, nil
	})
	id := "preflight-cleanup-failure"
	_, err := b.CreateSession(ctx, sandbox.SessionSpec{
		SessionID: id, BotHome: h, LayerChain: []string{"base", "team"},
	})
	var preflight *sessionPodPreflightError
	if !errors.As(err, &preflight) || !errors.Is(err, denied) || !strings.Contains(err.Error(), "layer chain depth") || updates != 2 || creates != 0 {
		t.Fatalf("must report local rejection and exact failed cancellation without submission: %v updates=%d creates=%d", err, updates, creates)
	}
	before := homeReservations(t, b, h)
	if len(before) != 1 {
		t.Fatalf("failed cancellation lost reservation: %+v", before)
	}
	for token, r := range before {
		if token == "" || r.Pod != podNameForSession(id) || !r.Pending {
			t.Fatalf("failed cancellation changed pending authority: %+v", before)
		}
	}
	cms := client.CoreV1().ConfigMaps(b.cfg.Namespace)
	metadata, err := cms.Get(ctx, botHomeSessionName(id), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var stored sandbox.BotHomeBinding
	if metadata.Immutable == nil || !*metadata.Immutable || metadata.Data["session"] != id || json.Unmarshal([]byte(metadata.Data["binding"]), &stored) != nil || !stored.Equal(original) {
		t.Fatal("missing exact immutable session binding")
	}
	assertRetained := func() {
		t.Helper()
		after, err := cms.Get(ctx, botHomeSessionName(id), metav1.GetOptions{})
		if err != nil || !reflect.DeepEqual(metadata, after) || !h.Equal(original) || !reflect.DeepEqual(before, homeReservations(t, b, h)) {
			t.Fatal("failed release changed metadata/binding/reservations", err)
		}
		if row, err := b.sessions.GetSession(id); err != nil || row != nil {
			t.Fatalf("unsubmitted session registered: %+v %v", row, err)
		}
		if _, err := client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, podNameForSession(id), metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			t.Fatalf("unsubmitted pod exists: %v", err)
		}
	}
	assertRetained()
	other := sharedHomeBackend(t, b)
	service := b.botStorage
	other.SetFileService(service.Client, service.StorageInstanceID, service.Audience, service.Volume, service.SigningKey)
	if err := other.DestroySession(ctx, id); err == nil || err.Error() != "DestroySession: release home: sandbox/k8s: unresolved home attachment reservation" {
		t.Fatalf("missing exact unresolved authority refusal: %v", err)
	}
	assertRetained()
	// Unresolved attachment authority prevents the caller from advancing to
	// purge; this is not a claim that DeleteBotHome enforces Kubernetes fences.
}

func TestBotHomeAttachmentLocalPreflightPreservesAmbiguousOwner(t *testing.T) {
	for _, createErr := range []error{errors.New("unknown create outcome"), context.Canceled} {
		t.Run(createErr.Error(), func(t *testing.T) {
			b, h := canonicalHomeTestBackend(t)
			original := h.Clone()
			// context.Canceled is a submitted API sentinel, not a canceled caller.
			ctx := context.Background()
			spec := sandbox.SessionSpec{SessionID: "ambiguous-preflight", BotHome: h}
			client := b.client.(*fake.Clientset)
			creates := 0
			client.PrependReactor("create", "pods", func(a ktesting.Action) (bool, runtime.Object, error) {
				creates++
				if a.(ktesting.CreateAction).GetObject().(*corev1.Pod).Name != podNameForSession(spec.SessionID) {
					t.Fatal("submitted unexpected pod")
				}
				return true, nil, createErr
			})
			_, err := b.CreateSession(ctx, spec)
			var preflight *sessionPodPreflightError
			if !errors.Is(err, createErr) || errors.As(err, &preflight) || creates != 1 {
				t.Fatalf("expected exact submitted API failure: %v creates=%d", err, creates)
			}
			before := homeReservations(t, b, h)
			if len(before) != 1 {
				t.Fatal("lost ambiguous reservation")
			}
			for token, r := range before {
				if token == "" || r.Pod != podNameForSession(spec.SessionID) || !r.Pending {
					t.Fatalf("missing exact pending creator authority: %+v", before)
				}
			}
			cms := client.CoreV1().ConfigMaps(b.cfg.Namespace)
			metadata, err := cms.Get(ctx, botHomeSessionName(spec.SessionID), metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			var stored sandbox.BotHomeBinding
			if metadata.Immutable == nil || !*metadata.Immutable || metadata.Data["session"] != spec.SessionID || json.Unmarshal([]byte(metadata.Data["binding"]), &stored) != nil || !stored.Equal(original) {
				t.Fatal("missing exact immutable session binding")
			}
			assertRetained := func() {
				t.Helper()
				after, err := cms.Get(ctx, botHomeSessionName(spec.SessionID), metav1.GetOptions{})
				if err != nil || !reflect.DeepEqual(metadata, after) || !h.Equal(original) || !reflect.DeepEqual(before, homeReservations(t, b, h)) {
					t.Fatal("local failure/release changed original authority", err)
				}
				if row, err := b.sessions.GetSession(spec.SessionID); err != nil || row != nil {
					t.Fatalf("ambiguous session registered: %+v %v", row, err)
				}
				if _, err := client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, podNameForSession(spec.SessionID), metav1.GetOptions{}); !apierrors.IsNotFound(err) {
					t.Fatalf("ambiguous pod exists: %v", err)
				}
			}
			assertRetained()
			other := sharedHomeBackend(t, b)
			service := b.botStorage
			other.SetFileService(service.Client, service.StorageInstanceID, service.Audience, service.Volume, service.SigningKey)
			other.cfg.MaxChainDepth = 1
			spec.LayerChain = []string{"base", "team"}
			_, err = other.CreateSession(ctx, spec)
			if !errors.As(err, &preflight) || !strings.Contains(err.Error(), "layer chain depth") || creates != 1 {
				t.Fatalf("expected typed local rejection without second submission: %v creates=%d", err, creates)
			}
			assertRetained()
			if err := other.DestroySession(ctx, spec.SessionID); err == nil || err.Error() != "DestroySession: release home: sandbox/k8s: unresolved home attachment reservation" {
				t.Fatalf("missing exact unresolved authority refusal: %v", err)
			}
			assertRetained()
			// Do not advance to purge under unresolved compute authority. This
			// proves caller sequencing, not backend-level purge enforcement.
		})
	}
}

func TestBotHomeAttachmentLocalPreflightRetryAndPurge(t *testing.T) {
	if goruntime.GOOS != "linux" {
		dir, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		for {
			if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
				break
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				t.Fatal("BLOCKED: repository go.mod not found")
			}
			dir = parent
		}
		cmd := exec.Command("python3", "-B", "-c", `import importlib.util, os, tempfile
from pathlib import Path
p = Path('tests/e2eboot/bots_acceptance_driver.py').resolve()
spec = importlib.util.spec_from_file_location('k8s_purge_driver', p)
d = importlib.util.module_from_spec(spec)
spec.loader.exec_module(d)
source = dict(os.environ)
env = {k:v for k,v in d.file_first_env(source).items() if not k.startswith('ASTONISH_')}
tier = 'k8s-preflight-purge-fixture'
package = './pkg/sandbox/k8s'
root = 'TestBotHomeAttachmentLocalPreflightRetryAndPurge'
required = [root] + [root+'/'+case for case in ('create','start','recover')]
runner, issues = d.consolidation_linux_fixture_prerequisites(source, tier, env)
if issues:
    raise SystemExit('BLOCKED: '+'; '.join(issues))
directory = Path(tempfile.mkdtemp(prefix='astonish-k8s-preflight-purge-'))
with (directory/'preflight-purge.jsonl').open('w') as log:
    evidence = d.ConsolidationEvidence(required, log, env)
    ok = d.consolidation_linux_fixture_run(tier, package, [root], runner, env, directory, evidence)
issues = d.consolidation_exact_errors(evidence, package, required)
print('K8S_PREFLIGHT_PURGE_LOG', directory/'preflight-purge.jsonl', flush=True)
print('K8S_PREFLIGHT_PURGE_RUNNER', runner, flush=True)
if not ok or issues:
    raise SystemExit('FAIL: '+'; '.join(issues or ['subprocess failed']))
print('K8S_PREFLIGHT_PURGE_PASS', flush=True)
`)
		cmd.Dir = dir
		output, err := cmd.CombinedOutput()
		fmt.Print(string(output))
		if err != nil {
			t.Fatalf("Linux preflight/purge proof failed: %v\n%s", err, output)
		}
		return
	}
	for _, mode := range []string{"create", "start", "recover"} {
		t.Run(mode, func(t *testing.T) {
			b, h, generation := localHomeFilesBackend(t)
			client := b.client.(*fake.Clientset)
			t.Cleanup(client.ClearActions)
			ctx := context.Background()
			original := h.Clone()
			service := b.botStorage
			binding, err := service.Binding(h)
			if err != nil {
				t.Fatal(err)
			}
			expectedGeneration := "v1/orgs/local/users/user/sessions/" + binding.ResourceID + "/" + binding.Generation
			if !strings.HasSuffix(filepath.ToSlash(generation), "/"+expectedGeneration) {
				t.Fatalf("wrong physical generation: %s", generation)
			}
			sharedRoot := strings.TrimSuffix(filepath.ToSlash(generation), "/"+expectedGeneration)
			owner := filepath.Join(sharedRoot, "v1/orgs/local/users/user")
			public := filepath.Join(generation, "public")
			private := filepath.Join(generation, "private")
			sibling, err := service.NewSessionBinding(h.Scope, uuid.NewString(), "")
			if err != nil {
				t.Fatal(err)
			}
			if err := service.Ensure(ctx, sibling); err != nil {
				t.Fatal(err)
			}
			siblingBinding, err := service.Binding(sibling)
			if err != nil {
				t.Fatal(err)
			}
			siblingGeneration := filepath.Join(owner, "sessions", siblingBinding.ResourceID, siblingBinding.Generation)
			sentinels := map[string]string{
				filepath.Join(public, "preflight-public"):                      "target public bytes",
				filepath.Join(private, "preflight-private"):                    "target private bytes",
				filepath.Join(siblingGeneration, "public", "sibling-public"):   "sibling public bytes",
				filepath.Join(siblingGeneration, "private", "sibling-private"): "sibling private bytes",
			}
			for path, data := range sentinels {
				if err := os.WriteFile(path, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			spec := sandbox.SessionSpec{SessionID: "preflight", BotHome: h, LayerChain: []string{"base", "team"}}
			b.cfg.MaxChainDepth = 2
			if mode != "create" {
				if _, err := b.CreateSession(ctx, spec); err != nil {
					t.Fatal(err)
				}
				if err := b.client.CoreV1().Pods(b.cfg.Namespace).Delete(ctx, podNameForSession(spec.SessionID), metav1.DeleteOptions{}); err != nil {
					t.Fatal(err)
				}
			} else if err := b.mutateBotHomeFence(ctx, h, func(botHomeFenceState, map[string]botHomeReservation) error { return nil }); err != nil {
				t.Fatal(err)
			}
			beforeReservations := homeReservations(t, b, h)
			before := len(beforeReservations)
			other := sharedHomeBackend(t, b)
			other.SetFileService(service.Client, service.StorageInstanceID, service.Audience, service.Volume, service.SigningKey)
			execCalls := 0
			denyExec := func(_ *rest.Config, _ string, _ *url.URL) (remoteExecutor, error) {
				execCalls++
				t.Error("preflight/purge invoked an executor")
				return nil, errors.New("exec forbidden in file-service fixture")
			}
			b.execExecutorFactory = denyExec
			other.execExecutorFactory = denyExec
			other.cfg.MaxChainDepth = 1
			invoke := func() error {
				if mode == "start" {
					return other.StartSession(ctx, spec.SessionID)
				}
				_, err := other.CreateSession(ctx, spec)
				return err
			}
			// Assert setup lifecycle evidence before isolating rejection actions.
			seedCreates, seedDeletes := 0, 0
			for _, a := range client.Actions() {
				if a.Matches("create", "pods") {
					seedCreates++
				}
				if a.Matches("delete", "pods") {
					seedDeletes++
				}
			}
			if mode == "create" {
				if seedCreates != 0 || seedDeletes != 0 {
					t.Fatal("create fixture unexpectedly submitted compute")
				}
			} else if seedCreates != 1 || seedDeletes != 1 {
				t.Fatal("missing seed creation/eviction evidence")
			}
			client.ClearActions()
			if err := invoke(); err == nil || !strings.Contains(err.Error(), "layer chain depth") {
				t.Fatalf("expected local rejection, got %v", err)
			}
			for _, a := range client.Actions() {
				if a.Matches("create", "pods") {
					t.Fatal("local rejection submitted a pod")
				}
			}
			rs := homeReservations(t, b, h)
			if len(rs) != before || !reflect.DeepEqual(rs, beforeReservations) {
				t.Fatalf("local rejection changed reservations: before=%+v after=%+v", beforeReservations, rs)
			}
			for _, r := range rs {
				if r.Pending {
					t.Fatal("local rejection stranded pending admission")
				}
			}
			stored, err := other.sessionBotHome(ctx, spec.SessionID, original, true)
			if err != nil || !stored.Equal(original) || !h.Equal(original) {
				t.Fatal("local rejection changed saved binding", err)
			}
			other.cfg.MaxChainDepth = 2
			if err := invoke(); err != nil {
				t.Fatal(err)
			}
			pod, err := b.client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, podNameForSession(spec.SessionID), metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if err := other.validatePodBotHome(pod, original); err != nil {
				t.Fatal(err)
			}
			for _, v := range pod.Spec.Volumes {
				if v.Name == volumeBotHome && (v.PersistentVolumeClaim == nil || v.PersistentVolumeClaim.ClaimName != "shared-pvc") {
					t.Fatal("retry changed retained claim")
				}
			}
			for _, c := range pod.Spec.Containers {
				for _, m := range c.VolumeMounts {
					if m.Name == volumeBotHome && m.SubPath != expectedGeneration+"/public" {
						t.Fatal("retry replaced original public generation")
					}
				}
			}
			rs = homeReservations(t, b, h)
			if len(rs) != 1 {
				t.Fatalf("retry missing settled admission: %+v", rs)
			}
			for token, r := range rs {
				if token == "" || r.Pod != pod.Name || r.Pending {
					t.Fatalf("retry admission not settled: %+v", rs)
				}
			}
			if err := other.DestroySession(ctx, spec.SessionID); err != nil {
				t.Fatal(err)
			}
			if _, err := b.client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, pod.Name, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
				t.Fatalf("destroy did not prove pod absence: %v", err)
			}
			if row, err := b.sessions.GetSession(spec.SessionID); err != nil || row != nil {
				t.Fatalf("destroy retained registry row: %+v %v", row, err)
			}
			if _, err := b.client.CoreV1().ConfigMaps(b.cfg.Namespace).Get(ctx, botHomeSessionName(spec.SessionID), metav1.GetOptions{}); !apierrors.IsNotFound(err) {
				t.Fatalf("destroy retained session metadata: %v", err)
			}
			if rs := homeReservations(t, b, h); len(rs) != 0 {
				t.Fatalf("destroy retained attachment reservations: %+v", rs)
			}
			retryCreates, destroyDeletes := 0, 0
			for _, a := range client.Actions() {
				if a.Matches("create", "pods") {
					retryCreates++
				}
				if a.Matches("delete", "pods") {
					destroyDeletes++
				}
				if a.Matches("delete", "persistentvolumeclaims") {
					t.Fatal("lifecycle deleted shared claim")
				}
			}
			if retryCreates != 1 || destroyDeletes != 1 {
				t.Fatal("missing retry/destroy lifecycle evidence")
			}
			for path, data := range sentinels {
				got, err := os.ReadFile(path)
				if err != nil || string(got) != data {
					t.Fatalf("lifecycle changed retained bytes: %s %v", path, err)
				}
			}
			client.ClearActions()
			// Purge requires production retirement (closed admission) first.
			if err := other.ReconcileBotHomeSessions(ctx, h, func(context.Context) error { return nil }); err != nil {
				t.Fatalf("local rejection blocked retirement: %v", err)
			}
			for _, a := range client.Actions() {
				if a.Matches("create", "pods") || a.Matches("delete", "persistentvolumeclaims") {
					t.Fatal("retirement created compute or deleted shared claim")
				}
			}
			client.ClearActions()
			if err := other.DeleteBotHome(ctx, h); err != nil {
				t.Fatalf("local rejection blocked later purge: %v", err)
			}
			if mutatingActions(client) != 0 || execCalls != 0 {
				t.Fatal("signed purge mutated Kubernetes API or used exec")
			}
			for _, path := range []string{filepath.Join(public, "preflight-public"), filepath.Join(private, "preflight-private")} {
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Fatalf("purge retained sentinel: %s %v", path, err)
				}
			}
			for _, path := range []string{public, private} {
				entries, err := os.ReadDir(path)
				if err != nil || len(entries) != 0 {
					t.Fatalf("purged directory not empty: %s %v", path, err)
				}
			}
			for _, path := range []string{sharedRoot, owner, generation, filepath.Join(generation, "control")} {
				info, err := os.Lstat(path)
				if err != nil || !info.IsDir() {
					t.Fatalf("purge removed retained root: %s %v", path, err)
				}
			}
			if _, err := os.Lstat(filepath.Join(generation, "control", "deleted")); err != nil {
				t.Fatal("missing real purge tombstone", err)
			}
			if err := other.DeleteBotHome(ctx, h); err != nil {
				t.Fatal("repeat signed purge failed", err)
			}
			if mutatingActions(client) != 0 || execCalls != 0 {
				t.Fatal("repeat purge mutated Kubernetes API or used exec")
			}
			for path, data := range sentinels {
				if !strings.HasPrefix(path, siblingGeneration+string(filepath.Separator)) {
					continue
				}
				got, err := os.ReadFile(path)
				if err != nil || string(got) != data {
					t.Fatalf("purge changed sibling bytes: %s %v", path, err)
				}
			}
			after, err := other.botStorage.Binding(h)
			if err != nil || !reflect.DeepEqual(binding, after) || !h.Equal(original) || b.botStorage != service || other.botStorage.Client != service.Client || other.botStorage.StorageInstanceID != "files-test" || other.botStorage.Volume != "shared-pvc" {
				t.Fatal("purge changed original service/binding/generation", err)
			}
		})
	}
}

func TestBotHomeAttachmentRecoveryAndForeignFence(t *testing.T) {
	if goruntime.GOOS != "linux" {
		dir, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		for {
			if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
				break
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				t.Fatal("BLOCKED: repository go.mod not found")
			}
			dir = parent
		}
		cmd := exec.Command("python3", "-B", "-c", `import importlib.util, os, tempfile
from pathlib import Path
p = Path('tests/e2eboot/bots_acceptance_driver.py').resolve()
spec = importlib.util.spec_from_file_location('k8s_purge_driver', p)
d = importlib.util.module_from_spec(spec)
spec.loader.exec_module(d)
source = dict(os.environ)
env = {k:v for k,v in d.file_first_env(source).items() if not k.startswith('ASTONISH_')}
tier = 'k8s-preflight-purge-fixture'
package = './pkg/sandbox/k8s'
root = 'TestBotHomeAttachmentRecoveryAndForeignFence'
required = [root]
runner, issues = d.consolidation_linux_fixture_prerequisites(source, tier, env)
if issues:
    raise SystemExit('BLOCKED: '+'; '.join(issues))
directory = Path(tempfile.mkdtemp(prefix='astonish-k8s-preflight-purge-'))
with (directory/'preflight-purge.jsonl').open('w') as log:
    evidence = d.ConsolidationEvidence(required, log, env)
    ok = d.consolidation_linux_fixture_run(tier, package, [root], runner, env, directory, evidence)
issues = d.consolidation_exact_errors(evidence, package, required)
print('K8S_PREFLIGHT_PURGE_LOG', directory/'preflight-purge.jsonl', flush=True)
print('K8S_PREFLIGHT_PURGE_RUNNER', runner, flush=True)
if not ok or issues:
    raise SystemExit('FAIL: '+'; '.join(issues or ['subprocess failed']))
print('K8S_PREFLIGHT_PURGE_PASS', flush=True)
`)
		cmd.Dir = dir
		output, err := cmd.CombinedOutput()
		fmt.Print(string(output))
		if err != nil {
			t.Fatalf("Linux recovery/foreign-fence proof failed: %v\n%s", err, output)
		}
		return
	}
	b, h, generation := localHomeFilesBackend(t)
	ctx := context.Background()
	original := h.Clone()
	client := b.client.(*fake.Clientset)
	t.Cleanup(client.ClearActions)
	other := sharedHomeBackend(t, b)
	service := b.botStorage
	other.SetFileService(service.Client, service.StorageInstanceID, service.Audience, service.Volume, service.SigningKey)
	execCalls := 0
	denyExec := func(_ *rest.Config, _ string, _ *url.URL) (remoteExecutor, error) {
		execCalls++
		t.Error("recovery/file fixture invoked an executor")
		return nil, errors.New("exec forbidden in file-service fixture")
	}
	b.execExecutorFactory = denyExec
	other.execExecutorFactory = denyExec
	payload := []byte("foreign fence does not revoke scoped files\n")
	file := filepath.Join(generation, "public", "file")
	if err := os.WriteFile(file, payload, 0600); err != nil {
		t.Fatal(err)
	}
	spec := sandbox.SessionSpec{SessionID: "recover", BotHome: h}
	if _, err := b.CreateSession(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err := client.CoreV1().Pods(b.cfg.Namespace).Delete(ctx, podNameForSession(spec.SessionID), metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, podNameForSession(spec.SessionID), metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("eviction did not remove actual pod: %v", err)
	}
	if err := other.StartSession(ctx, spec.SessionID); err != nil {
		t.Fatal(err)
	}
	pod, err := client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, podNameForSession(spec.SessionID), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := other.validatePodBotHome(pod, original); err != nil {
		t.Fatal(err)
	}
	public, err := service.PublicSubpath(original)
	if err != nil {
		t.Fatal(err)
	}
	mounts, claims := 0, 0
	for _, v := range pod.Spec.Volumes {
		if v.Name == volumeBotHome {
			claims++
			if v.PersistentVolumeClaim == nil || v.PersistentVolumeClaim.ClaimName != "shared-pvc" {
				t.Fatal("recovery changed retained claim")
			}
		}
	}
	for _, c := range append(append([]corev1.Container{}, pod.Spec.InitContainers...), pod.Spec.Containers...) {
		for _, m := range c.VolumeMounts {
			if m.Name == volumeBotHome {
				mounts++
				if m.SubPath != public || !strings.HasSuffix(m.SubPath, "/public") {
					t.Fatal("recovery mounted shared/private or replacement generation")
				}
			}
		}
	}
	if claims != 1 || mounts == 0 || len(pod.Spec.InitContainers) != 0 {
		t.Fatal("missing canonical public-only recovery mount")
	}
	reservations := homeReservations(t, b, h)
	if len(reservations) != 1 {
		t.Fatalf("recovery leaked settled attempts: %+v", reservations)
	}
	for token, r := range reservations {
		if token == "" || r.Pod != pod.Name || r.Pending {
			t.Fatalf("recovery did not settle exact pod authority: %+v", reservations)
		}
	}
	cms := client.CoreV1().ConfigMaps(b.cfg.Namespace)
	metadata, err := cms.Get(ctx, botHomeSessionName(spec.SessionID), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var stored sandbox.BotHomeBinding
	if metadata.Immutable == nil || !*metadata.Immutable || metadata.Data["session"] != spec.SessionID || json.Unmarshal([]byte(metadata.Data["binding"]), &stored) != nil || !stored.Equal(original) {
		t.Fatal("recovery changed immutable binding")
	}
	registry, err := b.sessions.GetSession(spec.SessionID)
	if err != nil || registry == nil {
		t.Fatal("missing recovered registry", err)
	}
	creates, deletes := 0, 0
	for _, a := range client.Actions() {
		if a.Matches("create", "pods") {
			creates++
		}
		if a.Matches("delete", "pods") {
			deletes++
		}
		if a.Matches("delete", "persistentvolumeclaims") {
			t.Fatal("recovery deleted shared claim")
		}
	}
	if creates != 2 || deletes != 1 || execCalls != 0 {
		t.Fatalf("missing create/evict/recover lifecycle evidence: creates=%d deletes=%d exec=%d", creates, deletes, execCalls)
	}
	assertFiles := func() {
		t.Helper()
		client.ClearActions() // Lifecycle evidence was asserted before this file-only interval.
		got, err := other.ReadBotHomeArtifact(ctx, original, "file", int64(len(payload)+100))
		if err != nil || !bytes.Equal(got, payload) || len(client.Actions()) != 0 || execCalls != 0 {
			t.Fatalf("authorized file read changed bytes or used API/exec: %q %v actions=%d exec=%d", got, err, len(client.Actions()), execCalls)
		}
		physical, err := os.ReadFile(file)
		if err != nil || !bytes.Equal(physical, payload) {
			t.Fatal("physical public bytes changed", err)
		}
		if _, err := os.Lstat(filepath.Join(generation, "control", "deleted")); !os.IsNotExist(err) {
			t.Fatalf("unexpected deletion tombstone: %v", err)
		}
	}
	assertFiles()
	cm, err := cms.Get(ctx, botHomeFenceName(h), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	beforeFence := cm.DeepCopy()
	foreign := original.Clone()
	foreign.Scope.UserID = "foreign"
	raw, err := json.Marshal(foreign)
	if err != nil {
		t.Fatal(err)
	}
	cm.Data["binding"] = string(raw)
	foreignFence, err := cms.Update(ctx, cm, metav1.UpdateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if foreignFence.Data["state"] != beforeFence.Data["state"] || foreignFence.Data["reservations"] != beforeFence.Data["reservations"] {
		t.Fatal("foreign fixture changed state/reservations")
	}
	assertAuthority := func(podAbsent bool) {
		t.Helper()
		afterFence, err := cms.Get(ctx, botHomeFenceName(h), metav1.GetOptions{})
		if err != nil || !reflect.DeepEqual(foreignFence, afterFence) || !reflect.DeepEqual(reservations, homeReservations(t, b, h)) {
			t.Fatal("refusal changed foreign fence/reservations", err)
		}
		afterMetadata, err := cms.Get(ctx, botHomeSessionName(spec.SessionID), metav1.GetOptions{})
		if err != nil || !reflect.DeepEqual(metadata, afterMetadata) || !h.Equal(original) {
			t.Fatal("refusal changed original immutable binding", err)
		}
		afterRegistry, err := b.sessions.GetSession(spec.SessionID)
		if err != nil || !reflect.DeepEqual(registry, afterRegistry) {
			t.Fatal("refusal changed registry", err)
		}
		afterPod, err := client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, pod.Name, metav1.GetOptions{})
		if podAbsent {
			if !apierrors.IsNotFound(err) {
				t.Fatalf("failed release did not follow actual pod deletion: %v", err)
			}
		} else if err != nil || !reflect.DeepEqual(pod, afterPod) {
			t.Fatal("foreign start refusal changed recovered pod", err)
		}
	}
	if err := other.StartSession(ctx, spec.SessionID); err == nil || err.Error() != "StartSession: recreate pod: sandbox/k8s: invalid home attachment fence" {
		t.Fatalf("missing exact foreign start refusal: %v", err)
	}
	assertAuthority(false)
	for _, a := range client.Actions() {
		if a.Matches("create", "pods") || a.Matches("delete", "pods") {
			t.Fatal("foreign start refusal submitted/deleted compute")
		}
	}
	// File capabilities authorize the original scoped storage independently of
	// compute attachment authority; changing only the compute fence cannot revoke it.
	assertFiles()
	if err := other.DestroySession(ctx, spec.SessionID); err == nil || err.Error() != "DestroySession: release home: sandbox/k8s: invalid home attachment fence" {
		t.Fatalf("missing exact foreign release refusal: %v", err)
	}
	assertAuthority(true)
	deletes = 0
	for _, a := range client.Actions() {
		if a.Matches("delete", "pods") {
			deletes++
		}
		if a.Matches("create", "pods") || a.Matches("delete", "configmaps") || a.Matches("delete", "persistentvolumeclaims") {
			t.Fatal("failed release changed retained authority/storage")
		}
	}
	if deletes != 1 {
		t.Fatal("missing actual pod deletion before failed release")
	}
	// Pod absence is not release authority. Never advance to purge after this
	// refusal, restore the foreign fence, or withdraw the retained reservation.
	assertFiles()
}

func TestBotHomeRetirementConfiguredFileService(t *testing.T) {
	for _, mode := range []string{"configured", "secret", "key-file", "key-file-wrong", "label-only", "wrong-uid", "wrong-command", "extra-mount"} {
		t.Run(mode, func(t *testing.T) {
			b, h := canonicalHomeTestBackend(t)
			ctx := context.Background()
			b.botStorage.SigningKey = []byte(strings.Repeat("k", 32))
			b.botStorage.Client = &sandbox.FileServiceClient{URL: "http://retained-files." + b.cfg.Namespace + ".svc:9394"}
			p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "file-service", Namespace: b.cfg.Namespace, UID: "file-service-uid", Labels: map[string]string{"astonish.io/file-service": "v1"}}, Spec: corev1.PodSpec{Volumes: []corev1.Volume{{Name: "files", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: b.botStorage.Volume}}}}, Containers: []corev1.Container{{Name: "files", Command: []string{"/usr/bin/astonish"}, Args: []string{"file-service", "--root=/files", "--listen=0.0.0.0:9394", "--storage-instance=" + b.botStorage.StorageInstanceID, "--audience=" + b.botStorage.Audience}, Env: []corev1.EnvVar{{Name: "ASTONISH_FILE_SERVICE_KEY", Value: string(b.botStorage.SigningKey)}}, VolumeMounts: []corev1.VolumeMount{{Name: "files", MountPath: "/files"}}}}}}
			endpoint := &corev1.Endpoints{ObjectMeta: metav1.ObjectMeta{Name: "retained-files", Namespace: b.cfg.Namespace}, Subsets: []corev1.EndpointSubset{{Addresses: []corev1.EndpointAddress{{IP: "10.0.0.1", TargetRef: &corev1.ObjectReference{Kind: "Pod", Namespace: b.cfg.Namespace, Name: p.Name, UID: p.UID}}}}}}
			switch mode {
			case "secret":
				_, err := b.client.CoreV1().Secrets(b.cfg.Namespace).Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "files-key"}, Data: map[string][]byte{"key": b.botStorage.SigningKey}}, metav1.CreateOptions{})
				if err != nil {
					t.Fatal(err)
				}
				p.Spec.Containers[0].Env[0] = corev1.EnvVar{Name: "ASTONISH_FILE_SERVICE_KEY", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "files-key"}, Key: "key"}}}
			case "key-file", "key-file-wrong":
				data := b.botStorage.SigningKey
				if mode == "key-file-wrong" {
					data = []byte(strings.Repeat("x", 32))
				}
				if _, err := b.client.CoreV1().Secrets(b.cfg.Namespace).Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "files-key"}, Data: map[string][]byte{"signing-key": data}}, metav1.CreateOptions{}); err != nil {
					t.Fatal(err)
				}
				c := &p.Spec.Containers[0]
				c.Env = nil
				c.Args = append(c.Args, "--tls-cert=/etc/files-tls/tls.crt", "--tls-key=/etc/files-tls/tls.key", "--signing-key-file=/etc/files-key/signing-key")
				c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{Name: "signing-key", MountPath: "/etc/files-key", ReadOnly: true})
				p.Spec.Volumes = append(p.Spec.Volumes, corev1.Volume{Name: "signing-key", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "files-key", Items: []corev1.KeyToPath{{Key: "signing-key", Path: "signing-key"}}}}})
			case "wrong-uid":
				endpoint.Subsets[0].Addresses[0].TargetRef.UID = "foreign"
			case "wrong-command":
				p.Spec.Containers[0].Args[0] = "shell"
			case "extra-mount":
				p.Spec.Containers[0].VolumeMounts = append(p.Spec.Containers[0].VolumeMounts, corev1.VolumeMount{Name: "files", MountPath: "/foreign"})
			}
			if mode != "label-only" {
				if _, err := b.client.CoreV1().Endpoints(b.cfg.Namespace).Create(ctx, endpoint, metav1.CreateOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := b.client.CoreV1().Pods(b.cfg.Namespace).Create(ctx, p, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
			targets, err := b.discoverBotHomeCleanup(ctx, h)
			allowed := mode == "configured" || mode == "secret" || mode == "key-file"
			if allowed && (err != nil || len(targets) != 0) {
				t.Fatalf("configured root blocked: %v %+v", err, targets)
			}
			if !allowed && err == nil {
				t.Fatal("unproven service root exempted")
			}
			if _, err := b.client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, p.Name, metav1.GetOptions{}); err != nil {
				t.Fatal("file service removed", err)
			}
		})
	}
}

func TestBotHomeRetirementCASPendingCompletion(t *testing.T) {
	b, h := canonicalHomeTestBackend(t)
	ctx := context.Background()
	enforceHomeCAS(b)
	if err := b.mutateBotHomeFenceMode(ctx, h, false, func(state botHomeFenceState, rs map[string]botHomeReservation) error { return nil }); err != nil {
		t.Fatal(err)
	}
	client := b.client.(*fake.Clientset)
	token, err := b.reserveBotHome(ctx, h, podNameForSession("paused"))
	if err != nil {
		t.Fatal(err)
	}
	conflicted := false
	client.PrependReactor("update", "configmaps", func(a ktesting.Action) (bool, runtime.Object, error) {
		cm := a.(ktesting.UpdateAction).GetObject().(*corev1.ConfigMap)
		if cm.Name == botHomeFenceName(h) && cm.Data["state"] == string(botHomeDeleting) && !conflicted {
			conflicted = true
			obj, err := client.Tracker().Get(corev1.SchemeGroupVersion.WithResource("configmaps"), b.cfg.Namespace, cm.Name)
			if err != nil {
				return true, nil, err
			}
			current := obj.(*corev1.ConfigMap).DeepCopy()
			var rs map[string]botHomeReservation
			_ = json.Unmarshal([]byte(current.Data["reservations"]), &rs)
			rs["racing-creator"] = botHomeReservation{Pod: podNameForSession("racing"), Pending: true}
			raw, _ := json.Marshal(rs)
			current.Data["reservations"] = string(raw)
			current.ResourceVersion = "2"
			_ = client.Tracker().Update(corev1.SchemeGroupVersion.WithResource("configmaps"), current, b.cfg.Namespace)
			return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, cm.Name, errors.New("creator won CAS"))
		}
		return false, nil, nil
	})
	auth := func(context.Context) error { return nil }
	if _, err = b.closeBotHomeAdmission(ctx, h, auth); err != nil {
		t.Fatal(err)
	}
	rs := homeReservations(t, b, h)
	if !conflicted || len(rs) != 2 || !rs[token].Pending || !rs["racing-creator"].Pending {
		t.Fatalf("close lost pending creators: %+v", rs)
	}
	if err = b.ReconcileBotHomeSessions(ctx, h, auth); err == nil {
		t.Fatal("pending creator allowed cleanup")
	}
	if err = b.settleBotHome(ctx, h, token); err == nil {
		t.Fatal("closed completion granted adoption")
	}
	rs = homeReservations(t, b, h)
	if rs[token].Pending || !rs["racing-creator"].Pending || len(rs) != 2 {
		t.Fatalf("completion changed another creator: %+v", rs)
	}
	if err = b.guardBotHomePurge(ctx, h); err == nil {
		t.Fatal("pending/complete attachments allowed raw purge")
	}
	if _, err = b.reserveBotHome(ctx, h, podNameForSession("successor")); err == nil {
		t.Fatal("closed home reopened")
	}
}
