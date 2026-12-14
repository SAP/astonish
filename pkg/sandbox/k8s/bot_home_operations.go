package k8s

import (
	"bytes"
	"context"
	"errors"
	"reflect"

	"github.com/SAP/astonish/pkg/sandbox"
	corev1 "k8s.io/api/core/v1"
)

var _ sandbox.BotHomeArtifactBackend = (*K8sBackend)(nil)

// ReadBotHomeArtifact uses a read-only scoped helper, never a session or a
// provisioning init container. Authorization of the binding belongs to callers.
func (b *K8sBackend) ReadBotHomeArtifact(ctx context.Context, h *sandbox.BotHomeBinding, path string, limit int64) (data []byte, err error) {
	return b.botStorage.ReadArtifact(ctx, h, path, limit)
}

func safeBotHomeReadPod(actual, expected *corev1.Pod) bool {
	if len(actual.Spec.Volumes) != 1 || len(actual.Spec.Containers) != 1 || len(actual.Spec.InitContainers) != 0 || len(actual.Spec.EphemeralContainers) != 0 || actual.Spec.AutomountServiceAccountToken == nil || *actual.Spec.AutomountServiceAccountToken {
		return false
	}
	v := actual.Spec.Volumes[0]
	if v.Name != volumeBotHome || v.PersistentVolumeClaim == nil || *v.PersistentVolumeClaim != *expected.Spec.Volumes[0].PersistentVolumeClaim {
		return false
	}
	c := actual.Spec.Containers[0]
	return c.Name == containerName && c.Image == expected.Spec.Containers[0].Image && reflect.DeepEqual(c.Command, expected.Spec.Containers[0].Command) && len(c.Args) == 0 && len(c.Env) == 0 && len(c.EnvFrom) == 0 && reflect.DeepEqual(c.SecurityContext, expected.Spec.Containers[0].SecurityContext) && !actual.Spec.HostPID && !actual.Spec.HostIPC && !actual.Spec.HostNetwork && len(c.VolumeMounts) == 1 && reflect.DeepEqual(c.VolumeMounts[0], expected.Spec.Containers[0].VolumeMounts[0])
}

type botHomeBoundedBuffer struct {
	bytes.Buffer
	limit    int64
	exceeded bool
}

func (w *botHomeBoundedBuffer) Write(p []byte) (int, error) {
	if int64(len(p)) > w.limit-int64(w.Len()) {
		w.exceeded = true
		return 0, errors.New("home helper output limit exceeded")
	}
	return w.Buffer.Write(p)
}

// Validate both canonical paths and the opened descriptor before reading. The
// second check closes a symlink-replacement race between realpath and open.
// /proc is the helper's own procfs, not workload-controlled storage. Size and
// output are independently bounded; a racing growth cannot overflow the caller.
const botHomeReadScript = `set -eu
root=/mnt/astonish-bot-home
[ ! -L "$root/.owner" ] && [ -f "$root/.owner" ] || exit 1
exec 4< "$root/.owner"
[ "$(readlink -f /proc/$$/fd/4)" = "$root/.owner" ] || exit 1
[ "$(stat -Lc %s /proc/$$/fd/4)" -eq "$(( ${#1} + 1 ))" ] || exit 1
[ "$(head -c 128 <&4)" = "$1" ] || exit 1
[ ! -L "$root/data" ] && [ -d "$root/data" ] || exit 1
base=$(readlink -f "$root/data")
[ "$base" = "$root/data" ] || exit 1
target=$(readlink -f "$base/$2")
case "$target" in "$base"/*) ;; *) exit 1 ;; esac
[ -f "$target" ] && [ ! -L "$base/$2" ] || exit 1
exec 3< "$target"
opened=$(readlink -f /proc/$$/fd/3)
case "$opened" in "$base"/*) ;; *) exit 1 ;; esac
[ -f /proc/$$/fd/3 ] || exit 1
size=$(stat -Lc %s /proc/$$/fd/3)
[ "$size" -le "$3" ] || exit 1
head -c "$(( $3 + 1 ))" <&3
`
