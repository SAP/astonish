package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type executorPoolBackend struct {
	Backend
	prepares atomic.Int64
}

func (b *executorPoolBackend) PrepareBotRunExecutor(ctx context.Context, r store.BotExecutorReservation, commit BotExecutorCommit) (*store.BotExecutorIdentity, error) {
	b.prepares.Add(1)
	return commit(func() (*store.BotExecutorIdentity, error) {
		return &store.BotExecutorIdentity{Reservation: r, ResourceID: "physical"}, nil
	})
}
func (*executorPoolBackend) RevokeBotRunExecutor(context.Context, store.BotExecutorIdentity) error {
	return nil
}
func (*executorPoolBackend) VerifyBotRunExecutor(context.Context, store.BotExecutorIdentity) error {
	return nil
}
func (*executorPoolBackend) WaitBotRunExecutorReady(context.Context, store.BotExecutorIdentity) error {
	return nil
}
func TestBotExecutorPoolWithdrawnDiscardExact(t *testing.T) {
	b := &executorPoolBackend{}
	p := NewBackendPool(b, ResourceLimits{}).(*backendPool)
	bid := uuid.New()
	r := store.BotExecutorReservation{BotID: bid, RunID: uuid.New(), Fence: 1, WorkerID: "worker", Generation: uuid.New(), CanonicalSessionID: "home", Home: store.BotHomeBinding{Backend: "docker", StorageKey: "home"}, HomeScope: store.BotExecutorHomeScope{BotID: bid.String(), UserID: "user"}}
	commit := func(func() (*store.BotExecutorIdentity, error)) (*store.BotExecutorIdentity, error) {
		t.Fatal("discard submitted physical work")
		return nil, nil
	}
	if err := p.BindBotRunExecutor("home", r, commit); err != nil {
		t.Fatal(err)
	}
	old := p.GetOrCreate("home")
	p.Alias("child", "home")
	if err := p.DiscardBotRunExecutor(r); err != nil {
		t.Fatal(err)
	}
	if len(p.clients) != 0 || len(p.executors) != 0 || len(p.homes) != 0 || b.prepares.Load() != 0 {
		t.Fatal("exact local metadata remains")
	}
	if err := old.EnsureReady("home"); err == nil {
		t.Fatal("discarded client usable")
	}
	newer := r
	newer.Generation = uuid.New()
	if err := p.BindBotRunExecutor("home", newer, commit); err != nil {
		t.Fatal(err)
	}
	fresh := p.GetOrCreate("home")
	if err := p.DiscardBotRunExecutor(r); err != nil {
		t.Fatal(err)
	}
	if p.GetOrCreate("home") != fresh || p.executors["home"].reservation != newer {
		t.Fatal("old discard affected newer owner")
	}
}

func TestBotExecutorPoolDiscardJoinRetry(t *testing.T) {
	p := NewBackendPool(&executorPoolBackend{}, ResourceLimits{}).(*backendPool)
	r := store.BotExecutorReservation{CanonicalSessionID: "owner", Generation: uuid.New()}
	e := &botPoolExecutor{reservation: r}
	done := make(chan struct{})
	c := &backendNodeClient{executor: e, state: backendUnbound, attempt: &backendPrepareAttempt{done: done, cancel: func() {}}}
	p.clients["owner"] = c
	p.executors = map[string]*botPoolExecutor{"owner": e}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := p.discardBotRunExecutor(ctx, r); err == nil {
		t.Fatal("join failure hidden")
	}
	if p.clients["owner"] != c || p.executors["owner"] != e {
		t.Fatal("failed join lost retry metadata")
	}
	close(done)
	if err := p.DiscardBotRunExecutor(r); err != nil {
		t.Fatal(err)
	}
	if len(p.clients) != 0 || len(p.executors) != 0 {
		t.Fatal("joined metadata remains")
	}
}

func TestBotExecutorPoolAmbiguousSubmissionNoGenericRetry(t *testing.T) {
	b := &executorPoolBackend{}
	p := NewBackendPool(b, ResourceLimits{}).(*backendPool)
	bid := uuid.New()
	r := store.BotExecutorReservation{BotID: bid, RunID: uuid.New(), Fence: 1, WorkerID: "worker", Generation: uuid.New(), CanonicalSessionID: "home", Home: store.BotHomeBinding{Backend: "docker", StorageKey: "home"}, HomeScope: store.BotExecutorHomeScope{BotID: bid.String(), UserID: "user"}}
	commit := func(f func() (*store.BotExecutorIdentity, error)) (*store.BotExecutorIdentity, error) {
		_, _ = f()
		return nil, fmt.Errorf("ambiguous SQL commit")
	}
	if err := p.BindBotRunExecutor("home", r, commit); err != nil {
		t.Fatal(err)
	}
	c := p.GetOrCreate("home")
	p.Alias("child", "home")
	if err := c.EnsureReady("home"); err == nil {
		t.Fatal("ambiguous submission accepted")
	}
	if err := p.GetOrCreate("child").EnsureReady("child"); err == nil {
		t.Fatal("retry accepted")
	}
	if b.prepares.Load() != 1 {
		t.Fatalf("resubmitted %d times", b.prepares.Load())
	}
	newer := r
	newer.Generation = uuid.New()
	if err := p.BindBotRunExecutor("home", newer, commit); err == nil {
		t.Fatal("live binding replaced")
	}
	if err := p.ReleaseBotRunExecutor(store.BotExecutorIdentity{Reservation: r, ResourceID: "physical"}); err != nil {
		t.Fatal(err)
	}
	if err := p.BindBotRunExecutor("home", newer, commit); err != nil {
		t.Fatal(err)
	}
	fresh := p.GetOrCreate("home")
	if err := p.ReleaseBotRunExecutor(store.BotExecutorIdentity{Reservation: r, ResourceID: "physical"}); err != nil {
		t.Fatal(err)
	}
	if p.GetOrCreate("home") != fresh {
		t.Fatal("old release removed newer canonical client")
	}
}

// processNodeBackend exercises the actual node protocol, without importing or
// registering mock or contacting any external sandbox. Unused Backend methods
// deliberately remain unimplemented; this test starts with a bound client.
type processNodeBackend struct {
	Backend
	binary string
	home   string
	result *ExecResult
	state  *os.ProcessState
}

func (b *processNodeBackend) CreateSession(ctx context.Context, spec SessionSpec) (*Session, error) {
	return &Session{SessionID: spec.SessionID}, ctx.Err()
}

func (b *processNodeBackend) StartSession(ctx context.Context, _ string) error { return ctx.Err() }

func (b *processNodeBackend) SessionState(ctx context.Context, _ string) (SessionState, error) {
	return SessionStateRunning, ctx.Err()
}

func (b *processNodeBackend) WaitForSessionReady(ctx context.Context, _ string) error {
	return ctx.Err()
}

func (b *processNodeBackend) Exec(ctx context.Context, _ string, spec ExecSpec) (*ExecResult, error) {
	if len(spec.Command) != 2 || spec.Command[0] != "astonish" || spec.Command[1] != "node" {
		return nil, fmt.Errorf("unexpected command: %q", spec.Command)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, b.binary, spec.Command[1:]...)
	cmd.Dir = b.home
	cmd.Env = []string{"HOME=" + b.home, "XDG_CONFIG_HOME=" + b.home, "XDG_CACHE_HOME=" + b.home, "PATH=" + os.Getenv("PATH")}
	cmd.Stdin = spec.Stdin
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run() // Run waits/reaps the child, including cancellation failures.
	b.state = cmd.ProcessState
	if err != nil {
		return nil, fmt.Errorf("node subprocess: %w; stderr=%s", err, stderr.String())
	}
	b.result = &ExecResult{ExitCode: cmd.ProcessState.ExitCode(), Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}
	return b.result, nil
}

func TestBackendNodeLargeResultProcess(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "astonish")
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	build := exec.CommandContext(ctx, "go", "build", "-o", binary, ".")
	build.Dir = filepath.Join("..", "..") // Build the root CLI, not a test protocol surrogate.
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build root CLI: %v\n%s", err, output)
	}

	// One UTF-8 line remains below read_file's own 256 KiB output cap while
	// producing an NDJSON response well above Scanner's default 64 KiB limit.
	content := strings.Repeat("héllo 世界 🌍 ", 6000)
	path := filepath.Join(dir, "large.txt")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	backend := &processNodeBackend{binary: binary, home: dir}
	client := &backendNodeClient{backend: backend, sessionID: "large-result-test", state: backendReady}
	result, err := client.Call("large-result-test", "read_file", map[string]interface{}{"path": path, "force": true})
	if err != nil {
		t.Fatalf("read_file via real node process: %v", err)
	}
	if backend.state == nil || !backend.state.Success() || backend.result == nil || backend.result.ExitCode != 0 {
		t.Fatal("node subprocess did not exit cleanly")
	}
	if len(backend.result.Stdout) <= 64*1024 || !bytes.HasPrefix(backend.result.Stdout, []byte("{\"ready\":true}\n")) {
		t.Fatal("expected real ready frame and >64 KiB response")
	}
	var got struct {
		Content    string `json:"content"`
		TotalLines int    `json:"total_lines"`
		Truncated  bool   `json:"truncated"`
	}
	if err := json.Unmarshal(result, &got); err != nil {
		t.Fatalf("decode read_file result: %v", err)
	}
	// read_file intentionally prefixes each line with its line number.
	if got.Content != "1: "+content || got.TotalLines != 1 || got.Truncated {
		t.Fatalf("read_file content changed: got %d bytes, want %d; lines=%d truncated=%v", len(got.Content), len(content)+3, got.TotalLines, got.Truncated)
	}
	t.Logf("real node read_file: %d file bytes, %d stdout bytes, exact UTF-8 content, exit=%d", len(content), len(backend.result.Stdout), backend.result.ExitCode)
}

func TestBackendPool_Alias(t *testing.T) {
	// Use a nil backend — we only test pool-level aliasing, not Exec.
	pool := &backendPool{
		clients: make(map[string]*backendNodeClient),
	}

	parentID := "parent-session-111"
	childID := "child-session-222"

	// Pre-populate the parent client.
	parentClient := &backendNodeClient{}
	pool.clients[parentID] = parentClient

	// Alias child → parent.
	pool.Alias(childID, parentID)

	// GetOrCreate(child) should return the same client as the parent.
	got := pool.GetOrCreate(childID)
	if got != parentClient {
		t.Fatalf("Alias: GetOrCreate(child) returned %p, want %p (parent)", got, parentClient)
	}

	// GetOrCreate(parent) should still return the parent.
	gotParent := pool.GetOrCreate(parentID)
	if gotParent != parentClient {
		t.Fatalf("Alias: GetOrCreate(parent) returned %p, want %p", gotParent, parentClient)
	}
}

func TestBackendPool_Alias_NoOpWhenParentMissing(t *testing.T) {
	pool := &backendPool{
		clients: make(map[string]*backendNodeClient),
	}

	// Alias with no parent in pool — should be a no-op.
	pool.Alias("child", "nonexistent-parent")

	if _, ok := pool.clients["child"]; ok {
		t.Fatal("Alias should not create an entry when parent is missing")
	}
}

func TestBackendPool_Alias_NoOpAfterCleanup(t *testing.T) {
	pool := &backendPool{
		clients: make(map[string]*backendNodeClient),
	}

	parentClient := &backendNodeClient{}
	pool.clients["parent"] = parentClient

	// Close the pool.
	pool.closed = true

	pool.Alias("child", "parent")

	// Should not have created the alias because pool is closed.
	if _, ok := pool.clients["child"]; ok {
		t.Fatal("Alias should not create an entry when pool is closed")
	}
}

func TestBackendPool_Alias_EmptyIDs(t *testing.T) {
	pool := &backendPool{
		clients: make(map[string]*backendNodeClient),
	}

	parentClient := &backendNodeClient{}
	pool.clients["parent"] = parentClient

	// Empty child — no-op.
	pool.Alias("", "parent")
	if len(pool.clients) != 1 {
		t.Fatal("empty child should not add entry")
	}

	// Empty parent — no-op.
	pool.Alias("child", "")
	if len(pool.clients) != 1 {
		t.Fatal("empty parent should not add entry")
	}
}

type legacyReadinessClient struct {
	ToolNodeClient
	id  string
	err error
}

func (c *legacyReadinessClient) EnsureReady(id string) error { c.id = id; return c.err }

type ownedReadinessClient struct {
	legacyReadinessClient
	owner string
	ctx   context.Context
}

func (c *ownedReadinessClient) SandboxSessionID() string { return c.owner }
func (c *ownedReadinessClient) EnsureReadyContext(ctx context.Context, id string) error {
	c.ctx, c.id = ctx, id
	return c.err
}

func TestCanonicalSessionID(t *testing.T) {
	var typedNil *ownedReadinessClient
	for _, tt := range []struct {
		name   string
		client ToolNodeClient
		want   string
	}{
		{"nil", nil, "logical"},
		{"typed nil", typedNil, "logical"},
		{"legacy", &legacyReadinessClient{}, "logical"},
		{"empty owner", &ownedReadinessClient{}, "logical"},
		{"owned", &ownedReadinessClient{owner: "physical"}, "physical"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := CanonicalSessionID(tt.client, "logical"); got != tt.want {
				t.Fatalf("owner = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestReadinessHelper(t *testing.T) {
	if err := EnsureToolClientReady(context.Background(), nil, "logical"); err == nil {
		t.Fatal("nil client accepted")
	}
	var typedNil *ownedReadinessClient
	if err := EnsureToolClientReady(context.Background(), typedNil, "logical"); err == nil {
		t.Fatal("typed nil accepted")
	}
	failure := fmt.Errorf("readiness failure")
	legacy := &legacyReadinessClient{err: failure}
	if err := EnsureToolClientReady(context.Background(), legacy, "logical"); err != failure || legacy.id != "logical" {
		t.Fatalf("legacy fallback: %v, %q", err, legacy.id)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	owned := &ownedReadinessClient{owner: "physical"}
	if err := EnsureToolClientReady(ctx, owned, "logical"); err != nil || owned.id != "physical" || owned.ctx != ctx {
		t.Fatalf("context ownership forwarding: %v, %+v", err, owned)
	}
	cancel()
	owned.id = ""
	if err := EnsureToolClientReady(ctx, owned, "logical"); err != context.Canceled || owned.id != "" {
		t.Fatalf("cancelled readiness caused side effect: %v", err)
	}
}

func TestBackendNodeReadinessDirectFirstBindOwner(t *testing.T) {
	c := newBackendNodeClient(&processNodeBackend{}, "default", nil, "", ResourceLimits{}, nil)
	c.BindSession("parent")
	if err := c.EnsureReady("child"); err != nil {
		t.Fatal(err)
	}
	if got := c.SandboxSessionID(); got != "parent" {
		t.Fatalf("owner = %q", got)
	}
	c.discard()
	if err := c.EnsureReady("child"); err == nil {
		t.Fatal("discarded client became ready")
	}
}

// These fakes attest revocation explicitly; production backends without that
// separate receipt must destroy even after successful descendant termination.
type lifecyclePoolBackend struct {
	Backend
	acquires, destroys, stops atomic.Int64
	token                     ComputeRunToken
	previous                  *ComputeRunToken
}

func (*lifecyclePoolBackend) Kind() BackendKind { return BackendKind("docker") }
func (b *lifecyclePoolBackend) AcquireComputeRun(_ context.Context, _ string, _ SessionSpec, t ComputeRunToken, prev *ComputeRunToken) error {
	b.acquires.Add(1)
	b.token = t
	b.previous = prev
	return nil
}
func (*lifecyclePoolBackend) TerminateComputeRun(context.Context, string, ComputeRunToken) error {
	return nil
}
func (b *lifecyclePoolBackend) DestroyComputeRun(context.Context, string, ComputeRunToken) error {
	b.destroys.Add(1)
	return nil
}
func (b *lifecyclePoolBackend) StopComputeRun(context.Context, string, ComputeRunToken) error {
	b.stops.Add(1)
	return nil
}
func (*lifecyclePoolBackend) BindComputeRunContext(ctx context.Context, _ ComputeRunToken) context.Context {
	return ctx
}
func (*lifecyclePoolBackend) Exec(ctx context.Context, _ string, _ ExecSpec) (*ExecResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &ExecResult{Stdout: []byte("{\"id\":\"1\",\"result\":{\"ok\":true}}\n")}, nil
}

type verifiedLifecyclePoolBackend struct{ *lifecyclePoolBackend }

func (*verifiedLifecyclePoolBackend) VerifyComputeRunRevoked(context.Context, string, ComputeRunToken) error {
	return nil
}
func bindLifecyclePool(t *testing.T, b Backend, now func() time.Time) (*backendPool, string) {
	t.Helper()
	p := NewBackendPool(b, ResourceLimits{}).(*backendPool)
	if err := p.ConfigureComputeLifecycle(BackendPoolComputeConfig{IdleTimeout: time.Hour, CleanupTimeout: time.Second, Now: now}); err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	binding := store.FileStorageBinding{Version: 1, Adapter: store.SharedFilesV1, BackendID: "docker", StorageInstanceID: "volume", OrgID: "local", ResourceScope: store.FileResourceUser, OwnerID: "alice", ResourceID: id, Generation: uuid.NewString()}
	if err := p.BindSessionWorkspace(id, binding); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Cleanup)
	return p, id
}

type canonicalCommandPoolBackend struct {
	*verifiedLifecyclePoolBackend
	command []string
}

func (b *canonicalCommandPoolBackend) Exec(ctx context.Context, id string, spec ExecSpec) (*ExecResult, error) {
	b.command = append([]string(nil), spec.Command...)
	return b.verifiedLifecyclePoolBackend.Exec(ctx, id, spec)
}
func (*canonicalCommandPoolBackend) CreateSession(ctx context.Context, spec SessionSpec) (*Session, error) {
	return &Session{SessionID: spec.SessionID}, ctx.Err()
}
func (*canonicalCommandPoolBackend) StartSession(ctx context.Context, _ string) error {
	return ctx.Err()
}
func (*canonicalCommandPoolBackend) SessionState(ctx context.Context, _ string) (SessionState, error) {
	return SessionStateRunning, ctx.Err()
}
func (*canonicalCommandPoolBackend) WaitForSessionReady(ctx context.Context, _ string) error {
	return ctx.Err()
}

func TestComputeLifecyclePoolCanonicalManagedNodeCommand(t *testing.T) {
	backend := &canonicalCommandPoolBackend{verifiedLifecyclePoolBackend: &verifiedLifecyclePoolBackend{&lifecyclePoolBackend{}}}
	p, id := bindLifecyclePool(t, backend, time.Now)
	lease, err := p.AcquireRun(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.GetOrCreate(id).Call(id, "test", nil); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(backend.command, " "); got != "/usr/local/bin/astonish node" {
		t.Fatalf("managed command = %q; must use canonical absolute workload binary", got)
	}
	if err := p.ReleaseRun(context.Background(), id, lease.Token); err != nil {
		t.Fatal(err)
	}
	// Unbound legacy execution retains its historical PATH-selected command.
	legacy := newBackendNodeClient(backend, "default", nil, "", ResourceLimits{}, nil)
	defer legacy.discard()
	if _, err := legacy.Call("legacy", "test", nil); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(backend.command, " "); got != "astonish node" {
		t.Fatalf("legacy command = %q; historical dispatch changed", got)
	}
}

func TestComputeLifecyclePoolExplicitAdmissionAndStaleView(t *testing.T) {
	backend := &verifiedLifecyclePoolBackend{&lifecyclePoolBackend{}}
	p, id := bindLifecyclePool(t, backend, time.Now)
	before := p.GetOrCreate(id)
	before.BindSession(id)
	if err := before.EnsureReady(id); err == nil || backend.acquires.Load() != 0 {
		t.Fatal("readiness implicitly admitted compute")
	}
	lease, err := p.AcquireRun(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := before.Call(id, "test", nil); err == nil {
		t.Fatal("pre-admission view refreshed its epoch")
	}
	old := p.GetOrCreate(id)
	if _, err := old.Call(id, "test", nil); err != nil {
		t.Fatal(err)
	}
	if err := p.ReleaseRun(context.Background(), id, lease.Token); err != nil {
		t.Fatal(err)
	}
	if err := old.EnsureReady(id); err == nil {
		t.Fatal("sealed readiness resumed")
	}
	next, err := p.AcquireRun(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if next.Token.Incarnation != lease.Token.Incarnation || next.Token.Epoch <= lease.Token.Epoch {
		t.Fatal("bad warm handoff")
	}
	if _, err := old.Call(id, "test", nil); err == nil {
		t.Fatal("stale tool reached successor")
	}
	if err := p.CancelRun(context.Background(), id, lease.Token); err == nil {
		t.Fatal("stale cancel accepted")
	}
	if err := p.CancelRun(context.Background(), id, next.Token); err != nil {
		t.Fatal(err)
	}
	if backend.destroys.Load() != 1 {
		t.Fatal("cancellation retained authority")
	}
}
func TestComputeLifecyclePoolRequiresRevocationReceipt(t *testing.T) {
	backend := &lifecyclePoolBackend{}
	p, id := bindLifecyclePool(t, backend, time.Now)
	lease, err := p.AcquireRun(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.ReleaseRun(context.Background(), id, lease.Token); !errors.Is(err, ErrComputeContainmentUnsupported) {
		t.Fatalf("release: %v", err)
	}
	if backend.destroys.Load() != 1 {
		t.Fatal("missing receipt retained compute")
	}
}
func TestComputeLifecyclePoolIdleClockBusyAndShutdownJoin(t *testing.T) {
	backend := &verifiedLifecyclePoolBackend{&lifecyclePoolBackend{}}
	var clock atomic.Int64
	clock.Store(time.Now().Unix())
	p, id := bindLifecyclePool(t, backend, func() time.Time { return time.Unix(clock.Load(), 0) })
	lease, err := p.AcquireRun(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	clock.Add(7200)
	if err := p.EvictIdleRuns(context.Background()); err != nil {
		t.Fatal(err)
	}
	if backend.stops.Load() != 0 {
		t.Fatal("model wait idle evicted")
	}
	if err := p.ReleaseRun(context.Background(), id, lease.Token); err != nil {
		t.Fatal(err)
	}
	clock.Add(7200)
	if err := p.EvictIdleRuns(context.Background()); err != nil {
		t.Fatal(err)
	}
	if backend.stops.Load() != 1 {
		t.Fatal("idle compute not stopped")
	}
	lease, err = p.AcquireRun(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	op, finish, err := p.RunContext(context.Background(), id, lease)
	if err != nil {
		t.Fatal(err)
	}
	joined := make(chan error, 1)
	go func() { joined <- p.Shutdown(context.Background()) }()
	<-op.Done()
	select {
	case <-joined:
		t.Fatal("shutdown did not join active operation")
	default:
	}
	finish()
	if err := <-joined; err != nil {
		t.Fatal(err)
	}
	if p.GetOrCreate(id) != nil {
		t.Fatal("shutdown admitted successor")
	}
}

func TestComputeLifecyclePoolRejectsForgedHostScope(t *testing.T) {
	backend := &verifiedLifecyclePoolBackend{&lifecyclePoolBackend{}}
	p, id := bindLifecyclePool(t, backend, time.Now)
	lease, err := p.AcquireRun(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	forged, err := NewComputeRunScope(context.Background(), lease.Token)
	if err != nil {
		t.Fatal(err)
	}
	ctx, finish, err := p.RunContext(context.Background(), id, ComputeLease{Token: lease.Token, Scope: forged})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- p.CancelRun(context.Background(), id, lease.Token) }()
	// Caller-provided Scope is never trusted. Cancellation must cancel and join
	// the controller's actual registered scope, even if the caller supplied another.
	<-ctx.Done()
	select {
	case <-done:
		t.Fatal("forged scope bypassed host join")
	default:
	}
	finish()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestNodeCallTimeout(t *testing.T) {
	cases := []struct {
		name string
		tool string
		args map[string]interface{}
		want time.Duration
	}{
		{"other tool", "read_file", map[string]interface{}{"timeout": float64(900)}, backendExecTimeout},
		{"no timeout", "shell_command", map[string]interface{}{"command": "ls"}, backendExecTimeout},
		{"short", "shell_command", map[string]interface{}{"timeout": float64(120)}, backendExecTimeout},
		{"long", "shell_command", map[string]interface{}{"timeout": float64(720)}, 780 * time.Second},
		{"int", "shell_command", map[string]interface{}{"timeout": 400}, 460 * time.Second},
		{"cap", "shell_command", map[string]interface{}{"timeout": float64(99999)}, nodeCallMaxTimeout},
		{"background", "shell_command", map[string]interface{}{"timeout": float64(900), "background": true}, backendExecTimeout},
		{"nil args", "shell_command", nil, backendExecTimeout},
	}
	for _, c := range cases {
		if got := nodeCallTimeout(c.tool, c.args); got != c.want {
			t.Errorf("%s: got %s want %s", c.name, got, c.want)
		}
	}
}

func TestBackendPoolSessionLimitsOverride(t *testing.T) {
	pool := NewBackendPool(&executorPoolBackend{}, ResourceLimits{CPUs: 2, MemoryMiB: 2048, PIDs: 512}).(*backendPool)
	if got := PoolDefaultLimits(pool); got.CPUs != 2 || got.MemoryMiB != 2048 {
		t.Fatalf("PoolDefaultLimits = %+v", got)
	}
	SetPoolSessionLimits(pool, "s1", ResourceLimits{MemoryMiB: 4096})
	c := pool.GetOrCreate("s1").(*backendNodeClient)
	if c.limits.MemoryMiB != 4096 || c.limits.CPUs != 2 || c.limits.PIDs != 512 {
		t.Fatalf("override limits = %+v", c.limits)
	}
	other := pool.GetOrCreate("s2").(*backendNodeClient)
	if other.limits.MemoryMiB != 2048 {
		t.Fatalf("default limits = %+v", other.limits)
	}
	// Changing the override updates the existing client for later recreates.
	SetPoolSessionLimits(pool, "s1", ResourceLimits{CPUs: 3})
	c.mu.Lock()
	got := c.limits
	c.mu.Unlock()
	if got.CPUs != 3 || got.MemoryMiB != 2048 {
		t.Fatalf("updated limits = %+v", got)
	}
	// Non-pool values are a no-op.
	SetPoolSessionLimits(nil, "s1", ResourceLimits{CPUs: 1})
	if PoolDefaultLimits(nil) != (ResourceLimits{}) {
		t.Fatal("nil pool should report zero limits")
	}
}
