package k8s

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"k8s.io/client-go/tools/remotecommand"
	k8sexec "k8s.io/client-go/util/exec"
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
