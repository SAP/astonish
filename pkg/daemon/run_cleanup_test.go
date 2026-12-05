package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/sandbox/mock"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"github.com/google/uuid"
)

func TestCleanupCyclePreservesLiveSession(t *testing.T) {
	mb, registry, deps := cleanupTestDeps(t, "live-session")
	logger, logPath := cleanupTestLogger(t)

	runCleanupCycle(context.Background(), cleanupTestConfig(), func(context.Context) (map[string]bool, error) {
		return map[string]bool{"live-session": true}, nil
	}, nil, logger, deps)

	if calls := mb.DestroySessionCalls(); len(calls) != 0 {
		t.Fatalf("DestroySession calls = %v, want none", calls)
	}
	assertCleanupLogContains(t, logger, logPath, "live=1 pruned=0")
	if got := registry.Get("live-session"); got == nil {
		t.Fatal("live registry entry was removed")
	}
}

func TestCleanupCycleAuthoritativeEmptyPrunesOrphan(t *testing.T) {
	mb, _, deps := cleanupTestDeps(t, "orphan-session")
	logger, logPath := cleanupTestLogger(t)

	runCleanupCycle(context.Background(), cleanupTestConfig(), func(context.Context) (map[string]bool, error) {
		return map[string]bool{}, nil
	}, nil, logger, deps)

	if calls := mb.DestroySessionCalls(); len(calls) != 1 || calls[0] != "orphan-session" {
		t.Fatalf("DestroySession calls = %v, want [orphan-session]", calls)
	}
	assertCleanupLogContains(t, logger, logPath, "live=0 pruned=1")
}

func TestCleanupCycleEnumerationFailureSkipsThenHealthyCyclePrunes(t *testing.T) {
	mb, _, deps := cleanupTestDeps(t, "retry-orphan")
	logger, logPath := cleanupTestLogger(t)

	runCleanupCycle(context.Background(), cleanupTestConfig(), func(context.Context) (map[string]bool, error) {
		return nil, errors.New("tenant scan failed")
	}, nil, logger, deps)
	if calls := mb.DestroySessionCalls(); len(calls) != 0 {
		t.Fatalf("DestroySession calls after failed enumeration = %v, want none", calls)
	}
	assertCleanupLogContains(t, logger, logPath, "Skipped orphan pruning")

	runCleanupCycle(context.Background(), cleanupTestConfig(), func(context.Context) (map[string]bool, error) {
		return map[string]bool{}, nil
	}, nil, logger, deps)
	if calls := mb.DestroySessionCalls(); len(calls) != 1 || calls[0] != "retry-orphan" {
		t.Fatalf("DestroySession calls after healthy retry = %v, want [retry-orphan]", calls)
	}
	assertCleanupLogContains(t, logger, logPath, "pruned=1")
}

func cleanupTestDeps(t *testing.T, sessionID string) (*mock.MockBackend, *sandbox.SessionRegistry, cleanupCycleDeps) {
	t.Helper()
	st, err := sandbox.NewLocalSessionStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewLocalSessionStore: %v", err)
	}
	registry := sandbox.NewSessionRegistryFromStore(st)
	if err := registry.Put(sessionID, "pod-"+sessionID, "@base"); err != nil {
		t.Fatalf("registry.Put: %v", err)
	}
	mb := mock.New()
	if _, err := mb.CreateSession(context.Background(), sandbox.SessionSpec{SessionID: sessionID}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	return mb, registry, cleanupCycleDeps{
		loadConfig: func() (*config.AppConfig, error) { return nil, errors.New("use supplied config") },
		backend: func(*config.AppConfig) (sandbox.Backend, func(), error) {
			return mb, nil, nil
		},
		registry: func() (*sandbox.SessionRegistry, error) { return registry, nil },
	}
}

func cleanupTestConfig() *config.AppConfig {
	enabled := true
	return &config.AppConfig{Sandbox: config.SandboxConfig{Enabled: &enabled}}
}

func cleanupTestLogger(t *testing.T) (*Logger, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cleanup.log")
	logger, err := NewLogger(path)
	if err != nil {
		t.Fatalf("NewLogger: %v", err)
	}
	t.Cleanup(func() { _ = logger.Close() })
	return logger, path
}

func assertCleanupLogContains(t *testing.T, logger *Logger, path, want string) {
	t.Helper()
	logger.mu.Lock()
	if logger.file != nil {
		_ = logger.file.Sync()
	}
	logger.mu.Unlock()
	data, err := readLogFile(path)
	if err != nil {
		t.Fatalf("read cleanup log: %v", err)
	}
	if !strings.Contains(data, want) {
		t.Fatalf("cleanup log %q does not contain %q", data, want)
	}
}

func readLogFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	return string(data), err
}

func TestCleanupCycleSQLiteTeamBackedSandboxes(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	_, entStore, err := entstore.NewPlatformServices(ctx, entstore.Config{
		DSN:     filepath.Join(dir, "platform.db"),
		DataDir: dir,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = entStore.Close() })

	orgID := uuid.NewString()
	if err := entStore.Organizations().Create(ctx, &store.Organization{
		ID: orgID, Name: "Acme", Slug: "acme", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	if err := entStore.ProvisionOrg(ctx, orgID, "acme"); err != nil {
		t.Fatal(err)
	}
	org, err := entStore.ForOrg("acme")
	if err != nil {
		t.Fatal(err)
	}
	if err := org.ProvisionTeam(ctx, "general"); err != nil {
		t.Fatal(err)
	}
	if err := org.Teams().CreateTeam(ctx, &store.Team{
		ID: uuid.NewString(), Name: "General", Slug: "general", SchemaName: "team_general",
	}); err != nil {
		t.Fatal(err)
	}

	teamSB := entStore.SandboxSessionsForTeam(ctx, "acme", "general")
	if teamSB == nil {
		t.Fatal("expected team sandbox store")
	}
	for _, sess := range []*store.SandboxSession{
		{
			SessionID:     "orphan-unpinned",
			ChatSessionID: "orphan-unpinned",
			Backend:       "docker",
			ContainerName: "astonish-session-orphan",
			State:         store.SandboxSessionStateRunning,
		},
		{
			SessionID:     "orphan-pinned",
			ChatSessionID: "orphan-pinned",
			Backend:       "docker",
			ContainerName: "astonish-session-pinned",
			State:         store.SandboxSessionStateRunning,
			Pinned:        true,
		},
		{
			SessionID:     "live-session",
			ChatSessionID: "live-session",
			Backend:       "docker",
			ContainerName: "astonish-session-live",
			State:         store.SandboxSessionStateRunning,
		},
	} {
		if err := teamSB.Put(ctx, sess); err != nil {
			t.Fatal(err)
		}
	}

	mb := mock.New()
	for _, id := range []string{"orphan-unpinned", "orphan-pinned", "live-session"} {
		if _, err := mb.CreateSession(ctx, sandbox.SessionSpec{SessionID: id, OrgSlug: "acme", TeamSlug: "general"}); err != nil {
			t.Fatal(err)
		}
	}

	deps := defaultCleanupCycleDeps(entStore)
	deps.loadConfig = func() (*config.AppConfig, error) { return nil, errors.New("use supplied config") }
	deps.backendWithSessions = func(_ *config.AppConfig, reg *sandbox.SessionRegistry) (sandbox.Backend, func(), error) {
		return &registryGateBackend{Backend: mb, reg: reg}, nil, nil
	}

	logger, logPath := cleanupTestLogger(t)
	runCleanupCycle(ctx, cleanupTestConfig(), func(context.Context) (map[string]bool, error) {
		return map[string]bool{"live-session": true}, nil
	}, nil, logger, deps)

	calls := mb.DestroySessionCalls()
	if len(calls) != 1 || calls[0] != "orphan-unpinned" {
		t.Fatalf("DestroySessionCalls = %v, want [orphan-unpinned]", calls)
	}
	if got, _ := teamSB.Get(ctx, "orphan-unpinned"); got != nil {
		t.Fatalf("expected orphan-unpinned to be removed from team store, got %+v", got)
	}
	if got, _ := teamSB.Get(ctx, "orphan-pinned"); got == nil {
		t.Fatal("expected orphan-pinned to survive cleanup")
	}
	if got, _ := teamSB.Get(ctx, "live-session"); got == nil {
		t.Fatal("expected live-session to survive cleanup")
	}
	assertCleanupLogContains(t, logger, logPath, "live=1 pruned=1")
}

// registryGateBackend simulates DockerBackend's requireRegisteredSession gate:
// DestroySession refuses an ID that is not in the injected registry and removes
// the row from the injected registry on success.
type registryGateBackend struct {
	sandbox.Backend
	reg *sandbox.SessionRegistry
}

func (b *registryGateBackend) DestroySession(ctx context.Context, sessionID string) error {
	if b.reg == nil {
		return errors.New("nil registry")
	}
	rec, err := b.reg.GetSession(sessionID)
	if err != nil {
		return err
	}
	if rec == nil {
		return errors.New("session not registered in injected registry")
	}
	if err := b.Backend.DestroySession(ctx, sessionID); err != nil {
		return err
	}
	return b.reg.Remove(sessionID)
}

type transientListFailStore struct {
	store.SandboxSessionStore
	failList bool
}

func (s *transientListFailStore) List(ctx context.Context, filter store.SandboxSessionFilter) ([]*store.SandboxSession, error) {
	if s.failList {
		return nil, errors.New("simulated transient list failure")
	}
	return s.SandboxSessionStore.List(ctx, filter)
}

func TestCleanupCycleFailsClosedOnListErrorAndIncompleteOrgFilter(t *testing.T) {
	ctx := context.Background()

	// 1. Transient registry List() failure followed by working Get() on an old pinned pod:
	// PruneOrphansForBackendFiltered MUST abort on ListStrict error and never delete the pod.
	baseStore, err := sandbox.NewLocalSessionStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := baseStore.Put(ctx, &store.SandboxSession{
		SessionID:     "old-pinned-pod",
		ChatSessionID: "old-pinned-pod",
		Backend:       "k8s",
		ContainerName: "astn-sess-old-pinned",
		State:         store.SandboxSessionStateRunning,
		Pinned:        true,
		CreatedAt:     time.Now().Add(-3 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	flakyStore := &transientListFailStore{SandboxSessionStore: baseStore, failList: true}
	flakyReg := sandbox.NewSessionRegistryFromStore(flakyStore)

	mb := mock.New()
	_, _ = mb.CreateSession(ctx, sandbox.SessionSpec{
		SessionID: "old-pinned-pod",
		OrgSlug:   "org-a",
		TeamSlug:  "general",
	})
	mb.SetSessionCreatedAt("old-pinned-pod", time.Now().Add(-3*time.Hour))

	if _, err := sandbox.PruneOrphansForBackendFiltered(ctx, mb, flakyReg, map[string]bool{}, &sandbox.SessionFilter{
		OrgSlug:  "org-a",
		TeamSlug: "general",
	}); err == nil {
		t.Fatal("expected PruneOrphansForBackendFiltered to fail closed when registry List fails")
	}
	if calls := mb.DestroySessionCalls(); len(calls) != 0 {
		t.Fatalf("DestroySession called despite registry List failure: %v", calls)
	}

	// 2. Two organizations sharing the same team slug ("general"), with an old pinned non-chat pod in org-b.
	// Reconciling org-a/general must never touch org-b/general's pod, and an incomplete filter (OrgSlug=="")
	// must be rejected.
	mb2 := mock.New()
	orgAStore, _ := sandbox.NewLocalSessionStore(t.TempDir())
	orgAReg := sandbox.NewSessionRegistryFromStore(orgAStore)

	_, _ = mb2.CreateSession(ctx, sandbox.SessionSpec{
		SessionID: "org-b-pinned-pod",
		OrgSlug:   "org-b",
		TeamSlug:  "general",
	})
	mb2.SetSessionCreatedAt("org-b-pinned-pod", time.Now().Add(-3*time.Hour))

	// Incomplete filter (missing OrgSlug) must fail closed BEFORE any registered deletion happens.
	if err := orgAStore.Put(ctx, &store.SandboxSession{
		SessionID:     "registered-orphan",
		ChatSessionID: "registered-orphan",
		Backend:       "k8s",
		ContainerName: "astn-sess-reg-orphan",
		State:         store.SandboxSessionStateRunning,
		CreatedAt:     time.Now().Add(-2 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	_, _ = mb2.CreateSession(ctx, sandbox.SessionSpec{
		SessionID: "registered-orphan",
		OrgSlug:   "org-a",
		TeamSlug:  "general",
	})
	if _, err := sandbox.PruneOrphansForBackendFiltered(ctx, mb2, orgAReg, map[string]bool{}, &sandbox.SessionFilter{
		TeamSlug: "general",
	}); err == nil {
		t.Fatal("expected incomplete tenant filter (empty OrgSlug) to be rejected")
	}
	if calls := mb2.DestroySessionCalls(); len(calls) != 0 {
		t.Fatalf("incomplete filter allowed registered deletions before validation: %v", calls)
	}
	_ = orgAStore.Delete(ctx, "registered-orphan")

	// Complete filter for org-a/general must not delete org-b/general's pod.
	pruned, err := sandbox.PruneOrphansForBackendFiltered(ctx, mb2, orgAReg, map[string]bool{}, &sandbox.SessionFilter{
		OrgSlug:  "org-a",
		TeamSlug: "general",
	})
	if err != nil {
		t.Fatalf("PruneOrphansForBackendFiltered(org-a/general): %v", err)
	}
	if calls := mb2.DestroySessionCalls(); len(calls) != 0 {
		t.Fatalf("reconciling org-a/general deleted pods %v (pruned=%d)", calls, pruned)
	}
}

func TestCleanupCyclePreservesNewlyCreatedLiveSessionAfterSnapshot(t *testing.T) {
	ctx := context.Background()
	st, err := sandbox.NewLocalSessionStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	reg := sandbox.NewSessionRegistryFromStore(st)
	mb := mock.New()

	// Deterministically simulate:
	// 1. Live-chat snapshot is captured at T0 (empty).
	// 2. Immediately after T0, a new chat + unpinned sandbox "new-live-after-snapshot" is created.
	// 3. Cleanup enumerates the sandbox registry and must NOT delete "new-live-after-snapshot".
	deps := cleanupCycleDeps{
		loadConfig: func() (*config.AppConfig, error) { return nil, errors.New("use supplied config") },
		backend: func(*config.AppConfig) (sandbox.Backend, func(), error) {
			return mb, nil, nil
		},
		registry: func() (*sandbox.SessionRegistry, error) { return reg, nil },
	}
	logger, _ := cleanupTestLogger(t)
	runCleanupCycle(ctx, cleanupTestConfig(), func(context.Context) (map[string]bool, error) {
		snapshot := map[string]bool{}
		// Concurrent user creates a new unpinned session right after the snapshot is taken.
		if err := st.Put(ctx, &store.SandboxSession{
			SessionID:     "new-live-after-snapshot",
			ChatSessionID: "new-live-after-snapshot",
			Backend:       "docker",
			ContainerName: "astonish-session-new-live",
			State:         store.SandboxSessionStateRunning,
			CreatedAt:     time.Now().Add(10 * time.Millisecond),
		}); err != nil {
			t.Fatal(err)
		}
		_, _ = mb.CreateSession(ctx, sandbox.SessionSpec{SessionID: "new-live-after-snapshot"})
		return snapshot, nil
	}, nil, logger, deps)

	if calls := mb.DestroySessionCalls(); len(calls) != 0 {
		t.Fatalf("DestroySession called on newly created session after snapshot: %v", calls)
	}
}
