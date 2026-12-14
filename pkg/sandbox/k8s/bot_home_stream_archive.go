package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/SAP/astonish/pkg/sandbox"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
)

var _ sandbox.BotHomeStreamArchiveBackend = (*K8sBackend)(nil)

// Existing admission readers reject this state. It never expires: an ambiguous
// helper create/delete requires operator reconciliation, not automatic adoption.
const botHomeArchiving botHomeFenceState = "archiving"
const archiveOperationKey = "archive-operation"

func (b *K8sBackend) archiveFence(ctx context.Context, h *sandbox.BotHomeBinding, name string, acquire bool) error {
	cms := b.client.CoreV1().ConfigMaps(b.cfg.Namespace)
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cm, err := cms.Get(ctx, botHomeFenceName(h), metav1.GetOptions{})
		if err != nil {
			return err
		} // Never create missing admission evidence.
		var stored sandbox.BotHomeBinding
		var rs map[string]botHomeReservation
		if cm.DeletionTimestamp != nil || json.Unmarshal([]byte(cm.Data["binding"]), &stored) != nil || !h.Equal(&stored) || json.Unmarshal([]byte(cm.Data["reservations"]), &rs) != nil || rs == nil || len(rs) != 0 {
			return errors.New("sandbox/k8s: archive requires valid detached admission")
		}
		if acquire {
			if botHomeFenceState(cm.Data["state"]) != botHomeActive || cm.Data[archiveOperationKey] != "" {
				return errors.New("sandbox/k8s: archive admission fenced")
			}
			cm.Data["state"], cm.Data[archiveOperationKey] = string(botHomeArchiving), name
		} else {
			if botHomeFenceState(cm.Data["state"]) != botHomeArchiving || cm.Data[archiveOperationKey] != name {
				return errors.New("sandbox/k8s: archive fence changed")
			}
			cm.Data["state"] = string(botHomeActive)
			delete(cm.Data, archiveOperationKey)
		}
		_, err = cms.Update(ctx, cm, metav1.UpdateOptions{})
		return err
	})
}

func (b *K8sBackend) ExportBotHomeArchive(ctx context.Context, h *sandbox.BotHomeBinding, out io.Writer, barrier sandbox.BotHomeArchiveBarrier) (*sandbox.BotHomeArchiveManifest, error) {
	return b.botStorage.ExportArchive(ctx, h, out, barrier)
}
func (b *K8sBackend) RestoreBotHomeArchive(ctx context.Context, h *sandbox.BotHomeBinding, m *sandbox.BotHomeArchiveManifest, in io.Reader, barrier sandbox.BotHomeArchiveBarrier) error {
	return b.botStorage.RestoreArchive(ctx, h, m, in, barrier)
}
