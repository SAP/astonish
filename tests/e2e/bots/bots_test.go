//go:build e2e

package bots_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"errors"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/tests/e2eboot"
	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
)

// TestBotsLiveKubernetesRetainedHome is intentionally strict: selecting this
// release test without its dedicated infrastructure fails instead of skipping.
// No fake Kubernetes client or host-file fallback participates in this proof.
func TestBotsLiveKubernetesRetainedHome(t *testing.T) {
	h, open := e2eboot.BootstrapRetainedHomeKubernetes(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	b, reg := open()
	pool := sandbox.NewBackendPool(b, sandbox.ResourceLimits{}, reg)
	runtime := e2eboot.NewRetainedHomeBotRuntime(t, ctx, h, b, pool)
	var ids []string
	runs := map[string]*store.BotRun{}
	runContexts := map[string]context.Context{}
	destroySession := func(c context.Context, id string) error {
		var last error
		for c.Err() == nil {
			last = b.DestroySession(c, id)
			if last == nil {
				return nil
			}
			// Kubernetes DELETE acknowledgement precedes physical termination.
			// Retry the product's conservative fence release, never bypass it.
			select {
			case <-c.Done():
				return last
			case <-time.After(time.Second):
			}
		}
		return last
	}
	var homes []*sandbox.BotHomeBinding
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 2*time.Minute)
		defer stop()
		// Product destruction first: never delete PVCs, scope roots, fence records,
		// or namespaces to force past a failed attachment fence.
		blockedHomes := map[string]bool{}
		for _, id := range ids {
			if err := destroySession(cleanup, id); err != nil {
				t.Errorf("cleanup %s: %v", id, err)
				if run := runs[id]; run != nil {
					blockedHomes[run.BotID.String()] = true
				}
				continue // retain binding and root lease barrier on uncertain physical teardown
			}
			pool.Remove(id)
			if run := runs[id]; run != nil {
				commitCtx, cancel := context.WithTimeout(context.WithoutCancel(runContexts[id]), 15*time.Second)
				err := runtime.Bots.CommitRun(commitCtx, store.BotRunCommit{Lease: run.Lease, Status: store.RunCancelled, Report: store.BotReport{Summary: "Home-only test cleanup after physical destruction"}})
				cancel()
				if err != nil {
					blockedHomes[run.BotID.String()] = true
					t.Errorf("cleanup root lease retained for %s: %v", id, err)
				}
			}
		}
		for _, home := range homes {
			if blockedHomes[home.Scope.BotID] {
				continue
			}
			if err := b.(sandbox.BotHomeDeleteBackend).DeleteBotHome(cleanup, home); err != nil {
				t.Errorf("safe cleanup home %s (retain fence for operator repair): %v", home.Scope.Key(), err)
			}
		}
	})
	kubectl := func(args ...string) string {
		t.Helper()
		args = append([]string{"--kubeconfig", os.Getenv("KUBECONFIG"), "--context", os.Getenv("ASTONISH_E2E_KUBE_CONTEXT")}, args...)
		out, err := exec.CommandContext(ctx, "kubectl", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("kubectl %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	check := func(id, script string) {
		t.Helper()
		out, err := b.Exec(ctx, id, sandbox.ExecSpec{Command: []string{"/bin/sh", "-c", script}})
		if err != nil || out == nil || out.ExitCode != 0 {
			t.Fatalf("exec %s: %+v %v", id, out, err)
		}
	}
	var uids []string
	create := func(owner *store.Bot, home *sandbox.BotHomeBinding) {
		t.Helper()
		runCtx, run := runtime.Claim(t, owner.ID)
		id := owner.HomeSessionID.String()
		ids = append(ids, id)
		runs[id], runContexts[id] = run, runCtx
		registered, err := runtime.Manager.Ensure(runCtx, bot.HomeRequest{BotID: owner.ID, Scope: owner.Scope})
		if err != nil {
			t.Fatal(err)
		}
		executorStore := runtime.Bots.(store.BotRunExecutorStore)
		reservation, err := executorStore.ReserveBotRunExecutor(runCtx, run.Lease, registered)
		if err != nil {
			t.Fatal(err)
		}
		binding := bot.HomeRunBinding{Home: registered, PhysicalSessionID: run.SessionID, Lease: run.Lease, Executor: reservation, ExecutorCommit: func(op func() (*store.BotExecutorIdentity, error)) (*store.BotExecutorIdentity, error) {
			return executorStore.WithBotRunExecutorCommit(runCtx, *reservation, op)
		}}
		stale := binding
		stale.Lease.Fence--
		if err := runtime.Manager.BindRun(runCtx, stale); !errors.Is(err, store.ErrBotConflict) {
			t.Fatalf("stale lease accepted: %v", err)
		}
		if err := runtime.Manager.BindRun(context.Background(), binding); !errors.Is(err, store.ErrBotForbidden) {
			t.Fatalf("unauthenticated bind accepted: %v", err)
		}
		if err := runtime.Manager.BindRun(runCtx, binding); err != nil {
			t.Fatal(err)
		}
		if err := sandbox.EnsureToolClientReady(ctx, pool.GetOrCreate(id), id); err != nil {
			t.Fatal(err)
		}
		if reg.Get(id) == nil {
			t.Fatal("missing production registry entry")
		}
		raw := kubectl("get", "pod", "-n", e2eboot.SandboxNamespace(), e2eboot.DerivePodName(id), "-o", "json")
		var pod corev1.Pod
		if err := json.Unmarshal([]byte(raw), &pod); err != nil {
			t.Fatal(err)
		}
		uid := string(pod.UID)
		if uid == "" {
			t.Fatal("missing physical pod UID")
		}
		for _, prior := range uids {
			if uid == prior {
				t.Fatal("reused physical pod")
			}
		}
		uids = append(uids, uid)
		mounted := false
		for _, c := range pod.Spec.Containers {
			for _, m := range c.VolumeMounts {
				if m.MountPath == "/mnt/astonish-bot-home" {
					mounted = m.SubPath == home.Scope.Key()+"/data" && m.SubPathExpr == "" && !m.ReadOnly
				}
			}
		}
		if !mounted || pod.Spec.AutomountServiceAccountToken == nil || *pod.Spec.AutomountServiceAccountToken {
			t.Fatal("retained workload isolation manifest mismatch")
		}
		check(id, `test "$HOME" = /root && test "$PWD" = /root && mountpoint -q /root`)
		t.Logf("physical session=%s pod=%s UID=%s scoped home=%s", id, pod.Name, uid, home.Scope.Key())
	}
	destroy := func(id string) {
		t.Helper()
		if err := destroySession(ctx, id); err != nil {
			t.Fatal(err)
		}
		if got := kubectl("get", "pod", "-n", e2eboot.SandboxNamespace(), e2eboot.DerivePodName(id), "--ignore-not-found", "-o", "name"); got != "" {
			t.Fatalf("physical pod remains: %s", got)
		}
		if reg.Get(id) != nil {
			t.Fatal("destroyed registry entry remains")
		}
		pool.Remove(id)
		if err := runtime.Bots.CommitRun(runContexts[id], store.BotRunCommit{Lease: runs[id].Lease, Status: store.RunSucceeded, Report: store.BotReport{Summary: "Physical retained-home invocation verified and destroyed"}}); err != nil {
			t.Fatal(err)
		}
		delete(runs, id)
	}
	owner, home := runtime.Create(t, "Retained home owner")
	scope := home.Scope
	homes = append(homes, home)
	otherOwner, other := runtime.Create(t, "Isolated other Bot")
	homes = append(homes, other)
	if home.Ref == other.Ref {
		t.Fatal("different Bots share retained storage")
	}
	create(owner, home)
	check(ids[0], `printf durable-marker > marker && printf scratch > /tmp/run-only && ln -s /etc/passwd escape && ln -s marker local-link && mkdir folder`)
	destroy(ids[0])
	// Real restore into a sibling generation before any other PVC attachment.
	target, err := b.(interface {
		CreateBotHomeRestoreTarget(context.Context, sandbox.BotHomeScope) (*sandbox.BotHomeBinding, error)
	}).CreateBotHomeRestoreTarget(ctx, scope)
	if err != nil {
		t.Fatal(err)
	}
	homes = append(homes, target)
	// A generation with no initialized subtree is not recoverable. Successful
	// subsequent restore (which rejects existing .owner) proves check-only recovery.
	if err := b.(sandbox.BotHomeRecoveryBackend).RecoverBotHome(ctx, target); err == nil {
		t.Fatal("missing restored subtree recovered")
	}
	payload := []byte("selected-generation")
	manifest := &sandbox.BotHomeArchiveManifest{Version: 1, Binding: scope.Key(), Entries: []sandbox.BotHomeArchiveEntry{{Root: sandbox.BotHomeArchiveHome, Path: "restored-marker", Size: int64(len(payload)), SHA256: fmt.Sprintf("%x", sha256.Sum256(payload)), Mode: 0600}}}
	barrier := func(c context.Context, selected *sandbox.BotHomeBinding, op func(context.Context) error) error {
		if !target.Equal(selected) {
			return store.ErrBotConflict
		}
		return op(c)
	}
	if err := b.(sandbox.BotHomeStreamArchiveBackend).RestoreBotHomeArchive(ctx, target, manifest, bytes.NewReader(payload), barrier); err != nil {
		t.Fatal(err)
	}
	b, reg = open()
	if err := b.(sandbox.BotHomeRecoveryBackend).RecoverBotHome(ctx, target); err != nil {
		t.Fatal(err)
	}
	executors := b.(sandbox.BotRunExecutorBackend)
	reservation := store.BotExecutorReservation{BotID: owner.ID, RunID: uuid.New(), Fence: 1, WorkerID: "retained-physical", Generation: uuid.New(), CanonicalSessionID: owner.HomeSessionID.String(), Home: store.BotHomeBinding{BotID: owner.ID, Backend: string(target.Backend), StorageKey: target.Ref}, HomeScope: store.BotExecutorHomeScope{OrgID: scope.OrgID, TeamID: scope.TeamID, UserID: scope.UserID, BotID: scope.BotID}}
	// Register exact canonical cleanup before the first generation submission.
	t.Cleanup(func() {
		c, stop := context.WithTimeout(context.Background(), time.Minute)
		defer stop()
		if err := destroySession(c, reservation.CanonicalSessionID); err != nil {
			t.Errorf("restored executor cleanup: %v", err)
		}
	})
	admit := func(op func() (*store.BotExecutorIdentity, error)) (*store.BotExecutorIdentity, error) { return op() }
	physical, err := executors.PrepareBotRunExecutor(ctx, reservation, admit)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.(sandbox.BotRunExecutorReadinessBackend).WaitBotRunExecutorReady(ctx, *physical); err != nil {
		t.Fatal(err)
	}
	if physical.ResourceID == "" {
		t.Fatal("missing immutable UID")
	}
	check(reservation.CanonicalSessionID, `test "$(cat restored-marker)" = selected-generation && test ! -e marker`)
	if err := b.StopSession(ctx, reservation.CanonicalSessionID); err != nil {
		t.Fatal(err)
	}
	if err := b.(sandbox.BotHomeSessionPreparer).PrepareBotHomeSession(ctx, target, reservation.CanonicalSessionID); err != nil {
		t.Fatal(err)
	}
	check(reservation.CanonicalSessionID, `test "$(cat restored-marker)" = selected-generation`)
	// Resume may replace a pod; acquire that exact UID before immutable teardown.
	raw := kubectl("get", "pod", "-n", physical.Namespace, physical.ResourceName, "-o", "json")
	var resumed corev1.Pod
	if err := json.Unmarshal([]byte(raw), &resumed); err != nil {
		t.Fatal(err)
	}
	physical.ResourceID = string(resumed.UID)
	if err := executors.RevokeBotRunExecutor(ctx, *physical); err != nil {
		t.Fatal(err)
	}
	if err := destroySession(ctx, reservation.CanonicalSessionID); err != nil {
		t.Fatal(err)
	}
	reservation.Generation, reservation.RunID = uuid.New(), uuid.New()
	successor, err := executors.PrepareBotRunExecutor(ctx, reservation, admit)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.(sandbox.BotRunExecutorReadinessBackend).WaitBotRunExecutorReady(ctx, *successor); err != nil {
		t.Fatal(err)
	}
	if successor.ResourceID == physical.ResourceID {
		t.Fatal("UID reused")
	}
	if err := executors.RevokeBotRunExecutor(ctx, *physical); err == nil {
		t.Fatal("old UID deletion falsely confirmed replacement death")
	}
	check(reservation.CanonicalSessionID, `test "$(cat restored-marker)" = selected-generation`)
	if err := executors.RevokeBotRunExecutor(ctx, *successor); err != nil {
		t.Fatal(err)
	}
	if err := destroySession(ctx, reservation.CanonicalSessionID); err != nil {
		t.Fatal(err)
	}
	entered, release, delayed := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		_, e := executors.PrepareBotRunExecutor(ctx, reservation, func(op func() (*store.BotExecutorIdentity, error)) (*store.BotExecutorIdentity, error) {
			close(entered)
			select {
			case <-release:
				return nil, store.ErrBotConflict
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
		delayed <- e
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	close(release)
	if err := <-delayed; !errors.Is(err, store.ErrBotConflict) {
		t.Fatalf("revoked delayed submission: %v", err)
	}
	if got := kubectl("get", "pod", "-n", physical.Namespace, physical.ResourceName, "--ignore-not-found", "-o", "name"); got != "" {
		t.Fatalf("delayed submission created %s", got)
	}
	if err := b.(sandbox.BotHomeDeleteBackend).DeleteBotHome(ctx, target); err != nil {
		t.Fatal(err)
	}
	homes = homes[:len(homes)-1]
	// Reopen registry and factory, discarding the old pool and in-memory binding.
	b, reg = open()
	pool = sandbox.NewBackendPool(b, sandbox.ResourceLimits{}, reg)
	runtime.Manager = &launcher.BotHomeManager{Backend: b.(sandbox.BotHomeBackend), Pool: pool, Bots: runtime.Bots}
	registered, err := runtime.Manager.Ensure(runtime.Context, bot.HomeRequest{BotID: owner.ID, Scope: owner.Scope})
	if err != nil || registered != owner.Home {
		t.Fatalf("reopened registered home: %+v %v", registered, err)
	}
	reopened := &sandbox.BotHomeBinding{Scope: scope, Backend: sandbox.BackendKind(registered.Backend), Ref: registered.StorageKey}
	if !home.Equal(reopened) {
		t.Fatal("home changed after backend/registry reopen")
	}
	create(owner, reopened)
	check(ids[1], `test "$(cat marker)" = durable-marker && test ! -e /tmp/run-only`)
	create(otherOwner, other)
	check(ids[2], `test ! -e marker && test ! -e /tmp/run-only && printf other-bot > marker`)
	deleter := b.(sandbox.BotHomeDeleteBackend)
	if err := deleter.DeleteBotHome(ctx, home); err == nil {
		t.Fatal("attached home purge accepted")
	}
	check(ids[1], `test "$(cat marker)" = durable-marker`)
	destroy(ids[1])
	reader := b.(sandbox.BotHomeArtifactBackend)
	for _, path := range []string{"marker", "local-link"} {
		data, err := reader.ReadBotHomeArtifact(ctx, home, path, 14)
		if err != nil || string(data) != "durable-marker" {
			t.Fatalf("offline %s: %q %v", path, data, err)
		}
	}
	for _, path := range []string{"../etc/passwd", "/etc/passwd", "escape", "folder", "missing"} {
		data, err := reader.ReadBotHomeArtifact(ctx, home, path, 1024)
		if err == nil || len(data) != 0 {
			t.Fatalf("unsafe offline read %s: %q %v", path, data, err)
		}
	}
	if _, err := reader.ReadBotHomeArtifact(ctx, home, "marker", 3); err == nil {
		t.Fatal("oversized artifact accepted")
	}
	foreign := home.Clone()
	foreign.Ref = other.Ref
	if err := deleter.DeleteBotHome(ctx, foreign); err == nil {
		t.Fatal("foreign binding purge accepted")
	}
	if err := deleter.DeleteBotHome(ctx, home); err != nil {
		t.Fatal(err)
	}
	if err := deleter.DeleteBotHome(ctx, home); err != nil {
		t.Fatalf("idempotent purge: %v", err)
	}
	if _, err := reader.ReadBotHomeArtifact(ctx, home, "marker", 1024); err == nil {
		t.Fatal("purged artifact readable")
	}
	if _, err := b.(sandbox.BotHomeBackend).EnsureBotHome(ctx, scope); err == nil {
		t.Fatal("purged home reopened")
	}
	check(ids[2], `test "$(cat marker)" = other-bot`)
	// Shared retained claim survives run teardown and authorized scoped purge.
	kubectl("get", "pvc", "-n", e2eboot.SandboxNamespace(), os.Getenv("ASTONISH_E2E_HOMES_PVC"))
	t.Log("real Kubernetes: distinct pod UIDs; backend/registry reopened; HOME persisted without scratch; offline artifacts bounded; attached/foreign purge denied; scoped purge leaves other Bot and PVC intact")
}

func TestBotsLiveKubernetesAllModeRetainedLifecycle(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) { e2eboot.NewRetainedHomeLifecycle(t, scope).Run(t, false) })
	}
}

func TestBotsLiveKubernetesNoPythonScheduledContinuationDelegate(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) { e2eboot.NewRetainedHomeLifecycle(t, scope).Run(t, true) })
	}
}

func TestBotsLiveKubernetesTeamLifecycleExactDownloads(t *testing.T) {
	f := e2eboot.NewRetainedHomeLifecycle(t, store.BotScopeTeam)
	f.Run(t, true)
	f.StopAndBrowse(t)
}

// The cold backup tier must not accidentally count unsupported production
// Kubernetes/PostgreSQL archive support as success. It exercises stopped cold
// browsing first, then calls the production backup path and fails on refusal.
func TestBotsLiveKubernetesStoppedColdBrowseBackupRestore(t *testing.T) {
	f := e2eboot.NewRetainedHomeLifecycle(t, store.BotScopePersonal)
	f.Run(t, true)
	f.StopAndBrowse(t)
	f.ColdBackupRestore(t)
}
