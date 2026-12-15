package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

// recoveryAdmissionStore is the only substitute: it records the run's single
// durable admission. Backend, file service, overlay and containers are real.
type recoveryAdmissionStore struct {
	mu        sync.Mutex
	admission *store.BotExecutorAdmission
	commits   int
}

func (s *recoveryAdmissionStore) WithBotRunExecutorAdmissionCommit(_ context.Context, r store.BotExecutorReservation, intent store.BotExecutorSubmissionIntent, fn func(store.BotExecutorAdmission) (*store.BotExecutorIdentity, error)) (*store.BotExecutorIdentity, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.commits++
	a := store.BotExecutorAdmission{Reservation: r, Epoch: 1, OperationID: uuid.New(), Intent: intent}
	id, err := fn(a)
	if err == nil {
		s.admission = &a
	}
	return id, err
}

func (s *recoveryAdmissionStore) GetBotRunExecutorAdmission(_ context.Context, bot store.BotID, run store.RunID, fence int64) (*store.BotExecutorAdmission, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.admission == nil || s.admission.Reservation.BotID != bot || s.admission.Reservation.RunID != run || s.admission.Reservation.Fence != fence {
		return nil, store.ErrBotNotFound
	}
	a := *s.admission
	return &a, nil
}

type recoveryFixture struct {
	t         *testing.T
	ctx       context.Context
	backend   sandbox.Backend
	pool      sandbox.ToolNodePool
	files     sandbox.BotHomeFilesBackend
	home      *sandbox.BotHomeBinding
	id        string
	admission *recoveryAdmissionStore
	lease     sandbox.ComputeLease
}

func recoveryDocker(t *testing.T, args ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func freeLoopbackPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// newRecoveryFixture starts a real Docker Bot run: an owned file service and
// shared volume, a Bot Home mounted at /workspace, the run's durable admission
// and an admitted compute incarnation.
func newRecoveryFixture(t *testing.T, limits sandbox.ResourceLimits) *recoveryFixture {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("real Docker required")
	}
	if _, err := recoveryDocker(t, "version", "--format", "{{.Server.Version}}"); err != nil {
		t.Skip("Docker daemon unavailable")
	}
	image := os.Getenv("ASTONISH_SANDBOX_IMAGE")
	if image == "" {
		image = "ghcr.io/sap/astonish-sandbox-base:latest"
	}
	layers := os.Getenv("ASTONISH_BOT_HOME_TEST_LAYERS")
	if layers == "" {
		home, _ := os.UserHomeDir()
		layers = filepath.Join(home, "Library", "Application Support", "astonish", "sandbox", "layers")
	}
	if _, err := recoveryDocker(t, "image", "inspect", "--format", "{{.Id}}", image); err != nil {
		t.Skipf("sandbox image %s not present locally", image)
	}
	if info, err := os.Stat(filepath.Join(layers, sandbox.BaseTemplateID)); err != nil || !info.IsDir() {
		t.Skipf("base layer missing under %s", layers)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", wd)
	root := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	t.Cleanup(cancel)

	nonce := strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
	instance, volume, container := "recovery-"+nonce, "astonish-recovery-files-"+nonce, "astonish-recovery-files-"+nonce
	keyFile := filepath.Join(root, "file.key")
	if err := os.WriteFile(keyFile, []byte(strings.Repeat("k", 48)), 0o600); err != nil {
		t.Fatal(err)
	}
	fcfg := config.FileServiceDeploymentConfig{Enabled: true, StorageInstanceID: instance, Audience: "astonish-files", SigningKeyFile: keyFile, Docker: config.FileServiceDockerConfig{Managed: true, Image: image, Volume: volume, ContainerName: container, Port: freeLoopbackPort(t), Entrypoint: "/usr/local/bin/astonish-host"}}
	t.Cleanup(func() {
		_, _ = recoveryDocker(t, "rm", "-f", container)
		_, _ = recoveryDocker(t, "volume", "rm", "-f", volume)
	})
	runtime, err := InitializeFileService(ctx, fcfg)
	if err != nil {
		t.Fatalf("file service: %v", err)
	}
	t.Cleanup(runtime.Close)

	st, err := sandbox.NewLocalSessionStore(filepath.Join(root, "registry"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := sandbox.NewBackend(sandbox.BackendFactoryConfig{Kind: sandbox.BackendKindDocker, Sessions: sandbox.NewSessionRegistryFromStore(st), Docker: sandbox.DockerRuntimeConfig{SandboxImage: image, LayersDir: layers, UppersDir: filepath.Join(root, "uppers"), OverlayMode: "fuse"}})
	if err != nil {
		t.Fatal(err)
	}
	b.(interface {
		SetFileService(*sandbox.FileServiceClient, string, string, string, []byte)
	}).SetFileService(runtime.Client, runtime.StorageInstanceID, runtime.Audience, volume, runtime.key)

	org := "recovery-" + nonce
	scope := sandbox.BotHomeScope{OrgID: org, TeamID: "team", UserID: uuid.NewString(), BotID: uuid.NewString()}
	id := uuid.NewString()
	home, err := b.(sandbox.BotHomeOwnedSessionBackend).EnsureBotHomeOwnedSession(ctx, scope, store.BotScopePersonal, id)
	if err != nil {
		t.Fatalf("ensure home: %v", err)
	}
	pool := sandbox.NewBackendPool(b, limits)
	t.Cleanup(func() {
		c, stop := context.WithTimeout(context.Background(), 90*time.Second)
		defer stop()
		if p, ok := pool.(sandbox.ComputeRunPool); ok {
			_ = p.Shutdown(c)
		}
		pool.Cleanup()
		out, _ := recoveryDocker(t, "ps", "-aq", "--filter", "label=astonish.session_id="+id)
		for _, cid := range strings.Fields(out) {
			_, _ = recoveryDocker(t, "rm", "-fv", cid)
		}
		_, _ = recoveryDocker(t, "volume", "rm", "-f", "astonish-session-"+id[:20]+"-overlay")
		_ = b.DestroySession(c, id)
		_ = b.(sandbox.BotHomeDeleteBackend).DeleteBotHome(c, home)
		_ = b.DeleteOrgNetwork(c, org)
	})
	if err := b.(sandbox.BotHomeSessionBinder).BindBotHomeSession(home, id); err != nil {
		t.Fatal(err)
	}
	if err := sandbox.BindBotHome(pool, id, home); err != nil {
		t.Fatal(err)
	}
	botID, err := uuid.Parse(scope.BotID)
	if err != nil {
		t.Fatal(err)
	}
	reservation := store.BotExecutorReservation{BotID: botID, RunID: uuid.New(), Fence: 7, WorkerID: "recovery-worker", Home: store.BotHomeBinding{ID: uuid.New(), BotID: botID, Scope: store.BotScopePersonal, Backend: string(sandbox.BackendKindDocker), StorageKey: home.Ref, Revision: 1}, Generation: uuid.New(), CanonicalSessionID: id, HomeScope: store.BotExecutorHomeScope{OrgID: scope.OrgID, TeamID: scope.TeamID, UserID: scope.UserID, BotID: scope.BotID}}
	admission := &recoveryAdmissionStore{}
	if err := pool.(sandbox.BotComputeAdmissionPool).BindBotComputeAdmission(ctx, id, reservation, admission); err != nil {
		t.Fatalf("bind admission: %v", err)
	}
	pool.GetOrCreateWithTemplate(id, sandbox.BaseTemplateID)
	lease, err := pool.(sandbox.ComputeRunPool).AcquireRun(ctx, id)
	if err != nil {
		t.Fatalf("acquire run: %v", err)
	}
	return &recoveryFixture{t: t, ctx: ctx, backend: b, pool: pool, files: b.(sandbox.BotHomeFilesBackend), home: home, id: id, admission: admission, lease: lease}
}

func (f *recoveryFixture) call(tool string, args map[string]any) (map[string]any, error) {
	f.t.Helper()
	raw, err := f.pool.GetOrCreate(f.id).Call(f.id, tool, args)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return out, nil
}

func (f *recoveryFixture) shell(command string) (string, error) {
	f.t.Helper()
	out, err := f.call("shell_command", map[string]any{"command": command})
	if err != nil {
		return "", err
	}
	stdout, _ := out["stdout"].(string)
	return strings.TrimSpace(strings.ReplaceAll(stdout, "\r\n", "\n")), nil
}

func (f *recoveryFixture) physical() string {
	f.t.Helper()
	out, err := recoveryDocker(f.t, "ps", "-q", "--no-trunc", "--filter", "label=astonish.session_id="+f.id)
	if err != nil {
		f.t.Fatalf("docker ps: %s %v", out, err)
	}
	return strings.TrimSpace(out)
}

// seed writes one file into the Bot's stored files (/workspace) and one into
// the overlay (/root), then proves both are visible.
func (f *recoveryFixture) seed() {
	f.t.Helper()
	if out, err := f.shell("mkdir -p /workspace/outputs && echo stored > /workspace/outputs/x.txt && echo overlay > /root/keep.txt && ls /workspace"); err != nil {
		f.t.Fatalf("seed: %v", err)
	} else if !strings.Contains(out, "outputs") {
		f.t.Fatalf("/workspace is not the Bot's file storage: %q", out)
	}
}

func (f *recoveryFixture) expectReplaced(err error) {
	f.t.Helper()
	var replaced *sandbox.ComputeReplacedError
	if !errors.As(err, &replaced) || !errors.Is(err, sandbox.ErrComputeReplaced) {
		f.t.Fatalf("expected compute replacement, got %v", err)
	}
	f.t.Logf("compute replaced: cause=%s processes=%d", replaced.Cause, replaced.Processes)
}

// verifyContinuity proves the replacement container kept the overlay and the
// stored files, the stored file is readable without compute, and the run kept
// its single durable admission.
func (f *recoveryFixture) verifyContinuity(before string) {
	f.t.Helper()
	out, err := f.shell("cat /workspace/outputs/x.txt /root/keep.txt")
	if err != nil {
		f.t.Fatalf("call after replacement: %v", err)
	}
	if out != "stored\noverlay" {
		f.t.Fatalf("files lost across replacement: %q", out)
	}
	if after := f.physical(); after == "" || after == before {
		f.t.Fatalf("no fresh container: before=%s after=%s", before, after)
	}
	page, err := f.files.ListBotHomeFiles(f.ctx, f.home, "outputs", "", 10)
	if err != nil || len(page.Entries) != 1 || page.Entries[0].Path != "outputs/x.txt" {
		f.t.Fatalf("stored file not visible through the file service: %+v %v", page, err)
	}
	f.admission.mu.Lock()
	commits := f.admission.commits
	f.admission.mu.Unlock()
	if commits != 1 {
		f.t.Fatalf("replacement must reuse the run admission; commits=%d", commits)
	}
}

func TestBotComputeRecoveryDocker(t *testing.T) {
	t.Run("kill", func(t *testing.T) {
		f := newRecoveryFixture(t, sandbox.ResourceLimits{})
		f.seed()
		before := f.physical()
		if out, err := recoveryDocker(t, "kill", before); err != nil {
			t.Fatalf("docker kill: %s %v", out, err)
		}
		_, err := f.shell("echo after-kill")
		f.expectReplaced(err)
		f.verifyContinuity(before)
	})
	t.Run("kill-during-call", func(t *testing.T) {
		f := newRecoveryFixture(t, sandbox.ResourceLimits{})
		f.seed()
		before := f.physical()
		go func() {
			time.Sleep(3 * time.Second)
			_, _ = recoveryDocker(t, "kill", before)
		}()
		_, err := f.shell("sleep 30; echo finished")
		f.expectReplaced(err)
		f.verifyContinuity(before)
	})
	t.Run("hung", func(t *testing.T) {
		f := newRecoveryFixture(t, sandbox.ResourceLimits{})
		f.seed()
		before := f.physical()
		if out, err := recoveryDocker(t, "pause", before); err != nil {
			t.Fatalf("docker pause: %s %v", out, err)
		}
		_, err := f.shell("echo after-pause")
		f.expectReplaced(err)
		f.verifyContinuity(before)
	})
	t.Run("process_limit", func(t *testing.T) {
		f := newRecoveryFixture(t, sandbox.ResourceLimits{PIDs: 64})
		f.seed()
		before := f.physical()
		_, _ = f.call("shell_command", map[string]any{"command": "for i in $(seq 600); do sleep 300 & done; wait", "background": true})
		var err error
		deadline := time.Now().Add(90 * time.Second)
		for time.Now().Before(deadline) {
			_, err = f.shell("echo probe")
			if err != nil {
				break
			}
			time.Sleep(time.Second)
		}
		var replaced *sandbox.ComputeReplacedError
		if !errors.As(err, &replaced) {
			t.Fatalf("process exhaustion not replaced: %v", err)
		}
		// Usually the saturated container is classified process_limit with its
		// count. Occasionally the exhaustion also kills the container's init
		// before the count is read; that is still lost compute and replaced.
		if replaced.Cause == sandbox.ComputeLostProcessLimit && replaced.Processes == 0 {
			t.Fatalf("process_limit without a process count")
		}
		if replaced.Cause != sandbox.ComputeLostProcessLimit {
			t.Logf("container died during exhaustion; cause=%s", replaced.Cause)
		}
		t.Logf("process exhaustion replaced: cause=%s processes=%d", replaced.Cause, replaced.Processes)
		f.verifyContinuity(before)
	})
}
