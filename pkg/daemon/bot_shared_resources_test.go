package daemon

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/browser"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"github.com/google/uuid"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
	"io"
	"iter"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Source-order guard complements the runtime pool join-error tests in launcher.
// The retained service must outlive pool cleanup and Bot worker joins in Run.
func TestBotSharedResourcesDaemonShutdownOrder(t *testing.T) {
	data, err := os.ReadFile("run.go")
	if err != nil {
		t.Fatal(err)
	}
	source := string(data)
	start := strings.Index(source, "// Drain HTTP admissions")
	if start < 0 {
		t.Fatal("missing shutdown sequence")
	}
	tail := source[start:]
	worker := strings.Index(tail, "botWorker.Stop()")
	reset := strings.Index(tail, "api.GetChatManager().Reset()")
	pool := strings.Index(tail, "executionOwner.ShutdownContext(shutdownCtx)")
	if worker < 0 || reset < worker || pool < reset {
		t.Fatal("compute shutdown precedes borrower joins")
	}
	filesDefer := strings.Index(source, "defer fileRuntime.Close()")
	poolDefer := strings.Index(source, "defer executionOwner.Close()")
	if filesDefer < 0 || poolDefer < filesDefer {
		t.Fatal("file service closes before compute owner")
	}
}

// Test-owned bootstrap mirrors Chat ownership; worker cleanup must not own it.
func botTestChatResources(t *testing.T, cfg *config.AppConfig) *launcher.ChatCatalogResources {
	t.Helper()
	b, cleanup, err := sandbox.BackendFromAppConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if cleanup != nil {
		t.Cleanup(cleanup)
	}
	pool := sandbox.NewBackendPool(b, sandbox.ResourceLimits{})
	t.Cleanup(pool.Cleanup)
	return &launcher.ChatCatalogResources{Backend: b, Pool: pool}
}

type resetHTTPBackend struct {
	*regressionHomeBackend
	executors *durabilityCostPool
}

func (b *resetHTTPBackend) PrepareBotRunExecutor(c context.Context, r store.BotExecutorReservation, commit sandbox.BotExecutorCommit) (*store.BotExecutorIdentity, error) {
	h, err := sandbox.BotExecutorHome(r)
	if err != nil {
		return nil, err
	}
	if err := b.RecoverBotHome(c, h); err != nil {
		return nil, err
	}
	return (&durabilityCostBackend{pool: b.executors}).PrepareBotRunExecutor(c, r, commit)
}
func (b *resetHTTPBackend) RevokeBotRunExecutor(c context.Context, i store.BotExecutorIdentity) error {
	return (&durabilityCostBackend{pool: b.executors}).RevokeBotRunExecutor(c, i)
}
func (b *resetHTTPBackend) VerifyBotRunExecutor(c context.Context, i store.BotExecutorIdentity) error {
	return (&durabilityCostBackend{pool: b.executors}).VerifyBotRunExecutor(c, i)
}

func (b *resetHTTPBackend) Kind() sandbox.BackendKind { return sandbox.BackendKindOpenShell }
func (b *resetHTTPBackend) RecoverBotHome(ctx context.Context, h *sandbox.BotHomeBinding) error {
	_, err := b.StatBotHomeFile(ctx, h, "MEMORY.md")
	return err
}

type resetHTTPPool struct {
	intentHTTPPool
	backend sandbox.Backend
	closed  atomic.Int32
	started chan struct{}
	release chan struct{}
}

func (p *resetHTTPPool) BindBotRunExecutor(_ string, r store.BotExecutorReservation, commit sandbox.BotExecutorCommit) error {
	_, err := p.backend.(sandbox.BotRunExecutorBackend).PrepareBotRunExecutor(context.Background(), r, commit)
	return err
}
func (p *resetHTTPPool) ReleaseBotRunExecutor(i store.BotExecutorIdentity) error {
	return p.backend.(sandbox.BotRunExecutorBackend).RevokeBotRunExecutor(context.Background(), i)
}

func (p *resetHTTPPool) GetOrCreate(string) sandbox.ToolNodeClient                     { return p }
func (p *resetHTTPPool) GetOrCreateWithTemplate(string, string) sandbox.ToolNodeClient { return p }
func (p *resetHTTPPool) GetBackend() sandbox.Backend                                   { return p.backend }
func (p *resetHTTPPool) Cleanup()                                                      { p.closed.Add(1) }
func (p *resetHTTPPool) Call(_ string, name string, _ map[string]interface{}) (json.RawMessage, error) {
	if p.closed.Load() != 0 {
		return nil, errors.New("shared pool closed")
	}
	if name != "read_file" {
		return nil, store.ErrBotForbidden
	}
	select {
	case p.started <- struct{}{}:
	default:
	}
	<-p.release
	if p.closed.Load() != 0 {
		return nil, errors.New("shared pool closed during tool")
	}
	return json.RawMessage(`{"content":"controlled retained read"}`), nil
}

type resetHTTPModel struct{ calls int }

func (*resetHTTPModel) Name() string { return "reset-controlled" }
func (m *resetHTTPModel) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	if response, ok := workerWorkAssessment(req, nil); ok {
		return response
	}
	m.calls++
	if m.calls == 1 {
		return func(yield func(*model.LLMResponse, error) bool) {
			yield(&model.LLMResponse{Content: &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: uuid.NewString(), Name: "execute_tool", Args: map[string]any{"name": "read_file", "arguments": map[string]any{"path": "MEMORY.md"}}}}}}}, nil)
		}
	}
	return (&workerTestModel{}).GenerateContent(ctx, req, stream)
}

// resetHTTPPrivateContent supplies only the private staging transport seam. The
// ownership journey runs on Darwin too, where the confined Linux file service is
// deliberately unsupported. This is not storage-confinement or sandbox evidence:
// real codecs, scoped grants, commit barriers and terminal receipts remain wired.
func resetHTTPPrivateContent(t *testing.T, db *entstore.Store, owner string) func() {
	t.Helper()
	key := bytes.Repeat([]byte("reset-content-key"), 2)
	type object struct {
		entry store.BotFileEntry
		data  []byte
	}
	var mu sync.Mutex
	initialized := make(map[store.FileStorageBinding]bool)
	objects := make(map[string]object)
	frame := func(w io.Writer, kind byte, data []byte) {
		var header [5]byte
		header[0] = kind
		binary.BigEndian.PutUint32(header[1:], uint32(len(data)))
		if _, err := w.Write(header[:]); err != nil {
			t.Error(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Error(err)
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = http.NewResponseController(w).EnableFullDuplex()
		in := bufio.NewReader(r.Body)
		line, err := in.ReadBytes('\n')
		var request sandbox.FileServiceRequest
		if err != nil || json.Unmarshal(line, &request) != nil {
			t.Error("invalid private content request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		encoded, _, _ := strings.Cut(request.Capability, ".")
		raw, err := base64.RawURLEncoding.DecodeString(encoded)
		var grant sandbox.FileServiceGrant
		if err != nil || json.Unmarshal(raw, &grant) != nil {
			t.Error("invalid private content grant")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		expected, err := sandbox.SignFileServiceGrant(key, grant)
		if err != nil || expected != request.Capability || grant.RequestDigest != sandbox.FileServiceRequestDigest(request.Request) || grant.Binding.OrgID != "reset-http" || grant.Binding.ResourceScope != store.FileResourceUser || grant.Binding.OwnerID != owner || grant.Namespace != sandbox.FileServiceSessions || grant.Domain != sandbox.FileServiceContent {
			t.Error("unscoped private content request")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var q struct {
			Op       string               `json:"op"`
			Path     string               `json:"path"`
			Kind     store.BotContentKind `json:"kind"`
			Revision int64                `json:"revision"`
			Size     int64                `json:"size"`
		}
		if json.Unmarshal(request.Request, &q) != nil || q.Op != grant.Operation {
			t.Error("invalid private content operation")
			return
		}
		mu.Lock()
		defer mu.Unlock()
		objectKey := grant.Binding.ResourceID + "/" + grant.Binding.Generation + "/" + q.Path
		switch q.Op {
		case "ensure":
			initialized[grant.Binding] = true
			frame(w, 1, []byte("{\"ready\":true}\n"))
		case "put":
			if !initialized[grant.Binding] || q.Size < 0 || q.Size > 1<<20 {
				t.Error("publication without exact initialized generation")
				return
			}
			data := make([]byte, q.Size)
			if _, err := io.ReadFull(in, data); err != nil {
				t.Error(err)
				return
			}
			frame(w, 2, nil)
			_ = http.NewResponseController(w).Flush()
			decision, err := in.ReadString('\n')
			if err != nil || decision != "commit\n" {
				t.Error("private publication not committed through barrier")
				return
			}
			path := fmt.Sprintf("content-v1/%s-%d-%s", q.Kind, q.Revision, strings.ReplaceAll(uuid.NewString(), "-", ""))
			entry := store.BotFileEntry{Path: path, SizeBytes: int64(len(data)), SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}
			objects[grant.Binding.ResourceID+"/"+grant.Binding.Generation+"/"+path] = object{entry, data}
			metadata, _ := json.Marshal(entry)
			frame(w, 1, append(metadata, '\n'))
		case "open":
			obj, ok := objects[objectKey]
			if !ok {
				t.Error("missing exact private object")
				return
			}
			metadata, _ := json.Marshal(obj.entry)
			frame(w, 1, append(metadata, '\n'))
			frame(w, 1, obj.data)
		default:
			t.Errorf("unexpected private content operation %q", q.Op)
			return
		}
		receipt, _ := json.Marshal(sandbox.FileServiceReceipt{OperationID: grant.OperationID, RequestDigest: grant.RequestDigest, State: sandbox.FileServiceDurable})
		frame(w, 3, receipt)
	}))
	if err := db.InstallBotContentFileService(&sandbox.FileServiceClient{URL: server.URL, HTTP: server.Client()}, "reset-content", "reset-content", func(g sandbox.FileServiceGrant) (string, error) { return sandbox.SignFileServiceGrant(key, g) }); err != nil {
		server.Close()
		t.Fatal(err)
	}
	return server.Close
}

// Actual loopback settings handler and ChatManager reset, SQLite and a started
// production worker/Chat adapter. Provider, tool and private staging transports
// are controlled; resource ownership and store authorization are production code.
func TestBotSharedResourcesResetHTTP(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("APPDATA", dir)
	disabled := false
	cfg := &config.AppConfig{}
	cfg.Sandbox.Enabled, cfg.Skills.Enabled = &disabled, &disabled
	if err := config.SaveAppConfig(cfg); err != nil {
		t.Fatal(err)
	}
	db, owner := setupChannelResolverFixtureWithoutContent(t, "reset-http", "team", "telegram", "linked")
	closeContent := resetHTTPPrivateContent(t, db.(*entstore.Store), owner)
	defer closeContent() // owner closes private service after worker and Chat borrowers join
	org, err := db.ForOrg("reset-http")
	if err != nil {
		t.Fatal(err)
	}
	repo := org.ForUser(owner).Bots()
	backend := &resetHTTPBackend{regressionHomeBackend: newRegressionHomeBackend(t), executors: &durabilityCostPool{active: make(map[string]store.BotExecutorIdentity)}}
	mockCfg := &config.AppConfig{}
	enabled := true
	mockCfg.Sandbox.Enabled, mockCfg.Sandbox.Backend = &enabled, "mock"
	mockBackend, mockCleanup, err := sandbox.BackendFromAppConfig(mockCfg)
	if err != nil {
		t.Fatal(err)
	}
	if mockCleanup != nil {
		defer mockCleanup()
	}
	backend.setupHomeBackend.Backend = mockBackend
	if err := db.(*entstore.Store).InstallBotContentHomeBackend(backend); err != nil {
		t.Fatal(err)
	}
	pool := &resetHTTPPool{intentHTTPPool: intentHTTPPool{workerTestPool: workerTestPool{ToolNodePool: sandbox.NewBackendPool(backend, sandbox.ResourceLimits{})}}, backend: backend, started: make(chan struct{}, 1), release: make(chan struct{})}
	defer pool.Cleanup()
	shared := &launcher.ChatCatalogResources{Backend: backend, Pool: pool, BrowserManager: browser.NewManager(browser.DefaultConfig())}
	shared.BrowserManager.SandboxEnabled = true
	shared.BrowserManager.ContainerResolveFunc = func(string) (string, string, error) { return "", "", store.ErrBotUnsupported }
	shared.BrowserManager.ContainerStartBrowserFunc = func(string) (io.Closer, error) { return nil, store.ErrBotUnsupported }
	shared.BrowserManager.ContainerDialFunc = func(string, int) (net.Conn, error) { return nil, store.ErrBotUnsupported }
	defer shared.BrowserManager.Cleanup()
	var cleanupCount atomic.Int32
	cm := api.GetChatManager()
	api.SetPreWarmContextFunc(nil)
	cm.Reset()
	var failProvider atomic.Bool
	api.SetStudioChatInitFunc(func(ctx context.Context) (*api.StudioChatComponents, error) {
		if failProvider.Load() {
			return nil, errors.New("controlled provider initialization failure")
		}
		r, err := launcher.NewWiredChatAgent(ctx, &launcher.ChatFactoryConfig{AppConfig: cfg, PlatformMode: true, AllowMissingProvider: true, ExecutionResources: shared})
		if err != nil {
			return nil, err
		}
		return &api.StudioChatComponents{ChatAgent: r.ChatAgent, SandboxPool: r.SandboxPool, RuntimeFactory: r.RuntimeFactory, Cleanup: func() { r.Cleanup(); cleanupCount.Add(1) }}, nil
	})
	t.Cleanup(func() { api.SetPreWarmContextFunc(nil); cm.Reset(); api.SetStudioChatInitFunc(nil) })
	if err := cm.PreWarm(t.Context()); err != nil {
		t.Fatal(err)
	}
	svc := &store.Services{Mode: store.ModePlatform}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer controlled-admin" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		ctx := api.WithPlatformUser(store.WithServices(r.Context(), svc), &api.PlatformUser{ID: owner, PlatformRole: "superadmin"})
		api.UpdateFullConfigHandler(w, r.WithContext(ctx))
	}))
	defer server.Close()
	reset := func() {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPut, server.URL+"/api/settings/full", strings.NewReader(`{"chat":{"system_prompt":"updated reset settings"}}`))
		req.Header.Set("Authorization", "Bearer controlled-admin")
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("settings reset %d %s", resp.StatusCode, body)
		}
	}
	reset() // idle reset disposes only the local runtime
	if cleanupCount.Load() != 1 || pool.closed.Load() != 0 {
		t.Fatal("idle reset closed shared resources or skipped local cleanup")
	}
	if err := cm.PreWarm(t.Context()); err != nil {
		t.Fatal(err)
	}
	mdl := &resetHTTPModel{}
	registry := execution.NewBotTurnAuthorizationRegistry(16)
	defer registry.Close()
	worker, err := NewBotWorker(BotWorkerConfig{TurnRegistry: registry, MandatePolicy: newProductionBotMandatePolicy(db, cfg), Backend: db, Sandbox: backend, Pool: pool, WorkerID: "reset-http", PollInterval: time.Hour, ContextWindow: 32768, ModelOptions: provider.BudgetLLMOptions{MaxOutputTokens: 100, SupportsOutputLimit: true, EstimateInput: func(context.Context, *model.LLMRequest) (int64, error) { return 100, nil }}, ResolveModel: func(context.Context, execution.Principal, store.BotScope, string, string) (model.LLM, error) {
		return mediateDaemonModel(mdl), nil
	}, Prepare: func(_ context.Context, q bot.RunRequest, scope *launcher.BotChatScope) (*launcher.BotChatSafeResources, error) {
		scope.Services.BotFilesFactory = func(c context.Context, svc *store.Services, sc store.BotScope) (store.BotFiles, error) {
			return productionBotFiles(c, backend, svc, sc)
		}
		return &launcher.BotChatSafeResources{ChatConfig: cfg, Catalog: shared, WorkspaceDir: "/workspace", PolicyRuntime: agent.BotPolicyRuntime{Guard: botLiveGuard{repo: repo, request: q}, Classifier: botUnknownClassifier{}}, VerifyIsolation: func(context.Context) error { return nil }, Cleanup: func() {}}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Stop()
	released := false
	defer func() {
		if !released {
			close(pool.release)
		}
	}()
	auth, _, err := worker.authenticateOwner(t.Context(), BotSchedulerScope{"reset-http", "team", owner})
	if err != nil {
		t.Fatal(err)
	}
	v := store.DefaultBotVersion()
	v.Charter = "Controlled retained read"
	v.Autonomy.AllowedTools = []string{"read_file"}
	b, err := repo.Create(auth, store.BotCreateRequest{Name: "Reset", OwnerID: uuid.MustParse(owner), Version: v, IdempotencyKey: "reset"})
	if err != nil {
		t.Fatal(err)
	}
	b, err = worker.provisionHome(auth, repo, b.ID, b.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if err = org.ForUser(owner).SetSessionPin(auth, b.HomeSessionID.String(), "controlled", "model"); err != nil {
		t.Fatal(err)
	}
	run, err := repo.RequestRun(auth, store.BotRunRequest{BotID: b.ID, Version: b.Version, Trigger: store.TriggerManual, Instructions: "Read the retained file", IdempotencyKey: "active"})
	if err != nil {
		t.Fatal(err)
	}
	worker.Start(t.Context())
	select {
	case <-pool.started:
	case <-time.After(10 * time.Second):
		saved, _ := repo.GetRun(auth, b.ID, run.ID)
		detail, _ := json.Marshal(saved)
		t.Fatalf("started worker never reached blocked tool: %s", detail)
	}
	reset()
	if pool.closed.Load() != 0 || cleanupCount.Load() != 2 {
		t.Fatal("active reset destroyed borrowed transport")
	}
	if err := cm.PreWarm(t.Context()); err != nil {
		t.Fatal(err)
	}
	failProvider.Store(true)
	reset()
	if err := cm.PreWarm(t.Context()); err == nil {
		t.Fatal("provider failure not exercised")
	}
	if pool.closed.Load() != 0 {
		t.Fatal("provider failure closed shared resources")
	}
	failProvider.Store(false)
	if err := cm.PreWarm(t.Context()); err != nil {
		t.Fatal(err)
	}
	close(pool.release)
	released = true
	deadline := time.Now().Add(10 * time.Second)
	for {
		saved, err := repo.GetRun(auth, b.ID, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if saved.Status.Terminal() {
			if saved.Status != store.RunSucceeded {
				t.Fatalf("blocked tool reset run: %+v", saved)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("post-reset worker did not complete")
		}
		time.Sleep(10 * time.Millisecond)
	}
	worker.Stop() // join before owner close
	cm.Reset()
	if pool.closed.Load() != 0 {
		t.Fatal("borrower shutdown closed shared transport")
	}
}

func TestProductionBotWorkerBorrowsChatResources(t *testing.T) {
	dir := t.TempDir()
	_, db, err := entstore.NewPlatformServices(t.Context(), entstore.Config{DSN: filepath.Join(dir, "platform.db"), DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	b := newRegressionHomeBackend(t)
	pool := sandbox.NewBackendPool(b, sandbox.ResourceLimits{})
	defer pool.Cleanup()
	shared := &launcher.ChatCatalogResources{Backend: b, Pool: pool}
	worker, release, err := newProductionBotWorker(db, &config.AppConfig{}, shared, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Stop()
	if worker.config.Pool != pool || worker.config.Sandbox != b {
		t.Fatal("worker replaced borrowed infrastructure")
	}
	client := pool.GetOrCreate("test-owned-lazy-session")
	release()
	if pool.GetOrCreate("test-owned-lazy-session") != client {
		t.Fatal("worker cleanup closed borrowed pool")
	}
	if _, _, err := newProductionBotWorker(db, &config.AppConfig{}, nil, nil); err == nil {
		t.Fatal("missing shared infrastructure accepted")
	}
}
