package k8s

import (
	"context"
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/remotecommand"
	k8sexec "k8s.io/client-go/util/exec"

	"github.com/SAP/astonish/pkg/store"
)

func TestPrepareSessionDataBindsPVCFolder(t *testing.T) {
	b, _ := newBackendWithFakeClient(t)
	seedSession(t, b, "s1", "astn-sess-s1")
	se := stubFactory(t, b, nil)
	if err := b.PrepareSessionData(context.Background(), "s1"); err != nil {
		t.Fatalf("PrepareSessionData: %v", err)
	}
	if se.url == nil {
		t.Fatal("executor not called")
	}
	if !strings.Contains(se.url.Path, "/pods/astn-sess-s1/exec") {
		t.Fatalf("path = %s", se.url.Path)
	}
	script := strings.Join(se.url.Query()["command"], " ")
	for _, want := range []string{
		"src='/mnt/astonish-uppers/session-data'",
		"dst='/sandbox/rootfs/astonish/session-data'",
		"mount --bind",
		"/proc/mounts",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("command missing %q: %s", want, script)
		}
	}

	if err := b.PrepareSessionData(context.Background(), "nope"); err == nil || !strings.Contains(err.Error(), "no pod") {
		t.Fatalf("missing pod: %v", err)
	}

	stubFactory(t, b, func(_ context.Context, opts remotecommand.StreamOptions) error {
		_, _ = opts.Stderr.Write([]byte("mount: denied"))
		return k8sexec.CodeExitError{Err: fmt.Errorf("exit 32"), Code: 32}
	})
	err := b.PrepareSessionData(context.Background(), "s1")
	if err == nil || !strings.Contains(err.Error(), "exited 32") || !strings.Contains(err.Error(), "mount: denied") {
		t.Fatalf("non-zero exit: %v", err)
	}
}

// The session-data folder sits beside upper.tar.zst on the PVC; the persist
// tar reads only the node-local upper, so its content is never archived.
func TestPersistUpperExcludesSessionData(t *testing.T) {
	s := buildPersistUpperScript(mountUppers, "")
	if !strings.Contains(s, "-C "+mountUpper+" -cf") {
		t.Fatalf("persist must tar only the upper: %s", s)
	}
	if strings.Contains(s, "session-data") || strings.Contains(s, "-C "+mountUppers+" ") {
		t.Fatalf("persist must not read the PVC folder: %s", s)
	}
	if !strings.HasPrefix(sessionDataSource, mountUppers+"/") {
		t.Fatalf("session data must live in the PVC folder: %s", sessionDataSource)
	}
}

// A ready pod marks the session running in the registry, so running-session
// listings (the Code Cloud idle sweep) see it.
func TestWaitForSessionReadyMarksRunning(t *testing.T) {
	b, cs := newBackendWithFakeClient(t)
	if err := b.sessions.PutSession(&store.SandboxSession{SessionID: "s1", Backend: "k8s", PodName: "astn-sess-s1", State: store.SandboxSessionStateCreating}); err != nil {
		t.Fatal(err)
	}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "astn-sess-s1", Namespace: b.cfg.Namespace}, Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}}}
	if _, err := cs.CoreV1().Pods(b.cfg.Namespace).Create(context.Background(), pod, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := b.WaitForSessionReady(context.Background(), "s1"); err != nil {
		t.Fatal(err)
	}
	rec, _ := b.sessions.GetSession("s1")
	if rec == nil || rec.State != store.SandboxSessionStateRunning {
		t.Fatalf("state %+v", rec)
	}
}

// Preview hosts are "<container>-<port>.<domain>": the first label must fit
// the 63-character DNS limit even for port 65535 (the pod name does not).
func TestContainerHandleFitsPreviewLabel(t *testing.T) {
	for _, id := range []string{"b0b0d730-edb1-4636-9810-26f208c28b12", "email:thread@example.com", strings.Repeat("x", 200), "---"} {
		h := containerHandleForSession(id)
		if label := h + "-65535"; len(label) > 63 || toDNSLabel(h) != h {
			t.Fatalf("%q: handle %q (label %d chars)", id, h, len(label))
		}
		if h != containerHandleForSession(id) {
			t.Fatal("not deterministic")
		}
	}
	if containerHandleForSession("a") == containerHandleForSession("b") {
		t.Fatal("collision")
	}
}
