package k8s

import (
	"bufio"
	"bytes"
	"context"
	"net/http"
	"reflect"
	"sync/atomic"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/SAP/astonish/pkg/sandbox"
)

// Compute phase, including terminal phase, is not durable proof of a detached
// writer. Caller-owned archive admission must exclude every unproven writer;
// the shared service must never inspect, delete, or provision its compute.
func TestK8sArchiveTerminalAttachmentStillExcluded(t *testing.T) {
	for _, phase := range []corev1.PodPhase{corev1.PodPending, corev1.PodRunning, corev1.PodSucceeded, corev1.PodFailed, corev1.PodUnknown} {
		t.Run(string(phase), func(t *testing.T) {
			var dispatch atomic.Int32
			var h *sandbox.BotHomeBinding
			var expected sandbox.BotHomeArchiveManifest
			b, binding := sharedHomeFilesBackendForDomain(t, sandbox.FileServiceArchive, func(w http.ResponseWriter, _ *http.Request, reader *bufio.Reader, g sandbox.FileServiceGrant) {
				dispatch.Add(1)
				expected = signedK8sArchivePayload(t, w, reader, g, h)
				sharedHomeTerminal(w, g, sandbox.FileServiceDurable)
			})
			h = binding
			detached := false
			admissions := 0
			barrier := func(c context.Context, admitted *sandbox.BotHomeBinding, op func(context.Context) error) error {
				admissions++
				if !detached || !reflect.DeepEqual(admitted, h) {
					return sandbox.ErrFileServiceDenied
				}
				return op(c)
			}
			var out bytes.Buffer
			manifest, err := b.ExportBotHomeArchive(t.Context(), h, &out, barrier)
			if err == nil || manifest != nil || out.Len() != 0 || dispatch.Load() != 0 || admissions != 1 {
				t.Fatalf("unproven %s writer admitted: manifest=%v bytes=%d dispatch=%d admissions=%d err=%v", phase, manifest, out.Len(), dispatch.Load(), admissions, err)
			}
			// Only explicit durable detached/authorized evidence changes admission,
			// not a Pod phase transition or a fabricated Kubernetes reservation.
			detached = true
			manifest, err = b.ExportBotHomeArchive(t.Context(), h, &out, barrier)
			if err != nil || out.String() != "abc" || !reflect.DeepEqual(manifest, &expected) || dispatch.Load() != 1 || admissions != 2 {
				t.Fatalf("detached authorized control: manifest=%v bytes=%q dispatch=%d admissions=%d err=%v", manifest, out.String(), dispatch.Load(), admissions, err)
			}
		})
	}
}
