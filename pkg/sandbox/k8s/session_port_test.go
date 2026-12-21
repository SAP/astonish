package k8s

import (
	"context"
	"io"
	"net/url"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
)

func TestK8sSessionPortTrustedRelayArgv(t *testing.T) {
	b, r, id := k8sRunFixture(t)
	se := stubFactory(t, b, func(_ context.Context, opts remotecommand.StreamOptions) error {
		_, _ = io.WriteString(opts.Stdout, "HTTP/1.1 200 OK\r\n\r\n")
		_, _ = io.Copy(io.Discard, opts.Stdin)
		return nil
	})
	conn, err := b.DialSessionPortTrusted(context.Background(), id, 6901)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 12)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "HTTP/1.1 200" {
		t.Fatalf("relay read %q %v", buf, err)
	}
	_ = conn.Close()
	cmd := se.url.Query()["command"]
	want := []string{"/usr/local/bin/astonish-host", "run-supervisor", "port-relay", "--port=6901"}
	if strings.Join(cmd, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("relay argv %q", cmd)
	}
	if !strings.Contains(se.url.Path, r.podName) {
		t.Fatalf("relay targeted %s, want exact pod %s", se.url.Path, r.podName)
	}
	for _, a := range cmd {
		if strings.Contains(a, "astonish-shell") || strings.Contains(a, "chroot") || strings.Contains(a, "socat") {
			t.Fatalf("relay used an overlay or shell path: %q", cmd)
		}
	}
	if _, err := b.DialSessionPortTrusted(context.Background(), id, 0); err == nil {
		t.Fatal("port 0 accepted")
	}
}

func TestK8sSessionServiceCommands(t *testing.T) {
	b, r, id := k8sRunFixture(t)
	var calls [][]string
	out := "running\n"
	stubFactoryURL(t, b, func(cmd []string, opts remotecommand.StreamOptions) error {
		calls = append(calls, cmd)
		_, _ = io.WriteString(opts.Stdout, out)
		return nil
	})
	if err := b.StartSessionService(context.Background(), id, sandbox.SessionServiceBrowser, sandbox.Viewport{W: 1920, H: 1080}); err != nil {
		t.Fatal(err)
	}
	state, err := b.SessionServiceStatus(context.Background(), id, sandbox.SessionServiceBrowser)
	if err != nil || state != sandbox.SessionServiceRunning {
		t.Fatalf("status %s %v", state, err)
	}
	if err := b.StopSessionService(context.Background(), id, sandbox.SessionServiceBrowser); err != nil {
		t.Fatal(err)
	}
	want := []string{"/usr/local/bin/astonish-host", "run-supervisor", "service-start", "--boot-id=" + r.boot.String(), "--service=browser", "--width=1920", "--height=1080"}
	if len(calls) != 3 || strings.Join(calls[0], "\x00") != strings.Join(want, "\x00") || calls[2][2] != "service-stop" {
		t.Fatalf("service commands %q", calls)
	}
	// Unmanaged (Code Cloud) sessions run the browser detached in the
	// overlay instead of through the supervisor; a session without a pod
	// reports it stopped.
	if st, err := b.SessionServiceStatus(context.Background(), "unmanaged", sandbox.SessionServiceBrowser); err != nil || st != sandbox.SessionServiceStopped {
		t.Fatalf("unmanaged session without a pod: %s %v", st, err)
	}
}

func TestK8sUnmanagedBrowserRunsInOverlay(t *testing.T) {
	b, cs := newBackendWithFakeClient(t)
	seedSession(t, b, "s1", "astn-sess-s1")
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "astn-sess-s1", Namespace: b.cfg.Namespace}, Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}}}
	if _, err := cs.CoreV1().Pods(b.cfg.Namespace).Create(context.Background(), pod, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	var calls [][]string
	stubFactoryURL(t, b, func(cmd []string, opts remotecommand.StreamOptions) error {
		calls = append(calls, cmd)
		_, _ = io.WriteString(opts.Stdout, sandbox.UnmanagedBrowserReadyMarker+"\n")
		return nil
	})
	if err := b.StartSessionService(context.Background(), "s1", sandbox.SessionServiceBrowser, sandbox.Viewport{W: 800, H: 600}); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0][0] != "/bin/sh" || calls[0][2] != overlayExecScript || !strings.Contains(strings.Join(calls[0], " "), "exit 0") {
		t.Fatalf("browser start argv %q", calls)
	}
	for _, a := range calls[0] {
		if strings.Contains(a, "run-supervisor") {
			t.Fatalf("unmanaged browser must not use the supervisor: %q", calls[0])
		}
	}
}

// stubFactoryURL is stubFactory with per-call argv capture.
func stubFactoryURL(t *testing.T, b *K8sBackend, behave func(cmd []string, opts remotecommand.StreamOptions) error) {
	t.Helper()
	b.restConfig = &rest.Config{Host: "https://example.test"}
	b.execExecutorFactory = func(_ *rest.Config, _ string, u *url.URL) (remoteExecutor, error) {
		cmd := u.Query()["command"]
		return &stubExecutor{behave: func(_ context.Context, opts remotecommand.StreamOptions) error { return behave(cmd, opts) }}, nil
	}
}
