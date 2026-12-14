package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
)

var _ sandbox.BotHomeSessionCleanupBackend = (*K8sBackend)(nil)

type botHomeRetirementHistory string

const botHomeHistoryMissing botHomeRetirementHistory = "missing"

type botHomeCleanupIdentity struct {
	Pod         string                   `json:"pod"`
	UID         types.UID                `json:"uid"`
	RV          string                   `json:"rv"`
	MetadataUID types.UID                `json:"metadata_uid"`
	Token       *sandbox.ComputeRunToken `json:"token,omitempty"`
}

func (b *K8sBackend) closeBotHomeAdmission(ctx context.Context, h *sandbox.BotHomeBinding, authorize func(context.Context) error) (*corev1.ConfigMap, error) {
	var result *corev1.ConfigMap
	err := retry.OnError(retry.DefaultRetry, func(e error) bool { return apierrors.IsConflict(e) || apierrors.IsAlreadyExists(e) }, func() error {
		if err := authorize(ctx); err != nil {
			return err
		}
		cms := b.client.CoreV1().ConfigMaps(b.cfg.Namespace)
		cm, err := cms.Get(ctx, botHomeFenceName(h), metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			raw, _ := json.Marshal(h)
			result, err = cms.Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: botHomeFenceName(h)}, Data: map[string]string{"binding": string(raw), "state": string(botHomeDeleting), "reservations": "{}", "retirement_history": string(botHomeHistoryMissing)}}, metav1.CreateOptions{})
			return err
		}
		if err != nil {
			return err
		}
		if _, err := validateRetirementFence(cm, h, false); err != nil {
			return err
		}
		if botHomeFenceState(cm.Data["state"]) == botHomeActive {
			cm.Data["state"] = string(botHomeDeleting)
		}
		result, err = cms.Update(ctx, cm, metav1.UpdateOptions{})
		return err
	})
	return result, err
}
func validateRetirementFence(cm *corev1.ConfigMap, h *sandbox.BotHomeBinding, closed bool) (map[string]botHomeReservation, error) {
	var stored sandbox.BotHomeBinding
	var rs map[string]botHomeReservation
	if cm.DeletionTimestamp != nil || json.Unmarshal([]byte(cm.Data["binding"]), &stored) != nil || !stored.Equal(h) || json.Unmarshal([]byte(cm.Data["reservations"]), &rs) != nil || rs == nil {
		return nil, errors.New("sandbox/k8s: invalid retirement fence")
	}
	state := botHomeFenceState(cm.Data["state"])
	if state != botHomeActive && state != botHomeDeleting && state != botHomeDeleted {
		return nil, errors.New("sandbox/k8s: invalid retirement state")
	}
	if closed && state == botHomeActive {
		return nil, errors.New("sandbox/k8s: retirement admission still active")
	}
	if closed && cm.Data["retirement_history"] != "" {
		return nil, errors.New("sandbox/k8s: missing retirement recovery history; purge permanently blocked")
	}
	for token, r := range rs {
		if token == "" || r.Pod == "" {
			return nil, errors.New("sandbox/k8s: invalid retirement reservation")
		}
	}
	return rs, nil
}
func botHomeCleanupPathsIntersect(a, b string) bool {
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

// configuredBotHomeFileService positively binds a root mount to the configured
// Service's endpoint UID and the authenticated file-service command. Labels alone
// never exempt a workload from attachment discovery.
func (b *K8sBackend) configuredBotHomeFileService(ctx context.Context, p *corev1.Pod) bool {
	u, err := url.Parse(b.botStorage.Client.URL)
	if err != nil || p.UID == "" || p.DeletionTimestamp != nil {
		return false
	}
	host := strings.Split(u.Hostname(), ".")
	if len(host) != 1 && !(len(host) >= 3 && host[1] == b.cfg.Namespace && host[2] == "svc") {
		return false
	}
	endpoints, err := b.client.CoreV1().Endpoints(b.cfg.Namespace).Get(ctx, host[0], metav1.GetOptions{})
	if err != nil {
		return false
	}
	identified := false
	for _, subset := range endpoints.Subsets {
		for _, a := range subset.Addresses {
			if r := a.TargetRef; r != nil && r.Kind == "Pod" && r.Namespace == b.cfg.Namespace && r.Name == p.Name && r.UID == p.UID {
				identified = true
			}
		}
	}
	if !identified || len(p.Spec.Containers) != 1 || len(p.Spec.InitContainers) != 0 || len(p.Spec.EphemeralContainers) != 0 {
		return false
	}
	c := p.Spec.Containers[0]
	command := append(append([]string{}, c.Command...), c.Args...)
	expected := []string{"file-service", "--root=/files", "--listen=0.0.0.0:9394", "--storage-instance=" + b.botStorage.StorageInstanceID, "--audience=" + b.botStorage.Audience}
	if len(command) < len(expected)+1 || path.Base(command[0]) != "astonish" || !slices.Equal(command[1:len(expected)+1], expected) || len(c.VolumeDevices) != 0 {
		return false
	}
	// Optional trailing flags are limited to TLS material and a mounted key file.
	keyFile := ""
	for _, a := range command[len(expected)+1:] {
		switch {
		case strings.HasPrefix(a, "--tls-cert=") || strings.HasPrefix(a, "--tls-key="):
		case strings.HasPrefix(a, "--signing-key-file=") && keyFile == "":
			keyFile = strings.TrimPrefix(a, "--signing-key-file=")
		default:
			return false
		}
	}
	key := false
	if keyFile != "" {
		key = b.fileServiceKeyFileMatches(ctx, p, c, keyFile)
	}
	for _, e := range c.Env {
		if e.Name == "ASTONISH_FILE_SERVICE_KEY" {
			if keyFile != "" {
				return false
			}
			if e.ValueFrom == nil {
				key = e.Value == string(b.botStorage.SigningKey)
			} else if ref := e.ValueFrom.SecretKeyRef; ref != nil {
				secret, err := b.client.CoreV1().Secrets(b.cfg.Namespace).Get(ctx, ref.Name, metav1.GetOptions{})
				key = err == nil && string(secret.Data[ref.Key]) == string(b.botStorage.SigningKey)
			}
		}
	}
	aliases := map[string]bool{}
	for _, v := range p.Spec.Volumes {
		if v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == b.botStorage.Volume {
			aliases[v.Name] = true
		}
	}
	rootMounts := 0
	for _, m := range c.VolumeMounts {
		if !aliases[m.Name] {
			continue
		}
		if m.MountPath != "/files" || m.SubPath != "" || m.SubPathExpr != "" || m.ReadOnly {
			return false
		}
		rootMounts++
	}
	return len(b.botStorage.SigningKey) >= 32 && key && len(aliases) == 1 && rootMounts == 1
}

// fileServiceKeyFileMatches proves a --signing-key-file path is a read-only
// Secret volume item whose bytes equal the configured signing key.
func (b *K8sBackend) fileServiceKeyFileMatches(ctx context.Context, p *corev1.Pod, c corev1.Container, keyFile string) bool {
	for _, m := range c.VolumeMounts {
		if !m.ReadOnly || m.SubPath != "" || !strings.HasPrefix(keyFile, strings.TrimRight(m.MountPath, "/")+"/") {
			continue
		}
		item := strings.TrimPrefix(keyFile, strings.TrimRight(m.MountPath, "/")+"/")
		for _, v := range p.Spec.Volumes {
			if v.Name != m.Name || v.Secret == nil {
				continue
			}
			secretKey := item
			for _, it := range v.Secret.Items {
				if it.Path == item {
					secretKey = it.Key
				}
			}
			secret, err := b.client.CoreV1().Secrets(b.cfg.Namespace).Get(ctx, v.Secret.SecretName, metav1.GetOptions{})
			return err == nil && len(secret.Data[secretKey]) > 0 && string(secret.Data[secretKey]) == string(b.botStorage.SigningKey)
		}
	}
	return false
}

func (b *K8sBackend) discoverBotHomeCleanup(ctx context.Context, h *sandbox.BotHomeBinding) (map[string]botHomeCleanupIdentity, error) {
	public, err := b.botStorage.PublicSubpath(h)
	if err != nil {
		return nil, err
	}
	pods, err := b.client.CoreV1().Pods(b.cfg.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	cms, err := b.client.CoreV1().ConfigMaps(b.cfg.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	targets := map[string]botHomeCleanupIdentity{}
	for _, cm := range cms.Items {
		var stored sandbox.BotHomeBinding
		if json.Unmarshal([]byte(cm.Data["binding"]), &stored) != nil || !stored.Equal(h) || cm.Data["session"] == "" {
			continue
		}
		id := cm.Data["session"]
		if cm.Name != botHomeSessionName(id) || cm.Immutable == nil || !*cm.Immutable || cm.UID == "" {
			return nil, errors.New("sandbox/k8s: invalid cleanup metadata")
		}
		targets[id] = botHomeCleanupIdentity{Pod: podNameForSession(id), MetadataUID: cm.UID}
	}
	for _, pod := range pods.Items {
		aliases := map[string]bool{}
		for _, v := range pod.Spec.Volumes {
			if v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == b.botStorage.Volume {
				aliases[v.Name] = true
			}
		}
		if len(aliases) == 0 || b.configuredBotHomeFileService(ctx, &pod) {
			continue
		}
		overlap := false
		scan := func(mounts []corev1.VolumeMount, devices []corev1.VolumeDevice) error {
			for _, d := range devices {
				if aliases[d.Name] {
					return errors.New("sandbox/k8s: shared claim device blocks cleanup")
				}
			}
			for _, m := range mounts {
				if !aliases[m.Name] {
					continue
				}
				if m.SubPathExpr != "" || m.SubPath == "" || m.SubPath == "." || path.IsAbs(m.SubPath) || path.Clean(m.SubPath) != m.SubPath || strings.HasPrefix(m.SubPath, "../") {
					return errors.New("sandbox/k8s: ambiguous shared claim mount blocks cleanup")
				}
				if botHomeCleanupPathsIntersect(m.SubPath, public) {
					overlap = true
				}
			}
			return nil
		}
		for _, c := range pod.Spec.Containers {
			if err := scan(c.VolumeMounts, c.VolumeDevices); err != nil {
				return nil, err
			}
		}
		for _, c := range pod.Spec.InitContainers {
			if err := scan(c.VolumeMounts, c.VolumeDevices); err != nil {
				return nil, err
			}
		}
		for _, c := range pod.Spec.EphemeralContainers {
			if err := scan(c.VolumeMounts, c.VolumeDevices); err != nil {
				return nil, err
			}
		}
		if !overlap {
			continue
		}
		id := ""
		for candidate, x := range targets {
			if x.Pod == pod.Name {
				id = candidate
				break
			}
		}
		if id == "" || pod.UID == "" || pod.ResourceVersion == "" {
			return nil, errors.New("sandbox/k8s: unattributed home attachment")
		}
		if err := b.validatePodBotHome(&pod, h); err != nil {
			return nil, err
		}
		x := targets[id]
		x.UID = pod.UID
		x.RV = pod.ResourceVersion
		if raw := pod.Annotations[annotationComputeRun]; raw != "" {
			var token sandbox.ComputeRunToken
			if json.Unmarshal([]byte(raw), &token) != nil || token.Validate() != nil {
				return nil, sandbox.ErrComputeScopeToken
			}
			owner := token.Owner
			storage, err := b.botStorage.Binding(h)
			if err != nil {
				return nil, err
			}
			expectedScope, ownerID := storage.ResourceScope, storage.OwnerID
			cleanupScope, supplied, err := sandbox.BotHomeCleanupScopeFromContext(ctx, h)
			if err != nil {
				return nil, err
			}
			if supplied {
				expectedScope, ownerID = store.FileResourceUser, h.Scope.UserID
				if cleanupScope == store.BotScopeTeam {
					expectedScope, ownerID = store.FileResourceTeam, h.Scope.TeamID
				}
			}
			if owner.Kind != sandbox.ComputeOwnerBot || owner.OrgID != func() string {
				if h.Scope.OrgID == "" {
					return "local"
				}
				return h.Scope.OrgID
			}() || owner.Scope != expectedScope || owner.OwnerID != ownerID || owner.ResourceID != h.Scope.BotID {
				return nil, sandbox.ErrComputeScopeToken
			}
			x.Token = &token
		}
		targets[id] = x
	}
	for id, x := range targets {
		rec, err := b.sessions.GetSession(id)
		if err != nil {
			return nil, err
		}
		// Exact immutable metadata without a registry row and without any
		// attributed attachment is a create that was denied (or crashed) before
		// registration under the now-closed admission. It owns no compute and is
		// retired by exact metadata UID; checkBotHomeCleanupIdentity re-proves pod
		// absence. A present attachment always requires its exact registry owner.
		if rec == nil && x.UID == "" {
			continue
		}
		if rec == nil || rec.Backend != "k8s" || rec.CreatedBy != h.Scope.UserID || rec.PodName != x.Pod {
			return nil, errors.New("sandbox/k8s: cleanup registry ownership mismatch")
		}
	}
	return targets, nil
}
func (b *K8sBackend) checkBotHomeCleanupIdentity(ctx context.Context, h *sandbox.BotHomeBinding, id string, x botHomeCleanupIdentity) error {
	if x.Pod != podNameForSession(id) || x.MetadataUID == "" {
		return errors.New("sandbox/k8s: invalid frozen cleanup identity")
	}
	if rec, err := b.sessions.GetSession(id); err != nil {
		return err
	} else if rec != nil && (rec.Backend != "k8s" || rec.CreatedBy != h.Scope.UserID || rec.PodName != x.Pod) {
		return errors.New("sandbox/k8s: cleanup registry ownership changed")
	}
	cm, err := b.client.CoreV1().ConfigMaps(b.cfg.Namespace).Get(ctx, botHomeSessionName(id), metav1.GetOptions{})
	if err != nil {
		if !apierrors.IsNotFound(err) {
			return err
		}
		if _, e := b.client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, x.Pod, metav1.GetOptions{}); !apierrors.IsNotFound(e) {
			return errors.New("sandbox/k8s: missing metadata for present attachment")
		}
	} else {
		var stored sandbox.BotHomeBinding
		if cm.UID != x.MetadataUID || cm.Immutable == nil || !*cm.Immutable || cm.Data["session"] != id || json.Unmarshal([]byte(cm.Data["binding"]), &stored) != nil || !stored.Equal(h) {
			return errors.New("sandbox/k8s: cleanup metadata changed")
		}
	}
	if local := b.computeRun(id); local != nil {
		if x.Token == nil || local.token != *x.Token || local.uid != x.UID {
			return sandbox.ErrComputeScopeToken
		}
	}
	p, err := b.client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, x.Pod, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	raw := ""
	if x.Token != nil {
		raw = computeTokenJSON(*x.Token)
	}
	if x.UID == "" || p.UID != x.UID || p.Annotations[annotationComputeRun] != raw {
		return sandbox.ErrComputeScopeToken
	}
	return b.validatePodBotHome(p, h)
}
func (b *K8sBackend) retireBotHomeSessionLocked(ctx context.Context, h *sandbox.BotHomeBinding, id string, x botHomeCleanupIdentity, authorize func(context.Context) error) error {
	if err := authorize(ctx); err != nil {
		return err
	}
	if err := b.checkBotHomeCleanupIdentity(ctx, h, id, x); err != nil {
		return err
	}
	if rec, err := b.sessions.GetSession(id); err != nil {
		return err
	} else if rec != nil && (rec.Backend != "k8s" || rec.CreatedBy != h.Scope.UserID || rec.PodName != x.Pod) {
		return errors.New("sandbox/k8s: cleanup registry ownership changed")
	}
	local := b.computeRun(id)
	if local != nil {
		if err := local.scope.Seal(*x.Token); err != nil {
			return err
		}
	}
	pods := b.client.CoreV1().Pods(b.cfg.Namespace)
	p, err := pods.Get(ctx, x.Pod, metav1.GetOptions{})
	if err == nil {
		raw := ""
		if x.Token != nil {
			raw = computeTokenJSON(*x.Token)
		}
		if x.UID == "" || p.UID != x.UID || p.ResourceVersion == "" || p.Annotations[annotationComputeRun] != raw {
			return sandbox.ErrComputeScopeToken
		}
		if err := b.validatePodBotHome(p, h); err != nil {
			return err
		}
		rv := p.ResourceVersion
		err = pods.Delete(ctx, x.Pod, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &x.UID, ResourceVersion: &rv}})
	}
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	if local != nil {
		if err := local.scope.CancelAndJoin(ctx, *x.Token); err != nil {
			return err
		}
	}
	for {
		p, err = pods.Get(ctx, x.Pod, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			break
		}
		if err != nil {
			return err
		}
		if p.UID != x.UID || p.Annotations[annotationComputeRun] != func() string {
			if x.Token == nil {
				return ""
			}
			return computeTokenJSON(*x.Token)
		}() {
			return sandbox.ErrComputeScopeToken
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
	if local != nil {
		local.removed = true
	}
	return b.finishBotHomeSessionRetirement(ctx, h, id, x)
}
func (b *K8sBackend) finishBotHomeSessionRetirement(ctx context.Context, h *sandbox.BotHomeBinding, id string, x botHomeCleanupIdentity) error {
	if err := b.releaseBotHomePodMode(ctx, h, x.Pod, true); err != nil {
		return err
	}
	cms := b.client.CoreV1().ConfigMaps(b.cfg.Namespace)
	cm, err := cms.Get(ctx, botHomeSessionName(id), metav1.GetOptions{})
	if err == nil {
		if cm.UID != x.MetadataUID {
			return errors.New("sandbox/k8s: metadata replacement")
		}
		rv := cm.ResourceVersion
		err = cms.Delete(ctx, cm.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &x.MetadataUID, ResourceVersion: &rv}})
	}
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	if err := b.sessions.Remove(id); err != nil {
		return err
	}
	return b.mutateCleanup(ctx, h, func(entries map[string]botHomeCleanupIdentity) error { delete(entries, id); return nil })
}
func (b *K8sBackend) mutateCleanup(ctx context.Context, h *sandbox.BotHomeBinding, change func(map[string]botHomeCleanupIdentity) error) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cms := b.client.CoreV1().ConfigMaps(b.cfg.Namespace)
		cm, err := cms.Get(ctx, botHomeFenceName(h), metav1.GetOptions{})
		if err != nil {
			return err
		}
		rs, err := validateRetirementFence(cm, h, true)
		if err != nil {
			return err
		}
		for _, r := range rs {
			if r.Pending {
				return errors.New("sandbox/k8s: pending creator")
			}
		}
		entries := map[string]botHomeCleanupIdentity{}
		if raw := cm.Data["cleanup"]; raw != "" {
			if json.Unmarshal([]byte(raw), &entries) != nil || entries == nil {
				return errors.New("sandbox/k8s: invalid cleanup evidence")
			}
		}
		if err := change(entries); err != nil {
			return err
		}
		raw, _ := json.Marshal(entries)
		cm.Data["cleanup"] = string(raw)
		_, err = cms.Update(ctx, cm, metav1.UpdateOptions{})
		return err
	})
}
func (b *K8sBackend) ReconcileBotHomeSessions(ctx context.Context, h *sandbox.BotHomeBinding, authorize func(context.Context) error) error {
	if h == nil || b.client == nil || b.sessions == nil || authorize == nil {
		return errors.New("sandbox/k8s: cleanup dependencies missing")
	}
	exact := *h
	h = &exact
	if err := b.validateBotHome(h); err != nil {
		return err
	}
	cm, err := b.closeBotHomeAdmission(ctx, h, authorize)
	if err != nil {
		return err
	}
	rs, err := validateRetirementFence(cm, h, true)
	if err != nil {
		return err
	}
	for _, r := range rs {
		if r.Pending {
			return errors.New("sandbox/k8s: unresolved home creator")
		}
	}
	targets, err := b.discoverBotHomeCleanup(ctx, h)
	if err != nil {
		return err
	}
	saved := map[string]botHomeCleanupIdentity{}
	if raw := cm.Data["cleanup"]; raw != "" {
		if json.Unmarshal([]byte(raw), &saved) != nil || saved == nil {
			return errors.New("sandbox/k8s: invalid saved cleanup")
		}
	}
	for id, x := range saved {
		targets[id] = x
	}
	ids := make([]string, 0, len(targets))
	for id := range targets {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	unlocks := []func(){}
	defer func() {
		for i := len(unlocks) - 1; i >= 0; i-- {
			unlocks[i]()
		}
	}()
	for _, id := range ids {
		unlock, err := b.lockExecutor(ctx, id)
		if err != nil {
			return err
		}
		unlocks = append(unlocks, unlock)
	}
	for _, id := range ids {
		if err := b.checkBotHomeCleanupIdentity(ctx, h, id, targets[id]); err != nil {
			return err
		}
	}
	if err := b.mutateCleanup(ctx, h, func(entries map[string]botHomeCleanupIdentity) error {
		for id, x := range targets {
			if prior, ok := entries[id]; ok {
				a, _ := json.Marshal(prior)
				z, _ := json.Marshal(x)
				if string(a) != string(z) {
					return fmt.Errorf("sandbox/k8s: frozen cleanup changed")
				}
			}
			entries[id] = x
		}
		return nil
	}); err != nil {
		return err
	}
	for _, id := range ids {
		if err := b.retireBotHomeSessionLocked(ctx, h, id, targets[id], authorize); err != nil {
			return err
		}
	}
	// Completed attempts may outlive their metadata, but closure plus a positive
	// NotFound is sufficient to retire their attachment accounting. Pending
	// attempts were rejected above and are never inferred completed from absence.
	for _, r := range rs {
		if err := b.releaseBotHomePodMode(ctx, h, r.Pod, true); err != nil {
			return err
		}
	}
	if err := b.guardBotHomePurge(ctx, h); err != nil {
		return err
	}
	return authorize(ctx)
}
func (b *K8sBackend) guardBotHomePurge(ctx context.Context, h *sandbox.BotHomeBinding) error {
	if h == nil || b.client == nil {
		return errors.New("sandbox/k8s: purge dependencies missing")
	}
	if err := b.validateBotHome(h); err != nil {
		return err
	}
	cm, err := b.client.CoreV1().ConfigMaps(b.cfg.Namespace).Get(ctx, botHomeFenceName(h), metav1.GetOptions{})
	if err != nil {
		return err
	}
	rs, err := validateRetirementFence(cm, h, true)
	if err != nil {
		return err
	}
	if len(rs) != 0 {
		return errors.New("sandbox/k8s: home reservations remain")
	}
	entries := map[string]botHomeCleanupIdentity{}
	if raw := cm.Data["cleanup"]; raw != "" {
		if json.Unmarshal([]byte(raw), &entries) != nil || entries == nil {
			return errors.New("sandbox/k8s: invalid cleanup")
		}
	}
	if len(entries) != 0 {
		return errors.New("sandbox/k8s: cleanup unfinished")
	}
	targets, err := b.discoverBotHomeCleanup(ctx, h)
	if err != nil {
		return err
	}
	if len(targets) != 0 {
		return errors.New("sandbox/k8s: home attachment remains")
	}
	return ctx.Err()
}
