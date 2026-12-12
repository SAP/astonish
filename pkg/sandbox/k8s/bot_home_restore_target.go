package k8s

import (
	"context"
	"encoding/json"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func (b *K8sBackend) CreateBotHomeRestoreTarget(ctx context.Context, scope sandbox.BotHomeScope) (*sandbox.BotHomeBinding, error) {
	return b.CreateBotHomeRestoreTargetJournaled(ctx, scope, func(*sandbox.BotHomeBinding) error { return nil })
}

// CreateBotHomeRestoreTargetJournaled records the exact independently disposable
// generation before its durable admission fence is allocated. It never adopts an
// existing fence or touches source storage. Physical initialization is deferred
// to RestoreBotHomeArchive's exclusively owned attachment, not a Bot session.
func (b *K8sBackend) CreateBotHomeRestoreTargetJournaled(ctx context.Context, scope sandbox.BotHomeScope, reserve func(*sandbox.BotHomeBinding) error) (*sandbox.BotHomeBinding, error) {
	if reserve == nil {
		return nil, sandbox.ErrBotHomeUnsupported
	}
	h, err := b.botStorage.NewBinding(scope, uuid.NewString())
	if err != nil {
		return nil, err
	}
	if err = reserve(h.Clone()); err != nil {
		return nil, err
	}
	// Journal, then the target's own admission fence, then storage: a failed
	// fence create allocates nothing and cleanup never meets storage without
	// retirement history.
	if err = b.createRestoreTargetFence(ctx, h); err != nil {
		return nil, err
	}
	if err = b.botStorage.Ensure(ctx, h); err != nil {
		return nil, err
	}
	return h, nil
}

// CreateBotHomeRestoreTargetFromSourceJournaled preserves the canonical session
// identity and reserves a fresh exact generation before any service allocation.
func (b *K8sBackend) CreateBotHomeRestoreTargetFromSourceJournaled(ctx context.Context, source *sandbox.BotHomeBinding, reserve func(*sandbox.BotHomeBinding) error) (*sandbox.BotHomeBinding, error) {
	if reserve == nil {
		return nil, sandbox.ErrBotHomeUnsupported
	}
	h, err := b.botStorage.NewRestoreBinding(source)
	if err != nil {
		return nil, err
	}
	if err = reserve(h.Clone()); err != nil {
		return nil, err
	}
	// Journal, then the target's own admission fence, then storage: a failed
	// fence create allocates nothing and cleanup never meets storage without
	// retirement history.
	if err = b.createRestoreTargetFence(ctx, h); err != nil {
		return nil, err
	}
	if err = b.botStorage.Ensure(ctx, h); err != nil {
		return nil, err
	}
	return h, nil
}

// createRestoreTargetFence allocates the fresh generation's own admission
// fence. No retry/adoption on AlreadyExists or transport ambiguity: the journal
// keeps this exact reference for fenced cleanup even if the response is lost.
func (b *K8sBackend) createRestoreTargetFence(ctx context.Context, h *sandbox.BotHomeBinding) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	raw, _ := json.Marshal(h)
	_, err := b.client.CoreV1().ConfigMaps(b.cfg.Namespace).Create(ctx, &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: botHomeFenceName(h), Namespace: b.cfg.Namespace},
		Data:       map[string]string{"binding": string(raw), "state": string(botHomeActive), "reservations": "{}"},
	}, metav1.CreateOptions{})
	return err
}
