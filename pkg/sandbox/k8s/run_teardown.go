package k8s

import (
	"context"
	"fmt"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"k8s.io/apimachinery/pkg/types"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func (b *K8sBackend) validateExecutorIdentity(i store.BotExecutorIdentity) error {
	if _, err := sandbox.BotExecutorHome(i.Reservation); err != nil {
		return err
	}
	if b.client == nil || b.executorDeployment() == "" || i.Backend != string(sandbox.BackendKindK8s) || i.DeploymentLocator != b.executorDeployment() || i.Namespace != b.cfg.Namespace || i.ResourceName != podNameForSession(i.Reservation.CanonicalSessionID) || i.ResourceID == "" {
		return store.ErrBotConflict
	}
	return nil
}

func (b *K8sBackend) VerifyBotRunExecutor(ctx context.Context, i store.BotExecutorIdentity) error {
	if err := b.validateExecutorIdentity(i); err != nil {
		return err
	}
	for {
		pod, err := b.client.CoreV1().Pods(i.Namespace).Get(ctx, i.ResourceName, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if string(pod.UID) != i.ResourceID {
			// An API name replacement alone does not attest old node-writer death.
			return fmt.Errorf("sandbox/k8s: executor replaced; old writer requires reconciliation")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (b *K8sBackend) RevokeBotRunExecutor(ctx context.Context, i store.BotExecutorIdentity) error {
	if err := b.validateExecutorIdentity(i); err != nil {
		return err
	}
	unlock, err := b.lockExecutor(ctx, i.Reservation.CanonicalSessionID)
	if err != nil {
		return err
	}
	defer unlock()
	uid := types.UID(i.ResourceID)
	err = b.client.CoreV1().Pods(i.Namespace).Delete(ctx, i.ResourceName, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}})
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return b.VerifyBotRunExecutor(ctx, i)
}

// VerifySessionDestroyed observes the physical pod, not the drained registry.
// A terminating pod still owns compute and is not a destruction receipt.
func (b *K8sBackend) VerifySessionDestroyed(ctx context.Context, sessionID string) error {
	if b.client == nil || sessionID == "" {
		return fmt.Errorf("sandbox/k8s: physical verification unavailable")
	}
	for {
		_, err := b.client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, podNameForSession(sessionID), metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}
