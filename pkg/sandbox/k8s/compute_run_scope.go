package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
)

const annotationComputeRun = "astonish.io/compute-run-token"
const envSupervisorIncarnation = "ASTONISH_RUN_SUPERVISOR_INCARNATION"

type computeRunLaunchKey struct{}
type computeRunDispatchKey struct{}
type computeRunTokenKey struct{}

// BindComputeRunContext pins dispatch to a lease epoch. The optional backend
// seam lets the daemon bind contexts without importing a concrete backend.
func (b *K8sBackend) BindComputeRunContext(ctx context.Context, token sandbox.ComputeRunToken) context.Context {
	return context.WithValue(ctx, computeRunTokenKey{}, token)
}

type k8sComputeRun struct {
	token   sandbox.ComputeRunToken
	podName string
	uid     types.UID
	boot    uuid.UUID
	scope   sandbox.ComputeRunScope
	receipt *sandbox.RunSupervisorRevocationReceipt
	clean   bool
	removed bool
	// Only caller-supplied environment can carry unrevocable authority; the
	// deterministic workload baseline is composed separately.
	unrevocableEnv atomic.Bool
}
type computeRunKey struct {
	backend *K8sBackend
	session string
}

// Keep sealed tombstones after deletion: ordinary Exec must not become a legacy
// bypass merely because the managed pod is absent or a controller restarted.
var computeRuns sync.Map

func (b *K8sBackend) computeRun(id string) *k8sComputeRun {
	v, _ := computeRuns.Load(computeRunKey{b, id})
	if v == nil {
		return nil
	}
	return v.(*k8sComputeRun)
}

// AcquireComputeRun is optional; the mandatory Backend and OpenShell contracts
// remain unchanged. A trusted outer supervisor needs a writable, pod-local cgroup
// v2 hierarchy and identity user namespace. RuntimeClass is optional placement,
// never containment proof; the entrypoint and supervisor must prove enforcement.
// Existing legacy compute is never adopted.
func (b *K8sBackend) AcquireComputeRun(ctx context.Context, id string, spec sandbox.SessionSpec, token sandbox.ComputeRunToken, previous *sandbox.ComputeRunToken) (resultErr error) {
	if err := token.Validate(); err != nil {
		return err
	}
	if id == "" || spec.SessionID != id || b.client == nil {
		return errors.New("sandbox/k8s: invalid managed compute session")
	}
	if b.cfg.HostUsers != nil && !*b.cfg.HostUsers {
		return fmt.Errorf("%w: managed Kubernetes outer supervisor requires identity user namespace", sandbox.ErrComputeContainmentUnsupported)
	}
	if b.cfg.RuntimeClassName != "" && len(validation.IsDNS1123Subdomain(b.cfg.RuntimeClassName)) != 0 {
		return fmt.Errorf("%w: managed Kubernetes RuntimeClass must be a DNS subdomain", sandbox.ErrComputeContainmentUnsupported)
	}
	// Session creation currently persists spec.Env in the PID 1 environment.
	// No key-name heuristic can distinguish configuration from durable credentials.
	// Reject all such values until launch composition supplies ephemeral run grants.
	if len(spec.Env) != 0 {
		return fmt.Errorf("%w: managed Kubernetes session environment persists authority in PID 1; ephemeral grant composition required", sandbox.ErrComputeContainmentUnsupported)
	}
	unlock, err := b.lockExecutor(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	home, err := b.sessionBotHome(ctx, id, spec.BotHome, true)
	if err != nil {
		return err
	}
	reservation, err := b.reserveBotHome(ctx, home, podNameForSession(id))
	if err != nil {
		return err
	}
	old := b.computeRun(id)
	if previous != nil {
		if old != nil && old.token == *previous {
			if err := b.verifyComputeRunRevoked(ctx, old); err != nil {
				return err
			}
		}
		if old == nil || old.token != *previous || !old.clean || token.Owner != old.token.Owner || token.Recipe != old.token.Recipe || token.Incarnation != old.token.Incarnation || token.Epoch <= old.token.Epoch {
			return sandbox.ErrComputeScopeToken
		}
		if !old.removed {
			if _, err := b.exactComputePod(ctx, old); err != nil {
				return err
			}
		}
	} else {
		// Only an exactly removed tombstone for the same owner admits a fresh
		// incarnation; physical absence is still re-observed below.
		if old != nil && (!old.removed || old.token.Owner != token.Owner || old.token.Incarnation == token.Incarnation) {
			return sandbox.ErrComputeScopeToken
		}
		_, err := b.client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, podNameForSession(id), metav1.GetOptions{})
		if !apierrors.IsNotFound(err) {
			if err != nil {
				return err
			}
			return errors.New("sandbox/k8s: cannot adopt existing legacy or unreconciled pod")
		}
	}
	scope, err := sandbox.NewComputeRunScope(context.Background(), token)
	if err != nil {
		return err
	}
	run := &k8sComputeRun{token: token, scope: scope, podName: podNameForSession(id)}
	if old != nil && !old.removed {
		run.uid, run.boot = old.uid, old.boot
	}
	computeRuns.Store(computeRunKey{b, id}, run) // fence dispatch before any API submission
	defer func() {
		if resultErr != nil {
			_ = scope.Seal(token)
		}
	}()
	if old == nil || old.removed {
		if _, err := b.CreateSession(context.WithValue(ctx, computeRunLaunchKey{}, token), spec); err != nil {
			_ = scope.Seal(token)
			return err
		}
		pod, err := b.client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, run.podName, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if pod.UID == "" || pod.Annotations[annotationComputeRun] != computeTokenJSON(token) {
			return sandbox.ErrComputeScopeToken
		}
		run.uid = pod.UID
		if err := b.WaitForSessionReady(ctx, id); err != nil {
			return err
		}
		res, err := b.execInPod(context.WithValue(ctx, computeRunDispatchKey{}, true), run.podName, sandbox.ExecSpec{Command: []string{"/bin/cat", "/run/astonish-supervisor/ready.json"}})
		if err != nil {
			return err
		}
		var hello sandbox.RunSupervisorFrame
		if res.ExitCode != 0 || json.Unmarshal(res.Stdout, &hello) != nil || hello.BootID == uuid.Nil {
			return errors.New("sandbox/k8s: protected supervisor readiness unavailable")
		}
		run.boot = hello.BootID
	} else {
		pod, err := b.exactComputePod(ctx, old)
		if err != nil {
			return err
		}
		pod.Annotations[annotationComputeRun] = computeTokenJSON(token)
		if _, err := b.client.CoreV1().Pods(b.cfg.Namespace).Update(ctx, pod, metav1.UpdateOptions{}); err != nil {
			return err
		}
	}
	if _, err := b.exactComputePod(ctx, run); err != nil {
		return err
	}
	if err := b.supervisorControl(ctx, run, sandbox.RunSupervisorOpen); err != nil {
		return err
	}
	return b.settleBotHomeMode(ctx, home, reservation, true)
}

func computeTokenJSON(t sandbox.ComputeRunToken) string { v, _ := json.Marshal(t); return string(v) }
func (b *K8sBackend) exactComputePod(ctx context.Context, r *k8sComputeRun) (*corev1.Pod, error) {
	if r.uid == "" {
		return nil, errors.New("sandbox/k8s: physical pod UID unresolved; reconciliation required")
	}
	p, err := b.client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, r.podName, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	if p.UID != r.uid || p.Annotations[annotationComputeRun] != computeTokenJSON(r.token) {
		return nil, sandbox.ErrComputeScopeToken
	}
	if err := validateManagedOuterNamespaces(p); err != nil {
		return nil, err
	}
	return p, nil
}

func validateManagedOuterNamespaces(p *corev1.Pod) error {
	if p.Spec.HostPID || p.Spec.HostIPC || p.Spec.HostNetwork || (p.Spec.ShareProcessNamespace != nil && *p.Spec.ShareProcessNamespace) || (p.Spec.HostUsers != nil && !*p.Spec.HostUsers) {
		return fmt.Errorf("%w: managed Kubernetes outer host/shared or remapped namespaces are forbidden", sandbox.ErrComputeContainmentUnsupported)
	}
	return nil
}
func supervisorCommand(r *k8sComputeRun, op string, argv []string, dir string, env map[string]string) []string {
	c := []string{"/usr/local/bin/astonish-host", "run-supervisor", op, "--boot-id=" + r.boot.String(), "--token-json=" + computeTokenJSON(r.token)}
	if op == sandbox.RunSupervisorLaunch {
		if dir == "" {
			dir = "/"
		}
		c = append(c, "--workdir="+dir)
		// Never inherit outer environment. Only this non-secret baseline is
		// trusted; every caller override keeps destructive release semantics.
		if len(env) > 0 {
			r.unrevocableEnv.Store(true)
		}
		baseline := map[string]string{
			"PATH": "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
			"HOME": "/root",
		}
		for k, v := range env {
			baseline[k] = v
		}
		env = baseline
		keys := make([]string, 0, len(env))
		for k := range env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			c = append(c, "--env="+k+"="+env[k])
		}
		c = append(c, "--")
		c = append(c, argv...)
	}
	return c
}
func (b *K8sBackend) supervisorControl(ctx context.Context, r *k8sComputeRun, op string) error {
	res, err := b.execInPod(context.WithValue(ctx, computeRunDispatchKey{}, true), r.podName, sandbox.ExecSpec{Command: supervisorCommand(r, op, nil, "", nil)})
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("sandbox/k8s: supervisor %s rejected: %s", op, res.Stderr)
	}
	return nil
}

// TerminateComputeRun joins host transports and verifies the exact supervisor's
// narrow local receipt. VerifyComputeRunRevoked separately gates warm reuse.
func (b *K8sBackend) TerminateComputeRun(ctx context.Context, id string, token sandbox.ComputeRunToken) error {
	unlock, err := b.lockExecutor(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	r := b.computeRun(id)
	if r == nil || r.token != token {
		return sandbox.ErrComputeScopeToken
	}
	if _, err := b.exactComputePod(ctx, r); err != nil {
		return err
	}
	if r.clean {
		return b.verifyComputeRunRevoked(ctx, r)
	}
	if err := r.scope.Seal(token); err != nil {
		return err
	}
	sealErr := b.supervisorControl(ctx, r, sandbox.RunSupervisorSeal)
	joinErr := r.scope.CancelAndJoin(ctx, token)
	if err := errors.Join(sealErr, joinErr); err != nil {
		return err
	}
	res, err := b.execInPod(context.WithValue(ctx, computeRunDispatchKey{}, true), r.podName, sandbox.ExecSpec{Command: supervisorCommand(r, sandbox.RunSupervisorTerminate, nil, "", nil)})
	if err != nil {
		return err
	}
	var frame sandbox.RunSupervisorFrame
	if res.ExitCode != 0 || json.Unmarshal(res.Stdout, &frame) != nil || frame.Type != sandbox.RunSupervisorFrameOK {
		return errors.New("sandbox/k8s: supervisor terminate receipt unavailable")
	}
	r.receipt = frame.Receipt
	if err := b.verifyComputeRunRevoked(ctx, r); err != nil {
		r.receipt = nil
		return err
	}
	r.clean = true
	return nil
}

var _ sandbox.ComputeRunRevocationVerifier = (*K8sBackend)(nil)

func (b *K8sBackend) VerifyComputeRunRevoked(ctx context.Context, id string, token sandbox.ComputeRunToken) error {
	unlock, err := b.lockExecutor(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	r := b.computeRun(id)
	if r == nil || r.token != token {
		return sandbox.ErrComputeScopeToken
	}
	if !r.clean {
		return errors.New("sandbox/k8s: run has no verified revocation receipt")
	}
	return b.verifyComputeRunRevoked(ctx, r)
}

func (b *K8sBackend) verifyComputeRunRevoked(ctx context.Context, r *k8sComputeRun) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.unrevocableEnv.Load() {
		return fmt.Errorf("%w: caller launch environment requires external revocation", sandbox.ErrComputeContainmentUnsupported)
	}
	v := r.receipt
	if v == nil || r.boot == uuid.Nil || v.BootID != r.boot || v.Token != r.token || !v.ProcessesJoined || !v.EphemeralGrantRemoved || !v.ScopedAuthoritiesRevoked {
		return errors.New("sandbox/k8s: missing exact process, grant and scoped authority revocation receipt")
	}
	if r.removed {
		return nil // exact deletion was joined before this tombstone was recorded
	}
	p, err := b.exactComputePod(ctx, r)
	if err != nil {
		return err
	}
	// The supervisor's receipt covers only declared ephemeral grants. Kubernetes
	// mounts and PID 1 env are outside that authority; never attest them erased.
	if p.Spec.AutomountServiceAccountToken == nil || *p.Spec.AutomountServiceAccountToken {
		return fmt.Errorf("%w: pod service-account authority is not explicitly disabled", sandbox.ErrComputeContainmentUnsupported)
	}
	for _, volume := range p.Spec.Volumes {
		if volume.Secret != nil || volume.Projected != nil || volume.CSI != nil {
			return fmt.Errorf("%w: durable pod credential volume requires external revocation", sandbox.ErrComputeContainmentUnsupported)
		}
	}
	for _, c := range append(append([]corev1.Container(nil), p.Spec.Containers...), p.Spec.InitContainers...) {
		if len(c.EnvFrom) != 0 {
			return fmt.Errorf("%w: persistent pod environment authority", sandbox.ErrComputeContainmentUnsupported)
		}
		for _, e := range c.Env {
			// The retained Bot Home pod-identity downward field is the pod's
			// own UID, not a credential or external authority.
			if e.Name == "ASTONISH_POD_UID" && e.Value == "" && e.ValueFrom != nil && e.ValueFrom.FieldRef != nil && e.ValueFrom.FieldRef.FieldPath == "metadata.uid" &&
				e.ValueFrom.ResourceFieldRef == nil && e.ValueFrom.ConfigMapKeyRef == nil && e.ValueFrom.SecretKeyRef == nil {
				continue
			}
			if e.ValueFrom != nil {
				return fmt.Errorf("%w: persistent pod environment authority", sandbox.ErrComputeContainmentUnsupported)
			}
			switch e.Name {
			case "ASTONISH_BOT_HOME":
				if e.Value != "1" {
					return fmt.Errorf("%w: unrevoked PID 1 environment authority %q", sandbox.ErrComputeContainmentUnsupported, e.Name)
				}
			case "HOME":
				if e.Value != "/root" {
					return fmt.Errorf("%w: unrevoked PID 1 environment authority %q", sandbox.ErrComputeContainmentUnsupported, e.Name)
				}
			case "ASTONISH_SESSION_ID", "ASTONISH_LAYER_CHAIN", "ASTONISH_UPPER_DIR", "ASTONISH_WORK_DIR", "ASTONISH_LAYERS_DIR", "ASTONISH_UPPERS_DIR", "ASTONISH_HANDOFF", "ASTONISH_HANDOFF_ARGS", "ASTONISH_SESSION_WORKSPACE", envOverlayMode, envEnsureFuseDevice, envSupervisorIncarnation:
			case "KUBERNETES_SERVICE_HOST":
				// Admission webhooks (e.g. Gardener's apiserver proxy) inject the
				// API server address. It is a plain address, not a credential;
				// service-account authority is already proven disabled above.
				if strings.ContainsAny(e.Value, "/@?#: \t\n") || e.Value == "" {
					return fmt.Errorf("%w: unrevoked PID 1 environment authority %q", sandbox.ErrComputeContainmentUnsupported, e.Name)
				}
			default:
				return fmt.Errorf("%w: unrevoked PID 1 environment authority %q", sandbox.ErrComputeContainmentUnsupported, e.Name)
			}
		}
	}
	return nil
}
func (b *K8sBackend) DestroyComputeRun(ctx context.Context, id string, token sandbox.ComputeRunToken) error {
	return b.removeComputeRun(ctx, id, token, false)
}
func (b *K8sBackend) StopComputeRun(ctx context.Context, id string, token sandbox.ComputeRunToken) error {
	return b.removeComputeRun(ctx, id, token, true)
}
func (b *K8sBackend) removeComputeRun(ctx context.Context, id string, token sandbox.ComputeRunToken, stop bool) error {
	unlock, err := b.lockExecutor(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	r := b.computeRun(id)
	if r == nil || r.token != token {
		return sandbox.ErrComputeScopeToken
	}
	if stop {
		if !r.clean {
			return errors.New("sandbox/k8s: idle stop requires clean terminated scope")
		}
		if err := b.verifyComputeRunRevoked(ctx, r); err != nil {
			return err
		}
	}
	if err := r.scope.Seal(token); err != nil {
		return err
	}
	p, err := b.exactComputePod(ctx, r)
	gone := apierrors.IsNotFound(err) && !stop
	if err != nil && !gone {
		return err
	}
	if gone {
		// The pod is already gone (deleted or evicted): exact destruction is
		// observed by the API. Join and tombstone so a fresh incarnation may be
		// admitted over the same PVC subpaths.
		if err := r.scope.CancelAndJoin(ctx, token); err != nil {
			return err
		}
	} else {
		// ResourceVersion CAS protects the current epoch, UID protects physical identity.
		rv := p.ResourceVersion
		err = b.client.CoreV1().Pods(b.cfg.Namespace).Delete(ctx, p.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &r.uid, ResourceVersion: &rv}})
		if err != nil {
			return err
		}
		if err := r.scope.CancelAndJoin(ctx, token); err != nil {
			return err
		}
	}
	for {
		p, err = b.client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, r.podName, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			break
		}
		if err != nil {
			return err
		}
		if p.UID != r.uid {
			return errors.New("sandbox/k8s: replacement pod cannot attest old writer death")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	r.removed = true
	rec, err := b.sessions.GetSession(id)
	if err != nil {
		return err
	}
	if rec != nil {
		rec.State = store.SandboxSessionStateEvicted
		if err := b.sessions.PutSession(rec); err != nil {
			return err
		}
	}
	return nil
}

// beginComputeOperation runs before command wrapping, executor construction or
// dispatch. Unknown recovered managed authority fails closed, never legacy exec.
func (b *K8sBackend) beginComputeOperation(ctx context.Context, id string) (context.Context, func(), *k8sComputeRun, error) {
	unlock, err := b.lockExecutor(ctx, id)
	if err != nil {
		return nil, nil, nil, err
	}
	defer unlock()
	r := b.computeRun(id)
	if r == nil {
		rec, err := b.sessions.GetSession(id)
		if err != nil {
			return nil, nil, nil, err
		}
		if rec != nil && rec.PodName != "" && b.client != nil {
			p, err := b.client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, rec.PodName, metav1.GetOptions{})
			if err != nil && !apierrors.IsNotFound(err) {
				return nil, nil, nil, err
			}
			if err == nil && p.Annotations[annotationComputeRun] != "" {
				return nil, nil, nil, errors.New("sandbox/k8s: recovered managed pod requires reconciliation")
			}
		}
		return ctx, func() {}, nil, nil
	}
	expected, bound := ctx.Value(computeRunTokenKey{}).(sandbox.ComputeRunToken)
	if !bound || expected != r.token {
		return nil, nil, nil, sandbox.ErrComputeScopeToken
	}
	op, done, err := r.scope.BeginOperation(ctx, expected)
	if err != nil {
		return nil, nil, nil, err
	}
	if _, err := b.exactComputePod(op, r); err != nil {
		done()
		return nil, nil, nil, err
	}
	if r.boot == uuid.Nil {
		done()
		return nil, nil, nil, errors.New("sandbox/k8s: supervisor not ready")
	}
	return op, done, r, nil
}

// VerifyBotComputeSubmissionAbsent observes, never deletes. It holds the same
// executor lock as AcquireComputeRun, so no submission for this session can be
// in flight. The canonical pod name or any pod carrying this exact
// reservation's labels, or a live in-memory incarnation, is presence.
func (b *K8sBackend) VerifyBotComputeSubmissionAbsent(ctx context.Context, r store.BotExecutorReservation, intent store.BotExecutorSubmissionIntent) error {
	id := r.CanonicalSessionID
	if b.client == nil || id == "" || intent.Backend != "k8s" || intent.BotID != r.BotID || intent.ResourceName != podNameForSession(id) || intent.Namespace != b.cfg.Namespace || intent.DeploymentLocator != b.executorDeployment() {
		return errors.New("sandbox/k8s: submission intent does not match this deployment")
	}
	unlock, err := b.lockExecutor(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	if run := b.computeRun(id); run != nil && uuid.UUID(run.token.Incarnation) == intent.Incarnation && !run.removed {
		return errors.New("sandbox/k8s: uncertain submission has a live incarnation")
	}
	if _, err := b.client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, podNameForSession(id), metav1.GetOptions{}); err == nil {
		return errors.New("sandbox/k8s: canonical compute pod exists")
	} else if !apierrors.IsNotFound(err) {
		return err
	}
	labels := sandbox.BotExecutorLabelsKubernetes(r)
	selector := make([]string, 0, len(labels))
	for k, v := range labels {
		selector = append(selector, k+"="+v)
	}
	sort.Strings(selector)
	pods, err := b.client.CoreV1().Pods(b.cfg.Namespace).List(ctx, metav1.ListOptions{LabelSelector: strings.Join(selector, ",")})
	if err != nil {
		return err
	}
	if len(pods.Items) != 0 {
		return errors.New("sandbox/k8s: pod for uncertain reservation exists")
	}
	return nil
}
