package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"strings"
	"sync"
)

const mountBotHomeScope = "/mnt/astonish-bot-scope"

var executorLifecycleLocks sync.Map

func (b *K8sBackend) executorDeployment() string {
	if b.restConfig == nil {
		return ""
	}
	return b.restConfig.Host
}
func (b *K8sBackend) lockExecutor(ctx context.Context, id string) (func(), error) {
	key := b.executorDeployment() + "|" + b.cfg.Namespace + "|" + id
	candidate := make(chan struct{}, 1)
	candidate <- struct{}{}
	value, _ := executorLifecycleLocks.LoadOrStore(key, candidate)
	token := value.(chan struct{})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-token:
		return func() { token <- struct{}{} }, nil
	}
}
func (b *K8sBackend) prepareBotExecutorSpec(ctx context.Context, r store.BotExecutorReservation, h *sandbox.BotHomeBinding) (sandbox.SessionSpec, string, error) {
	name := podNameForSession(r.CanonicalSessionID)
	_, err := b.client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, name, metav1.GetOptions{})
	if err == nil {
		return sandbox.SessionSpec{}, "", store.ErrBotConflict
	}
	if !apierrors.IsNotFound(err) {
		return sandbox.SessionSpec{}, "", err
	}
	spec, present := sandbox.BotExecutorSessionSpec(ctx)
	if !present {
		return sandbox.SessionSpec{}, "", fmt.Errorf("sandbox/k8s: admitted Bot executor launch recipe required")
	}
	spec.SessionID, spec.BotHome, spec.Type = r.CanonicalSessionID, h, sandbox.SessionTypeChat
	spec.OrgSlug, spec.TeamSlug, spec.UserID = h.Scope.OrgID, h.Scope.TeamID, h.Scope.UserID
	if spec.TemplateID == "" {
		spec.TemplateID = sandbox.BaseTemplateID
	}
	if len(spec.LayerChain) == 0 {
		spec.LayerChain = []string{spec.TemplateID}
	}
	pod, err := b.buildPodManifest(spec)
	if err != nil {
		return sandbox.SessionSpec{}, "", err
	}
	reserved := make(map[string]bool, len(pod.Spec.Containers[0].Env))
	for _, env := range pod.Spec.Containers[0].Env {
		reserved[env.Name] = true
	}
	for key := range spec.Env {
		if reserved[key] {
			return sandbox.SessionSpec{}, "", fmt.Errorf("reserved Bot executor environment key %q", key)
		}
	}
	if rec, err := b.sessions.GetSession(r.CanonicalSessionID); err != nil {
		return sandbox.SessionSpec{}, "", err
	} else if rec != nil {
		home, err := b.sessionBotHome(ctx, r.CanonicalSessionID, nil, true)
		if err != nil {
			return sandbox.SessionSpec{}, "", err
		}
		if !h.Equal(home) || rec.SessionID != spec.SessionID || rec.CreatedBy != spec.UserID || (rec.PodName != "" && rec.PodName != name) || rec.TemplateID != spec.TemplateID || len(layerChainFromSessionRecord(rec)) == 0 || strings.Join(layerChainFromSessionRecord(rec), ",") != strings.Join(spec.LayerChain, ",") {
			return sandbox.SessionSpec{}, "", fmt.Errorf("sandbox/k8s: incompatible admitted Bot executor template; retained overlay unchanged")
		}
	}
	labels := make(map[string]string, len(spec.Labels)+3)
	for k, v := range spec.Labels {
		labels[k] = v
	}
	for k, v := range sandbox.BotExecutorLabels(r) {
		labels[k] = v
	}
	spec.Labels = labels
	return spec, name, nil
}

func (b *K8sBackend) PrepareBotRunExecutor(ctx context.Context, r store.BotExecutorReservation, commit sandbox.BotExecutorCommit) (*store.BotExecutorIdentity, error) {
	h, err := sandbox.BotExecutorHome(r)
	if err != nil || h.Backend != sandbox.BackendKindK8s || commit == nil {
		return nil, store.ErrBotInvalid
	}
	if b.client == nil || b.sessions == nil || b.executorDeployment() == "" {
		return nil, store.ErrBotUnsupported
	}
	unlock, err := b.lockExecutor(ctx, r.CanonicalSessionID)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if _, _, err := b.prepareBotExecutorSpec(ctx, r, h); err != nil {
		return nil, err
	}
	return commit(func() (*store.BotExecutorIdentity, error) {
		spec, name, err := b.prepareBotExecutorSpec(ctx, r, h)
		if err != nil {
			return nil, err
		}
		if _, err := b.createBotRunExecutorSession(ctx, spec); err != nil {
			return nil, err
		}
		pod, err := b.client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		if pod.UID == "" {
			return nil, store.ErrBotConflict
		}
		for k, v := range sandbox.BotExecutorLabels(r) {
			if pod.Labels[k] != v {
				return nil, store.ErrBotConflict
			}
		}
		return &store.BotExecutorIdentity{Reservation: r, Backend: string(sandbox.BackendKindK8s), DeploymentLocator: b.executorDeployment(), Namespace: b.cfg.Namespace, ResourceName: name, ResourceID: string(pod.UID)}, nil
	})
}
func (b *K8sBackend) WaitBotRunExecutorReady(ctx context.Context, i store.BotExecutorIdentity) error {
	if err := b.validateExecutorIdentity(i); err != nil {
		return err
	}
	unlock, err := b.lockExecutor(ctx, i.Reservation.CanonicalSessionID)
	if err != nil {
		return err
	}
	defer unlock()
	pod, err := b.client.CoreV1().Pods(i.Namespace).Get(ctx, i.ResourceName, metav1.GetOptions{})
	if err != nil {
		return err
	}
	if string(pod.UID) != i.ResourceID {
		return store.ErrBotConflict
	}
	return b.WaitForSessionReady(ctx, i.Reservation.CanonicalSessionID)
}

var _ sandbox.BotRunExecutorBackend = (*K8sBackend)(nil)

// BindBotHomeSession is a trusted in-memory composition boundary, never SQL IO.
func (b *K8sBackend) BindBotHomeSession(h *sandbox.BotHomeBinding, id string) error {
	if h == nil || id == "" {
		return errors.New("sandbox/k8s: Home and canonical session required")
	}
	if err := b.validateBotHome(h); err != nil {
		return err
	}
	if old, loaded := b.botFileSessions.LoadOrStore(*h, id); loaded && old.(string) != id {
		return errors.New("sandbox/k8s: Bot file session binding is immutable")
	}
	return nil
}
func (b *K8sBackend) PrepareBotHomeSession(ctx context.Context, h *sandbox.BotHomeBinding, id string) error {
	if err := b.BindBotHomeSession(h, id); err != nil {
		return err
	}
	home, err := b.sessionBotHome(ctx, id, nil, true)
	if err != nil {
		return err
	}
	if !h.Equal(home) {
		return errors.New("sandbox/k8s: canonical session Home mismatch")
	}
	if err = b.StartSession(ctx, id); err != nil {
		return err
	}
	return b.WaitForSessionReady(ctx, id)
}

type botHomeFileTarget struct {
	name string
	uid  types.UID
}

// Only positively absent canonical compute admits a retained helper. Inspection,
// ownership and readiness failures never authorize fallback or workload startup.
func (b *K8sBackend) resolveBotHomeFileTarget(ctx context.Context, h *sandbox.BotHomeBinding) (*botHomeFileTarget, error) {
	value, ok := b.botFileSessions.Load(*h)
	if !ok {
		return nil, nil
	}
	id := value.(string)
	name := podNameForSession(id)
	pod, err := b.client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	home, err := b.sessionBotHome(ctx, id, nil, true)
	if err != nil {
		return nil, err
	}
	if !h.Equal(home) {
		return nil, errors.New("sandbox/k8s: canonical session Home mismatch")
	}
	if err = b.validatePodBotHome(pod, h); err != nil {
		return nil, err
	}
	if len(pod.Spec.Containers) != 1 {
		return nil, errors.New("sandbox/k8s: invalid Home containers")
	}
	for _, m := range pod.Spec.Containers[0].VolumeMounts {
		if m.MountPath == mountBotHomeScope && m.Name != volumeBotHome || strings.HasPrefix(m.MountPath, mountBotHomeScope+"/") {
			return nil, errors.New("sandbox/k8s: shadowed Home scope mount")
		}
	}
	uidEnv := 0
	for _, env := range pod.Spec.Containers[0].Env {
		if env.Name == "ASTONISH_POD_UID" {
			uidEnv++
			if env.Value != "" || env.ValueFrom == nil || env.ValueFrom.FieldRef == nil || env.ValueFrom.FieldRef.FieldPath != "metadata.uid" || env.ValueFrom.FieldRef.APIVersion != "v1" || env.ValueFrom.ResourceFieldRef != nil || env.ValueFrom.ConfigMapKeyRef != nil || env.ValueFrom.SecretKeyRef != nil {
				return nil, errors.New("sandbox/k8s: invalid pod UID projection")
			}
		}
	}
	if uidEnv != 1 {
		return nil, errors.New("sandbox/k8s: missing pod UID projection")
	}
	if pod.UID == "" || pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodRunning || len(pod.Status.ContainerStatuses) != 1 || pod.Status.ContainerStatuses[0].Name != containerName || !pod.Status.ContainerStatuses[0].Ready || pod.Status.ContainerStatuses[0].State.Running == nil {
		return nil, errors.New("sandbox/k8s: canonical Home pod is not ready")
	}
	cm, err := b.client.CoreV1().ConfigMaps(b.cfg.Namespace).Get(ctx, botHomeFenceName(h), metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	var stored sandbox.BotHomeBinding
	var reservations map[string]botHomeReservation
	if cm.DeletionTimestamp != nil || botHomeFenceState(cm.Data["state"]) != botHomeActive || json.Unmarshal([]byte(cm.Data["binding"]), &stored) != nil || !h.Equal(&stored) || json.Unmarshal([]byte(cm.Data["reservations"]), &reservations) != nil {
		return nil, errors.New("sandbox/k8s: invalid Home attachment fence")
	}
	for _, r := range reservations {
		if r.Pod == name && !r.Pending {
			return &botHomeFileTarget{name: name, uid: pod.UID}, nil
		}
	}
	return nil, errors.New("sandbox/k8s: canonical Home attachment missing")
}
