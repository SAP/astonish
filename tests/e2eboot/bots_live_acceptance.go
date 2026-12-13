//go:build e2e

package e2eboot

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"

	"gopkg.in/yaml.v3"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/browser"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/daemon"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/sandbox"
	dockerbackend "github.com/SAP/astonish/pkg/sandbox/docker"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"github.com/google/uuid"
	"google.golang.org/adk/model"
	adksession "google.golang.org/adk/session"
	"google.golang.org/genai"
)

// LiveBotAcceptance composes the existing HTTP bootstrap with a real worker.
// Bootstrap itself starts Studio only; the daemon production constructor is
// private. This deliberately narrow toolless composition does not claim parity
// with the daemon's full tool catalogue, scheduler, or channel delivery.
type LiveBotAcceptance struct {
	Harness         *Harness
	Client          *Client
	Context         context.Context
	Principal       execution.Principal
	Bots            store.BotStore
	Homes           *launcher.BotHomeManager
	Backend         sandbox.Backend
	Worker          *daemon.BotWorker
	Provider, Model string
	pin             func(context.Context, string, string, string) error
}

func BootstrapLiveBotAcceptance(t *testing.T) *LiveBotAcceptance {
	t.Helper()
	h, open := BootstrapRetainedHomeKubernetes(t) // strict preflight, never skip
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Minute)
	t.Cleanup(cancel)
	seed := Seed(t, h)
	user := seed.Users[UserAliceEmail]
	p := execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: user.ID, OrgSlug: user.OrgSlug, TeamSlug: user.TeamSlug, Authenticated: true}
	owner, err := execution.WithPrincipal(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	org, err := h.Store.ForOrg(p.OrgSlug)
	if err != nil {
		t.Fatal(err)
	}
	b, registry := open()
	pool := sandbox.NewBackendPool(b, sandbox.ResourceLimits{}, registry)
	r := &LiveBotAcceptance{Harness: h, Client: seed.Client(UserAliceEmail), Context: owner, Principal: p, Bots: org.ForUser(p.Subject).Bots(), Backend: b, pin: org.ForUser(p.Subject).SetSessionPin}
	r.Homes = &launcher.BotHomeManager{Backend: b.(sandbox.BotHomeBackend), Pool: pool, Bots: r.Bots}
	settings, err := h.Store.PlatformSettings().Get(ctx)
	if err != nil || settings == nil {
		t.Fatalf("platform provider settings: %v", err)
	}
	r.Provider, r.Model = settings.DefaultProvider, settings.DefaultModel
	// Only use this isolated bootstrap's configured real provider. Never substitute
	// a fake model if provider construction, credentials, or generation fails.
	local := &config.AppConfig{Providers: map[string]config.ProviderConfig{}}
	for name, values := range settings.Providers {
		copy := config.ProviderConfig{}
		for key, value := range values {
			copy[key] = value
		}
		local.Providers[name] = copy
	}
	w, err := daemon.NewBotWorker(daemon.BotWorkerConfig{
		Backend: h.Store, Sandbox: b, Pool: pool, WorkerID: "live-lifecycle-" + uuid.NewString(), PollInterval: 200 * time.Millisecond,
		ContextWindow: 32768, ModelOptions: provider.BudgetLLMOptions{MaxOutputTokens: 1024, SupportsOutputLimit: true},
		ResolveModel: func(c context.Context, got execution.Principal, scope store.BotScope, name, modelName string) (model.LLM, error) {
			if got.Subject != p.Subject || got.OrgSlug != p.OrgSlug || got.TeamSlug != p.TeamSlug || scope != store.BotScopePersonal || name != r.Provider || modelName != r.Model {
				return nil, store.ErrBotForbidden
			}
			return provider.GetProvider(c, name, modelName, local)
		},
		Prepare: func(c context.Context, q bot.RunRequest, scope *launcher.BotChatScope) (*launcher.BotChatSafeResources, error) {
			id := q.Run.SessionID.String()
			pool.SetSessionScope(id, q.Principal.OrgSlug, q.Principal.TeamSlug)
			client := pool.GetOrCreateWithTemplate(id, q.Version.SandboxTemplate)
			guard := liveBotReadOnlyGuard{repo: scope.Services.PersonalBots, request: q}
			resources := &launcher.BotChatSafeResources{WorkspaceDir: "/root", PolicyRuntime: agent.BotPolicyRuntime{Guard: guard, Classifier: launcher.BotCatalogueClassifier{}}, Cleanup: func() {
				cleanup, stop := context.WithTimeout(context.WithoutCancel(c), time.Minute)
				defer stop()
				if err := destroyLiveBotSession(cleanup, b, id); err != nil {
					t.Errorf("physical Bot session teardown %s: %v", id, err)
					return
				}
				pool.Remove(id)
			}}
			if err := sandbox.EnsureToolClientReady(c, client, id); err != nil {
				return resources, err
			}
			resources.VerifyIsolation = func(check context.Context) error {
				if err := guard.check(check); err != nil {
					return err
				}
				state, err := b.SessionState(check, id)
				if err != nil {
					return err
				}
				if state != sandbox.SessionStateRunning {
					return store.ErrBotUnsupported
				}
				return nil
			}
			if err := resources.VerifyIsolation(c); err != nil {
				return resources, err
			}
			// A real retained-home fixture, not a fabricated model tool outcome. The
			// report is generated by the real provider; artifact bytes are checked offline.
			result, err := b.Exec(c, id, sandbox.ExecSpec{Command: []string{"/bin/sh", "-c", "test \"$HOME\" = /root && mountpoint -q /root && printf live-lifecycle-artifact > /root/lifecycle.txt"}})
			if err != nil || result == nil || result.ExitCode != 0 {
				return resources, fmt.Errorf("retained-home fixture: result=%+v err=%v", result, err)
			}
			return resources, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	r.Worker = w
	// Worker context intentionally carries no HTTP viewer or ambient owner values.
	w.Start(ctx)
	t.Cleanup(w.Stop)
	return r
}

func destroyLiveBotSession(ctx context.Context, b sandbox.Backend, id string) error {
	for {
		err := b.DestroySession(ctx, id)
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: %v", ctx.Err(), err)
		case <-time.After(time.Second):
		}
	}
}

// RegisterHome is the trusted administrative operation missing from public draft
// creation. Provision first, attest exactly that result, then recover it through
// the same scoped manager used by worker activation and run binding.
func (r *LiveBotAcceptance) RegisterHome(t *testing.T, draft store.Bot) store.Bot {
	t.Helper()
	scope := sandbox.BotHomeScope{OrgID: r.Principal.OrgSlug, TeamID: r.Principal.TeamSlug, UserID: r.Principal.Subject, BotID: draft.ID.String()}
	home, err := r.Homes.Backend.EnsureBotHome(r.Context, scope)
	if err != nil {
		t.Fatal(err)
	}
	internal, err := execution.WithPrincipal(r.Context, execution.Principal{Kind: execution.PrincipalKindService, Authentication: execution.AuthMethodOAuth, Surface: execution.SurfaceCode, ClientID: "live-lifecycle-home-registry", OrgSlug: r.Principal.OrgSlug, TeamSlug: r.Principal.TeamSlug, Authenticated: true, Scopes: []string{entstore.BotHomeRegistrationScope}})
	if err != nil {
		t.Fatal(err)
	}
	q := entstore.BotHomeRegistration{BotID: draft.ID, ExpectedRevision: draft.Revision, Home: store.BotHomeBinding{ID: uuid.New(), BotID: draft.ID, Scope: draft.Scope, Backend: string(home.Backend), StorageKey: home.Ref, Revision: 1}}
	err = entstore.RegisterBotHomeBinding(internal, r.Bots, q, func(_ context.Context, got entstore.BotHomeRegistration) error {
		if got != q || home.Validate() != nil || home.Scope != scope || got.Home.StorageKey != home.Ref || got.Home.Backend != string(home.Backend) {
			return store.ErrBotConflict
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	actual, err := r.Homes.Ensure(r.Context, bot.HomeRequest{BotID: draft.ID, Scope: draft.Scope})
	if err != nil || actual != q.Home {
		t.Fatalf("scoped registered home: %+v %v", actual, err)
	}
	current, err := r.Bots.Get(r.Context, draft.ID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		r.Worker.Stop()
		cleanup, stop := context.WithTimeout(context.WithoutCancel(r.Context), time.Minute)
		defer stop()
		// Backend refuses attached homes; never force-delete PVCs/fences on failure.
		if err := r.Backend.(sandbox.BotHomeDeleteBackend).DeleteBotHome(cleanup, home); err != nil {
			t.Errorf("safe retained-home cleanup: %v", err)
		}
	})
	return *current
}

func (r *LiveBotAcceptance) PinModel(t *testing.T, b store.Bot) {
	t.Helper()
	if err := r.pin(r.Context, b.HomeSessionID.String(), r.Provider, r.Model); err != nil {
		t.Fatal(err)
	}
}

// No executable tools are exposed in this first lifecycle scenario. Recheck the
// real durable lease and budget, and deny rather than fabricate action authority.
type liveBotReadOnlyGuard struct {
	repo    store.BotStore
	request bot.RunRequest
}

func (g liveBotReadOnlyGuard) check(ctx context.Context) error {
	if err := g.request.Budget.Check(ctx); err != nil {
		return err
	}
	b, err := g.repo.Get(ctx, g.request.Bot.ID)
	if err != nil {
		return err
	}
	if b == nil || b.Status != store.BotActive || b.Version != g.request.Version.Version || b.OwnerID != g.request.Bot.OwnerID {
		return store.ErrBotForbidden
	}
	run, err := g.repo.GetRun(ctx, b.ID, g.request.Run.ID)
	if err != nil {
		return err
	}
	lease := g.request.Run.Lease
	if run == nil || run.Status != store.RunRunning || run.SessionID != g.request.Run.SessionID || run.Lease.Fence != lease.Fence || run.Lease.WorkerID != lease.WorkerID || !time.Now().Before(run.Lease.ExpiresAt) {
		return store.ErrBotConflict
	}
	return nil
}
func (g liveBotReadOnlyGuard) Authorize(ctx context.Context, _ execution.ActionDescriptor) (execution.PolicyDecision, error) {
	if err := g.check(ctx); err != nil {
		return execution.PolicyDecision{}, err
	}
	return execution.PolicyDecision{Kind: execution.PolicyDeny, Reason: "toolless lifecycle acceptance"}, store.ErrBotForbidden
}

// RunSharedBotStorageAcceptance is invoked by the strict unified-files driver.
// It never calls the legacy bootstrap (which sweeps resources and needs a model).
// The driver owns the single Linux service and named volume; all Bot operations
// below use current production adapters and isolated SQLite/HTTP authorization.
type sharedFilesAcceptanceTransport struct {
	t    *testing.T
	key  []byte
	base http.RoundTripper
}

func (a sharedFilesAcceptanceTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil && req.URL.Path == "/v1/operation" {
		body := req.Body
		r := bufio.NewReader(body)
		header, err := r.ReadBytes('\n')
		if err != nil {
			return nil, err
		}
		var wire sandbox.FileServiceRequest
		if err = json.Unmarshal(header, &wire); err != nil {
			return nil, err
		}
		raw, err := base64.RawURLEncoding.DecodeString(strings.Split(wire.Capability, ".")[0])
		if err != nil {
			return nil, err
		}
		var grant sandbox.FileServiceGrant
		if err = json.Unmarshal(raw, &grant); err != nil {
			return nil, err
		}
		signed, err := sandbox.SignFileServiceGrant(a.key, grant)
		if err != nil || signed != wire.Capability || grant.RequestDigest != sandbox.FileServiceRequestDigest(wire.Request) {
			return nil, fmt.Errorf("acceptance request does not prove signed operation ownership")
		}
		// Record only verified authority, never the capability or key. Reconstruct
		// the original stream unchanged; production still verifies every request.
		a.t.Logf("SHARED_BOT_OPERATION %s request=%+v", raw, wire.Request)
		req.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(header), r), body}
	}
	base := a.base
	if base == nil {
		base = http.DefaultTransport
	}
	resp, err := base.RoundTrip(req)
	if os.Getenv("ASTONISH_FACTORY_DOCUMENTS_DIAGNOSTIC") != "" && err == nil && resp.StatusCode != http.StatusOK {
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 256))
		resp.Body.Close()
		resp.Body = io.NopCloser(bytes.NewReader(raw))
		// Server failure bodies here are fixed labels, not workload payloads.
		label := strings.TrimSpace(string(raw))
		if label != "resource unavailable" && label != "denied" && label != "operation already submitted" {
			label = "unclassified"
		}
		a.t.Logf("FACTORY_DOCUMENT_HTTP_ERROR status=%d reason=%s read_error=%v", resp.StatusCode, label, readErr)
	}
	return resp, err
}

type factoryDocumentsDiagnosticFiles struct {
	store.BotFiles
	t *testing.T
}

func (*factoryDocumentsDiagnosticFiles) BotBootstrapReadsConcurrent() bool { return true }

func (f *factoryDocumentsDiagnosticFiles) Open(ctx context.Context, id store.BotID, path string, span store.BotFileRange) (*store.BotFileStream, error) {
	stream, err := f.BotFiles.Open(ctx, id, path, span)
	if err != nil {
		// Only fixed bootstrap document names and errors; never bodies or capabilities.
		f.t.Logf("FACTORY_DOCUMENT_OPEN_ERROR document=%s type=%T error=%v context=%v", path, err, err, ctx.Err())
	}
	if stream != nil && stream.ReadCloser != nil {
		stream.ReadCloser = &factoryDocumentsDiagnosticStream{ReadCloser: stream.ReadCloser, t: f.t, name: path}
	}
	return stream, err
}

type factoryDocumentsDiagnosticStream struct {
	io.ReadCloser
	t    *testing.T
	name string
}

func (s *factoryDocumentsDiagnosticStream) Read(p []byte) (int, error) {
	n, err := s.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		s.t.Logf("FACTORY_DOCUMENT_READ_ERROR document=%s type=%T error=%v", s.name, err, err)
	}
	return n, err
}
func (s *factoryDocumentsDiagnosticStream) Close() error {
	err := s.ReadCloser.Close()
	if err != nil {
		s.t.Logf("FACTORY_DOCUMENT_CLOSE_ERROR document=%s type=%T error=%v", s.name, err, err)
	}
	return err
}

// sharedAcceptanceBackend keeps the harness backend-neutral without expanding Backend.
type sharedAcceptanceBackend interface {
	sandbox.Backend
	sandbox.ComputeRunBackend
	VerifyComputeRunRevoked(context.Context, string, sandbox.ComputeRunToken) error
	sandbox.ComputeRunContextBackend
	sandbox.BotHomeBackend
	sandbox.BotHomeOwnedSessionBackend
	sandbox.BotHomeSessionCleanupBackend
	// Preserve recovery through trace wrappers: production activation verifies
	// registered storage via this capability without provisioning or compute.
	sandbox.BotHomeRecoveryBackend
	sandbox.BotHomeFilesBackend
	sandbox.BotHomeWorkspaceBackend
	sandbox.BotHomeSourceRestoreBackend
	sandbox.BotHomeStreamArchiveBackend
	sandbox.BotHomeDeleteBackend
	sandbox.BotRunExecutorBackend
	sandbox.BotRunExecutorReadinessBackend
	sandbox.BotComputeAdmissionBackend
	SetFileService(*sandbox.FileServiceClient, string, string, string, []byte)
	VerifySessionDestroyed(context.Context, string) error
	SnapshotBotKnowledge(context.Context, *sandbox.BotHomeBinding) ([]store.BotKnowledgeFileSummary, error)
	CheckBotKnowledgeRotation(context.Context, *sandbox.BotHomeBinding) error
	PublishBotKnowledge(context.Context, *sandbox.BotHomeBinding, store.BotKnowledgeExtractionLease, store.BotKnowledgeExtraction, func(context.Context) error) ([]store.BotKnowledgeFileReadback, error)
	VerifyBotKnowledge(context.Context, *sandbox.BotHomeBinding, store.BotKnowledgeExtractionLease, store.BotKnowledgeExtraction, []store.BotKnowledgeFileReadback) error
}

func RunSharedBotStorageAcceptance(t *testing.T) {
	t.Helper()
	endpoint, key, volume := os.Getenv("ASTONISH_SHARED_FILES_URL"), os.Getenv("ASTONISH_SHARED_FILES_KEY"), os.Getenv("ASTONISH_SHARED_FILES_VOLUME")
	if endpoint == "" || key == "" || volume == "" {
		t.Fatal("BLOCKED: isolated Linux file-service inputs required")
	}
	ctx := t.Context()
	// Docker Desktop cannot bind Darwin's private /var/folders test directory.
	// Follow the existing live Docker fixture convention: keep all disposable
	// layers/uppers beneath the daemon-shared checkout, never in user storage.
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", wd)
	root := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", root)
	t.Setenv("SUDO_USER", "")
	t.Setenv("ASTONISH_MASTER_KEY", e2eFixedMasterKeyHex)
	cfg := config.AppConfig{Storage: config.StorageConfig{Backend: "sqlite", SQLite: config.SQLiteConfig{DataDir: root}, Auth: config.PlatformAuthConfig{Mode: "builtin", LoopbackBypass: "with_token", JWTSecret: defaultJWTSecret}}}
	if err := os.MkdirAll(filepath.Join(root, "astonish"), 0700); err != nil {
		t.Fatal(err)
	}
	// JSON is valid YAML; avoid any ambient sandbox/provider configuration.
	raw, _ := json.Marshal(cfg)
	if err := os.WriteFile(filepath.Join(root, "astonish", "config.yaml"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	svc, es, err := entstore.NewPlatformServices(ctx, entstore.Config{DSN: "file:" + filepath.Join(root, "platform.db"), DataDir: root})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { es.Close() })
	fileClient := &sandbox.FileServiceClient{URL: endpoint, HTTP: &http.Client{Timeout: 30 * time.Second, Transport: sharedFilesAcceptanceTransport{t: t, key: []byte(key)}}}
	if err := es.InstallBotContentFileService(fileClient, "test-volume", "test-files", func(g sandbox.FileServiceGrant) (string, error) { return sandbox.SignFileServiceGrant([]byte(key), g) }); err != nil {
		t.Fatal(err)
	}
	registry, err := sandbox.NewSessionRegistry()
	if err != nil {
		t.Fatal(err)
	}
	var backend sharedAcceptanceBackend
	if os.Getenv("ASTONISH_SHARED_FILES_BACKEND") == "k8s" {
		backend = newSharedKubernetesAcceptanceBackend(t, registry)
	} else {
		backend, err = dockerbackend.New(dockerbackend.Config{SandboxImage: os.Getenv("ASTONISH_SANDBOX_IMAGE"), Sessions: registry, LayersDir: filepath.Join(root, "layers"), UppersDir: filepath.Join(root, "uppers")})
		if err != nil {
			t.Fatal(err)
		}
	}
	backendFiles := fileClient
	if svcName := os.Getenv("ASTONISH_SHARED_FILES_K8S_SERVICE"); os.Getenv("ASTONISH_SHARED_FILES_BACKEND") == "k8s" && svcName != "" {
		// Production retirement positively identifies the file service through
		// its Service endpoints; address it by that in-cluster name and route
		// the bytes over the harness bridge to the same exact Pod.
		local, e := url.Parse(endpoint)
		if e != nil {
			t.Fatal(e)
		}
		dial := &net.Dialer{Timeout: 10 * time.Second}
		bridge := &http.Transport{DialContext: func(c context.Context, network, _ string) (net.Conn, error) {
			return dial.DialContext(c, network, local.Host)
		}}
		backendFiles = &sandbox.FileServiceClient{URL: "http://" + svcName + "." + os.Getenv("ASTONISH_E2E_SANDBOX_NAMESPACE") + ".svc:9394", HTTP: &http.Client{Timeout: 30 * time.Second, Transport: sharedFilesAcceptanceTransport{t: t, key: []byte(key), base: bridge}}}
	}
	backend.SetFileService(backendFiles, "test-volume", "test-files", volume, []byte(key))
	if err = es.InstallBotContentHomeBackend(backend); err != nil {
		t.Fatal(err)
	}
	var studio *launcher.StudioServer
	h := &Harness{Store: es, DataDir: root}
	// File admission/refresh must run without execution resources. Enable the
	// historical compute-dependent adapter only for the released resume case;
	// otherwise a provider-less admission would attempt managed acquisition and
	// leave a fenced epoch before this fixture seeds its isolated base layer.
	startAPI := func(legacyRuntime bool) {
		svc.SessionFilesFactory = func(context.Context, *store.Services) (store.SessionFiles, error) {
			return &api.SharedSessionFiles{Service: &sandbox.BotFileService{Client: fileClient, SigningKey: []byte(key), StorageInstanceID: "test-volume", Audience: "test-files", Volume: volume, Backend: backend.Kind()}}, nil
		}
		svc.BotFilesFactory = func(c context.Context, s *store.Services, scope store.BotScope) (store.BotFiles, error) {
			repo := s.PersonalBots
			if scope == store.BotScopeTeam {
				repo = s.Bots
			}
			if repo == nil {
				return nil, store.ErrBotUnsupported
			}
			files := &launcher.BotHomeManager{Backend: backend, Bots: repo, Scope: scope}
			if os.Getenv("ASTONISH_FACTORY_DOCUMENTS_DIAGNOSTIC") != "" {
				return &factoryDocumentsDiagnosticFiles{BotFiles: files, t: t}, nil
			}
			return files, nil
		}
		api.SetPlatformBackend(es)
		api.SetPlatformSecrets(es.Secrets())
		options := []launcher.StudioOption{launcher.WithServices(svc), launcher.WithPlatformAuth(api.NewPlatformAuth(cfg.Storage.Auth, es, cfg.Storage), nil), launcher.WithBackend(es), launcher.WithTenantMiddleware(entstore.TenantMiddleware(es))}
		if legacyRuntime {
			options = append(options, launcher.WithStudioExecutionResources(&launcher.ChatCatalogResources{BrowserManager: browser.NewManager(browser.BrowserConfig{}), Backend: backend, Pool: sandbox.NewBackendPool(backend, sandbox.ResourceLimits{}, registry), SessionRegistry: registry}))
		}
		studio, err = launcher.NewStudioServer(0, options...)
		if err != nil {
			t.Fatal(err)
		}
		serving := studio
		go func() {
			if e := serving.Serve(); e != nil && e != http.ErrServerClosed {
				t.Errorf("Studio: %v", e)
			}
		}()
		h.BaseURL = fmt.Sprintf("http://127.0.0.1:%d", studio.Port())
		h.Store = es
	}
	startAPI(false)
	t.Cleanup(func() {
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = studio.Shutdown(c)
	})
	orgID := provisionOrg(t, ctx, h, "shared-files", "Shared files")
	owner := createUser(t, ctx, h, "shared-owner@test.local", "Owner")
	addOrgMember(t, ctx, h, owner, orgID, "owner")
	org := getOrgDataStore(t, h, "shared-files")
	teamID := provisionTeam(t, ctx, org, "files", "Files")
	addTeamMember(t, ctx, org, owner, teamID, "admin")
	provisionPersonalSchema(t, ctx, org, owner)
	token, err := api.NewJWTIssuer(defaultJWTSecret, 15*time.Minute, 90*24*time.Hour).IssueAccessToken(owner, "shared-owner@test.local", "Owner", "shared-files", "files", "owner", "")
	if err != nil {
		t.Fatal(err)
	}
	principal := execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: owner, OrgSlug: "shared-files", TeamSlug: "files", Authenticated: true}
	auth, err := execution.WithPrincipal(ctx, principal)
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("ASTONISH_SHARED_FILES_CASE") == "native-drill" {
		runNativeSessionFilesAcceptance(t, h, svc, auth, owner, token)
		return
	}
	if os.Getenv("ASTONISH_SHARED_FILES_CASE") == "compute-lifecycle" || os.Getenv("ASTONISH_SHARED_FILES_CASE") == "compute-controller" {
		runComputeLifecycleAcceptance(t, backend, auth, owner)
		if os.Getenv("ASTONISH_SHARED_FILES_CASE") == "compute-lifecycle" {
			shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := studio.Shutdown(shutdown); err != nil {
				t.Fatal(err)
			}
			runProductionChatComputeAcceptance(t, h, svc, cfg, backend, registry, auth, owner, token)
		}
		return
	}
	if os.Getenv("ASTONISH_SHARED_FILES_CASE") == "session-compatibility" {
		runSessionCompatibilityAcceptance(t, h, svc, backend, registry, auth, owner, token, func() {
			shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := studio.Shutdown(shutdown); err != nil {
				t.Fatal(err)
			}
			// Released Chat reads use the recorded compute-dependent adapter,
			// which resolves the configured backend. Kubernetes must therefore be
			// the configured backend; the default (Docker) cannot see its pods.
			if backend.Kind() == sandbox.BackendKindK8s {
				enabled := true
				cfg.Sandbox.Enabled = &enabled
				cfg.Sandbox.Backend = string(backend.Kind())
				kcfg, e := sharedKubernetesAcceptanceConfig(os.Getenv)
				if e != nil {
					t.Fatal(e)
				}
				cfg.Sandbox.Kubernetes = kcfg
				// AppConfig sections carry yaml (not json) tags; JSON-encoded
				// sandbox keys would be ignored and silently select Docker.
				raw, e := yaml.Marshal(cfg)
				if e != nil {
					t.Fatal(e)
				}
				if e = os.WriteFile(filepath.Join(root, "astonish", "config.yaml"), raw, 0600); e != nil {
					t.Fatal(e)
				}
			}
			startAPI(true)
		})
		return
	}
	internal, err := execution.WithPrincipal(ctx, execution.Principal{Kind: execution.PrincipalKindService, Authentication: execution.AuthMethodOAuth, Surface: execution.SurfaceCode, ClientID: "shared-files-acceptance", OrgSlug: "shared-files", TeamSlug: "files", Authenticated: true, Scopes: []string{entstore.BotHomeRegistrationScope}})
	if err != nil {
		t.Fatal(err)
	}
	barrier := func(commit func() error) error { return commit() } // isolated, no worker/assignment can race
	ownership := func(kind string, home *sandbox.BotHomeBinding, botID, sessionID string) {
		binding, e := storageBindingForAcceptance(home, endpoint)
		if e != nil {
			t.Fatal(e)
		}
		raw, e := json.Marshal(map[string]any{"kind": kind, "home": home, "scope_key": home.Scope.Key(), "binding": binding, "bot_id": botID, "home_session_id": sessionID, "org_sql_id": orgID, "team_sql_id": teamID, "user_sql_id": owner})
		if e != nil {
			t.Fatal(e)
		}
		t.Log("SHARED_BOT_OWNER " + string(raw))
	}
	assertOwnedPath := func(b *store.Bot, home *sandbox.BotHomeBinding) *store.FileStorageBinding {
		storage := &sandbox.BotFileService{Client: fileClient, StorageInstanceID: "test-volume", Backend: backend.Kind()}
		binding, e := storage.Binding(home)
		if e != nil || binding == nil {
			t.Fatalf("decode actual owned Home: %+v %v", binding, e)
		}
		ownership, marked, e := sandbox.InspectBotHomeBindingOwnership(home)
		if e != nil || !marked || ownership != b.Scope || binding.ResourceID != b.HomeSessionID.String() {
			t.Fatalf("stored ownership/canonical HomeSessionID: bot=%+v binding=%+v ownership=%s marked=%t err=%v", b, binding, ownership, marked, e)
		}
		kind, ownerID, directory := store.FileResourceUser, b.OwnerID.String(), "users"
		if b.Scope == store.BotScopeTeam {
			kind, ownerID, directory = store.FileResourceTeam, home.Scope.TeamID, "teams"
		}
		if home.Scope.OrgID != "shared-files" || home.Scope.TeamID != "files" || home.Scope.UserID != b.OwnerID.String() || binding.OrgID != home.Scope.OrgID || binding.ResourceScope != kind || binding.OwnerID != ownerID {
			t.Fatalf("explicit ownership with ambient team: home=%+v binding=%+v", home.Scope, binding)
		}
		actual, e := storage.PublicSubpath(home)
		want := strings.Join([]string{"v1", "orgs", "shared-files", directory, ownerID, "sessions", b.HomeSessionID.String(), binding.Generation, "public"}, "/")
		if e != nil || actual != want {
			t.Fatalf("actual public mount subpath: got=%q want=%q err=%v", actual, want, e)
		}
		t.Logf("SHARED_BOT_OWNED_PATH scope=%s bot=%s public=%s", b.Scope, b.ID, actual)
		return binding
	}
	create := func(scope store.BotScope, name string) (*store.Bot, *sandbox.BotHomeBinding) {
		repo := org.ForUser(owner).Bots()
		if scope == store.BotScopeTeam {
			repo = org.ForTeam("files").Bots()
		}
		v := store.DefaultBotVersion()
		v.Charter = "Exact retained files"
		b, e := repo.Create(auth, store.BotCreateRequest{Name: name, OwnerID: uuid.MustParse(owner), Version: v, IdempotencyKey: name})
		if e != nil {
			t.Fatalf("BLOCKED: production Bot Create private-content service: %v", e)
		}
		if b.Scope != scope || b.HomeSessionID == uuid.Nil {
			t.Fatalf("stored Bot scope/session: %+v", b)
		}
		home, e := (&launcher.BotHomeManager{Backend: backend, Bots: repo, Scope: b.Scope}).Provision(auth, *b)
		if e != nil {
			t.Fatal(e)
		}
		assertOwnedPath(b, home)
		q := entstore.BotHomeRegistration{BotID: b.ID, ExpectedRevision: b.Revision, Home: store.BotHomeBinding{ID: uuid.New(), BotID: b.ID, Scope: scope, Backend: string(backend.Kind()), StorageKey: home.Ref, Revision: 1}}
		if e = entstore.RegisterBotHomeBinding(internal, repo, q, func(_ context.Context, got entstore.BotHomeRegistration) error {
			if got != q {
				return store.ErrBotConflict
			}
			return nil
		}); e != nil {
			t.Fatal(e)
		}
		if _, _, e = entstore.ResolveBotHomeBinding(auth, repo, b.ID); e != nil {
			t.Fatalf("registered Home resolver: %v", e)
		}
		ownership(name, home, b.ID.String(), b.HomeSessionID.String())
		return b, home
	}
	get := func(b *store.Bot, action, path string) []byte {
		req, e := http.NewRequestWithContext(ctx, "GET", h.BaseURL+"/api/studio/bots/"+b.ID.String()+"/files"+action+"?scope="+string(b.Scope)+"&path="+url.QueryEscape(path), nil)
		if e != nil {
			t.Fatal(e)
		}
		req.AddCookie(&http.Cookie{Name: "astonish_access", Value: token})
		req.Header.Set("X-Team-Slug", "files")
		resp, e := http.DefaultClient.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer resp.Body.Close()
		data, e := io.ReadAll(resp.Body)
		if e != nil || resp.StatusCode != 200 {
			t.Fatalf("HTTP %s: status=%d body=%s err=%v", action, resp.StatusCode, data, e)
		}
		return data
	}
	exact := func(got, want []byte) {
		if !bytes.Equal(got, want) {
			t.Fatalf("exact bytes mismatch: got %d want %d", len(got), len(want))
		}
	}
	read := func(home *sandbox.BotHomeBinding, ref store.BotContentRef) []byte {
		stream, e := backend.OpenBotContent(auth, home, ref, store.BotFileRange{})
		if e != nil {
			t.Fatal(e)
		}
		data, e := io.ReadAll(stream)
		closeErr := stream.Close()
		if e != nil || closeErr != nil {
			t.Fatalf("content stream: %v %v", e, closeErr)
		}
		return data
	}
	outsider := createUser(t, ctx, h, "shared-outsider@test.local", "Outsider")
	addOrgMember(t, ctx, h, outsider, orgID, "member")
	provisionPersonalSchema(t, ctx, org, outsider)
	outsiderToken, err := api.NewJWTIssuer(defaultJWTSecret, 15*time.Minute, 90*24*time.Hour).IssueAccessToken(outsider, "shared-outsider@test.local", "Outsider", "shared-files", "", "member", "")
	if err != nil {
		t.Fatal(err)
	}
	denyRead := func(b *store.Bot, path string) {
		req, e := http.NewRequestWithContext(ctx, http.MethodGet, h.BaseURL+"/api/studio/bots/"+b.ID.String()+"/files/download?scope="+string(b.Scope)+"&path="+url.QueryEscape(path), nil)
		if e != nil {
			t.Fatal(e)
		}
		req.AddCookie(&http.Cookie{Name: "astonish_access", Value: outsiderToken})
		req.Header.Set("X-Team-Slug", "files")
		resp, e := http.DefaultClient.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer resp.Body.Close()
		data, e := io.ReadAll(resp.Body)
		if e != nil || (resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusNotFound) {
			t.Fatalf("unauthorized %s read: status=%d body=%s err=%v", b.Scope, resp.StatusCode, data, e)
		}
		t.Logf("SHARED_BOT_READ_DENIED scope=%s status=%d", b.Scope, resp.StatusCode)
	}
	payload := []byte("WORKSPACE_READY\n{\"commit\":true}\nExact UTF-8: 世界\n")
	sum := sha256.Sum256(payload)
	digest := hex.EncodeToString(sum[:])
	sibling, siblingHome := create(store.BotScopePersonal, "sibling")
	if _, err = backend.WriteBotHomeFile(auth, siblingHome, store.BotFileWrite{Path: "keep.txt", Body: bytes.NewReader(payload), SizeBytes: int64(len(payload)), CreateOnly: true, BeforeCommit: barrier}); err != nil {
		t.Fatal(err)
	}
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		b, home := create(scope, string(scope))
		if _, err = backend.WriteBotHomeFile(auth, home, store.BotFileWrite{Path: "hello.txt", Body: bytes.NewReader(payload), SizeBytes: int64(len(payload)), CreateOnly: true, BeforeCommit: barrier}); err != nil {
			t.Fatal(err)
		}
		checkHTTP := func() {
			for i := 0; i < 5; i++ {
				var page store.BotFilePage
				if e := json.Unmarshal(get(b, "", ""), &page); e != nil {
					t.Fatal(e)
				}
				if len(page.Entries) != 1 || page.Entries[0].Path != "hello.txt" || page.Entries[0].SizeBytes != int64(len(payload)) {
					t.Fatalf("exact listing: %+v", page)
				}
			}
			var stat store.BotFileEntry
			if e := json.Unmarshal(get(b, "/stat", "hello.txt"), &stat); e != nil {
				t.Fatal(e)
			}
			if stat.SizeBytes != int64(len(payload)) || stat.SHA256 != digest {
				t.Fatalf("exact stat: %+v", stat)
			}
			var preview struct {
				Content   string
				Truncated bool
			}
			if e := json.Unmarshal(get(b, "/preview", "hello.txt"), &preview); e != nil {
				t.Fatal(e)
			}
			exact([]byte(preview.Content), payload)
			if preview.Truncated {
				t.Fatal("unexpected preview truncation")
			}
			exact(get(b, "/download", "hello.txt"), payload)
		}
		checkHTTP()
		denyRead(b, "hello.txt")
		exact(get(sibling, "/download", "keep.txt"), payload)
		t.Log("SHARED_BOT_STORAGE " + string(scope) + " http-list-stat-preview-download-no-compute")
		ref, e := backend.PublishBotArtifactSnapshot(auth, home, "hello.txt", "artifact", barrier)
		if e != nil {
			t.Fatal(e)
		}
		changed := []byte("overwritten\n")
		if _, e = backend.WriteBotHomeFile(auth, home, store.BotFileWrite{Path: "hello.txt", Body: bytes.NewReader(changed), SizeBytes: int64(len(changed)), ExpectedSHA256: digest, BeforeCommit: barrier}); e != nil {
			t.Fatal(e)
		}
		exact(read(home, *ref), payload)
		t.Log("SHARED_BOT_STORAGE " + string(scope) + " immutable-after-overwrite")
		taskPath := "tasks/" + uuid.NewString() + "/state/value"
		if e = backend.WriteBotHomeWorkspace(auth, home, sandbox.BotHomeWorkspaceFile{Path: taskPath, Data: payload, BeforeCommit: barrier}); e != nil {
			t.Fatal(e)
		}
		data, e := backend.ReadBotHomeWorkspace(auth, home, taskPath, 1024)
		if e != nil {
			t.Fatal(e)
		}
		exact(data, payload)
		if e = backend.CheckBotKnowledgeRotation(auth, home); e != nil {
			t.Fatal(e)
		}
		extractionID := uuid.New()
		outcome := store.BotKnowledgeOutcome{Status: "succeeded", Answer: "Exact stored observation"}
		input := store.BotKnowledgeExtractionInput{SchemaVersion: 1, Complete: true, OwnerMessage: "Retain observation", Outcome: outcome, Source: store.BotKnowledgeExtractionSource{BotID: b.ID, RunID: uuid.New(), OutcomeDigest: store.BotKnowledgeDigest(outcome), Sequence: 1, Version: 1}}
		decision := store.BotKnowledgeExtractionDecision{SchemaVersion: 1, Kind: store.BotKnowledgeDecisionChanges, Reason: "Observed", Proposals: []store.BotKnowledgeProposal{{Kind: store.BotKnowledgeProposalKnowledge, Path: "knowledge/topic.md", Content: "# Exact knowledge 世界\n"}}}
		lease := store.BotKnowledgeExtractionLease{BotID: b.ID, ExtractionID: extractionID, WorkerID: "shared-files", Fence: 1, ExpiresAt: time.Now().Add(4 * time.Minute)}
		record := store.BotKnowledgeExtraction{ID: extractionID, Input: input, State: store.BotKnowledgeExtractionPrepared, Revision: 3, Decision: &decision, DecisionDigest: store.BotKnowledgeDigest(decision)}
		knowledgeCtx := sandbox.WithBotKnowledgeCommitBarrier(auth, barrier)
		receipts, e := backend.PublishBotKnowledge(knowledgeCtx, home, lease, record, func(context.Context) error { return nil })
		if e != nil || len(receipts) != 1 {
			t.Fatalf("knowledge publication receipts: %+v %v", receipts, e)
		}
		if e = backend.VerifyBotKnowledge(auth, home, lease, record, receipts); e != nil {
			t.Fatal(e)
		}
		knowledge, e := backend.SnapshotBotKnowledge(auth, home)
		if e != nil || len(knowledge) != 1 || knowledge[0].Summary != decision.Proposals[0].Content {
			t.Fatalf("knowledge exact snapshot: %+v %v", knowledge, e)
		}
		t.Log("SHARED_BOT_STORAGE " + string(scope) + " knowledge-publication-receipt-exact")
		var archive bytes.Buffer
		archiveBarrier := func(c context.Context, h *sandbox.BotHomeBinding, op func(context.Context) error) error {
			if !h.Equal(home) {
				return store.ErrBotForbidden
			}
			return op(c)
		}
		manifest, e := backend.ExportBotHomeArchive(auth, home, &archive, archiveBarrier)
		if e != nil {
			t.Fatal(e)
		}
		target, e := backend.CreateBotHomeRestoreTargetFromSourceJournaled(auth, home, func(*sandbox.BotHomeBinding) error { return nil })
		if e != nil {
			t.Fatal(e)
		}
		ownership(string(scope)+"-restore", target, b.ID.String(), b.HomeSessionID.String())
		if e = backend.RestoreBotHomeArchive(auth, target, manifest, bytes.NewReader(archive.Bytes()), func(c context.Context, h *sandbox.BotHomeBinding, op func(context.Context) error) error {
			if !h.Equal(target) {
				return store.ErrBotForbidden
			}
			return op(c)
		}); e != nil {
			t.Fatal(e)
		}
		restored := *ref
		restored.Scope.BotID = uuid.MustParse(target.Scope.BotID)
		exact(read(target, restored), payload)
		data, e = backend.ReadBotHomeWorkspace(auth, target, taskPath, 1024)
		if e != nil {
			t.Fatal(e)
		}
		exact(data, payload)
		if target.Scope != home.Scope || target.Ref == home.Ref {
			t.Fatal("restore target changed logical identity or reused source")
		}
		targetBinding := assertOwnedPath(b, target)
		sourceBinding := assertOwnedPath(b, home)
		sameGeneration := targetBinding.Generation == sourceBinding.Generation
		targetIdentity := *targetBinding
		targetIdentity.Generation = sourceBinding.Generation
		if sameGeneration || targetIdentity != *sourceBinding {
			t.Fatalf("restore must change only generation: source=%+v target=%+v", sourceBinding, targetBinding)
		}
		if e = backend.VerifyBotKnowledge(auth, target, lease, record, receipts); e != nil {
			t.Fatal(e)
		}
		knowledge, e = backend.SnapshotBotKnowledge(auth, target)
		if e != nil || len(knowledge) != 1 || knowledge[0].Summary != decision.Proposals[0].Content {
			t.Fatalf("restored knowledge: %+v %v", knowledge, e)
		}
		t.Log("SHARED_BOT_STORAGE " + string(scope) + " protected-workspace-knowledge-archive-roundtrip")
		if backend.Kind() == sandbox.BackendKindK8s {
			restartSharedKubernetesService(t, ctx)
		} else {
			command := exec.CommandContext(ctx, "docker", "restart", os.Getenv("ASTONISH_SHARED_FILES_CONTAINER"))
			if output, e := command.CombinedOutput(); e != nil {
				t.Fatalf("restart: %s %v", output, e)
			}
			// Docker may change an ephemeral published port on restart. All adapters
			// share this exact client; no operations are in flight while updating it.
			deadline := time.Now().Add(30 * time.Second)
			ready := false
			for time.Now().Before(deadline) {
				mapping, portErr := exec.CommandContext(ctx, "docker", "port", os.Getenv("ASTONISH_SHARED_FILES_CONTAINER"), "9394/tcp").CombinedOutput()
				if portErr != nil {
					t.Fatalf("rediscover file-service listener: %s %v", mapping, portErr)
				}
				address := strings.TrimSpace(string(mapping))
				if strings.HasPrefix(address, "127.0.0.1:") && !strings.Contains(address, "\n") {
					endpoint = "http://" + address
					req, requestErr := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"/", nil)
					if requestErr != nil {
						t.Fatal(requestErr)
					}
					resp, probeErr := fileClient.HTTP.Do(req)
					if probeErr == nil {
						_, drainErr := io.Copy(io.Discard, resp.Body)
						closeErr := resp.Body.Close()
						if resp.StatusCode == http.StatusNotFound && drainErr == nil && closeErr == nil {
							fileClient.URL = endpoint
							ready = true
							break
						}
					}
				}
				time.Sleep(100 * time.Millisecond)
			}
			if !ready {
				t.Fatal("restarted file-service listener absent or unhealthy")
			}
		}
		exact(read(home, *ref), payload)
		exact(read(target, restored), payload)
		if e = backend.VerifyBotKnowledge(auth, home, lease, record, receipts); e != nil {
			t.Fatal(e)
		}
		if e = backend.VerifyBotKnowledge(auth, target, lease, record, receipts); e != nil {
			t.Fatal(e)
		}
		t.Log("SHARED_BOT_STORAGE " + string(scope) + " restart-exact-immutable")
		if e = studio.Shutdown(ctx); e != nil {
			t.Fatal(e)
		}
		if e = es.Close(); e != nil {
			t.Fatal(e)
		}
		svc, es, e = entstore.NewPlatformServices(ctx, entstore.Config{DSN: "file:" + filepath.Join(root, "platform.db"), DataDir: root})
		if e != nil {
			t.Fatal(e)
		}
		if e = es.InstallBotContentFileService(fileClient, "test-volume", "test-files", func(g sandbox.FileServiceGrant) (string, error) { return sandbox.SignFileServiceGrant([]byte(key), g) }); e != nil {
			t.Fatal(e)
		}
		if e = es.InstallBotContentHomeBackend(backend); e != nil {
			t.Fatal(e)
		}
		startAPI(false)
		org = getOrgDataStore(t, h, "shared-files")
		reopenedRepo := org.ForUser(owner).Bots()
		if scope == store.BotScopeTeam {
			reopenedRepo = org.ForTeam("files").Bots()
		}
		reopenedBot, resolveErr := reopenedRepo.Get(auth, b.ID)
		if resolveErr != nil || reopenedBot == nil || reopenedBot.HomeSessionID != b.HomeSessionID || reopenedBot.Scope != scope {
			t.Fatalf("reopened scoped Bot identity: %+v %v", reopenedBot, resolveErr)
		}
		if _, _, resolveErr = entstore.ResolveBotHomeBinding(auth, reopenedRepo, b.ID); resolveErr != nil {
			t.Fatalf("reopened registered Home resolver: %v", resolveErr)
		}
		exact(get(b, "/download", "hello.txt"), changed)
		exact(get(sibling, "/download", "keep.txt"), payload)
		exact(read(home, *ref), payload)
		if e = backend.VerifyBotKnowledge(auth, home, lease, record, receipts); e != nil {
			t.Fatal(e)
		}
		t.Log("SHARED_BOT_STORAGE " + string(scope) + " api-sqlite-reopen-exact")
		// Use the same durable service reservation and manager reconciliation as
		// production retention; raw backend deletion is not cleanup authority.
		deleted, e := reopenedRepo.(store.BotPermanentDeleteStore).BeginPermanentDelete(auth, store.BotPermanentDeleteRequest{BotID: b.ID, ActorID: b.OwnerID, ExpectedRevision: reopenedBot.Revision, Confirm: true})
		if e != nil {
			t.Fatalf("authorize exact permanent deletion: %v", e)
		}
		cleanupCtx, e := execution.WithPrincipal(ctx, execution.Principal{Kind: execution.PrincipalKindService, Authentication: execution.AuthMethodOAuth, Surface: execution.SurfaceCode, ClientID: "shared-files-retention", OrgSlug: "shared-files", TeamSlug: "files", Authenticated: true, Scopes: []string{store.BotCleanupScope}})
		if e != nil {
			t.Fatal(e)
		}
		var claim *store.BotHomeCleanupClaim
		cleanup := &launcher.BotHomeManager{Backend: backend, Bots: reopenedRepo, Scope: scope, AuthorizeDelete: func(c context.Context, registered store.BotHomeBinding) (*sandbox.BotHomeBinding, error) {
			p, ok := execution.PrincipalFromContext(c)
			if !ok || p.Validate() != nil || p.Kind != execution.PrincipalKindService || p.Subject != "" || p.Surface != execution.SurfaceCode || !p.HasScope(store.BotCleanupScope) {
				return nil, store.ErrBotForbidden
			}
			if registered != deleted.Home || registered.StorageKey != home.Ref || registered.Backend != string(home.Backend) {
				return nil, store.ErrBotConflict
			}
			reserved, err := reopenedRepo.(store.BotHomeCleanupStore).ReserveHomeCleanup(c, registered, deleted.Revision)
			if err != nil {
				return nil, err
			}
			if reserved == nil || reserved.Request.Home != registered || reserved.Request.BotID != deleted.ID || reserved.Request.ExpectedRevision != deleted.Revision || reserved.OwnerID != home.Scope.UserID || reserved.OrgSlug != home.Scope.OrgID || reserved.TeamSlug != home.Scope.TeamID || claim != nil && *claim != *reserved {
				return nil, store.ErrBotConflict
			}
			claim = reserved
			return home.Clone(), nil
		}}
		if e = cleanup.Delete(cleanupCtx, deleted.Home); e != nil {
			t.Fatalf("authorized exact Home retirement: %v", e)
		}
		if claim == nil {
			t.Fatal("missing durable Home cleanup claim")
		}
		verified := store.WithBotCleanupVerifier(cleanupCtx, func(_ context.Context, q store.BotCleanupRequest) error {
			if q != claim.Request {
				return store.ErrBotConflict
			}
			return nil
		})
		if e = reopenedRepo.(store.BotCleanupStore).ConfirmCleanup(verified, claim.Request); e != nil {
			t.Fatalf("exact Home retirement receipt: %v", e)
		}
		exact(read(target, restored), payload)
		exact(get(sibling, "/download", "keep.txt"), payload)
		denyRead(sibling, "keep.txt")
		if backend.Kind() == sandbox.BackendKindK8s {
			verifySharedKubernetesClaim(t, ctx)
		} else if output, e := exec.CommandContext(ctx, "docker", "volume", "inspect", volume).CombinedOutput(); e != nil {
			t.Fatalf("shared volume removed: %s %v", output, e)
		}
		t.Log("SHARED_BOT_STORAGE " + string(scope) + " deletion-preserves-sibling-volume")
	}
	t.Log("SHARED_BOT_STORAGE complete")
}

// runComputeLifecycleDockerAcceptance proves the controller against a freshly
// rebuilt supervisor image. It intentionally does not claim HTTP Chat/Bot parity.
func runComputeLifecycleAcceptance(t *testing.T, backend sharedAcceptanceBackend, ctx context.Context, user string) {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	if docker, ok := backend.(*dockerbackend.DockerBackend); ok {
		// Export only this acceptance image, into only this fixture's layer directory.
		seed := "astonish-compute-seed-" + uuid.NewString()
		out, err := exec.CommandContext(ctx, "docker", "create", "--name="+seed, "--entrypoint=/bin/true", docker.SandboxImage()).CombinedOutput()
		if err != nil {
			t.Fatalf("seed image: %s %v", out, err)
		}
		defer exec.Command("docker", "rm", "-f", seed).Run()
		rootfs := filepath.Join(docker.LayersDir(), "@base", "rootfs")
		must(os.MkdirAll(rootfs, 0755))
		export := exec.CommandContext(ctx, "docker", "export", seed)
		pipe, err := export.StdoutPipe()
		must(err)
		extract := exec.CommandContext(ctx, "tar", "-C", rootfs, "-xf", "-")
		extract.Stdin = pipe
		must(export.Start())
		if out, err = extract.CombinedOutput(); err != nil {
			_ = export.Process.Kill()
			_ = export.Wait()
			t.Fatalf("export rootfs: %s %v", out, err)
		}
		must(export.Wait())
		// The sandbox-base image has an outer chroot wrapper at "astonish".
		// A composed workload base instead contains the actual node binary there;
		// exporting this minimal image must reproduce that production layer contract.
		nodeBinary, err := os.ReadFile(filepath.Join(rootfs, "usr/local/bin/astonish-host"))
		must(err)
		must(os.WriteFile(filepath.Join(rootfs, "usr/local/bin/astonish"), nodeBinary, 0755))
	}
	id := uuid.NewString()
	owner := sandbox.ComputeOwner{Kind: sandbox.ComputeOwnerChat, OrgID: "shared-files", Scope: store.FileResourceUser, OwnerID: user, ResourceID: id}
	digest := sha256.Sum256([]byte(os.Getenv("ASTONISH_SANDBOX_IMAGE")))
	recipe := sandbox.RecipeDigest(hex.EncodeToString(digest[:]))
	binding := store.FileStorageBinding{Version: 1, Adapter: store.SharedFilesV1, BackendID: string(backend.Kind()), StorageInstanceID: "test-volume", OrgID: owner.OrgID, ResourceScope: owner.Scope, OwnerID: user, ResourceID: id, Generation: uuid.NewString()}
	// Ensure via persistent service, never a shell filesystem helper.
	files := &sandbox.BotFileService{Client: &sandbox.FileServiceClient{URL: os.Getenv("ASTONISH_SHARED_FILES_URL"), HTTP: &http.Client{Timeout: 30 * time.Second}}, SigningKey: []byte(os.Getenv("ASTONISH_SHARED_FILES_KEY")), StorageInstanceID: "test-volume", Audience: "test-files", Volume: os.Getenv("ASTONISH_SHARED_FILES_VOLUME"), Backend: backend.Kind()}
	must((&api.SharedSessionFiles{Service: files}).Ensure(ctx, binding))
	spec := sandbox.SessionSpec{SessionID: id, Type: sandbox.SessionTypeChat, UserID: user, Workspace: &sandbox.SessionWorkspace{Binding: binding, MountPath: "/workspace"}}
	clock := time.Now()
	callbacks := &sandbox.ComputeLifecycleCallbacks{
		Acquire: func(c context.Context, token sandbox.ComputeRunToken, prev *sandbox.ComputeRunToken) error {
			err := backend.AcquireComputeRun(c, id, spec, token, prev)
			return err
		},
		TerminateAndVerify: func(c context.Context, token sandbox.ComputeRunToken) error {
			if e := backend.TerminateComputeRun(c, id, token); e != nil {
				return e
			}
			return backend.VerifyComputeRunRevoked(c, id, token)
		},
		Destroy: func(c context.Context, token sandbox.ComputeRunToken) error {
			return backend.DestroyComputeRun(c, id, token)
		},
		Stop: func(c context.Context, token sandbox.ComputeRunToken) error {
			return backend.StopComputeRun(c, id, token)
		},
	}
	controller, err := sandbox.NewComputeLifecycle(sandbox.ComputeLifecycleConfig{Owner: owner, Recipe: recipe, IdleTimeout: time.Minute, CleanupTimeout: time.Minute, Now: func() time.Time { return clock }, Callbacks: callbacks})
	must(err)
	defer backend.DestroySession(context.Background(), id)
	defer func() {
		c, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if e := controller.Shutdown(c); e != nil {
			t.Errorf("controller shutdown: %v", e)
		}
	}()
	physical := func(token sandbox.ComputeRunToken) string {
		pid := sharedAcceptancePhysicalID(t, ctx, backend, id)
		raw, _ := json.Marshal(map[string]any{"physical_id": pid, "token": token})
		t.Log("COMPUTE_PHYSICAL " + string(raw))
		return pid
	}
	contexts := make(map[sandbox.ComputeRunToken]context.Context)
	shell := func(token sandbox.ComputeRunToken, script string) []byte {
		runctx, ok := contexts[token]
		if !ok {
			var e error
			runctx, e = backend.ComputeRunContext(ctx, id, token)
			must(e)
			contexts[token] = runctx
		}
		r, e := backend.Exec(runctx, id, sandbox.ExecSpec{Command: []string{"/bin/sh", "-c", script}})
		if e != nil || r == nil || r.ExitCode != 0 {
			t.Fatalf("managed shell: %+v %v", r, e)
		}
		return r.Stdout
	}
	first, err := controller.Acquire(ctx, owner, recipe)
	must(err)
	pid := physical(first.Token)
	shell(first.Token, "printf 'persistent-compute-bytes' > /workspace/compute.txt")
	clock = clock.Add(24 * time.Hour)
	if controller.EvictIdle(ctx, first.Token) != sandbox.ErrComputeLifecycleBusy {
		t.Fatal("active assignment idle-evicted")
	}
	t.Log("COMPUTE_LIFECYCLE active-idle-immunity")
	must(controller.Release(ctx, first.Token))
	must(backend.VerifyComputeRunRevoked(ctx, id, first.Token))
	if controller.Snapshot().State != sandbox.ComputeWarmIdle {
		t.Fatal("verified release not warm")
	}
	t.Log("COMPUTE_LIFECYCLE backend-revocation")
	second, err := controller.Acquire(ctx, owner, recipe)
	must(err)
	if physical(second.Token) != pid || second.Token.Epoch <= first.Token.Epoch || second.Token.RunID == first.Token.RunID {
		t.Fatal("no exact physical/fresh epoch handoff")
	}
	t.Log("COMPUTE_LIFECYCLE same-physical-new-epoch")
	if err = backend.DestroyComputeRun(ctx, id, first.Token); err == nil {
		t.Fatal("stale cleanup accepted")
	}
	if err = controller.EvictIdle(ctx, first.Token); err != sandbox.ErrComputeLifecycleStale {
		t.Fatal("stale timer accepted")
	}
	if _, err = backend.Exec(contexts[first.Token], id, sandbox.ExecSpec{Command: []string{"/bin/true"}}); err == nil {
		t.Fatal("stale launch accepted")
	}
	t.Log("COMPUTE_LIFECYCLE stale-token-fenced")
	// setsid descendants survive shell return but remain in the protected cgroup.
	shell(second.Token, "setsid /bin/sh -c 'while :; do sleep 1; done' </dev/null >/dev/null 2>&1 &")
	must(controller.Release(ctx, second.Token))
	must(backend.VerifyComputeRunRevoked(ctx, id, second.Token))
	t.Log("COMPUTE_LIFECYCLE detached-descendants-joined")
	clock = clock.Add(2 * time.Minute)
	must(controller.EvictIdle(ctx, second.Token))
	state, err := backend.SessionState(ctx, id)
	must(err)
	if state != sharedAcceptanceIdleState(backend) {
		t.Fatalf("idle state: %v", state)
	}
	third, err := controller.Acquire(ctx, owner, recipe)
	must(err)
	resumed := physical(third.Token)
	if backend.Kind() == sandbox.BackendKindDocker && resumed != pid {
		t.Fatal("idle resume replaced physical container")
	}
	if string(shell(third.Token, "cat /workspace/compute.txt")) != "persistent-compute-bytes" {
		t.Fatal("idle resume lost files")
	}
	t.Log("COMPUTE_LIFECYCLE idle-stop-resume-files")
	must(controller.RegisterCloseRun(third.Token, func(context.Context) error { return fmt.Errorf("injected transport close failure") }))
	if err = controller.Release(ctx, third.Token); err == nil {
		t.Fatal("failed transport allowed warm release")
	}
	state, err = backend.SessionState(ctx, id)
	must(err)
	if state != sandbox.SessionStateGone || controller.Snapshot().State != sandbox.ComputeAbsent {
		t.Fatal("unproven transport did not destroy exact compute")
	}
	t.Log("COMPUTE_LIFECYCLE transport-failure-exact-destroy")
}

// runSessionCompatibilityAcceptance uses real Studio admission, tenant SQLite and
// Docker compute. An unavailable provider may stop generation, but never stands
// in for file or resume evidence: those are checked independently below.
// runNativeSessionFilesAcceptance holds a real authenticated Studio/SQLite stack
// for the native browser drill. Publication below is an API-backed artifact fixture,
// NOT agent tool execution; the separate production shell/tool gate remains required.
func runNativeSessionFilesAcceptance(t *testing.T, h *Harness, svc *store.Services, auth context.Context, owner, token string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Minute)
	defer cancel()
	readyPath, donePath := os.Getenv("ASTONISH_NATIVE_FILES_READY"), os.Getenv("ASTONISH_NATIVE_FILES_DONE")
	for _, path := range []string{readyPath, donePath} {
		if !filepath.IsAbs(path) {
			t.Fatal("BLOCKED: absolute isolated native readiness/completion paths required")
		}
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatal("BLOCKED: native handshake paths must initially be absent")
		}
	}
	if readyPath == donePath || svc.SessionFilesFactory == nil {
		t.Fatal("BLOCKED: distinct handshake paths and production session files required")
	}
	auth = store.WithTeamSlug(store.WithOrgSlug(auth, "shared-files"), "files")
	client := &http.Client{Timeout: 45 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	request := func(method, path string, body []byte, credential string) (int, []byte) {
		req, err := http.NewRequestWithContext(ctx, method, h.BaseURL+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if credential != "" {
			req.AddCookie(&http.Cookie{Name: "astonish_access", Value: credential})
		}
		req.Header.Set("X-Team-Slug", "files")
		if method == http.MethodPost && strings.HasPrefix(path, "/api/studio/chat") {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		data, readErr := io.ReadAll(io.LimitReader(res.Body, 4<<20))
		closeErr := res.Body.Close()
		if readErr != nil || closeErr != nil {
			t.Fatalf("native HTTP read/close: %v %v", readErr, closeErr)
		}
		return res.StatusCode, data
	}
	// Native Studio history requests use the default Chat app namespace (no ?app=).
	const appName = "astonish"
	admission, _ := json.Marshal(map[string]any{"message": "API-backed files acceptance fixture only; no agent tool execution", "appName": appName})
	status, data := request(http.MethodPost, "/api/studio/chat", admission, token)
	if status != http.StatusOK || bytes.Contains(data, []byte("Session file storage admission failed")) {
		t.Fatalf("BLOCKED: native production admission HTTP %d: %s", status, data)
	}
	org := getOrgDataStore(t, h, "shared-files")
	ss := org.ForUser(owner).Sessions()
	metas, err := ss.ListSessionMetas(auth, appName, owner)
	if err != nil || len(metas) != 1 {
		t.Fatalf("BLOCKED: native HTTP admission persisted session: %+v %v", metas, err)
	}
	id := metas[0].ID
	binding, err := ss.(store.SessionFileBindingStore).GetSessionFileBinding(auth, id)
	if err != nil || binding == nil || binding.Adapter != store.SharedFilesV1 || binding.OwnerID != owner || binding.ResourceID != id || binding.Validate() != nil {
		t.Fatalf("BLOCKED: native personal shared binding: %+v %v", binding, err)
	}
	const filename = "exact.txt"
	payload := []byte("Native API-backed persistent files fixture: exact authorized bytes.")
	sum := sha256.Sum256(payload)
	digest := hex.EncodeToString(sum[:])
	fileURL := "/api/studio/sessions/" + id + "/files"
	downloadURL := fileURL + "/download?path=" + filename
	readback := func() store.BotFileEntry {
		status, data := request(http.MethodGet, fileURL+"/stat?path="+filename, nil, token)
		var entry store.BotFileEntry
		if status != http.StatusOK || json.Unmarshal(data, &entry) != nil || entry.Path != filename || entry.Kind != store.BotFileRegular || entry.SizeBytes != int64(len(payload)) || entry.SHA256 != digest {
			t.Fatalf("native exact stat: status=%d entry=%+v", status, entry)
		}
		status, data = request(http.MethodGet, fileURL+"/preview?path="+filename, nil, token)
		var preview struct {
			Content   string `json:"content"`
			Truncated bool   `json:"truncated"`
		}
		if status != http.StatusOK || json.Unmarshal(data, &preview) != nil || preview.Truncated || !bytes.Equal([]byte(preview.Content), payload) {
			t.Fatalf("native exact preview: status=%d", status)
		}
		status, data = request(http.MethodGet, downloadURL, nil, token)
		if status != http.StatusOK || !bytes.Equal(data, payload) || sha256.Sum256(data) != sum {
			t.Fatalf("native exact download: status=%d", status)
		}
		return entry
	}
	// This publication intentionally uses real authorized HTTP, not a tool mock.
	// Only successful upload AND exact stat/preview/download generate render events.
	publishNativeAPIFile := func() {
		status, data := request(http.MethodPost, fileURL+"/upload?path="+filename, payload, token)
		var uploaded store.BotFileEntry
		if status != http.StatusOK || json.Unmarshal(data, &uploaded) != nil || uploaded.SHA256 != digest || uploaded.SizeBytes != int64(len(payload)) {
			t.Fatalf("native authorized upload: status=%d", status)
		}
		entry := readback()
		current, err := ss.Get(auth, &adksession.GetRequest{AppName: appName, UserID: owner, SessionID: id})
		if err != nil || current == nil || current.Session == nil {
			t.Fatalf("native persisted ADK session: %v", err)
		}
		callID := "native-api-backed-" + uuid.NewString()
		for _, content := range []*genai.Content{
			{Role: "model", Parts: []*genai.Part{{Text: "API-backed artifact fixture; not production agent-tool execution."}, {FunctionCall: &genai.FunctionCall{ID: callID, Name: "write_file", Args: map[string]any{"path": "/workspace/" + filename, "content": string(payload)}}}}},
			{Role: "user", Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{ID: callID, Name: "write_file", Response: map[string]any{"success": true, "path": "/workspace/" + filename, "sha256": entry.SHA256, "size_bytes": entry.SizeBytes, "fixture_kind": "api-backed-artifact-not-agent-tool-execution"}}}}},
		} {
			event := &adksession.Event{ID: uuid.NewString(), Author: "assistant", Timestamp: time.Now().UTC(), LLMResponse: model.LLMResponse{Content: content}}
			if err := ss.AppendEvent(auth, current.Session, event); err != nil {
				t.Fatal(err)
			}
		}
		status, data = request(http.MethodGet, "/api/studio/sessions/"+id, nil, token)
		var detail api.StudioSessionDetailResponse
		if status != http.StatusOK || json.Unmarshal(data, &detail) != nil || len(detail.Artifacts) != 1 || detail.Artifacts[0].Path != "/workspace/"+filename || detail.Artifacts[0].FileName != filename {
			t.Fatalf("native production artifact rendering contract: status=%d artifacts=%+v", status, detail.Artifacts)
		}
	}
	publishNativeAPIFile()
	for _, credential := range []string{"", "invalid"} {
		status, _ := request(http.MethodGet, downloadURL, nil, credential)
		if status != http.StatusUnauthorized && status != http.StatusForbidden {
			t.Fatalf("native unauthenticated download not denied: %d", status)
		}
	}
	other := createUser(t, ctx, h, "native-other@test.local", "Other")
	orgRecord, err := h.Store.Organizations().GetBySlug(ctx, "shared-files")
	if err != nil {
		t.Fatal(err)
	}
	addOrgMember(t, ctx, h, other, orgRecord.ID, "member")
	team, err := org.Teams().GetTeamBySlug(ctx, "files")
	if err != nil {
		t.Fatal(err)
	}
	addTeamMember(t, ctx, org, other, team.ID, "member")
	provisionPersonalSchema(t, ctx, org, other)
	otherToken, err := api.NewJWTIssuer(defaultJWTSecret, 15*time.Minute, 90*24*time.Hour).IssueAccessToken(other, "native-other@test.local", "Other", "shared-files", "files", "member", "")
	if err != nil {
		t.Fatal(err)
	}
	status, _ = request(http.MethodGet, downloadURL, nil, otherToken)
	if status != http.StatusForbidden && status != http.StatusNotFound {
		t.Fatalf("native wrong owner download not denied: %d", status)
	}
	target, err := url.Parse(h.BaseURL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = &http.Transport{ResponseHeaderTimeout: 45 * time.Second}
	defer proxy.Transport.(*http.Transport).CloseIdleConnections()
	bootstrapPath := "/native-bootstrap/" + uuid.NewString() + uuid.NewString()
	deadline, _ := ctx.Deadline()
	var server *httptest.Server
	server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != server.Listener.Addr().String() {
			http.Error(w, "invalid fixture origin", http.StatusForbidden)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if !time.Now().Before(deadline) || ctx.Err() != nil {
			http.Error(w, "fixture expired", http.StatusGone)
			return
		}
		if r.URL.Path == bootstrapPath {
			if r.Method != http.MethodGet || r.URL.RawQuery != "" {
				http.Error(w, "invalid bootstrap", http.StatusBadRequest)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "astonish_access", Value: token, HttpOnly: true, SameSite: http.SameSiteLaxMode, Path: "/", Expires: deadline})
			http.Redirect(w, r, "/#/chat/"+id, http.StatusSeeOther)
			return
		}
		// Never inject a viewer/principal or owner cookie into ordinary requests.
		proxy.ServeHTTP(w, r)
	}))
	server.Config.ReadHeaderTimeout = 5 * time.Second
	server.Config.WriteTimeout = 60 * time.Second
	server.Config.IdleTimeout = 60 * time.Second
	server.Start()
	defer server.Close()
	ready := map[string]any{"schema_version": 1, "bootstrap_url": server.URL + bootstrapPath, "url": server.URL + bootstrapPath, "origin": server.URL, "chat_url": server.URL + "/#/chat/" + id, "org": "shared-files", "team": "files", "session_id": id, "filename": filename, "text": string(payload), "download_url": downloadURL, "sha256": digest, "fixture_kind": "api-backed-artifact-not-agent-tool-execution"}
	raw, err := json.Marshal(ready)
	if err != nil {
		t.Fatal(err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(readyPath), ".native-ready-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmp.Name())
	if err = tmp.Chmod(0600); err != nil {
		tmp.Close()
		t.Fatal(err)
	}
	if _, err = tmp.Write(raw); err != nil {
		tmp.Close()
		t.Fatal(err)
	}
	if err = tmp.Sync(); err != nil {
		tmp.Close()
		t.Fatal(err)
	}
	if err = tmp.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(tmp.Name(), readyPath); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(readyPath)
	t.Log("NATIVE_SESSION_FILES api-backed-artifact-ready-before-runtime")
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		raw, err := os.ReadFile(donePath)
		if err == nil {
			var done struct {
				SchemaVersion int    `json:"schema_version"`
				Status        string `json:"status"`
				SessionID     string `json:"session_id"`
				SHA256        string `json:"sha256"`
			}
			if json.Unmarshal(raw, &done) != nil || done.SchemaVersion != 1 || done.Status != "PASS" || done.SessionID != id || done.SHA256 != digest {
				t.Fatal("native driver completion missing exact successful receipt")
			}
			readback()
			t.Log("NATIVE_SESSION_FILES final-authenticated-exact-readback")
			return
		}
		if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("native driver completion timeout/cancel: %v", ctx.Err())
		case <-ticker.C:
		}
	}
}

func runSessionCompatibilityAcceptance(t *testing.T, h *Harness, svc *store.Services, backend sharedAcceptanceBackend, registry *sandbox.SessionRegistry, auth context.Context, owner, token string, enableLegacyRuntime func()) {
	t.Helper()
	ctx := t.Context()
	auth = store.WithTeamSlug(store.WithOrgSlug(auth, "shared-files"), "files")
	request := func(method, path string, body []byte, credential string) (int, []byte) {
		req, err := http.NewRequestWithContext(ctx, method, h.BaseURL+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.AddCookie(&http.Cookie{Name: "astonish_access", Value: credential})
		req.Header.Set("X-Team-Slug", "files")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		return res.StatusCode, data
	}
	chat := func(id string) {
		raw, _ := json.Marshal(map[string]any{"sessionId": id, "message": "File compatibility admission only", "appName": "files-acceptance"})
		status, data := request("POST", "/api/studio/chat", raw, token)
		if status != 200 {
			t.Fatalf("BLOCKED: production session admission HTTP %d: %s", status, data)
		}
		if bytes.Contains(data, []byte("Session file storage admission failed")) {
			t.Fatalf("BLOCKED: production session admission SSE: %s", data)
		}
	}
	org := getOrgDataStore(t, h, "shared-files")
	ss := org.ForUser(owner).Sessions()
	chat("")
	metas, err := ss.ListSessionMetas(auth, "files-acceptance", owner)
	if err != nil || len(metas) != 1 {
		t.Fatalf("BLOCKED: real HTTP admission did not persist one session: %+v %v", metas, err)
	}
	id := metas[0].ID
	binding, err := ss.(store.SessionFileBindingStore).GetSessionFileBinding(auth, id)
	if err != nil || binding == nil || binding.Adapter != store.SharedFilesV1 {
		t.Fatalf("BLOCKED: shared binding not admitted: %+v %v", binding, err)
	}
	t.Log("SESSION_FILES binding-admitted-before-runtime")
	if docker, ok := backend.(*dockerbackend.DockerBackend); ok {
		// Export the preinstalled image into this isolated test's base layer. Never
		// mutate user base layers or call the non-isolated fixed-name seed helper.
		seedName := "astonish-files-seed-" + uuid.NewString()
		cmd := exec.CommandContext(ctx, "docker", "container", "create", "--name="+seedName, "--entrypoint=/bin/true", docker.SandboxImage())
		if out, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("seed: %s %v", out, e)
		}
		defer exec.Command("docker", "rm", "-f", seedName).Run()
		rootfs := filepath.Join(docker.LayersDir(), "@base", "rootfs")
		if err = os.MkdirAll(rootfs, 0755); err != nil {
			t.Fatal(err)
		}
		export := exec.CommandContext(ctx, "docker", "export", seedName)
		pipe, err := export.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		extract := exec.CommandContext(ctx, "tar", "-C", rootfs, "-xf", "-")
		extract.Stdin = pipe
		if err = export.Start(); err != nil {
			t.Fatal(err)
		}
		if out, e := extract.CombinedOutput(); e != nil {
			_ = export.Process.Kill()
			_ = export.Wait()
			t.Fatalf("extract: %s %v", out, e)
		}
		if err = export.Wait(); err != nil {
			t.Fatal(err)
		}
	}
	spec := sandbox.SessionSpec{SessionID: id, Type: sandbox.SessionTypeChat, UserID: owner, Workspace: &sandbox.SessionWorkspace{Binding: *binding, MountPath: "/workspace"}}
	if _, err = backend.CreateSession(auth, spec); err != nil {
		t.Fatal(err)
	}
	defer backend.DestroySession(context.Background(), id)
	if err = backend.WaitForSessionReady(auth, id); err != nil {
		t.Fatal(err)
	}
	shell := func(session, script string) []byte {
		// Production tool callers enter the composed overlay through the
		// canonical wrapper; Docker adds it implicitly, Kubernetes does not.
		// Shared Kubernetes workspaces are written as the public workload
		// identity (1000) on root-squashed RWX storage; root writes would be
		// anonymous-owned and correctly refused by the file service. Released
		// legacy sessions keep their historical root rootfs semantics.
		if backend.Kind() == sandbox.BackendKindK8s && session == id {
			script = "exec setpriv --reuid=1000 --regid=1000 --clear-groups /bin/sh -c '" + strings.ReplaceAll(script, "'", `'\''`) + "'"
		}
		result, e := backend.Exec(auth, session, sandbox.ExecSpec{Command: []string{"/usr/local/bin/astonish-shell", "/bin/sh", "-c", script}})
		if e != nil || result == nil || result.ExitCode != 0 {
			diag, _ := backend.Exec(auth, session, sandbox.ExecSpec{Command: []string{"/usr/local/bin/astonish-shell", "/bin/sh", "-c", "id; ls -ldn /workspace /workspace/. 2>&1; touch /workspace/.probe 2>&1; echo touch=$?"}})
			if diag != nil {
				t.Logf("shell diagnostics: exit=%d stdout=%q stderr=%q", diag.ExitCode, diag.Stdout, diag.Stderr)
			}
			t.Fatalf("shell: %+v %v", result, e)
		}
		return result.Stdout
	}
	payload := []byte("exact session bytes: 世界\nWORKSPACE_READY\n")
	shell(id, "test -d /workspace && printf '%s' '"+string(payload)+"' > /workspace/exact.txt")
	fileURL := "/api/studio/sessions/" + id + "/files"
	assertDownload := func() {
		status, data := request("GET", fileURL+"/download?path=exact.txt", nil, token)
		if status != 200 || !bytes.Equal(data, payload) {
			t.Fatalf("exact download: %d %q", status, data)
		}
	}
	assertDownload()
	t.Log("SESSION_FILES shell-to-authorized-api-exact")
	status, data := request("POST", fileURL+"/upload?path=api.txt", payload, token)
	if status != 200 {
		t.Fatalf("upload: %d %s", status, data)
	}
	if !bytes.Equal(shell(id, "cat /workspace/api.txt"), payload) {
		t.Fatal("API/shell bytes differ")
	}
	t.Log("SESSION_FILES api-to-shell-exact")
	// Capture the real immutable compute ID before teardown. SessionState fails
	// closed for a removed registry row, so Gone alone is not physical evidence.
	computeID := sharedAcceptancePhysicalID(t, ctx, backend, id)
	assertPhysicalState := func(want sandbox.SessionState) {
		if backend.Kind() == sandbox.BackendKindK8s {
			assertSharedKubernetesPhysicalState(t, ctx, id, computeID, want)
			return
		}
		actual, e := backend.SessionState(auth, id)
		if want == sandbox.SessionStateGone {
			if err := backend.VerifySessionDestroyed(ctx, id); err != nil {
				t.Fatal(err)
			}
			return
		}
		if e != nil || actual != want {
			t.Fatalf("physical state: %s %v", actual, e)
		}
		out, e := exec.CommandContext(ctx, "docker", "inspect", "--format", "{{.State.Status}}", computeID).CombinedOutput()
		if e != nil || strings.TrimSpace(string(out)) != "exited" {
			t.Fatalf("stopped: %q %v", out, e)
		}
	}
	for _, state := range []sandbox.SessionState{sandbox.SessionStateStopped, sandbox.SessionStateGone} {
		if state == sandbox.SessionStateStopped {
			err = backend.StopSession(auth, id)
		} else {
			err = backend.DestroySession(auth, id)
		}
		if err != nil {
			t.Fatal(err)
		}
		assertPhysicalState(state)
		t.Log("SESSION_FILES_REFRESH_BEGIN " + string(state) + " " + fmt.Sprint(time.Now().UnixNano()))
		for i := 0; i < 5; i++ {
			assertDownload()
			status, data = request("GET", fileURL, nil, token)
			if status != 200 {
				t.Fatalf("list: %d %s", status, data)
			}
		}
		assertPhysicalState(state)
		t.Log("SESSION_FILES_REFRESH_END " + string(state) + " " + fmt.Sprint(time.Now().UnixNano()))
		t.Log("SESSION_FILES " + string(state) + "-refresh-exact")
	}
	for _, path := range []string{"../private/secret", "/files/v1/orgs/shared-files", "missing.txt"} {
		status, _ = request("GET", fileURL+"/download?path="+url.QueryEscape(path), nil, token)
		if status == 200 {
			t.Fatalf("unsafe/missing path accepted: %s", path)
		}
	}
	status, _ = request("GET", fileURL+"/download?path=exact.txt", nil, "invalid")
	if status == 200 {
		t.Fatal("unauthenticated file access")
	}
	other := createUser(t, ctx, h, "files-other@test.local", "Other")
	orgRecord, e := h.Store.Organizations().GetBySlug(ctx, "shared-files")
	if e != nil {
		t.Fatal(e)
	}
	addOrgMember(t, ctx, h, other, orgRecord.ID, "member")
	provisionPersonalSchema(t, ctx, org, other)
	otherToken, e := api.NewJWTIssuer(defaultJWTSecret, 15*time.Minute, 90*24*time.Hour).IssueAccessToken(other, "files-other@test.local", "Other", "shared-files", "files", "member", "")
	if e != nil {
		t.Fatal(e)
	}
	status, _ = request("GET", fileURL+"/download?path=exact.txt", nil, otherToken)
	if status == 200 {
		t.Fatal("foreign personal accepted")
	}
	t.Log("SESSION_FILES foreign-personal-denied")
	// Explicit team file resource uses the real tenant store and trusted file
	// service factory; ordinary Chat admission remains personal by default.
	teamSession := uuid.NewString()
	teamStore := org.ForTeam("files").Sessions()
	if err = teamStore.AddSessionMeta(auth, store.SessionMeta{ID: teamSession, AppName: "files-acceptance", UserID: owner, WorkspaceDir: "/workspace"}); err != nil {
		t.Fatal(err)
	}
	files, err := svc.SessionFilesFactory(auth, svc)
	if err != nil {
		t.Fatal(err)
	}
	teamBinding, err := files.NewBinding(auth, store.FileStorageBinding{OrgID: "shared-files", ResourceScope: store.FileResourceTeam, OwnerID: "files", ResourceID: teamSession})
	if err != nil {
		t.Fatal(err)
	}
	teamBinding, err = teamStore.(store.SessionFileBindingStore).BindSessionFiles(auth, teamSession, *teamBinding)
	if err != nil {
		t.Fatal(err)
	}
	if err = files.Ensure(auth, *teamBinding); err != nil {
		t.Fatal(err)
	}
	status, data = request("POST", "/api/studio/sessions/"+teamSession+"/files/upload?path=exact.txt", payload, token)
	if status != 200 {
		t.Fatalf("team authorized upload: %d %s", status, data)
	}
	teamURL := "/api/studio/sessions/" + teamSession + "/files/download?path=exact.txt"
	status, data = request("GET", teamURL, nil, token)
	if status != 200 || !bytes.Equal(data, payload) {
		t.Fatalf("team authorized exact bytes: %d %s", status, data)
	}
	status, _ = request("GET", teamURL, nil, otherToken)
	if status == 200 {
		t.Fatal("foreign team accepted")
	}
	t.Log("SESSION_FILES foreign-team-denied")
	team, err := org.Teams().GetTeamBySlug(ctx, "files")
	if err != nil {
		t.Fatal(err)
	}
	addTeamMember(t, ctx, org, other, team.ID, "member")
	// Team-scoped storage never widens access beyond the session owner: a
	// current teammate who cannot read the session history cannot read files.
	status, _ = request("GET", teamURL, nil, otherToken)
	if status != 404 {
		t.Fatalf("teammate reached another owner's team session files: %d", status)
	}
	t.Log("SESSION_FILES teammate-non-owner-denied")
	if err = org.Teams().RemoveMember(ctx, other, team.ID); err != nil {
		t.Fatal(err)
	}
	status, _ = request("GET", teamURL, nil, otherToken)
	if status == 200 {
		t.Fatal("revoked team membership accepted")
	}
	t.Log("SESSION_FILES revoked-membership-denied")
	// Denial must not consult an available host artifact with the same name.
	if err = os.WriteFile(filepath.Join(h.DataDir, "missing.txt"), payload, 0600); err != nil {
		t.Fatal(err)
	}
	status, _ = request("GET", "/api/studio/artifacts/content?session="+id+"&path=/workspace/missing.txt", nil, token)
	if status == 200 {
		t.Fatal("shared error fell back")
	}
	t.Log("SESSION_FILES denial-no-fallback")
	// Released fixture: retain its old rootfs, then classify through the real
	// resume request, never by binding a fake legacy adapter in the harness.
	legacy := uuid.NewString()
	if err = ss.AddSessionMeta(auth, store.SessionMeta{ID: legacy, AppName: "files-acceptance", UserID: owner, WorkspaceDir: "/root"}); err != nil {
		t.Fatal(err)
	}
	// The released platform recipe belongs in the same tenant registry used by
	// real HTTP resume, not the fixture's personal-mode default registry.
	registry.SetStoreResolver(func(orgSlug, teamSlug string) store.SandboxSessionStore {
		return h.Store.SandboxSessionsForTeam(auth, orgSlug, teamSlug)
	})
	registry.SetSessionScope(legacy, "shared-files", "files")
	if _, err = backend.CreateSession(auth, sandbox.SessionSpec{SessionID: legacy, Type: sandbox.SessionTypeChat, UserID: owner, Image: os.Getenv("ASTONISH_SANDBOX_IMAGE")}); err != nil {
		t.Fatal(err)
	}
	defer backend.DestroySession(context.Background(), legacy)
	if err = backend.WaitForSessionReady(auth, legacy); err != nil {
		t.Fatal(err)
	}
	shell(legacy, "printf released-rootfs > /root/released.txt")
	if err = backend.StopSession(auth, legacy); err != nil {
		t.Fatal(err)
	}
	enableLegacyRuntime()
	chat(legacy)
	old, err := ss.(store.SessionFileBindingStore).GetSessionFileBinding(auth, legacy)
	if err != nil || old == nil || old.Adapter != store.LegacyChatSandboxV1 {
		t.Fatalf("BLOCKED: legacy production resume adapter: %+v %v", old, err)
	}
	if err = backend.StartSession(auth, legacy); err != nil {
		t.Fatal(err)
	}
	if err = backend.WaitForSessionReady(auth, legacy); err != nil {
		t.Fatal(err)
	}
	if string(shell(legacy, "cat /root/released.txt")) != "released-rootfs" {
		t.Fatal("legacy rootfs replaced")
	}
	row, err := registry.GetSession(legacy)
	if err != nil || row == nil {
		t.Fatal("legacy recipe lost", err)
	}
	t.Log("SESSION_FILES legacy-recorded-resume-retains-rootfs")
	status, data = request("GET", "/api/studio/artifacts?session="+legacy+"&path=/root/released.txt", nil, token)
	if status != 200 || string(data) != "released-rootfs" {
		if rc, e := backend.PullFile(auth, legacy, "/root/released.txt"); e != nil {
			t.Logf("direct legacy PullFile: %v", e)
		} else {
			b, re := io.ReadAll(rc)
			ce := rc.Close()
			t.Logf("direct legacy PullFile: %q read=%v close=%v", b, re, ce)
		}
		if st, e := backend.SessionState(auth, legacy); true {
			t.Logf("legacy state: %s %v", st, e)
		}
		t.Fatalf("BLOCKED: recorded legacy authorized API read: %d %q", status, data)
	}
	t.Log("SESSION_FILES legacy-api-read-exact")
	chat(legacy)
	again, err := ss.(store.SessionFileBindingStore).GetSessionFileBinding(auth, legacy)
	if err != nil || again == nil || *again != *old {
		t.Fatal("legacy binding changed", err)
	}
	t.Log("SESSION_FILES complete")
	_ = svc // exact production services are installed by the caller
}

// productionComputeTrace observes the real backend, without replacing execution,
// supervisor revocation, storage, or production runtime construction.
var _ sandbox.BotHomeRecoveryBackend = (*productionComputeTrace)(nil)
var _ sandbox.BotHomeSessionBinder = (*productionComputeTrace)(nil)

type productionComputeTrace struct {
	sharedAcceptanceBackend
	mu     sync.Mutex
	tokens map[string][]sandbox.ComputeRunToken
	t      *testing.T
}

func (b *productionComputeTrace) BindBotHomeSession(home *sandbox.BotHomeBinding, id string) error {
	// Preserve the concrete backend's metadata-only capability through the narrow
	// trace interface. HomeManager uses it to alias the run and acquire its durable
	// epoch; losing it leaves the managed private worker without admission.
	binder, ok := b.sharedAcceptanceBackend.(sandbox.BotHomeSessionBinder)
	if !ok {
		return store.ErrBotUnsupported
	}
	return binder.BindBotHomeSession(home, id)
}

func (b *productionComputeTrace) Exec(ctx context.Context, id string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
	result, err := b.sharedAcceptanceBackend.Exec(ctx, id, spec)
	if err != nil {
		b.t.Logf("COMPUTE_EXEC_ERROR session=%s command=%q error=%v", id, spec.Command, err)
	} else if result.ExitCode != 0 {
		b.t.Logf("COMPUTE_EXEC_ERROR session=%s command=%q exit=%d stderr=%s", id, spec.Command, result.ExitCode, result.Stderr)
	}
	return result, err
}

func (b *productionComputeTrace) AcquireComputeRun(ctx context.Context, id string, spec sandbox.SessionSpec, token sandbox.ComputeRunToken, previous *sandbox.ComputeRunToken) error {
	if err := b.sharedAcceptanceBackend.AcquireComputeRun(ctx, id, spec, token, previous); err != nil {
		b.t.Logf("COMPUTE_CHAT_ACQUIRE_ERROR spec=%+v error=%v", spec, err)
		return fmt.Errorf("production compute acquisition session=%s spec=%+v: %w", id, spec, err)
	}
	b.mu.Lock()
	b.tokens[id] = append(b.tokens[id], token)
	b.mu.Unlock()
	return nil
}

func runProductionChatComputeAcceptance(t *testing.T, h *Harness, svc *store.Services, cfg config.AppConfig, backend sharedAcceptanceBackend, registry *sandbox.SessionRegistry, auth context.Context, owner, credential string) {
	t.Helper()
	ctx := t.Context()
	// The isolated stack has no embedding model installed. Script that model
	// boundary too, while preserving the actual SQLite memory preparation/search.
	h.Store.SetEmbedFunc(func(context.Context, string) ([]float32, error) {
		vector := make([]float32, 384)
		vector[0] = 1
		return vector, nil
	})
	var modelMu sync.Mutex
	calls := 0
	botStage := false
	// Script only model responses. All HTTP admission, tools, lifecycle and Docker
	// work use the same production constructors as Studio; no fake backend.
	modelServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Stream bool `json:"stream"`
			Tools  []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
			Messages []struct {
				Role    string `json:"role"`
				Content any    `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		// Title generation is an auxiliary production call, not an assignment
		// dispatch; answer it without advancing the shell/final script.
		if len(q.Messages) == 1 && strings.Contains(fmt.Sprint(q.Messages[0].Content), "Generate a concise title") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "title", "object": "chat.completion", "model": "compute-script", "choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "Scripted compute acceptance"}, "finish_reason": "stop"}}})
			return
		}
		// Knowledge extraction is a separate production auxiliary call. It does
		// not dispatch assignment work or consume its deterministic script ordinal.
		if len(q.Tools) == 0 && len(q.Messages) == 2 && strings.Contains(fmt.Sprint(q.Messages[0].Content), "Understand this entire completed Bot turn") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "knowledge", "object": "chat.completion", "model": "compute-script", "choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": `{"schema_version":1,"kind":"no_change","reason":"The isolated byte roundtrip adds no standing preference or reusable knowledge.","proposals":[]}`}, "finish_reason": "stop"}}})
			return
		}
		modelMu.Lock()
		calls++
		n := calls
		isBot := botStage
		modelMu.Unlock()
		t.Logf("COMPUTE_MODEL_REQUEST call=%d bot=%t stream=%t message_count=%d", n, isBot, q.Stream, len(q.Messages))
		if isBot {
			for _, m := range q.Messages {
				if m.Role != "system" || len(q.Tools) == 0 {
					t.Logf("COMPUTE_BOT_MODEL_MESSAGE role=%s content=%v", m.Role, m.Content)
				}
			}
		}
		prefix, payload, workspace := "COMPUTE_CHAT_FINAL", "production-chat-bytes", "/workspace/chat.txt"
		if isBot {
			prefix, payload, workspace = "COMPUTE_BOT_FINAL", "production-bot-bytes", "/root/bot.txt"
		}
		message := map[string]any{"role": "assistant", "content": fmt.Sprintf("%s_%d", prefix, (n+1)/2)}
		finish := "stop"
		if !isBot && n%2 == 1 {
			shellArgs := map[string]any{"command": fmt.Sprintf("printf %s > %s; cat %s", payload, workspace, workspace), "timeout": 30, "background": false}
			args, _ := json.Marshal(map[string]any{"name": "shell_command", "arguments": shellArgs})
			message["content"] = nil
			message["tool_calls"] = []any{map[string]any{"id": fmt.Sprintf("compute-tool-%d", n), "type": "function", "function": map[string]any{"name": "execute_tool", "arguments": string(args)}}}
			finish = "tool_calls"
		} else if !isBot {
			found := false
			for _, m := range q.Messages {
				if m.Role == "tool" && strings.Contains(fmt.Sprint(m.Content), payload) {
					found = true
				}
			}
			if !found {
				http.Error(w, "actual shell result missing", 500)
				return
			}
		}
		if isBot {
			// Employee owns orchestration; only its private Chat worker has the
			// ordinary executable catalogue. Never call execute_tool on Employee.
			isEmployee := false
			for _, t := range q.Tools {
				isEmployee = isEmployee || t.Function.Name == "employee_chat"
			}
			if isEmployee {
				workerReturned := false
				for _, m := range q.Messages {
					workerReturned = workerReturned || m.Role == "tool" && strings.Contains(fmt.Sprint(m.Content), "production-bot-bytes")
				}
				if workerReturned {
					message = map[string]any{"role": "assistant", "content": fmt.Sprintf("COMPUTE_BOT_FINAL_%d: production-bot-bytes", (n+3)/4)}
					finish = "stop"
				} else {
					args, _ := json.Marshal(map[string]any{"message": "Run the exact shell assignment: printf production-bot-bytes > /root/bot.txt; cat /root/bot.txt. Return the actual observed bytes."})
					message = map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{map[string]any{"id": fmt.Sprintf("employee-%d", n), "type": "function", "function": map[string]any{"name": "employee_chat", "arguments": string(args)}}}}
					finish = "tool_calls"
				}
			} else {
				// Private worker shell and final occur after Employee's dispatch.
				if n%4 == 2 {
					args, _ := json.Marshal(map[string]any{"name": "shell_command", "arguments": map[string]any{"command": "printf production-bot-bytes > /root/bot.txt; cat /root/bot.txt", "timeout": 30, "background": false}})
					message = map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{map[string]any{"id": fmt.Sprintf("worker-%d", n), "type": "function", "function": map[string]any{"name": "execute_tool", "arguments": string(args)}}}}
					finish = "tool_calls"
				} else {
					found := false
					for _, m := range q.Messages {
						found = found || m.Role == "tool" && strings.Contains(fmt.Sprint(m.Content), `"exit_code":0`) && strings.Contains(fmt.Sprint(m.Content), "production-bot-bytes")
					}
					if !found {
						http.Error(w, "actual private worker shell result missing", 500)
						return
					}
					message = map[string]any{"role": "assistant", "content": "Observed production-bot-bytes from the actual shell result."}
					finish = "stop"
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		if !q.Stream {
			_ = json.NewEncoder(w).Encode(map[string]any{"id": fmt.Sprint(n), "object": "chat.completion", "model": "compute-script", "choices": []any{map[string]any{"index": 0, "message": message, "finish_reason": finish}}, "usage": map[string]int{"prompt_tokens": 100, "completion_tokens": 20, "total_tokens": 120}})
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if tc, ok := message["tool_calls"].([]any); ok {
			tc[0].(map[string]any)["index"] = 0
		}
		for _, choice := range []any{map[string]any{"index": 0, "delta": message, "finish_reason": nil}, map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": finish}} {
			data, _ := json.Marshal(map[string]any{"id": fmt.Sprint(n), "object": "chat.completion.chunk", "model": "compute-script", "choices": []any{choice}, "usage": map[string]int{"prompt_tokens": 100, "completion_tokens": 20, "total_tokens": 120}})
			fmt.Fprintf(w, "data: %s\n\n", data)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer modelServer.Close()
	settings := &store.PlatformSettings{DefaultProvider: "ComputeScript", DefaultModel: "compute-script", Providers: map[string]store.ProviderConfig{"ComputeScript": {"type": "openai_compat", "base_url": modelServer.URL + "/v1", "api_key": "isolated-compute-script"}}}
	if err := h.Store.PlatformSettings().Save(ctx, settings); err != nil {
		t.Fatal(err)
	}
	enabled := true
	cfg.Sandbox.Enabled = &enabled
	cfg.Sandbox.Backend = string(backend.Kind())
	if backend.Kind() == sandbox.BackendKindK8s {
		kcfg, e := sharedKubernetesAcceptanceConfig(os.Getenv)
		if e != nil {
			t.Fatal(e)
		}
		cfg.Sandbox.Kubernetes = kcfg
	}
	raw, err := yaml.Marshal(cfg) // sandbox sections carry yaml tags only
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.DataDir, "astonish", "config.yaml"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	trace := &productionComputeTrace{sharedAcceptanceBackend: backend, tokens: map[string][]sandbox.ComputeRunToken{}, t: t}
	registry.SetStoreResolver(func(org, team string) store.SandboxSessionStore {
		return h.Store.SandboxSessionsForTeam(auth, org, team)
	})
	pool := sandbox.NewBackendPool(trace, sandbox.ResourceLimits{}, registry)
	clock := time.Now()
	watchdog := pool.(sandbox.ComputeRunWatchdog)
	if err := watchdog.ConfigureComputeLifecycle(sandbox.BackendPoolComputeConfig{IdleTimeout: time.Minute, CleanupTimeout: time.Minute, Now: func() time.Time { return clock }}); err != nil {
		t.Fatal(err)
	}
	defer pool.(sandbox.ComputeRunPool).Shutdown(context.Background())
	studio, err := launcher.NewStudioServer(0, launcher.WithServices(svc), launcher.WithPlatformAuth(api.NewPlatformAuth(cfg.Storage.Auth, h.Store, cfg.Storage), nil), launcher.WithBackend(h.Store), launcher.WithTenantMiddleware(entstore.TenantMiddleware(h.Store)), launcher.WithStudioChatInitialized(func(result *launcher.ChatFactoryResult) {
		original := result.RuntimeFactory
		result.RuntimeFactory = func(c context.Context, q api.StudioChatRuntimeRequest) (*api.StudioChatRuntime, error) {
			r, e := original(c, q)
			if e != nil {
				t.Logf("COMPUTE_CHAT_RUNTIME_ERROR %v", e)
			} else if r != nil && r.ChatAgent != nil {
				// Internal diagnostics only; do not grant the HTTP user debug access.
				r.ChatAgent.DebugMode = true
			}
			return r, e
		}
	}), launcher.WithStudioExecutionResources(&launcher.ChatCatalogResources{Backend: trace, Pool: pool, SessionRegistry: registry, BrowserManager: browser.NewManager(browser.BrowserConfig{})}))
	if err != nil {
		t.Fatal(err)
	}
	go studio.Serve()
	defer studio.Shutdown(context.Background())
	h.BaseURL = fmt.Sprintf("http://127.0.0.1:%d", studio.Port())
	request := func(method, path string, body []byte) []byte {
		r, e := http.NewRequestWithContext(ctx, method, h.BaseURL+path, bytes.NewReader(body))
		if e != nil {
			t.Fatal(e)
		}
		r.AddCookie(&http.Cookie{Name: "astonish_access", Value: credential})
		r.Header.Set("X-Team-Slug", "files")
		r.Header.Set("Content-Type", "application/json")
		res, e := http.DefaultClient.Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		data, e := io.ReadAll(res.Body)
		if e != nil || res.StatusCode != 200 {
			t.Fatalf("production Chat HTTP %s %d: %s %v", path, res.StatusCode, data, e)
		}
		return data
	}
	id, physical := "", ""
	for turn := 1; turn <= 3; turn++ {
		body, _ := json.Marshal(map[string]any{"sessionId": id, "message": "Run the scripted shell assignment", "appName": "compute-acceptance", "autoApprove": true})
		data := request("POST", "/api/studio/chat", body)
		t.Logf("COMPUTE_CHAT_SSE turn=%d %s", turn, data)
		if bytes.Contains(data, []byte("event: error")) || !bytes.Contains(data, []byte(fmt.Sprintf("COMPUTE_CHAT_FINAL_%d", turn))) || !bytes.Contains(data, []byte("event: done")) {
			for _, line := range strings.Split(string(data), "\n") {
				if strings.HasPrefix(line, "data: ") {
					var event struct {
						SessionID string `json:"sessionId"`
					}
					if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event) == nil && event.SessionID != "" {
						t.Logf("COMPUTE_CHAT_FAILED_SESSION %s", event.SessionID)
						ss := getOrgDataStore(t, h, "shared-files").ForUser(owner).Sessions()
						events, err := ss.ReadTranscriptEvents(auth, "compute-acceptance", owner, event.SessionID)
						t.Logf("COMPUTE_CHAT_DIAGNOSTICS read_error=%v", err)
						for _, recorded := range events {
							if recorded.Content != nil {
								for _, part := range recorded.Content.Parts {
									t.Logf("COMPUTE_CHAT_DIAGNOSTICS author=%s part=%+v", recorded.Author, part)
								}
							}
						}
					}
				}
			}
			t.Fatalf("production Chat final/status missing: %s", data)
		}
		if id == "" {
			metas, e := getOrgDataStore(t, h, "shared-files").ForUser(owner).Sessions().ListSessionMetas(auth, "compute-acceptance", owner)
			if e != nil || len(metas) != 1 {
				t.Fatalf("session admission: %+v %v", metas, e)
			}
			id = metas[0].ID
			defer backend.DestroySession(context.Background(), id)
		}
		trace.mu.Lock()
		tokens := append([]sandbox.ComputeRunToken(nil), trace.tokens[id]...)
		trace.mu.Unlock()
		if len(tokens) != turn || uint64(tokens[turn-1].Epoch) != uint64(turn) {
			t.Fatalf("fresh production epoch missing: %+v", tokens)
		}
		if err := backend.VerifyComputeRunRevoked(ctx, id, tokens[turn-1]); err != nil {
			t.Fatalf("production final did not release: %v", err)
		}
		current := sharedAcceptancePhysicalID(t, ctx, backend, id)
		if physical != "" && current != physical && !(backend.Kind() == sandbox.BackendKindK8s && turn == 3) {
			t.Fatal("production clean turn replaced compute")
		}
		physical = current
		modelMu.Lock()
		actualCalls := calls
		modelMu.Unlock()
		if actualCalls != turn*2 {
			t.Fatalf("post-final model dispatch: %d", actualCalls)
		}
		if turn == 2 {
			clock = clock.Add(2 * time.Minute)
			if err := watchdog.EvictIdleRuns(ctx); err != nil {
				t.Fatal(err)
			}
			state, e := backend.SessionState(ctx, id)
			if e != nil || state != sharedAcceptanceIdleState(backend) {
				t.Fatalf("production idle stop: %s %v", state, e)
			}
			t.Logf("COMPUTE_CHAT_REFRESH_BEGIN %d", time.Now().UnixNano())
			for i := 0; i < 5; i++ {
				if got := request("GET", "/api/studio/sessions/"+id+"/files/download?path=chat.txt", nil); string(got) != "production-chat-bytes" {
					t.Fatalf("stopped exact files: %q", got)
				}
				request("GET", "/api/studio/sessions/"+id+"/files", nil)
			}
			t.Logf("COMPUTE_CHAT_REFRESH_END %d", time.Now().UnixNano())
		}
	}
	t.Log("COMPUTE_PRODUCTION chat-http-final-status-no-post-final-dispatch")
	t.Log("COMPUTE_PRODUCTION chat-same-physical-fresh-epochs-idle-resume")
	// Remove only this admitted session's compute, not its persistent files.
	if err := backend.DestroySession(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := backend.VerifySessionDestroyed(ctx, id); err != nil {
		t.Fatal(err)
	}
	t.Logf("COMPUTE_CHAT_REFRESH_BEGIN absent %d", time.Now().UnixNano())
	for i := 0; i < 5; i++ {
		if got := request("GET", "/api/studio/sessions/"+id+"/files/download?path=chat.txt", nil); string(got) != "production-chat-bytes" {
			t.Fatalf("absent exact files: %q", got)
		}
		request("GET", "/api/studio/sessions/"+id+"/files", nil)
	}
	t.Logf("COMPUTE_CHAT_REFRESH_END absent %d", time.Now().UnixNano())
	if err := backend.VerifySessionDestroyed(ctx, id); err != nil {
		t.Fatalf("file refresh recreated compute: %v", err)
	}
	t.Log("COMPUTE_PRODUCTION chat-files-absent-zero-creates")

	// The model alone is scripted; HTTP admission, worker, durable supervisor,
	// scoped Chat catalogue and protected Docker execution remain production code.
	modelMu.Lock()
	calls, botStage = 0, true
	modelMu.Unlock()
	org := getOrgDataStore(t, h, "shared-files")
	repo := org.ForUser(owner).Bots()
	worker, err := daemon.NewBotWorker(daemon.BotWorkerConfig{
		ObserveExecution: func(v entstore.BotExecutionTiming) {
			t.Logf("COMPUTE_BOT_STAGE stage=%s result=%d", launcher.BotFactoryStageName(v.Stage), v.Result)
		},
		Publish: func(c context.Context, event bot.RuntimeEvent) error {
			t.Logf("COMPUTE_BOT_EVENT type=%s", event.Type)
			return nil
		},
		Backend: h.Store, Sandbox: trace, Pool: pool, WorkerID: "compute-http-" + uuid.NewString(),
		ContextWindow: 32768, ModelOptions: provider.BudgetLLMOptions{MaxOutputTokens: 1024, SupportsOutputLimit: true},
		ResolveModel: func(c context.Context, p execution.Principal, scope store.BotScope, name, modelName string) (model.LLM, error) {
			if p.Subject != owner || p.OrgSlug != "shared-files" || p.TeamSlug != "files" || scope != store.BotScopePersonal || name != "ComputeScript" || modelName != "compute-script" {
				return nil, store.ErrBotForbidden
			}
			return provider.GetProvider(c, name, modelName, &config.AppConfig{Providers: map[string]config.ProviderConfig{"ComputeScript": {"type": "openai_compat", "base_url": modelServer.URL + "/v1", "api_key": "isolated-compute-script"}}})
		},
		Prepare: func(c context.Context, q bot.RunRequest, scope *launcher.BotChatScope) (*launcher.BotChatSafeResources, error) {
			local, e := launcher.BotScopedChatConfig(c, scope)
			if e != nil {
				return nil, e
			}
			if os.Getenv("ASTONISH_FACTORY_DOCUMENTS_DIAGNOSTIC") == "factory" {
				original := scope.Services.BotFilesFactory
				scope.Services.BotFilesFactory = func(c context.Context, services *store.Services, requested store.BotScope) (store.BotFiles, error) {
					files, err := original(c, services, requested)
					if err != nil {
						return nil, err
					}
					return &factoryDocumentsDiagnosticFiles{BotFiles: files, t: t}, nil
				}
			}
			guard := productionAcceptanceGuard{repo: repo, request: q}
			return &launcher.BotChatSafeResources{ChatConfig: local,
				Catalog:      &launcher.ChatCatalogResources{Backend: trace, Pool: pool, SessionRegistry: registry, BrowserManager: browser.NewManager(browser.BrowserConfig{})},
				WorkspaceDir: "/root", PolicyRuntime: agent.BotPolicyRuntime{ToolExecutionMode: q.ToolExecutionMode, Guard: guard, Classifier: launcher.BotCatalogueClassifier{}},
				VerifyIsolation: guard.check, Cleanup: func() {}}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Stop()
	botHTTP := func(method, path string, body any, status int) []byte {
		raw, e := json.Marshal(body)
		if e != nil {
			t.Fatal(e)
		}
		r, e := http.NewRequestWithContext(ctx, method, h.BaseURL+path, bytes.NewReader(raw))
		if e != nil {
			t.Fatal(e)
		}
		r.AddCookie(&http.Cookie{Name: "astonish_access", Value: credential})
		r.Header.Set("X-Team-Slug", "files")
		r.Header.Set("Content-Type", "application/json")
		res, e := http.DefaultClient.Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		data, e := io.ReadAll(res.Body)
		if e != nil || res.StatusCode != status {
			t.Fatalf("production Bot HTTP %s %d: %s %v", path, res.StatusCode, data, e)
		}
		return data
	}
	var b store.Bot
	if err := json.Unmarshal(botHTTP("POST", "/api/studio/bots?scope=personal", map[string]any{"name": "Compute acceptance", "idempotency_key": uuid.NewString(), "definition": map[string]any{"charter": "Run exact shell assignments"}}, 201), &b); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(botHTTP("POST", "/api/studio/bots/"+b.ID.String()+"/pause?scope=personal", map[string]any{"expected_revision": b.Revision, "reason": "Review isolated execution authority"}, 200), &b); err != nil {
		t.Fatal(err)
	}
	// Tool authority is reviewed through the configuration endpoint, never mass
	// assigned through draft creation (whose definition accepts only persona/charter).
	var configured store.BotVersion
	if err := json.Unmarshal(botHTTP("GET", "/api/studio/bots/"+b.ID.String()+"/versions/1?scope=personal", nil, 200), &configured); err != nil {
		t.Fatal(err)
	}
	configured.Autonomy.AllowedTools = []string{"shell_command", "publish_file"}
	if err := json.Unmarshal(botHTTP("PUT", "/api/studio/bots/"+b.ID.String()+"/configuration?scope=personal", store.BotConfigurationRequest{ExpectedRevision: b.Revision, ExpectedVersion: b.Version, Reviewed: true, Reason: "Review isolated shell and saved-file publication capability", Autonomy: configured.Autonomy, Budget: configured.Budget, Delivery: configured.Delivery}, 200), &b); err != nil {
		t.Fatal(err)
	}
	// Trusted Home registration is the same explicit administrative prerequisite
	// as other isolated acceptance fixtures; assignments themselves use HTTP.
	homes := &launcher.BotHomeManager{Backend: trace, Pool: pool, Bots: repo}
	home, err := homes.Provision(auth, b)
	if err != nil {
		t.Fatal(err)
	}
	internal, err := execution.WithPrincipal(ctx, execution.Principal{Kind: execution.PrincipalKindService, Authentication: execution.AuthMethodOAuth, Surface: execution.SurfaceCode, ClientID: "compute-home", OrgSlug: "shared-files", TeamSlug: "files", Authenticated: true, Scopes: []string{entstore.BotHomeRegistrationScope}})
	if err != nil {
		t.Fatal(err)
	}
	registration := entstore.BotHomeRegistration{BotID: b.ID, ExpectedRevision: b.Revision, Home: store.BotHomeBinding{ID: uuid.New(), BotID: b.ID, Scope: b.Scope, Backend: string(backend.Kind()), StorageKey: home.Ref, Revision: 1}}
	if err := entstore.RegisterBotHomeBinding(internal, repo, registration, func(_ context.Context, got entstore.BotHomeRegistration) error {
		if got != registration || home.Validate() != nil {
			return store.ErrBotConflict
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	current, err := repo.Get(auth, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	b = *current
	// Provision/registration intentionally do not initialize Home documents. The
	// production setup worker normally writes the two mandatory bootstrap files
	// (Bot-owned IDENTITY.md seeded from the charter, and MEMORY.md); this
	// isolated administrative fixture must supply the same prerequisite.
	version, err := repo.GetVersion(auth, b.ID, b.Version)
	if err != nil {
		t.Fatal(err)
	}
	identity := "# Identity\n"
	if charter := strings.TrimSpace(version.Charter); charter != "" {
		identity += "\n## What I am for\n" + charter + "\n"
	}
	for _, doc := range []struct{ name, content string }{
		{"IDENTITY.md", identity},
		{"MEMORY.md", "# Memory\n\n## Completed work\n\n## Unfinished work\n"},
	} {
		_, err := backend.WriteBotHomeFile(auth, home, store.BotFileWrite{Path: doc.name, CreateOnly: true, SizeBytes: int64(len(doc.content)), Body: strings.NewReader(doc.content), BeforeCommit: func(commit func() error) error {
			current, e := repo.Get(auth, b.ID)
			if e != nil {
				return e
			}
			if current.Revision != b.Revision || current.Home != b.Home {
				return store.ErrBotConflict
			}
			return commit()
		}})
		if err != nil {
			t.Fatalf("administrative bootstrap fixture %s: %v", doc.name, err)
		}
	}
	defer backend.DestroySession(context.Background(), b.HomeSessionID.String())
	if err := org.ForUser(owner).SetSessionPin(auth, b.HomeSessionID.String(), "ComputeScript", "compute-script"); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(botHTTP("POST", "/api/studio/bots/"+b.ID.String()+"/resume?scope=personal", map[string]any{"expected_revision": b.Revision, "reason": "Run reviewed isolated assignments"}, 200), &b); err != nil {
		t.Fatal(err)
	}
	botPhysical := ""
	for turn := 1; turn <= 2; turn++ {
		var admitted store.BotRun
		path := "/api/studio/bots/" + b.ID.String()
		if err := json.Unmarshal(botHTTP("POST", path+"/test-run?scope=personal", map[string]any{"version": b.Version, "idempotency_key": uuid.NewString(), "instructions": "Run the scripted shell assignment"}, 202), &admitted); err != nil {
			t.Fatal(err)
		}
		if err := worker.Poll(ctx); err != nil {
			t.Fatalf("production Bot worker: %v", err)
		}
		var finished store.BotRun
		data := botHTTP("GET", path+"/runs/"+admitted.ID.String()+"?scope=personal", nil, 200)
		if err := json.Unmarshal(data, &finished); err != nil {
			t.Fatal(err)
		}
		if finished.Status != store.RunSucceeded || finished.FinishedAt == nil || !bytes.Contains(data, []byte(fmt.Sprintf("COMPUTE_BOT_FINAL_%d", turn))) {
			t.Fatalf("Bot final/status missing: %s", data)
		}
		trace.mu.Lock()
		tokens := append([]sandbox.ComputeRunToken(nil), trace.tokens[b.HomeSessionID.String()]...)
		trace.mu.Unlock()
		if len(tokens) != turn || uint64(tokens[turn-1].Epoch) != uint64(turn) {
			t.Fatalf("Bot durable fresh epoch missing: %+v", tokens)
		}
		if err := backend.VerifyComputeRunRevoked(ctx, b.HomeSessionID.String(), tokens[turn-1]); err != nil {
			t.Fatal(err)
		}
		control, err := repo.(store.BotRunExecutorStore).GetBotRunExecutor(auth, b.ID, admitted.ID, finished.Lease.Fence)
		if err != nil || control.State != store.BotExecutorReleased {
			t.Fatalf("durable release: %+v %v", control, err)
		}
		physical := sharedAcceptancePhysicalID(t, ctx, backend, b.HomeSessionID.String())
		if botPhysical != "" && physical != botPhysical {
			t.Fatal("Bot clean run replaced physical compute")
		}
		botPhysical = physical
		if state, err := backend.SessionState(ctx, b.HomeSessionID.String()); err != nil || state != sandbox.SessionStateRunning {
			t.Fatalf("Bot clean assignment did not retain warm compute: %s %v", state, err)
		}
		t.Logf("COMPUTE_BOT_PHYSICAL physical_id=%s epoch=%d run_id=%s", physical, tokens[turn-1].Epoch, admitted.ID)
		modelMu.Lock()
		count := calls
		modelMu.Unlock()
		if count != turn*4 {
			t.Fatalf("Bot post-final model dispatch: %d", count)
		}
		if err := worker.Poll(ctx); err != nil {
			t.Fatal(err)
		}
		modelMu.Lock()
		after := calls
		modelMu.Unlock()
		if after != count {
			t.Fatal("Bot final run dispatched after publication")
		}
	}
	t.Log("COMPUTE_PRODUCTION bot-durable-epoch-bridge")
	t.Log("COMPUTE_PRODUCTION bot-final-status-no-post-final-dispatch")
}

type productionAcceptanceGuard struct {
	repo    store.BotStore
	request bot.RunRequest
}

func (g productionAcceptanceGuard) check(ctx context.Context) error {
	if err := g.request.Budget.Check(ctx); err != nil {
		return err
	}
	b, err := g.repo.Get(ctx, g.request.Bot.ID)
	if err != nil {
		return err
	}
	if b.Status != g.request.Bot.Status || b.Version != g.request.Version.Version || b.OwnerID != g.request.Bot.OwnerID {
		return store.ErrBotConflict
	}
	run, err := g.repo.GetRun(ctx, b.ID, g.request.Run.ID)
	if err != nil {
		return err
	}
	if run.Status != store.RunRunning || run.Lease.Fence != g.request.Run.Lease.Fence || run.Lease.WorkerID != g.request.Run.Lease.WorkerID || !time.Now().Before(run.Lease.ExpiresAt) {
		return store.ErrBotConflict
	}
	return nil
}
func (g productionAcceptanceGuard) Authorize(ctx context.Context, action execution.ActionDescriptor) (execution.PolicyDecision, error) {
	if err := g.check(ctx); err != nil {
		return execution.PolicyDecision{}, err
	}
	decision := execution.EvaluateRunPolicy(ctx, action, time.Now())
	if decision.Kind != execution.PolicyAllow {
		return decision, store.ErrBotForbidden
	}
	return decision, nil
}

func storageBindingForAcceptance(home *sandbox.BotHomeBinding, endpoint string) (*store.FileStorageBinding, error) {
	return (&sandbox.BotFileService{Client: &sandbox.FileServiceClient{URL: endpoint}, StorageInstanceID: "test-volume", Backend: home.Backend}).Binding(home)
}
