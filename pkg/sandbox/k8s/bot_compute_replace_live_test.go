package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

// liveAdmissionStore records the run's single durable admission; everything
// else (cluster, file service, PVCs, overlay, pods) is real.
type liveAdmissionStore struct {
	mu        sync.Mutex
	admission *store.BotExecutorAdmission
	commits   int
}

func (s *liveAdmissionStore) WithBotRunExecutorAdmissionCommit(_ context.Context, r store.BotExecutorReservation, intent store.BotExecutorSubmissionIntent, fn func(store.BotExecutorAdmission) (*store.BotExecutorIdentity, error)) (*store.BotExecutorIdentity, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.commits++
	a := store.BotExecutorAdmission{Reservation: r, Epoch: 1, OperationID: uuid.New(), Intent: intent}
	id, err := fn(a)
	if err == nil {
		s.admission = &a
	}
	return id, err
}

func (s *liveAdmissionStore) GetBotRunExecutorAdmission(_ context.Context, bot store.BotID, run store.RunID, fence int64) (*store.BotExecutorAdmission, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.admission == nil || s.admission.Reservation.BotID != bot || s.admission.Reservation.RunID != run || s.admission.Reservation.Fence != fence {
		return nil, store.ErrBotNotFound
	}
	a := *s.admission
	return &a, nil
}

func liveEnv(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

// TestK8sBotComputeReplaceLive proves, on the astonishdev cluster, that a Bot
// whose pod is deleted mid-run gets a fresh pod over the same overlay and the
// same /workspace storage, and that the call reports the replacement.
//
// Opt-in only: ASTONISH_K8S_LIVE=astonishdev plus KUBECONFIG, the sandbox
// image (ASTONISH_K8S_LIVE_IMAGE) and the file-service image
// (ASTONISH_K8S_LIVE_FILES_IMAGE). It only uses a namespace labelled
// astonish.acceptance.dedicated=true, never a production namespace.
func TestK8sBotComputeReplaceLive(t *testing.T) {
	if os.Getenv("ASTONISH_K8S_LIVE") != "astonishdev" {
		t.Skip("set ASTONISH_K8S_LIVE=astonishdev to run against the astonishdev cluster")
	}
	kubeconfig := os.Getenv("KUBECONFIG")
	image, filesImage := os.Getenv("ASTONISH_K8S_LIVE_IMAGE"), os.Getenv("ASTONISH_K8S_LIVE_FILES_IMAGE")
	if !filepath.IsAbs(kubeconfig) || image == "" || filesImage == "" {
		t.Fatal("KUBECONFIG (absolute), ASTONISH_K8S_LIVE_IMAGE and ASTONISH_K8S_LIVE_FILES_IMAGE are required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 18*time.Minute)
	t.Cleanup(cancel)
	kubectl := func(args ...string) (string, error) {
		// Independent of ctx so cleanup still runs after the test body ends.
		c, stop := context.WithTimeout(context.Background(), 3*time.Minute)
		defer stop()
		out, err := exec.CommandContext(c, "kubectl", append([]string{"--kubeconfig=" + kubeconfig}, args...)...).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	kubeContext, err := kubectl("config", "current-context")
	if err != nil || !strings.Contains(kubeContext, "astonishdev") || strings.Contains(kubeContext, "p-na-us-1") {
		t.Fatalf("current context must be the astonishdev cluster: %q %v", kubeContext, err)
	}
	ns := os.Getenv("ASTONISH_K8S_LIVE_NAMESPACE")
	if ns == "" {
		ns, err = kubectl("--context="+kubeContext, "get", "ns", "-l", "astonish.acceptance.dedicated=true", "-o=jsonpath={.items[0].metadata.name}")
		if err != nil || ns == "" {
			t.Fatalf("no dedicated acceptance namespace: %q %v", ns, err)
		}
	}
	if label, err := kubectl("--context="+kubeContext, "get", "ns", ns, "-o=jsonpath={.metadata.labels.astonish\\.acceptance\\.dedicated}"); err != nil || label != "true" {
		t.Fatalf("namespace %s is not a dedicated acceptance namespace: %q %v", ns, label, err)
	}
	k := func(args ...string) (string, error) {
		return kubectl(append([]string{"--context=" + kubeContext, "-n", ns}, args...)...)
	}
	homes := liveEnv("ASTONISH_K8S_LIVE_HOMES_PVC", "files-probe")
	layers := liveEnv("ASTONISH_K8S_LIVE_LAYERS_PVC", "compute-layers")
	uppers := liveEnv("ASTONISH_K8S_LIVE_UPPERS_PVC", "compute-uppers")
	owner := liveEnv("ASTONISH_K8S_LIVE_PROTECTED_OWNER", "65534:65534")
	t.Logf("cluster=%s namespace=%s homes=%s layers=%s uppers=%s image=%s", kubeContext, ns, homes, layers, uppers, image)

	// Real file service on the shared claim (same command shape as production).
	nonce := strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
	svcName := "astonish-replace-files-" + nonce
	key := strings.ReplaceAll(uuid.NewString()+uuid.NewString(), "-", "")
	manifest := fmt.Sprintf(`apiVersion: v1
kind: Secret
metadata: {name: %[1]s, labels: {astonish.acceptance.run: %[1]s}}
stringData: {key: %[2]s}
---
apiVersion: v1
kind: Pod
metadata: {name: %[1]s, labels: {astonish.acceptance.run: %[1]s, astonish.acceptance.files: %[1]s}}
spec:
  restartPolicy: Always
  containers:
  - name: files
    image: %[3]s
    imagePullPolicy: IfNotPresent
    command: ["/opt/astonish"]
    args: ["file-service", "--root=/files", "--listen=0.0.0.0:9394", "--storage-instance=test-volume", "--audience=test-files"]
    env:
    - {name: ASTONISH_FILE_SERVICE_KEY, valueFrom: {secretKeyRef: {name: %[1]s, key: key}}}
    - {name: ASTONISH_FILE_SERVICE_PROTECTED_OWNER, value: "%[4]s"}
    securityContext: {privileged: false, allowPrivilegeEscalation: false, capabilities: {drop: [ALL]}}
    volumeMounts: [{name: files, mountPath: /files}]
    readinessProbe: {tcpSocket: {port: 9394}, initialDelaySeconds: 1, periodSeconds: 1}
  volumes: [{name: files, persistentVolumeClaim: {claimName: %[5]s}}]
`, svcName, key, filesImage, owner, homes)
	apply := exec.CommandContext(ctx, "kubectl", "--kubeconfig="+kubeconfig, "--context="+kubeContext, "-n", ns, "apply", "-f", "-")
	apply.Stdin = strings.NewReader(manifest)
	if out, err := apply.CombinedOutput(); err != nil {
		t.Fatalf("file service: %s %v", out, err)
	}
	t.Cleanup(func() {
		_, _ = k("delete", "pod,secret", "-l", "astonish.acceptance.run="+svcName, "--wait=false")
	})
	if out, err := k("wait", "--for=condition=Ready", "pod/"+svcName, "--timeout=180s"); err != nil {
		t.Fatalf("file service not ready: %s %v", out, err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	forward := exec.CommandContext(ctx, "kubectl", "--kubeconfig="+kubeconfig, "--context="+kubeContext, "-n", ns, "port-forward", "pod/"+svcName, fmt.Sprintf("%d:9394", port))
	if err := forward.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = forward.Process.Kill(); _ = forward.Wait() })
	for i := 0; i < 60; i++ {
		if c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second); err == nil {
			_ = c.Close()
			break
		}
		time.Sleep(500 * time.Millisecond)
	}

	st, err := sandbox.NewLocalSessionStore(filepath.Join(t.TempDir(), "registry"))
	if err != nil {
		t.Fatal(err)
	}
	reg := sandbox.NewSessionRegistryFromStore(st)
	yes := true
	b, err := sandbox.NewBackend(sandbox.BackendFactoryConfig{Kind: sandbox.BackendKindK8s, Sessions: reg, K8s: config.SandboxKubernetesConfig{
		KubeconfigPath: kubeconfig, Context: kubeContext, Namespace: ns, ControlPlaneNamespace: ns,
		HomesPVCName: homes, LayersPVCName: layers, UppersPVCName: uppers, SandboxImage: image,
		OverlayMode: "auto", PrivilegedPods: true, HostUsers: &yes,
	}})
	if err != nil {
		t.Fatal(err)
	}
	b.(*K8sBackend).SetFileService(&sandbox.FileServiceClient{URL: fmt.Sprintf("http://127.0.0.1:%d", port), HTTP: &http.Client{Timeout: 60 * time.Second}}, "test-volume", "test-files", homes, []byte(key))

	org := "replace-" + nonce
	scope := sandbox.BotHomeScope{OrgID: org, TeamID: "team", UserID: uuid.NewString(), BotID: uuid.NewString()}
	id := uuid.NewString()
	home, err := b.(sandbox.BotHomeOwnedSessionBackend).EnsureBotHomeOwnedSession(ctx, scope, store.BotScopePersonal, id)
	if err != nil {
		t.Fatalf("ensure home: %v", err)
	}
	pool := sandbox.NewBackendPool(b, sandbox.ResourceLimits{}, reg)
	t.Cleanup(func() {
		c, stop := context.WithTimeout(context.Background(), 3*time.Minute)
		defer stop()
		if p, ok := pool.(sandbox.ComputeRunPool); ok {
			_ = p.Shutdown(c)
		}
		pool.Cleanup()
		_ = b.DestroySession(c, id)
		if err := b.(sandbox.BotHomeDeleteBackend).DeleteBotHome(c, home); err != nil {
			t.Logf("home cleanup: %v", err)
		}
		_ = b.DeleteOrgNetwork(c, org)
	})
	if err := b.(sandbox.BotHomeSessionBinder).BindBotHomeSession(home, id); err != nil {
		t.Fatal(err)
	}
	if err := sandbox.BindBotHome(pool, id, home); err != nil {
		t.Fatal(err)
	}
	botID := uuid.MustParse(scope.BotID)
	reservation := store.BotExecutorReservation{BotID: botID, RunID: uuid.New(), Fence: 7, WorkerID: "replace-live", Home: store.BotHomeBinding{ID: uuid.New(), BotID: botID, Scope: store.BotScopePersonal, Backend: string(sandbox.BackendKindK8s), StorageKey: home.Ref, Revision: 1}, Generation: uuid.New(), CanonicalSessionID: id, HomeScope: store.BotExecutorHomeScope{OrgID: scope.OrgID, TeamID: scope.TeamID, UserID: scope.UserID, BotID: scope.BotID}}
	admission := &liveAdmissionStore{}
	if err := pool.(sandbox.BotComputeAdmissionPool).BindBotComputeAdmission(ctx, id, reservation, admission); err != nil {
		t.Fatalf("bind admission: %v", err)
	}
	pool.GetOrCreateWithTemplate(id, sandbox.BaseTemplateID)
	if _, err := pool.(sandbox.ComputeRunPool).AcquireRun(ctx, id); err != nil {
		t.Fatalf("acquire run: %v", err)
	}
	shell := func(command string) (string, error) {
		raw, err := pool.GetOrCreate(id).Call(id, "shell_command", map[string]any{"command": command})
		if err != nil {
			return "", err
		}
		var out map[string]any
		_ = json.Unmarshal(raw, &out)
		stdout, _ := out["stdout"].(string)
		return strings.TrimSpace(strings.ReplaceAll(stdout, "\r\n", "\n")), nil
	}
	podUID := func() string {
		uid, _ := k("get", "pod", podNameForSession(id), "--ignore-not-found", "-o=jsonpath={.metadata.uid}")
		return uid
	}

	out, err := shell("mkdir -p /workspace/outputs && echo stored > /workspace/outputs/x.txt && echo overlay > /root/keep.txt && ls /workspace")
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	if !strings.Contains(out, "outputs") {
		t.Fatalf("/workspace is not the Bot's stored files: %q", out)
	}
	before := podUID()
	if before == "" {
		t.Fatal("no Bot pod")
	}
	t.Logf("seeded /workspace/outputs/x.txt and /root/keep.txt on pod uid=%s", before)

	if out, err := k("delete", "pod", podNameForSession(id), "--wait=true", "--timeout=180s"); err != nil {
		t.Fatalf("kubectl delete pod: %s %v", out, err)
	}
	t.Log("kubectl delete pod completed")

	_, err = shell("echo after-delete")
	var replaced *sandbox.ComputeReplacedError
	if !errors.As(err, &replaced) || !errors.Is(err, sandbox.ErrComputeReplaced) {
		t.Fatalf("expected compute replacement after pod deletion, got %v", err)
	}
	t.Logf("compute replaced: cause=%s processes=%d", replaced.Cause, replaced.Processes)

	out, err = shell("cat /workspace/outputs/x.txt /root/keep.txt")
	if err != nil {
		t.Fatalf("call on replacement pod: %v", err)
	}
	if out != "stored\noverlay" {
		t.Fatalf("files lost across replacement: %q", out)
	}
	after := podUID()
	if after == "" || after == before {
		t.Fatalf("no fresh pod: before=%s after=%s", before, after)
	}
	page, err := b.(sandbox.BotHomeFilesBackend).ListBotHomeFiles(ctx, home, "outputs", "", 10)
	if err != nil || len(page.Entries) != 1 || page.Entries[0].Path != "outputs/x.txt" {
		t.Fatalf("stored file not visible through the file service: %+v %v", page, err)
	}
	admission.mu.Lock()
	commits := admission.commits
	admission.mu.Unlock()
	if commits != 1 {
		t.Fatalf("replacement must reuse the run admission; commits=%d", commits)
	}
	t.Logf("K8S_REPLACE_LIVE ok: old_pod=%s new_pod=%s files_preserved=true file_service_lists=outputs/x.txt admission_commits=%d", before, after, commits)
}
