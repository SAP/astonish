package k8s

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

// TestK8sSessionBrowserLive proves on the astonishdev cluster that a managed
// Chat session's browser runs in the supervisor session service, survives the
// run's release, serves the KasmVNC page through the trusted outer
// port-relay (no astonish-shell, no run token), and stops on request.
//
// Opt-in only: ASTONISH_K8S_LIVE=astonishdev plus KUBECONFIG, the sandbox
// image (ASTONISH_K8S_LIVE_IMAGE), the file-service image
// (ASTONISH_K8S_LIVE_FILES_IMAGE) and a browser-capable layer id on the layers
// claim (ASTONISH_K8S_LIVE_BROWSER_LAYER; built when unset). It only uses a
// namespace labelled astonish.acceptance.dedicated=true, never production.
func TestK8sSessionBrowserLive(t *testing.T) {
	if os.Getenv("ASTONISH_K8S_LIVE") != "astonishdev" {
		t.Skip("set ASTONISH_K8S_LIVE=astonishdev to run against the astonishdev cluster")
	}
	kubeconfig := os.Getenv("KUBECONFIG")
	image, filesImage := os.Getenv("ASTONISH_K8S_LIVE_IMAGE"), os.Getenv("ASTONISH_K8S_LIVE_FILES_IMAGE")
	browserLayer := os.Getenv("ASTONISH_K8S_LIVE_BROWSER_LAYER")
	if !filepath.IsAbs(kubeconfig) || image == "" || filesImage == "" {
		t.Fatal("KUBECONFIG (absolute), ASTONISH_K8S_LIVE_IMAGE and ASTONISH_K8S_LIVE_FILES_IMAGE are required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Minute)
	t.Cleanup(cancel)
	kubectl := func(args ...string) (string, error) {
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
	t.Logf("cluster=%s namespace=%s layers=%s browser_layer=%s image=%s", kubeContext, ns, layers, browserLayer, image)

	// Real file service on the shared claim (same command shape as production).
	nonce := strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
	svcName := "astonish-browser-files-" + nonce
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
	kb := b.(*K8sBackend)
	kb.SetFileService(&sandbox.FileServiceClient{URL: fmt.Sprintf("http://127.0.0.1:%d", port), HTTP: &http.Client{Timeout: 60 * time.Second}}, "test-volume", "test-files", homes, []byte(key))

	id := uuid.NewString()
	token := sandbox.ComputeRunToken{Owner: sandbox.ComputeOwner{Kind: sandbox.ComputeOwnerChat, OrgID: "browser-" + nonce, Scope: store.FileResourceUser, OwnerID: uuid.NewString(), ResourceID: id}, Recipe: sandbox.RecipeDigest(strings.Repeat("a", 64)), Incarnation: sandbox.ComputeIncarnation(uuid.New()), Epoch: 1, RunID: uuid.New()}
	t.Cleanup(func() {
		c, stop := context.WithTimeout(context.Background(), 3*time.Minute)
		defer stop()
		_ = kb.DestroyComputeRun(c, id, token)
		_ = b.DestroySession(c, id)
		_ = b.DeleteOrgNetwork(c, token.Owner.OrgID)
	})
	vp := sandbox.Viewport{W: 1280, H: 720}
	if browserLayer == "" {
		browserLayer = buildLiveBrowserLayer(t, ctx, kb)
	}
	spec := sandbox.SessionSpec{SessionID: id, Type: sandbox.SessionTypeChat, TemplateID: "live-browser", LayerChain: []string{sandbox.BaseTemplateID, browserLayer}}
	if err := kb.AcquireComputeRun(ctx, id, spec, token, nil); err != nil {
		t.Fatalf("acquire managed compute: %v", err)
	}

	if err := kb.StartSessionService(ctx, id, sandbox.SessionServiceBrowser, vp); err != nil {
		logOut, _ := k("exec", podNameForSession(id), "--", "sh", "-c", `tail -c 3000 /run/astonish-supervisor/service-browser.log 2>&1; ls -lan /sandbox/rootfs/tmp 2>&1 | head; stat -c "%a %u %g %n" /sandbox/rootfs /sandbox/rootfs/tmp; mount | grep -E "rootfs|/tmp" | head -5; ls -n /run/astonish-supervisor`)
		t.Logf("session service log:\n%s", logOut)
		t.Fatalf("start session browser: %v", err)
	}
	if s, err := kb.SessionServiceStatus(ctx, id, sandbox.SessionServiceBrowser); err != nil || s != sandbox.SessionServiceRunning {
		t.Fatalf("status after start: %q %v", s, err)
	}

	// The turn ends: its run cgroup is killed; the session browser is not.
	if err := kb.TerminateComputeRun(ctx, id, token); err != nil {
		t.Fatalf("terminate run: %v", err)
	}
	if err := kb.VerifyComputeRunRevoked(ctx, id, token); err != nil {
		t.Fatalf("verify revoked: %v", err)
	}
	if s, err := kb.SessionServiceStatus(ctx, id, sandbox.SessionServiceBrowser); err != nil || s != sandbox.SessionServiceRunning {
		t.Fatalf("browser did not survive run release: %q %v", s, err)
	}

	code, body := k8sLiveHTTPGet(t, ctx, kb, id, 6901)
	if code != http.StatusOK || strings.Contains(body, "malformed") || !(strings.Contains(body, "KasmVNC") || strings.Contains(strings.ToLower(body), "novnc")) {
		t.Fatalf("KasmVNC through trusted relay after run release: %d %.300q", code, body)
	}

	if err := kb.StopSessionService(ctx, id, sandbox.SessionServiceBrowser); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if s, err := kb.SessionServiceStatus(ctx, id, sandbox.SessionServiceBrowser); err != nil || s != sandbox.SessionServiceStopped {
		t.Fatalf("status after stop: %q %v", s, err)
	}
	t.Logf("K8S_SESSION_BROWSER_LIVE ok: session=%s pod=%s vnc=%d survived_run_release=true stopped=true", id, podNameForSession(id), code)
}

func k8sLiveHTTPGet(t *testing.T, ctx context.Context, kb *K8sBackend, id string, port int) (int, string) {
	t.Helper()
	c, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	conn, err := kb.DialSessionPortTrusted(c, id, port)
	if err != nil {
		t.Fatalf("trusted dial %d: %v", port, err)
	}
	defer conn.Close()
	if _, err := fmt.Fprintf(conn, "GET / HTTP/1.0\r\nHost: 127.0.0.1\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("read HTTP response through relay: %v", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, string(data)
}

// buildLiveBrowserLayer builds a Chromium + KasmVNC layer on top of @base on
// the layers claim with the production install steps, and logs its id so it
// can be reused through ASTONISH_K8S_LIVE_BROWSER_LAYER.
func buildLiveBrowserLayer(t *testing.T, ctx context.Context, kb *K8sBackend) string {
	t.Helper()
	steps := []string{}
	for _, argv := range sandbox.BrowserContainerInstallCommands("default", "x86_64", sandbox.DistroDebianBookworm) {
		steps = append(steps, shellQuoteArgv(argv))
	}
	art, err := kb.BuildTemplate(ctx, sandbox.TemplateBuildSpec{TemplateID: "live-browser-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:8], ParentLayers: []string{sandbox.BaseTemplateID}, Steps: steps, Progress: func(m string) { t.Log(m) }})
	if err != nil {
		t.Fatalf("build browser layer: %v", err)
	}
	t.Logf("K8S_BROWSER_LAYER=%s (reuse via ASTONISH_K8S_LIVE_BROWSER_LAYER)", art.LayerID)
	if p := os.Getenv("ASTONISH_K8S_LIVE_BROWSER_LAYER_OUT"); p != "" {
		_ = os.WriteFile(p, []byte(art.LayerID), 0o600)
	}
	return art.LayerID
}

func shellQuoteArgv(argv []string) string {
	if len(argv) >= 3 && argv[0] == "sh" && argv[1] == "-c" {
		return argv[2]
	}
	parts := make([]string, len(argv))
	for i, a := range argv {
		parts[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return strings.Join(parts, " ")
}
