package k8s

import (
	"context"
	"fmt"

	"github.com/SAP/astonish/pkg/sandbox"
)

// sessionRootfs is the sandbox root composed by the entrypoint (the
// sandbox-base image's /sandbox/rootfs); identical to the Docker backend's
// mountRootfs.
const sessionRootfs = "/sandbox/rootfs"

// sessionDataSource is the session-data folder inside the pod's own uppers
// PVC SubPath folder (<PVC>/<session dir>/session-data), next to
// upper.tar.zst and outside the persisted upper.
const sessionDataSource = mountUppers + "/session-data"

var _ sandbox.SessionDataBackend = (*K8sBackend)(nil)

// PrepareSessionData implements sandbox.SessionDataBackend: binds the
// session's PVC session-data folder onto <rootfs>/astonish/session-data.
// Idempotent; re-run after every pod (re)start.
func (b *K8sBackend) PrepareSessionData(ctx context.Context, sessionID string) error {
	rec, err := b.sessions.GetSession(sessionID)
	if err != nil {
		return fmt.Errorf("sandbox/k8s: prepare session data: lookup session: %w", err)
	}
	if rec == nil || rec.PodName == "" {
		return fmt.Errorf("sandbox/k8s: prepare session data: session %q has no pod", sessionID)
	}
	res, err := b.execInPod(ctx, rec.PodName, sandbox.ExecSpec{Command: []string{"/bin/sh", "-c", sandbox.SessionDataBindScript(sessionDataSource, sessionRootfs)}})
	if err != nil {
		return fmt.Errorf("sandbox/k8s: prepare session data: %w", err)
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("sandbox/k8s: prepare session data exited %d: %s", res.ExitCode, truncate(string(res.Stderr), 512))
	}
	return nil
}
