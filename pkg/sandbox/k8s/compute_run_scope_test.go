package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	clienttesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/remotecommand"
)

func k8sRunFixture(t *testing.T) (*K8sBackend, *k8sComputeRun, string) {
	t.Helper()
	b, _ := newBackendWithFakeClient(t)
	id := "managed-" + uuid.NewString()
	token := sandbox.ComputeRunToken{Owner: sandbox.ComputeOwner{Kind: sandbox.ComputeOwnerChat, OrgID: "org", Scope: store.FileResourceUser, OwnerID: "user", ResourceID: uuid.NewString()}, Recipe: sandbox.RecipeDigest(strings.Repeat("a", 64)), Incarnation: sandbox.ComputeIncarnation(uuid.New()), Epoch: 1, RunID: uuid.New()}
	scope, err := sandbox.NewComputeRunScope(context.Background(), token)
	if err != nil {
		t.Fatal(err)
	}
	r := &k8sComputeRun{token: token, podName: podNameForSession(id), uid: types.UID(uuid.NewString()), boot: uuid.New(), scope: scope}
	_, err = b.client.CoreV1().Pods(b.cfg.Namespace).Create(context.Background(), &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: r.podName, UID: r.uid, Annotations: map[string]string{annotationComputeRun: computeTokenJSON(token)}}, Spec: corev1.PodSpec{AutomountServiceAccountToken: k8sRunBool(false)}}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	seedSession(t, b, id, r.podName)
	computeRuns.Store(computeRunKey{b, id}, r)
	t.Cleanup(func() { computeRuns.Delete(computeRunKey{b, id}) })
	return b, r, id
}
func TestK8sComputeRunSubmissionAbsenceObservesOnly(t *testing.T) {
	b, r, id := k8sRunFixture(t)
	q := store.BotExecutorReservation{BotID: uuid.New(), RunID: uuid.New(), Fence: 5, WorkerID: "w", Generation: uuid.New(), CanonicalSessionID: id}
	intent := store.BotExecutorSubmissionIntent{BotID: q.BotID, Backend: "k8s", DeploymentLocator: b.executorDeployment(), Namespace: b.cfg.Namespace, ResourceName: podNameForSession(id), Incarnation: uuid.UUID(r.token.Incarnation)}
	if b.VerifyBotComputeSubmissionAbsent(context.Background(), q, intent) == nil {
		t.Fatal("live incarnation reported absent")
	}
	intent.Incarnation = uuid.New()
	if b.VerifyBotComputeSubmissionAbsent(context.Background(), q, intent) == nil {
		t.Fatal("canonical pod reported absent")
	}
	if err := b.client.CoreV1().Pods(b.cfg.Namespace).Delete(context.Background(), r.podName, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	labelled := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "other", Labels: sandbox.BotExecutorLabelsKubernetes(q)}}
	if _, err := b.client.CoreV1().Pods(b.cfg.Namespace).Create(context.Background(), labelled, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if b.VerifyBotComputeSubmissionAbsent(context.Background(), q, intent) == nil {
		t.Fatal("labelled pod reported absent")
	}
	if err := b.client.CoreV1().Pods(b.cfg.Namespace).Delete(context.Background(), "other", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	client := b.client.(*fake.Clientset)
	client.ClearActions()
	if err := b.VerifyBotComputeSubmissionAbsent(context.Background(), q, intent); err != nil {
		t.Fatal(err)
	}
	for _, a := range client.Actions() {
		if a.GetVerb() != "get" && a.GetVerb() != "list" {
			t.Fatalf("verifier mutated compute: %s", a.GetVerb())
		}
	}
	foreign := intent
	foreign.Namespace = "other"
	if b.VerifyBotComputeSubmissionAbsent(context.Background(), q, foreign) == nil {
		t.Fatal("foreign namespace accepted")
	}
	// A removed tombstone admits a fresh incarnation; a live one never does.
	r.removed = true
	fresh := r.token
	fresh.Incarnation = sandbox.ComputeIncarnation(uuid.New())
	client.ClearActions()
	_ = b.AcquireComputeRun(context.Background(), id, sandbox.SessionSpec{SessionID: id}, fresh, nil)
	created := false
	for _, a := range client.Actions() {
		created = created || (a.GetVerb() == "create" && a.GetResource().Resource == "pods")
	}
	if !created {
		t.Fatal("removed tombstone blocked fresh incarnation before submission")
	}
	r.removed = false
	client.ClearActions()
	if err := b.AcquireComputeRun(context.Background(), id, sandbox.SessionSpec{SessionID: id}, fresh, nil); !errors.Is(err, sandbox.ErrComputeScopeToken) {
		t.Fatal("live tombstone replaced", err)
	}
}
func TestK8sComputeRunManagedEnvironmentBaseline(t *testing.T) {
	t.Setenv("AMBIENT_PARENT_SECRET", "must-not-inherit")
	for _, tc := range []struct {
		name     string
		env      map[string]string
		wantPath string
		unsafe   bool
	}{
		{name: "baseline", wantPath: "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"},
		{name: "exec-secret", env: map[string]string{"API_KEY": "durable"}, wantPath: "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", unsafe: true},
		{name: "intentional-path", env: map[string]string{"PATH": "/usr/bin:/bin"}, wantPath: "/usr/bin:/bin", unsafe: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, r, id := k8sRunFixture(t)
			se := stubFactory(t, b, func(_ context.Context, opts remotecommand.StreamOptions) error {
				return json.NewEncoder(opts.Stdout).Encode(sandbox.RunSupervisorFrame{Type: sandbox.RunSupervisorFrameOK, Receipt: k8sReceipt(r)})
			})
			if _, err := b.Exec(b.BindComputeRunContext(context.Background(), r.token), id, sandbox.ExecSpec{Command: []string{"/usr/local/bin/astonish", "node"}, WorkDir: "/root", Env: tc.env}); err != nil {
				t.Fatal(err)
			}
			env := map[string]string{}
			for _, arg := range se.url.Query()["command"] {
				if strings.HasPrefix(arg, "--env=") {
					key, value, _ := strings.Cut(strings.TrimPrefix(arg, "--env="), "=")
					if _, exists := env[key]; exists {
						t.Fatalf("duplicate environment %s", key)
					}
					env[key] = value
				}
			}
			if env["PATH"] != tc.wantPath || env["HOME"] != "/root" {
				t.Fatalf("missing workload baseline: %v", env)
			}
			if _, exists := env["AMBIENT_PARENT_SECRET"]; exists {
				t.Fatal("inherited parent secret")
			}
			err := b.TerminateComputeRun(context.Background(), id, r.token)
			if (err != nil) != tc.unsafe {
				t.Fatalf("revocation unsafe=%v: %v", tc.unsafe, err)
			}
			if !tc.unsafe {
				if err := b.VerifyComputeRunRevoked(context.Background(), id, r.token); err != nil {
					t.Fatal(err)
				}
			} else if err := b.VerifyComputeRunRevoked(context.Background(), id, r.token); err == nil {
				t.Fatal("caller environment retained warm")
			}
		})
	}
}

func TestK8sComputeRunExactUIDAndEpoch(t *testing.T) {
	for _, replace := range []bool{false, true} {
		t.Run(map[bool]string{false: "epoch", true: "UID"}[replace], func(t *testing.T) {
			b, r, id := k8sRunFixture(t)
			p, _ := b.client.CoreV1().Pods(b.cfg.Namespace).Get(context.Background(), r.podName, metav1.GetOptions{})
			if replace {
				p.UID = types.UID(uuid.NewString())
			} else {
				other := r.token
				other.Epoch++
				p.Annotations[annotationComputeRun] = computeTokenJSON(other)
			}
			_, _ = b.client.CoreV1().Pods(b.cfg.Namespace).Update(context.Background(), p, metav1.UpdateOptions{})
			se := stubFactory(t, b, nil)
			if _, err := b.Exec(b.BindComputeRunContext(context.Background(), r.token), id, sandbox.ExecSpec{Command: []string{"true"}}); !errors.Is(err, sandbox.ErrComputeScopeToken) {
				t.Fatalf("dispatch: %v", err)
			}
			if err := b.DestroyComputeRun(context.Background(), id, r.token); !errors.Is(err, sandbox.ErrComputeScopeToken) {
				t.Fatalf("destroy: %v", err)
			}
			if se.called {
				t.Fatal("stale authority dispatched")
			}
		})
	}
}
func TestK8sComputeRunUnsupportedAndLegacyAdoption(t *testing.T) {
	b, r, id := k8sRunFixture(t)
	spec := sandbox.SessionSpec{SessionID: id}
	b.cfg.HostUsers = k8sRunBool(false)
	if err := b.AcquireComputeRun(context.Background(), id, spec, r.token, nil); !errors.Is(err, sandbox.ErrComputeContainmentUnsupported) {
		t.Fatal(err)
	}
	b.cfg.HostUsers = nil
	computeRuns.Delete(computeRunKey{b, id})
	if err := b.AcquireComputeRun(context.Background(), id, spec, r.token, nil); err == nil {
		t.Fatal("adopted existing pod")
	}
}
func TestK8sComputeRunManagedBufferedAndPTY(t *testing.T) {
	b, r, id := k8sRunFixture(t)
	se := stubFactory(t, b, func(_ context.Context, opts remotecommand.StreamOptions) error {
		_, _ = io.WriteString(opts.Stdout, "ok")
		return nil
	})
	_, err := b.Exec(b.BindComputeRunContext(context.Background(), r.token), id, sandbox.ExecSpec{Command: []string{"astonish", "node", "--script=x"}, WorkDir: "/work", Env: map[string]string{"X": "a b"}})
	if err != nil {
		t.Fatal(err)
	}
	cmd := se.url.Query()["command"]
	want := supervisorCommand(r, sandbox.RunSupervisorLaunch, []string{"astonish", "node", "--script=x"}, "/work", map[string]string{"X": "a b"})
	if strings.Join(cmd, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("command %q != %q", cmd, want)
	}
	stream, err := b.ExecInteractive(b.BindComputeRunContext(context.Background(), r.token), id, sandbox.PTYSpec{Command: []string{"sh"}, Rows: 24, Cols: 80})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(stream); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Wait(); err != nil {
		t.Fatal(err)
	}
	cmd = se.url.Query()["command"]
	if len(cmd) < 4 || cmd[3] != "--tty" || se.url.Query().Get("tty") != "true" {
		t.Fatalf("unsafe PTY dispatch %q", cmd)
	}
	if err := r.scope.Seal(r.token); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Exec(b.BindComputeRunContext(context.Background(), r.token), id, sandbox.ExecSpec{Command: []string{"true"}}); !errors.Is(err, sandbox.ErrComputeScopeSealed) {
		t.Fatal(err)
	}
}
func TestK8sComputeRunStreamingJoin(t *testing.T) {
	b, r, id := k8sRunFixture(t)
	started := make(chan struct{})
	exited := make(chan struct{})
	b.restConfig = &rest.Config{Host: "https://fake.invalid"}
	b.execExecutorFactory = func(_ *rest.Config, _ string, u *url.URL) (remoteExecutor, error) {
		cmd := u.Query()["command"]
		if len(cmd) < 3 || cmd[0] != "/usr/local/bin/astonish-host" || cmd[2] != sandbox.RunSupervisorLaunch {
			t.Errorf("unsafe dispatch %q", cmd)
		}
		return &stubExecutor{behave: func(ctx context.Context, opts remotecommand.StreamOptions) error {
			close(started)
			<-ctx.Done()
			_, err := opts.Stdout.Write([]byte("blocked writer"))
			close(exited)
			return err
		}}, nil
	}
	stream, err := b.ExecStreaming(b.BindComputeRunContext(context.Background(), r.token), id, sandbox.ExecStreamSpec{Command: []string{"cat"}})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := r.scope.CancelAndJoin(ctx, r.token); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exited:
	default:
		t.Fatal("scope completed before transport joined")
	}
	_ = stream.Close()
}
func TestK8sComputeRunTerminateAndStaleStop(t *testing.T) {
	b, r, id := k8sRunFixture(t)
	ops := []string{}
	b.restConfig = &rest.Config{Host: "https://fake.invalid"}
	b.execExecutorFactory = func(_ *rest.Config, _ string, u *url.URL) (remoteExecutor, error) {
		ops = append(ops, u.Query()["command"][2])
		return &stubExecutor{behave: func(_ context.Context, opts remotecommand.StreamOptions) error {
			return json.NewEncoder(opts.Stdout).Encode(sandbox.RunSupervisorFrame{Type: sandbox.RunSupervisorFrameOK, Receipt: k8sReceipt(r)})
		}}, nil
	}
	if err := b.StopComputeRun(context.Background(), id, r.token); err == nil {
		t.Fatal("unclean idle stop")
	}
	if err := b.TerminateComputeRun(context.Background(), id, r.token); err != nil {
		t.Fatal(err)
	}
	if strings.Join(ops, ",") != "seal,terminate" || !r.clean {
		t.Fatalf("termination %v clean=%v", ops, r.clean)
	}
	stale := r.token
	stale.Epoch++
	if err := b.StopComputeRun(context.Background(), id, stale); !errors.Is(err, sandbox.ErrComputeScopeToken) {
		t.Fatal(err)
	}
	if err := b.StopComputeRun(context.Background(), id, r.token); err != nil {
		t.Fatal(err)
	}
	if !r.removed {
		t.Fatal("missing retained tombstone")
	}
	client := b.client.(*fake.Clientset)
	found := false
	for _, action := range client.Actions() {
		if action.GetVerb() == "delete" && action.GetResource().Resource == "pods" {
			opts := action.(clienttesting.DeleteAction).GetDeleteOptions()
			if opts.Preconditions == nil || opts.Preconditions.UID == nil || *opts.Preconditions.UID != r.uid || opts.Preconditions.ResourceVersion == nil {
				t.Fatal("delete omitted exact UID/epoch resource-version CAS")
			}
			found = true
		}
	}
	if !found {
		t.Fatal("no exact pod delete")
	}
}

func TestK8sComputeRunAcquireWarmHandoffAndResume(t *testing.T) {
	b, old, id := k8sRunFixture(t)
	if err := b.client.CoreV1().Pods(b.cfg.Namespace).Delete(context.Background(), old.podName, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	computeRuns.Delete(computeRunKey{b, id})
	b.cfg.RuntimeClassName = "delegated-private-cgroup"
	client := b.client.(*fake.Clientset)
	client.PrependReactor("create", "pods", func(a clienttesting.Action) (bool, runtime.Object, error) {
		p := a.(clienttesting.CreateAction).GetObject().(*corev1.Pod)
		p.UID = types.UID(uuid.NewString())
		p.Spec.AutomountServiceAccountToken = k8sRunBool(false)
		p.Status = corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}}
		return false, nil, nil
	})
	boot := uuid.New()
	stubFactory(t, b, func(_ context.Context, opts remotecommand.StreamOptions) error {
		run := b.computeRun(id)
		if run.boot == uuid.Nil {
			_, _ = io.WriteString(opts.Stdout, `{"boot_id":"`+boot.String()+`"}`)
		} else {
			_ = json.NewEncoder(opts.Stdout).Encode(sandbox.RunSupervisorFrame{Type: sandbox.RunSupervisorFrameOK, Receipt: k8sReceipt(run)})
		}
		return nil
	})
	spec := sandbox.SessionSpec{SessionID: id}
	if err := b.AcquireComputeRun(context.Background(), id, spec, old.token, nil); err != nil {
		t.Fatal(err)
	}
	first := b.computeRun(id)
	p, _ := client.CoreV1().Pods(b.cfg.Namespace).Get(context.Background(), first.podName, metav1.GetOptions{})
	found := false
	for _, e := range p.Spec.Containers[0].Env {
		if e.Name == envSupervisorIncarnation && e.Value == uuid.UUID(old.token.Incarnation).String() {
			found = true
		}
	}
	if !found || first.boot != boot {
		t.Fatal("supervisor launch environment/ready identity missing")
	}
	if err := b.TerminateComputeRun(context.Background(), id, first.token); err != nil {
		t.Fatal(err)
	}
	next := first.token
	next.Epoch++
	next.RunID = uuid.New()
	if err := b.AcquireComputeRun(context.Background(), id, spec, next, &first.token); err != nil {
		t.Fatal(err)
	}
	second := b.computeRun(id)
	if _, err := b.Exec(b.BindComputeRunContext(context.Background(), first.token), id, sandbox.ExecSpec{Command: []string{"true"}}); !errors.Is(err, sandbox.ErrComputeScopeToken) {
		t.Fatalf("stale callback reached successor: %v", err)
	}
	if _, err := b.Exec(context.Background(), id, sandbox.ExecSpec{Command: []string{"true"}}); !errors.Is(err, sandbox.ErrComputeScopeToken) {
		t.Fatalf("unbound dispatch reached managed run: %v", err)
	}
	if second.uid != first.uid || second.token.Epoch == first.token.Epoch {
		t.Fatal("warm handoff lost exact physical identity")
	}
	if err := b.DestroyComputeRun(context.Background(), id, first.token); !errors.Is(err, sandbox.ErrComputeScopeToken) {
		t.Fatal(err)
	}
	if err := b.TerminateComputeRun(context.Background(), id, next); err != nil {
		t.Fatal(err)
	}
	if err := b.StopComputeRun(context.Background(), id, next); err != nil {
		t.Fatal(err)
	}
	resumed := next
	resumed.Epoch++
	resumed.RunID = uuid.New()
	if err := b.AcquireComputeRun(context.Background(), id, spec, resumed, &next); err != nil {
		t.Fatal(err)
	}
	if b.computeRun(id).uid == second.uid {
		t.Fatal("stopped pod unexpectedly reused")
	}
}
func TestK8sComputeRunRecoveredManagedDispatchFailsClosed(t *testing.T) {
	b, r, id := k8sRunFixture(t)
	computeRuns.Delete(computeRunKey{b, id})
	se := stubFactory(t, b, nil)
	if _, err := b.Exec(b.BindComputeRunContext(context.Background(), r.token), id, sandbox.ExecSpec{Command: []string{"true"}}); err == nil {
		t.Fatal("recovered managed pod bypassed admission")
	}
	if se.called {
		t.Fatal("recovered pod dispatched")
	}
	if _, err := b.client.CoreV1().Pods(b.cfg.Namespace).Get(context.Background(), r.podName, metav1.GetOptions{}); err != nil {
		t.Fatal(err)
	}
}

func k8sReceipt(r *k8sComputeRun) *sandbox.RunSupervisorRevocationReceipt {
	return &sandbox.RunSupervisorRevocationReceipt{BootID: r.boot, Token: r.token, ProcessesJoined: true, EphemeralGrantRemoved: true, ScopedAuthoritiesRevoked: true}
}

func k8sRunBool(v bool) *bool { return &v }

func TestK8sComputeRunRejectPersistentSessionAuthority(t *testing.T) {
	b, r, id := k8sRunFixture(t)
	b.cfg.RuntimeClassName = "delegated-private-cgroup"
	before := len(b.client.(*fake.Clientset).Actions())
	for _, key := range []string{"API_TOKEN", "UNCLASSIFIED", "ASTONISH_RUN_SUPERVISOR_SECRET"} {
		err := b.AcquireComputeRun(context.Background(), id, sandbox.SessionSpec{SessionID: id, Env: map[string]string{key: "durable"}}, r.token, nil)
		if !errors.Is(err, sandbox.ErrComputeContainmentUnsupported) {
			t.Fatalf("%s: %v", key, err)
		}
	}
	if len(b.client.(*fake.Clientset).Actions()) != before {
		t.Fatal("unsafe environment caused API effects")
	}
}

func TestK8sComputeRunRevocationReceiptFailClosed(t *testing.T) {
	for _, tc := range []string{"missing", "wrong-boot", "wrong-token", "processes", "grant", "authority", "persistent-env", "service-account", "apiserver-url", "secret-pod-uid", "home-override"} {
		t.Run(tc, func(t *testing.T) {
			b, r, id := k8sRunFixture(t)
			receipt := k8sReceipt(r)
			switch tc {
			case "missing":
				receipt = nil
			case "wrong-boot":
				receipt.BootID = uuid.New()
			case "wrong-token":
				receipt.Token.Epoch++
			case "processes":
				receipt.ProcessesJoined = false
			case "grant":
				receipt.EphemeralGrantRemoved = false
			case "authority":
				receipt.ScopedAuthoritiesRevoked = false
			case "persistent-env", "service-account", "apiserver-url", "secret-pod-uid", "home-override":
				p, _ := b.client.CoreV1().Pods(b.cfg.Namespace).Get(context.Background(), r.podName, metav1.GetOptions{})
				if tc == "persistent-env" {
					p.Spec.Containers = []corev1.Container{{Env: []corev1.EnvVar{{Name: "API_TOKEN", Value: "durable"}}}}
				} else if tc == "secret-pod-uid" {
					p.Spec.Containers = []corev1.Container{{Env: []corev1.EnvVar{{Name: "ASTONISH_POD_UID", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "s"}, Key: "k"}}}}}}
				} else if tc == "home-override" {
					p.Spec.Containers = []corev1.Container{{Env: []corev1.EnvVar{{Name: "HOME", Value: "/tmp/elsewhere"}}}}
				} else if tc == "apiserver-url" {
					// A credential-bearing URL is not a bare injected host name.
					p.Spec.Containers = []corev1.Container{{Env: []corev1.EnvVar{{Name: "KUBERNETES_SERVICE_HOST", Value: "user:secret@api.example"}}}}
				} else {
					p.Spec.AutomountServiceAccountToken = nil
				}
				if _, err := b.client.CoreV1().Pods(b.cfg.Namespace).Update(context.Background(), p, metav1.UpdateOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			stubFactory(t, b, func(_ context.Context, opts remotecommand.StreamOptions) error {
				return json.NewEncoder(opts.Stdout).Encode(sandbox.RunSupervisorFrame{Type: sandbox.RunSupervisorFrameOK, Receipt: receipt})
			})
			if err := b.TerminateComputeRun(context.Background(), id, r.token); err == nil {
				t.Fatal("accepted unproven revocation")
			}
			if r.clean || r.receipt != nil {
				t.Fatal("unsafe run marked clean")
			}
			if err := b.VerifyComputeRunRevoked(context.Background(), id, r.token); err == nil {
				t.Fatal("verified unsafe receipt")
			}
		})
	}
}

// Platform admission (e.g. Gardener) injects the API server host name into
// every container. A bare host is an address, not run authority.
func TestK8sComputeRunAllowsInjectedAPIServerHost(t *testing.T) {
	b, r, id := k8sRunFixture(t)
	p, _ := b.client.CoreV1().Pods(b.cfg.Namespace).Get(context.Background(), r.podName, metav1.GetOptions{})
	p.Spec.Containers = []corev1.Container{{Env: []corev1.EnvVar{{Name: "KUBERNETES_SERVICE_HOST", Value: "api.cluster.internal.example.com"},
		// Retained Bot Home pods carry the fixed home mode and own pod UID.
		{Name: "ASTONISH_BOT_HOME", Value: "1"}, {Name: "HOME", Value: "/root"},
		{Name: "ASTONISH_POD_UID", ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{APIVersion: "v1", FieldPath: "metadata.uid"}}}}}}
	if _, err := b.client.CoreV1().Pods(b.cfg.Namespace).Update(context.Background(), p, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	stubFactory(t, b, func(_ context.Context, opts remotecommand.StreamOptions) error {
		return json.NewEncoder(opts.Stdout).Encode(sandbox.RunSupervisorFrame{Type: sandbox.RunSupervisorFrameOK, Receipt: k8sReceipt(r)})
	})
	if err := b.TerminateComputeRun(context.Background(), id, r.token); err != nil {
		t.Fatal(err)
	}
	if err := b.VerifyComputeRunRevoked(context.Background(), id, r.token); err != nil {
		t.Fatal(err)
	}
}

func TestK8sComputeRunOuterPreflight(t *testing.T) {
	for _, tc := range []struct {
		name         string
		privileged   bool
		hostUsers    *bool
		runtimeClass string
		reject       bool
	}{
		{name: "privileged-default", privileged: true},
		{name: "privileged-identity", privileged: true, hostUsers: k8sRunBool(true)},
		{name: "optional-runtime", privileged: true, runtimeClass: "optional-runtime"},
		{name: "delegated-outer", runtimeClass: "delegated"},
		{name: "remapped-outer", privileged: true, hostUsers: k8sRunBool(false), reject: true},
		{name: "invalid-runtime", privileged: true, runtimeClass: "../invalid", reject: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, r, id := k8sRunFixture(t)
			b.cfg.Privileged, b.cfg.HostUsers, b.cfg.RuntimeClassName = tc.privileged, tc.hostUsers, tc.runtimeClass
			computeRuns.Delete(computeRunKey{b, id})
			sentinel := errors.New("admission reached physical lookup")
			client := b.client.(*fake.Clientset)
			client.ClearActions()
			client.PrependReactor("get", "pods", func(clienttesting.Action) (bool, runtime.Object, error) { return true, nil, sentinel })
			err := b.AcquireComputeRun(t.Context(), id, sandbox.SessionSpec{SessionID: id}, r.token, nil)
			if tc.reject {
				if !errors.Is(err, sandbox.ErrComputeContainmentUnsupported) || len(client.Actions()) != 0 {
					t.Fatalf("unsafe configuration submitted: %v", err)
				}
			} else if !errors.Is(err, sentinel) {
				t.Fatalf("valid outer rejected before enforcement: %v", err)
			}
		})
	}
}

func TestK8sComputeRunRejectsOuterHostNamespaces(t *testing.T) {
	for _, field := range []string{"pid", "ipc", "network", "shared-process", "user"} {
		t.Run(field, func(t *testing.T) {
			b, r, _ := k8sRunFixture(t)
			p, err := b.client.CoreV1().Pods(b.cfg.Namespace).Get(t.Context(), r.podName, metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			switch field {
			case "pid":
				p.Spec.HostPID = true
			case "ipc":
				p.Spec.HostIPC = true
			case "network":
				p.Spec.HostNetwork = true
			case "shared-process":
				p.Spec.ShareProcessNamespace = k8sRunBool(true)
			case "user":
				p.Spec.HostUsers = k8sRunBool(false)
			}
			_, err = b.client.CoreV1().Pods(b.cfg.Namespace).Update(t.Context(), p, metav1.UpdateOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = b.exactComputePod(t.Context(), r); !errors.Is(err, sandbox.ErrComputeContainmentUnsupported) {
				t.Fatalf("unsafe namespace accepted: %v", err)
			}
		})
	}
}

func TestK8sComputeRunSupervisorBootFailureRequiresDestruction(t *testing.T) {
	b, old, id := k8sRunFixture(t)
	if err := b.client.CoreV1().Pods(b.cfg.Namespace).Delete(t.Context(), old.podName, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	computeRuns.Delete(computeRunKey{b, id})
	b.cfg.Privileged = true
	b.cfg.RuntimeClassName = ""
	client := b.client.(*fake.Clientset)
	client.PrependReactor("create", "pods", func(a clienttesting.Action) (bool, runtime.Object, error) {
		p := a.(clienttesting.CreateAction).GetObject().(*corev1.Pod)
		p.UID = types.UID(uuid.NewString())
		p.Status = corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}}
		return false, nil, nil
	})
	stubFactory(t, b, func(_ context.Context, opts remotecommand.StreamOptions) error {
		_, err := io.WriteString(opts.Stdout, `{"boot_id":"00000000-0000-0000-0000-000000000000"}`)
		return err
	})
	if err := b.AcquireComputeRun(t.Context(), id, sandbox.SessionSpec{SessionID: id}, old.token, nil); err == nil {
		t.Fatal("missing supervisor accepted")
	}
	r := b.computeRun(id)
	if r == nil || r.clean {
		t.Fatal("failed admission unfenced or marked clean")
	}
	if err := b.VerifyComputeRunRevoked(t.Context(), id, old.token); err == nil {
		t.Fatal("failed supervisor released warm")
	}
	if err := b.StopComputeRun(t.Context(), id, old.token); err == nil {
		t.Fatal("failed supervisor idle retained")
	}
	if _, err := b.Exec(b.BindComputeRunContext(t.Context(), old.token), id, sandbox.ExecSpec{Command: []string{"true"}}); !errors.Is(err, sandbox.ErrComputeScopeSealed) {
		t.Fatalf("failed admission dispatched: %v", err)
	}
	if err := b.DestroyComputeRun(t.Context(), id, old.token); err != nil {
		t.Fatal(err)
	}
	if !r.removed {
		t.Fatal("failed compute not destructively removed")
	}
}

// A pod deleted out from under an active run (kubectl delete pod, eviction)
// is exact-destroyed by observation, and the tombstone then admits a fresh
// incarnation for the same owner over the same retained storage.
func TestK8sComputeRunReplacementAfterRemoval(t *testing.T) {
	b, r, id := k8sRunFixture(t)
	if err := b.client.CoreV1().Pods(b.cfg.Namespace).Delete(context.Background(), r.podName, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := b.DestroyComputeRun(context.Background(), id, r.token); err != nil {
		t.Fatalf("destroy of already-gone pod: %v", err)
	}
	if !r.removed {
		t.Fatal("gone pod must leave a removed tombstone")
	}
	if err := b.StopComputeRun(context.Background(), id, r.token); err == nil {
		t.Fatal("idle stop must still require a clean exact pod")
	}
	fresh := r.token
	fresh.Incarnation = sandbox.ComputeIncarnation(uuid.New())
	client := b.client.(*fake.Clientset)
	client.ClearActions()
	_ = b.AcquireComputeRun(context.Background(), id, sandbox.SessionSpec{SessionID: id}, fresh, nil)
	created := false
	for _, a := range client.Actions() {
		created = created || (a.GetVerb() == "create" && a.GetResource().Resource == "pods")
	}
	if !created {
		t.Fatal("replacement after removal did not submit a fresh pod")
	}
}
