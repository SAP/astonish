package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SAP/astonish/pkg/a2aclient"
	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/browser"
	"github.com/SAP/astonish/pkg/cache"
	"github.com/SAP/astonish/pkg/chatruntime"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/credentials"
	emailpkg "github.com/SAP/astonish/pkg/email"
	"github.com/SAP/astonish/pkg/flowstore"
	"github.com/SAP/astonish/pkg/mcp"
	"github.com/SAP/astonish/pkg/memory"
	pluginsvc "github.com/SAP/astonish/pkg/plugins/service"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/sandbox/openshell"
	persistentsession "github.com/SAP/astonish/pkg/session"
	"github.com/SAP/astonish/pkg/skills"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/tools"
	"google.golang.org/adk/model"
	"google.golang.org/adk/session"
	"google.golang.org/adk/tool"
	"google.golang.org/genai"
)

// ChatFactoryConfig holds all inputs needed to build a fully-wired ChatAgent.
type ChatFactoryConfig struct {
	// SessionWorkspaceBinding is supplied only by authenticated session admission,
	// never decoded from model state. Nil preserves released/Code sessions.
	SessionWorkspaceBinding *store.FileStorageBinding
	// SessionWorkspaceMountPath is trusted configuration, not model state.
	// Empty uses /workspace.
	SessionWorkspaceMountPath string

	// CatalogResources supplies explicitly scoped executable dependencies; no host bootstrap.
	CatalogResources *ChatCatalogResources

	// ExecutionResources is borrowed daemon-lifetime infrastructure. Nil preserves
	// standalone/Code ownership; factory cleanup never closes borrowed resources.
	ExecutionResources *ChatCatalogResources

	AppConfig    *config.AppConfig
	ProviderName string
	ModelName    string
	DebugMode    bool
	AutoApprove  bool
	WorkspaceDir string
	IsDaemon     bool // When true, always run indexing/watchers (we ARE the daemon).

	// PlatformMode indicates multi-tenant platform mode. When true, DB skills are
	// resolved per-request from context-injected stores (platform → org → team)
	// ahead of the configured filesystem cascade.
	PlatformMode bool

	// CodeMode indicates the local, single-user Astonish Code runtime (the
	// `astonish code` TUI). It is mutually exclusive with PlatformMode.
	//
	// MCP servers are treated as first-class in Code mode: every configured
	// MCP server's tools are injected directly onto the main thread (as
	// llmagent Toolsets) so the coding agent can call them without a
	// search_tools detour. This is deliberately Code-only — Studio/platform
	// deployments can host thousands of org/team tools, so there MCP tools stay
	// behind search_tools (a high-level catalog entry in the system prompt)
	// to keep prompts small. Code sessions are personal and usually configure
	// only a handful of MCP servers for coding, so eager injection is the
	// better ergonomics/size trade-off.
	CodeMode bool

	// SandboxedCode composes CodeMode with the scoped Studio runtime: the
	// code-mode prompt, direct tools and code delegation run against the
	// session's sandbox container instead of the host filesystem (Code Cloud,
	// app astonish_cloud). It never installs the host folder gate; the
	// container is the boundary. Only newStudioChatRuntimeFactory sets it.
	SandboxedCode bool

	// RetainedSession marks a Bot session: ordinary (non-Code) Chat that runs
	// in the session's own retained container (app astonish_bot), whose
	// browser is bound to this runtime like a Code Cloud session's.
	RetainedSession bool

	// OwnerSessionID is the session that owns the sandbox container for an
	// agent-team role turn running in its own session; empty otherwise.
	OwnerSessionID string

	// ToolGroups restricts a team role turn's tools to these groups
	// (process.ToolGroup names); nil means no restriction.
	ToolGroups []string

	// PlatformToolVectorStore is the vector store for tool discovery.
	// When set, it's used for semantic tool matching via vector search.
	// Callers should create this via backend.NewToolVectorStore().
	PlatformToolVectorStore agent.ToolVectorStore

	// PlatformEmbedFunc is the embedding function for platform mode tool discovery.
	// Required when PlatformToolVectorStore is set (used to embed query strings
	// before vector search). Typically the same Hugot-based embedder used for memory.
	PlatformEmbedFunc agent.EmbedFunc

	// AllowMissingProvider lets the agent be constructed even when no provider
	// is configured or provider initialization fails. Instead of returning an
	// error, the factory installs a placeholder LLM (which errors on use) and
	// leaves ProviderName/ModelName empty. Used by code mode so the TUI can
	// open and let the user pick a model via /model. The placeholder is meant
	// to be replaced via result.SwappableLLM.Swap once a model is chosen.
	AllowMissingProvider bool

	// LoadProjectContext enables AGENTS.md discovery: when true, the factory
	// walks upward from WorkspaceDir loading AGENTS.md (fallback CLAUDE.md) plus
	// the global ~/.config/astonish/AGENTS.md, and injects the merged content
	// into the system prompt (see agent.LoadProjectContext). Used by code mode;
	// platform mode uses per-team DB instructions instead.
	LoadProjectContext bool

	// SessionService optionally overrides the session store the factory would
	// otherwise create (in-memory by default). Code mode injects a persistent
	// FileStore here so sessions survive restarts and are listable via
	// `/sessions`. When nil, the factory falls back to an in-memory service.
	SessionService session.Service
}

type preparedKnowledgeRetrieval struct {
	searcher store.PreparedThreeTierSearcher
	query    store.PreparedMemoryQuery
}

func prepareKnowledgeRetrieval(ctx context.Context, semanticQuery, keywordQuery string) (agent.PreparedKnowledgeRetrieval, error) {
	searcher, ok := store.ThreeTierSearcherFromContext(ctx).(store.PreparedThreeTierSearcher)
	if !ok || searcher == nil {
		raw := store.ThreeTierSearcherFromContext(ctx)
		slog.Warn("knowledge retrieval: no PreparedThreeTierSearcher in context",
			"component", "knowledge-retrieval",
			"raw_searcher_nil", raw == nil,
			"type_assert_ok", ok,
		)
		return nil, nil
	}
	query, err := searcher.PrepareQuery(ctx, semanticQuery, keywordQuery)
	if err != nil {
		return nil, err
	}
	return &preparedKnowledgeRetrieval{searcher: searcher, query: query}, nil
}

func (r *preparedKnowledgeRetrieval) SemanticQuery() string {
	return r.query.SemanticQuery
}

func (r *preparedKnowledgeRetrieval) Embedding() ([]float32, uintptr) {
	return r.query.Embedding, r.query.EmbeddingIdentity
}

func (r *preparedKnowledgeRetrieval) Search(ctx context.Context, maxResults int, minScore float64, category string) ([]agent.KnowledgeSearchResult, error) {
	results, err := r.searcher.SearchAllTiersPrepared(ctx, r.query, maxResults*2, minScore, category)
	if err != nil {
		return nil, err
	}
	results = memory.FilterPreferredScenarioResultsForQuery(r.query.SemanticQuery, results)
	if len(results) > maxResults {
		results = results[:maxResults]
	}
	knowledge := make([]agent.KnowledgeSearchResult, 0, len(results))
	for _, result := range results {
		knowledge = append(knowledge, agent.KnowledgeSearchResult{
			ID: result.ID, Path: result.Path, Score: result.Score, Snippet: result.Snippet,
			Category: result.Category, Scope: result.Scope, CreatedBy: result.CreatedBy,
			CreatedAt: result.CreatedAt, SessionID: result.SessionID,
		})
	}
	return knowledge, nil
}

// ChatFactoryResult holds everything produced by the factory.
// Callers (console, channel manager) unpack what they need.
type ChatFactoryResult struct {
	// RuntimeFactory creates independent platform HTTP attempts over borrowed bootstrap resources.
	RuntimeFactory api.StudioChatRuntimeFactory
	// SharedResources is the exact borrowed infrastructure captured by RuntimeFactory.
	// It contains no tenant tools, model, or owned cleanup; scoped attempts resolve
	// those independently. Callers must not close its backend or pool.
	SharedResources *ChatCatalogResources
	ChatAgent       *agent.ChatAgent
	LLM             model.LLM
	SwappableLLM    *provider.SwappableLLM // hot-swappable LLM wrapper (nil in non-Studio callers)
	ProviderName    string
	ModelName       string
	// ProviderConfigured is false when the agent was built without a usable
	// provider (AllowMissingProvider) and is running on the placeholder LLM.
	// Code mode uses this to prompt the user to run /model before a turn.
	ProviderConfigured    bool
	Compactor             *persistentsession.Compactor
	InternalTools         []tool.Tool
	MCPToolsets           []tool.Toolset
	MemorySearchAvailable bool
	IndexingDone          chan struct{}
	SessionService        session.Service
	StartupNotices        []string
	PromptBuilder         *agent.SystemPromptBuilder
	CredentialStore       *credentials.Store // Encrypted credential store (nil if unavailable)
	// FilesystemSkills is the exact configured filesystem slice loaded and wired
	// into skill lookup for this runtime.
	FilesystemSkills []skills.Skill

	// Cleanup aggregates all deferred cleanups (embedder, MCP, file watcher).
	// The caller must call this when the ChatAgent is no longer needed.
	Cleanup func()

	// ShutdownSandbox stops sandbox containers without destroying them.
	// Used during graceful daemon shutdown to preserve containers across restarts.
	// Nil when sandbox is not enabled.
	ShutdownSandbox func()

	// SandboxPool is the ToolNodePool used for OpenShell/K8s/Incus tool
	// wrapping (nil when sandbox is disabled). Adaptive scheduler uses
	// SandboxPool.Remove after DestroySandbox so the next tick rebinds.
	SandboxPool sandbox.ToolNodePool
}

// ChatComputeTurn is one admitted shared-files Chat attempt. Admission must happen
// before runtime construction/model waiting. The transport must join its workers
// and publish the final answer before Finish; Cleanup alone is never release proof.
// Legacy released sessions and local Code do not use this seam.
type ChatComputeTurn struct {
	Pool            sandbox.ToolNodePool
	Context         context.Context
	pool            sandbox.ComputeRunPool
	id              string
	lease           sandbox.ComputeLease
	finishOperation func()
	once            sync.Once
	finishErr       error
}

// BeginChatComputeTurn binds immutable storage and pins the executor view to this
// epoch. A nil/legacy binding preserves the explicit legacy path without admission.
func BeginChatComputeTurn(ctx context.Context, cfg *ChatFactoryConfig, resources *ChatCatalogResources) (*ChatComputeTurn, error) {
	if cfg == nil || resources == nil {
		return nil, fmt.Errorf("Chat compute configuration/resources required")
	}
	if cfg.CodeMode || cfg.SessionWorkspaceBinding == nil || cfg.SessionWorkspaceBinding.Adapter != store.SharedFilesV1 {
		return nil, nil
	}
	binding := *cfg.SessionWorkspaceBinding
	if err := bindChatWorkspace(resources.Pool, binding, cfg.SessionWorkspaceMountPath); err != nil {
		return nil, err
	}
	pool, ok := resources.Pool.(sandbox.ComputeRunPool)
	if !ok {
		return nil, sandbox.ErrComputeContainmentUnsupported
	}
	// Capture recipe metadata before admission, but never use the pre-admission view.
	sandbox.GetPoolClientFromContext(ctx, resources.Pool, binding.ResourceID)
	lease, err := pool.AcquireRun(ctx, binding.ResourceID)
	if err != nil {
		return nil, err
	}
	runCtx, finish, err := pool.RunContext(ctx, binding.ResourceID, lease)
	if err != nil {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		return nil, errors.Join(err, pool.CancelRun(cleanupCtx, binding.ResourceID, lease.Token))
	}
	client := resources.Pool.GetOrCreate(binding.ResourceID)
	return &ChatComputeTurn{Pool: &chatTurnPool{ToolNodePool: resources.Pool, client: client, owner: binding.ResourceID, aliases: map[string]bool{binding.ResourceID: true}}, Context: runCtx, pool: pool, id: binding.ResourceID, lease: lease, finishOperation: finish}, nil
}

// chatSandboxWorkspaceDir is the persistent directory advertised to the agent.
// Sessions bound to shared file storage persist (and serve) only the mounted
// workspace; everything else lives in disposable compute, so the agent must be
// pointed there. Released/legacy sessions keep the backend home directory.
func chatSandboxWorkspaceDir(cfg *ChatFactoryConfig) string {
	if cfg != nil && !cfg.CodeMode && cfg.SessionWorkspaceBinding != nil && cfg.SessionWorkspaceBinding.Adapter == store.SharedFilesV1 {
		return sandbox.SessionWorkspaceMountOrDefault(cfg.SessionWorkspaceMountPath)
	}
	if cfg != nil && cfg.AppConfig != nil && sandbox.BackendKind(cfg.AppConfig.Sandbox.BackendKind()) == sandbox.BackendKindOpenShell {
		return "/sandbox"
	}
	return "/root"
}

func bindChatWorkspace(pool sandbox.ToolNodePool, binding store.FileStorageBinding, mountPath string) error {
	if mountPath != "" {
		at, ok := pool.(interface {
			BindSessionWorkspaceAt(string, store.FileStorageBinding, string) error
		})
		if !ok {
			return fmt.Errorf("configured shared workspace path unsupported")
		}
		return at.BindSessionWorkspaceAt(binding.ResourceID, binding, mountPath)
	}
	binder, ok := pool.(sandbox.SessionWorkspaceBinder)
	if !ok {
		return fmt.Errorf("shared session workspace unsupported by sandbox pool")
	}
	return binder.BindSessionWorkspace(binding.ResourceID, binding)
}

// Bind implements ChatContextBinding. The runtime intersects this pinned context
// with invocation cancellation; it must not fetch successor authority from the pool.
func (t *ChatComputeTurn) Bind(ctx context.Context) (context.Context, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := t.Context.Err(); err != nil {
		return nil, err
	}
	return t.Context, nil
}

// RegisterMCP registers the error-returning join contract, not legacy Cleanup.
// Scoped per-attempt toolsets use CloseRun, so late discovery cannot restart them.
func (t *ChatComputeTurn) RegisterMCP(toolset *agent.LazyMCPToolset) error {
	if toolset == nil {
		return fmt.Errorf("nil MCP run toolset")
	}
	return t.RegisterCloser(toolset.CloseRun)
}

func (t *ChatComputeTurn) RegisterCloser(closer func(context.Context) error) error {
	return t.pool.RegisterRunCloser(t.id, t.lease.Token, closer)
}

// Finish receives true ONLY after successful final persistence/publication and
// joined workers. Cancellation, construction errors and uncertain effects pass false.
// Closers must use LazyMCPToolset.CloseRun/CleanupSessionRun and joined browser
// cleanup, never a void legacy Cleanup callback. Pool release verifies revocation.
func (t *ChatComputeTurn) Finish(ctx context.Context, completed bool) error {
	t.once.Do(func() {
		t.finishOperation()
		if completed {
			t.finishErr = t.pool.ReleaseRun(ctx, t.id, t.lease.Token)
		} else {
			t.finishErr = t.pool.CancelRun(ctx, t.id, t.lease.Token)
		}
	})
	return t.finishErr
}

// The per-attempt pool keeps delayed Node/MCP/delegate callbacks on the captured
// client. No new physical client/epoch may be fetched after final publication.
type chatTurnPool struct {
	sandbox.ToolNodePool
	mu      sync.Mutex
	client  sandbox.ToolNodeClient
	owner   string
	aliases map[string]bool
}

func (p *chatTurnPool) GetOrCreate(id string) sandbox.ToolNodeClient {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.aliases[id] {
		return p.client
	}
	return nil
}
func (p *chatTurnPool) GetOrCreateWithTemplate(id, _ string) sandbox.ToolNodeClient {
	return p.GetOrCreate(id)
}
func (p *chatTurnPool) GetOrCreateWithChain(id, _ string, _ []string) sandbox.ToolNodeClient {
	return p.GetOrCreate(id)
}
func (p *chatTurnPool) GetOrCreateWithImage(id, _ string, _ []string, _ string) sandbox.ToolNodeClient {
	return p.GetOrCreate(id)
}
func (p *chatTurnPool) Alias(child, parent string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.aliases[parent] {
		p.aliases[child] = true
	}
}

// ManagedCompute keeps browser dispatch bound to this turn's admitted run:
// the view hides ComputeRunPool but always fronts one.
func (p *chatTurnPool) ManagedCompute() bool                   { return sandbox.IsManagedComputePool(p.ToolNodePool) }
func (p *chatTurnPool) Remove(string)                          {}
func (p *chatTurnPool) Cleanup()                               {}
func (p *chatTurnPool) SetSessionScope(string, string, string) {}

// fixedProviderTools returns the cache-stable tool contract used outside Code
// mode. Code mode exposes its concrete tools directly instead.
func fixedProviderTools(toolIndex *agent.ToolIndex) ([]tool.Tool, error) {
	searchToolsTool, err := tools.NewSearchToolsTool(toolIndex)
	if err != nil {
		return nil, fmt.Errorf("create search_tools: %w", err)
	}
	bridgeTools, err := agent.NewProgressiveToolBridge(toolIndex)
	if err != nil {
		return nil, fmt.Errorf("create progressive tool bridge: %w", err)
	}
	providerTools := append([]tool.Tool{searchToolsTool}, bridgeTools...)
	want := [...]string{"search_tools", "describe_tools", "execute_tool"}
	if len(providerTools) != len(want) {
		return nil, fmt.Errorf("fixed tool bridge declarations are invalid")
	}
	for i, name := range want {
		if providerTools[i].Name() != name {
			return nil, fmt.Errorf("fixed tool bridge declarations are invalid")
		}
	}
	return providerTools, nil
}

func providerToolsForMode(codeMode bool, toolIndex *agent.ToolIndex, preferred []tool.Tool, groups []*agent.ToolGroup) ([]tool.Tool, error) {
	if codeMode {
		return directCodeTools(preferred, groups), nil
	}
	if toolIndex == nil {
		return nil, fmt.Errorf("initialize fixed tool bridge: tool index is nil")
	}
	bridge, err := fixedProviderTools(toolIndex)
	if err != nil {
		return nil, err
	}
	return append(directCodeTools(preferred, nil), bridge...), nil
}

// builtinToolGroups keeps the catalog groups that are not MCP servers, A2A
// agents or request groups: a bounded, known set of built-in tools.
func builtinToolGroups(groups []*agent.ToolGroup) []*agent.ToolGroup {
	var out []*agent.ToolGroup
	for _, g := range groups {
		if g != nil && (agentTeamBuiltinGroups[g.Name] || g.Name == "skill") {
			out = append(out, g)
		}
	}
	return out
}

// botProviderTools is the provider tool contract of a Bot turn (Lead and
// specialists): the built-in groups' tools are bound directly, as in Code
// Cloud, so agents call web_fetch, the browser or the configured search
// without discovery; MCP servers and A2A agents stay behind the fixed
// search_tools / describe_tools / execute_tool bridge, because org and team
// catalogs can be large.
func botProviderTools(toolIndex *agent.ToolIndex, preferred []tool.Tool, groups []*agent.ToolGroup) ([]tool.Tool, error) {
	if toolIndex == nil {
		return nil, fmt.Errorf("initialize fixed tool bridge: tool index is nil")
	}
	bridge, err := fixedProviderTools(toolIndex)
	if err != nil {
		return nil, err
	}
	return append(directCodeTools(preferred, builtinToolGroups(groups)), bridge...), nil
}

func directCodeTools(preferred []tool.Tool, groups []*agent.ToolGroup) []tool.Tool {
	seen := make(map[string]bool)
	direct := make([]tool.Tool, 0, len(preferred))
	appendTool := func(t tool.Tool) {
		if t == nil || seen[t.Name()] {
			return
		}
		seen[t.Name()] = true
		direct = append(direct, t)
	}
	for _, t := range preferred {
		appendTool(t)
	}
	for _, group := range groups {
		for _, t := range group.Tools {
			appendTool(t)
		}
	}
	return direct
}

func mainThreadToolAllowlist(codeMode bool) map[string]bool {
	// Delegation and basic file operations are main-thread capabilities, not
	// deferred domain integrations. Keep their full schemas visible in every mode.
	allow := map[string]bool{
		"delegate_tasks": true,
		"read_file":      true,
		"write_file":     true,
		"edit_file":      true,
		"load_file":      true,
		// The prompts tell agents to look at images with view_image, so it
		// must be callable directly, not only through execute_tool.
		"view_image": true,
		// The prompt makes skill_lookup mandatory in the first round
		// ("Skill-first rule", generative-ui before any app). Deferred, every
		// model spent its first call on search_tools("skill_lookup") and
		// loaded generative-ui only after the research. It is a fixed
		// catalog tool, so the declarations stay stable for the session.
		"skill_lookup": true,
	}
	if !codeMode {
		return allow
	}
	for name := range map[string]bool{
		"shell_command":         true,
		"grep_search":           true,
		"find_files":            true,
		"file_tree":             true,
		"process_read":          true,
		"process_write":         true,
		"process_kill":          true,
		"process_list":          true,
		"repo_map":              true,
		"code_definition":       true,
		"code_references":       true,
		"codegraph_explore":     true,
		"memory_save":           true,
		"memory_search":         true,
		"memory_delete":         true,
		"delegate_tasks":        true,
		"announce_plan":         true,
		"announce_completion":   true,
		"update_plan":           true,
		"gplan_reads":           true,
		"gplan_gaps":            true,
		"gplan_finalize":        true,
		"resolve_credential":    true,
		"skill_lookup":          true,
		"create_skill":          true,
		"perplexity_web_search": true,
	} {
		allow[name] = true
	}
	return allow
}

// optionalCredentialResolver preserves a nil interface when the optional
// file-backed store is unavailable. Assigning a nil *credentials.Store directly
// to CredentialResolver creates a non-nil interface whose methods panic.
func optionalCredentialResolver(store *credentials.Store) credentials.CredentialResolver {
	if store == nil {
		return nil
	}
	return store
}

func skillLookupMode(platformMode, codeMode bool) tools.SkillLookupMode {
	if platformMode {
		return tools.SkillLookupModePlatform
	}
	if codeMode {
		return tools.SkillLookupModeCode
	}
	return tools.SkillLookupModeLocal
}

func logChatFactoryPhase(started time.Time, phase string) {
	slog.Info("chat factory phase complete", "component", "chat-factory", "phase", phase, "elapsed", time.Since(started).Round(time.Millisecond))
}

func logChatFactoryInitialization(started time.Time, cfg *ChatFactoryConfig, result *ChatFactoryResult, err error) {
	attrs := []any{
		"component", "chat-factory",
		"elapsed", time.Since(started).Round(time.Millisecond),
		"platform", cfg.PlatformMode,
		"code_mode", cfg.CodeMode,
		"daemon", cfg.IsDaemon,
	}
	if err != nil {
		attrs = append(attrs, "error", err)
		slog.Warn("chat agent initialization failed", attrs...)
		return
	}
	attrs = append(attrs, "provider", result.ProviderName, "model", result.ModelName)
	slog.Info("chat agent initialized", attrs...)
}

// NewWiredChatAgent creates a fully-wired ChatAgent ready for use by any caller
// (interactive console, channel manager, daemon, etc.).
//
// It performs the entire initialization sequence: LLM provider, internal tools,
// memory (store, indexer, memory tools), MCP toolsets, session service, system
// prompt, flow registry, flow distiller, compactor, and knowledge search.
//
// The returned ChatFactoryResult contains the ChatAgent and all auxiliary objects
// that callers may need. Callers MUST call result.Cleanup() when done.
func NewWiredChatAgent(ctx context.Context, cfg *ChatFactoryConfig) (*ChatFactoryResult, error) {
	started := time.Now()
	result, err := newWiredChatAgent(ctx, cfg)
	logChatFactoryInitialization(started, cfg, result, err)
	return result, err
}

// mcpCleanupRegistry owns both initial and dynamically discovered toolsets.
// Registration after shutdown immediately disposes the toolset and refuses to
// publish it. Cleanup callbacks run outside the lock and at most once.
type mcpCleanupRegistry struct {
	mu       sync.Mutex
	closed   bool
	cleanups []func()
	once     sync.Once
}

func (r *mcpCleanupRegistry) add(cleanup func()) bool {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		cleanup()
		return false
	}
	r.cleanups = append(r.cleanups, cleanup)
	r.mu.Unlock()
	return true
}

func (r *mcpCleanupRegistry) Cleanup() {
	r.once.Do(func() {
		r.mu.Lock()
		r.closed = true
		cleanups := r.cleanups
		r.cleanups = nil
		r.mu.Unlock()
		for i := len(cleanups) - 1; i >= 0; i-- {
			cleanups[i]()
		}
	})
}

func wireMCPToolset(lt *agent.LazyMCPToolset, pool sandbox.ToolNodePool) {
	if pool != nil {
		lt.SetSandboxPool(pool)
	}
}

func newDelegateMCPGroup(serverName string, entries []cache.ToolEntry, cfg config.MCPServerConfig, debug bool, resolver credentials.CredentialResolver, pool sandbox.ToolNodePool, cleanups *mcpCleanupRegistry) *agent.ToolGroup {
	lt := agent.NewLazyMCPToolset(serverName, entries, cfg, debug)
	lt.SetCredentialResolver(resolver)
	wireMCPToolset(lt, pool)
	if !cleanups.add(lt.Cleanup) {
		return nil
	}
	return &agent.ToolGroup{
		Name:        "mcp:" + serverName,
		Description: fmt.Sprintf("MCP server: %s (%d tools)", serverName, lt.ToolCount()),
		Toolsets:    []tool.Toolset{agent.NewSanitizedToolset(lt, debug)},
	}
}

func aliasBackendChildSession(pool sandbox.ToolNodePool, mgr *browser.Manager, parentID, childID string) {
	// The parent's client is already owner-pinned even before provisioning.
	// Browser aliases are one-hop, so nested children must point to the owner.
	owner := sandbox.CanonicalSessionID(pool.GetOrCreate(parentID), parentID)
	pool.Alias(childID, parentID)
	mgr.AliasSession(childID, owner)
}

func newWiredChatAgent(ctx context.Context, cfg *ChatFactoryConfig) (*ChatFactoryResult, error) {
	phaseStarted := time.Now()
	var cleanups []func()
	mcpCleanups := &mcpCleanupRegistry{}
	var cleanupOnce sync.Once
	cleanup := func() {
		cleanupOnce.Do(func() {
			// Stop accepting dynamically discovered MCP groups before disposing
			// their sandbox/backend dependencies.
			mcpCleanups.Cleanup()
			// Run remaining cleanups in reverse order (LIFO, like defer).
			for i := len(cleanups) - 1; i >= 0; i-- {
				cleanups[i]()
			}
		})
	}

	// --- 0. Initialize credential store (must happen before LLM — secrets are scrubbed from config after migration) ---
	var credStore *credentials.Store
	configDir, configDirErr := config.GetConfigDir()
	if configDirErr == nil {
		cs, csErr := credentials.Open(configDir)
		if csErr != nil {
			if cfg.DebugMode {
				slog.Warn("failed to open credential store", "error", csErr)
			}
		} else {
			credStore = cs
			tools.SetCredentialStore(cs)

			// Wire credential store into config package for standard server lookups.
			// In platform mode, the daemon has already set a DB-backed getter
			// (daemonSecretGetter) that reads from platform_secrets first. Do NOT
			// overwrite it — otherwise IsStandardServerInstalled() will read from
			// the file-based store and miss keys that are only in the DB.
			// (Platform mode is always active; this getter is set by the daemon.)
			// In non-platform (code) mode, register the credential store getter so
			// that mergeStandardServersWithConfig can resolve API keys stored in
			// the encrypted credential store (e.g., web_servers.tavily.api_key).
			if !cfg.PlatformMode {
				config.SetInstalledSecretGetter(cs.GetSecret)
			}

			// Wire credential store into API handlers
			api.SetAPICredentialStore(cs)

			// Auto-migrate secrets from config.yaml to the encrypted store (one-time)
			migrated, migrateErr := credentials.MigrateFromConfig(cs, cfg.AppConfig, nil)
			if migrateErr != nil {
				if cfg.DebugMode {
					slog.Warn("credential migration error", "error", migrateErr)
				}
			} else if migrated > 0 {
				// Re-save config.yaml with secrets scrubbed
				if saveErr := config.SaveAppConfig(cfg.AppConfig); saveErr != nil {
					if cfg.DebugMode {
						slog.Warn("failed to save scrubbed config", "error", saveErr)
					}
				} else if cfg.DebugMode {
					slog.Debug("migrated secrets to encrypted store", "component", "chat-factory", "count", migrated)
				}
			}

			// Inject secrets back into config map so GetProvider() can read them.
			// This is needed because migration scrubs secrets from the config map,
			// and some providers (e.g. openai_compat) only read from the config map
			// with no env var fallback.
			config.InjectProviderSecretsToConfig(cfg.AppConfig, cs.GetSecret)
			if !cfg.PlatformMode {
				cfg.AppConfig.ProviderTokenRefresh = func(instanceName, accessToken, refreshToken string, expiresAt time.Time) error {
					instance, ok := cfg.AppConfig.Providers[instanceName]
					if !ok {
						return fmt.Errorf("provider instance %q not found", instanceName)
					}
					if err := cs.SetSecretBatch(map[string]string{
						"provider." + instanceName + ".access_token":  accessToken,
						"provider." + instanceName + ".refresh_token": refreshToken,
						"provider." + instanceName + ".expires_at":    expiresAt.Format(time.RFC3339),
					}); err != nil {
						return err
					}
					instance["access_token"] = accessToken
					instance["refresh_token"] = refreshToken
					instance["expires_at"] = expiresAt.Format(time.RFC3339)
					return nil
				}
			}

			// Setup provider env vars from credential store
			config.SetupAllProviderEnvFromStore(cfg.AppConfig, cs.GetSecret)
		}
	}
	// Fallback: if credential store unavailable, use legacy env setup
	if credStore == nil {
		config.SetupAllProviderEnv(cfg.AppConfig)
	}
	logChatFactoryPhase(phaseStarted, "credentials-config")
	phaseStarted = time.Now()

	// --- 1. Initialize LLM ---
	if cfg.DebugMode {
		slog.Debug("initializing LLM provider", "component", "chat-factory")
	}
	rawLLM, err := provider.GetProvider(ctx, cfg.ProviderName, cfg.ModelName, cfg.AppConfig)
	providerConfigured := err == nil
	if err != nil {
		if !cfg.AllowMissingProvider {
			return nil, fmt.Errorf("failed to initialize provider '%s' with model '%s': %w",
				cfg.ProviderName, cfg.ModelName, err)
		}
		// Code-mode path: no provider yet. Install a placeholder so the agent
		// (tools, MCP, sandbox, session) can still be built; the user picks a
		// model via /model, which swaps in the real LLM.
		if cfg.DebugMode {
			slog.Debug("no provider configured; using placeholder LLM (code mode)", "component", "chat-factory", "error", err)
		}
		rawLLM = provider.NewPlaceholderLLM()
		cfg.ProviderName = ""
		cfg.ModelName = ""
	}
	if cfg.DebugMode {
		slog.Debug("provider initialized", "component", "chat-factory", "provider", cfg.ProviderName, "model", cfg.ModelName)
	}
	logChatFactoryPhase(phaseStarted, "provider")
	phaseStarted = time.Now()

	// Wrap in SwappableLLM so the model can be hot-swapped without rebuilding
	// the entire ChatAgent (tools, MCP, sandbox, ToolIndex all survive).
	swappableLLM := provider.NewSwappableLLM(rawLLM)
	var llm model.LLM = swappableLLM

	baseCatalog, err := buildChatBase(cfg)
	if err != nil {
		return nil, err
	}
	coreTools, credToolsSlice := baseCatalog.CoreTools, baseCatalog.CredentialTools
	schedToolsSlice, slideToolsSlice := baseCatalog.SchedulerTools, baseCatalog.SlideTools
	distillToolsSlice, subAgentMgr := baseCatalog.DistillTools, baseCatalog.SubAgentManager

	// --- 2b/2c. Initialize semantic memory ---
	// Memory is fully managed by the DB (per-team vector tables).
	// No file-based vector store needed.
	memorySearchAvailable := true

	cleanups = append(cleanups, tools.CleanupProcessManager)

	// --- 2f. Initialize browser automation tools → deferred category ---
	browserCfg := browserConfigFromApp(cfg.AppConfig)
	browserMgr := (*browser.Manager)(nil)
	if cfg.ExecutionResources != nil {
		browserMgr = cfg.ExecutionResources.BrowserManager
		if browserMgr == nil {
			return nil, fmt.Errorf("borrowed browser manager required")
		}
	} else {
		browserMgr = browser.NewManager(browserCfg)
		cleanups = append(cleanups, browserMgr.Cleanup)
	}
	browserToolsSlice, browserErr := browserToolsForFactory(cfg, browserMgr)
	if browserErr != nil {
		if cfg.DebugMode {
			slog.Warn("failed to create browser tools", "error", browserErr)
		}
		browserToolsSlice = nil
	}

	// --- 2f-ii. Initialize email tools → deferred category ---
	// Create the email client here (before GetEmailTools) so tools are available
	// in both console and daemon modes. The daemon's initEmailTools becomes a
	// no-op when the factory has already set the client.
	if cfg.AppConfig != nil {
		emailCfg := cfg.AppConfig.Channels.Email
		emailPassword := emailCfg.Password
		if emailPassword == "" && credStore != nil {
			emailPassword = credStore.GetSecret("channels.email.password")
		}
		if emailPassword != "" && emailCfg.IMAPServer != "" &&
			emailCfg.SMTPServer != "" && emailCfg.Address != "" {
			client, clientErr := emailpkg.NewClient(&emailpkg.Config{
				Provider:     emailCfg.Provider,
				IMAPServer:   emailCfg.IMAPServer,
				SMTPServer:   emailCfg.SMTPServer,
				Address:      emailCfg.Address,
				Username:     emailCfg.Username,
				Password:     emailPassword,
				Folder:       emailCfg.Folder,
				MaxBodyChars: emailCfg.MaxBodyChars,
			})
			if clientErr != nil {
				if cfg.DebugMode {
					slog.Warn("failed to create email client", "error", clientErr)
				}
			} else {
				tools.SetEmailClient(client)
			}
		}
	}
	var emailToolsSlice []tool.Tool
	emailTools, emailErr := tools.GetEmailTools()
	if emailErr != nil {
		if cfg.DebugMode {
			slog.Warn("failed to create email tools", "error", emailErr)
		}
	} else if len(emailTools) > 0 {
		emailToolsSlice = emailTools
	}

	var fleetOnlyTools []tool.Tool

	// --- 2h. Initialize skills system → deferred category ---
	var skillIndex string
	var filesystemSkills []skills.Skill
	var skillToolSlice []tool.Tool
	if cfg.AppConfig != nil && cfg.AppConfig.Skills.IsSkillsEnabled() {
		lookupMode := skillLookupMode(cfg.PlatformMode, cfg.CodeMode)

		// Load the configured filesystem cascade in every runtime mode. Platform
		// requests layer DB skills over this static baseline via PromptOverrides.
		loadedFilesystemSkills, loadErr := skills.LoadSkills(
			cfg.AppConfig.Skills.GetUserSkillsDir(),
			cfg.AppConfig.Skills.ExtraDirs,
			cfg.AppConfig.Skills.Allowlist,
		)
		if loadErr != nil {
			cleanup()
			return nil, fmt.Errorf("failed to load filesystem skills: %w", loadErr)
		}
		filesystemSkills = loadedFilesystemSkills
		if cfg.CodeMode {
			skillIndex = skills.BuildCodeSkillIndex(filesystemSkills)
		} else {
			skillIndex = skills.BuildSkillIndex(filesystemSkills)
		}

		skillTool, stErr := tools.NewSkillLookupTool(filesystemSkills, lookupMode)
		if stErr != nil {
			if cfg.DebugMode {
				slog.Warn("failed to create skill_lookup tool", "error", stErr)
			}
		} else {
			skillToolSlice = append(skillToolSlice, skillTool)
		}

		// Skill creation is a personal-runtime capability. Bind it to the same
		// configured user root used by the loader; never expose it in platform mode.
		if !cfg.PlatformMode {
			createSkillTool, createErr := tools.NewCreateSkillTool(cfg.AppConfig.Skills.GetUserSkillsDir())
			if createErr != nil {
				if cfg.DebugMode {
					slog.Warn("failed to create create_skill tool", "error", createErr)
				}
			} else {
				skillToolSlice = append(skillToolSlice, createSkillTool)
			}
		}
		if cfg.DebugMode {
			slog.Debug("skills system initialized", "component", "chat-factory", "platform", cfg.PlatformMode, "filesystem_skills", len(filesystemSkills))
		}
	}

	// --- 3. Load MCP tools from cache (lazy) ---
	mcpCfg, err := loadMCPConfig(ctx, cfg.PlatformMode, cfg.AppConfig)
	if err != nil {
		slog.Warn("failed to load MCP config", "error", err)
	}
	var lazyToolsets []*agent.LazyMCPToolset

	if mcpCfg != nil && len(mcpCfg.MCPServers) > 0 {
		for name, serverCfg := range mcpCfg.MCPServers {
			if !serverCfg.IsEnabled() {
				continue
			}

			// Platform mode: tools are stored in the DB (cached_tools column)
			cachedTools := getPlatformCachedTools(ctx, name)

			// Fallback: if the platform DB has no cached tools yet (e.g., async
			// discovery is still running after a fresh install), try the
			// file-based cache. This avoids the race condition where PreWarm
			// or the first chat request arrives before async discovery completes.
			if len(cachedTools) == 0 {
				if fileTools := cache.GetToolsForServer(name); len(fileTools) > 0 {
					cachedTools = fileTools
					slog.Debug("MCP server: using file cache fallback", "server", name, "tools", len(cachedTools))
				}
			}

			// Standalone (personal / Astonish Code) mode: if there is still no
			// cache, discover tools eagerly by starting the server on the host.
			// This makes config-file MCP servers usable without a running daemon
			// and without any manual "refresh" step. Discovery results are
			// persisted to the file cache so subsequent launches are instant.
			if len(cachedTools) == 0 && !cfg.PlatformMode {
				if discovered := discoverAndCacheHostMCPTools(ctx, name, serverCfg, credStore, cfg.DebugMode); len(discovered) > 0 {
					cachedTools = discovered
				}
			}

			// Filter out excluded tools for standard servers (e.g., tavily_research
			// is expensive and redundant with Astonish's delegation-based approach).
			if excluded := config.GetExcludedTools(name); excluded != nil {
				filtered := make([]cache.ToolEntry, 0, len(cachedTools))
				for _, t := range cachedTools {
					if !excluded[t.Name] {
						filtered = append(filtered, t)
					}
				}
				cachedTools = filtered
			}

			if len(cachedTools) == 0 {
				if cfg.DebugMode {
					slog.Debug("MCP server has no cached tools", "component", "lazy-mcp", "server", name)
				}
				continue
			}
			lt := agent.NewLazyMCPToolset(name, cachedTools, serverCfg, cfg.DebugMode)
			if credStore != nil {
				lt.SetCredentialResolver(credStore)
			}
			lazyToolsets = append(lazyToolsets, lt)
		}

		// Note: MCP toolsets are NOT collected into a separate slice anymore.
		// Each server is registered as its own tool group (mcp:<name>)
		// in section 4b below, wrapped in SanitizedToolset at that point.
	}
	for _, lt := range lazyToolsets {
		mcpCleanups.add(lt.Cleanup)
	}

	// Track startup notices
	var startupNotices []string

	if mcpCfg != nil && len(mcpCfg.MCPServers) > 0 && len(lazyToolsets) == 0 {
		if cfg.PlatformMode {
			startupNotices = append(startupNotices,
				"MCP servers are configured but no tools are cached yet. "+
					"Open Settings → MCP and use Refresh, or wait for background discovery to finish.")
		} else {
			startupNotices = append(startupNotices,
				"MCP servers are configured but their tools could not be discovered. "+
					"Check that the server command is installed and runnable (see logs), then retry.")
		}
	}

	logChatFactoryPhase(phaseStarted, "tools-skills-mcp")
	phaseStarted = time.Now()

	// --- 3b. Initialize sandbox (session container isolation) ---
	// When sandbox is enabled, all internal tools are wrapped with NodeTool
	// proxies that route execution to an astonish node inside an Incus
	// container. Container creation is lazy — the first tool call triggers
	// cloning from the template and starting the node process.
	var sandboxNodePool *sandbox.NodeClientPool      // hoisted for leftover Incus-only tools
	var sandboxTplRegistry *sandbox.TemplateRegistry // hoisted for template/drill tools
	var sandboxSessRegistry *sandbox.SessionRegistry // hoisted for leftover Incus-only tools
	var backendSandboxPool sandbox.ToolNodePool      // hoisted for sub-agent alias and template tools
	var backendSessRegistry *sandbox.SessionRegistry // hoisted for sub-agent alias
	var backendSandbox sandbox.Backend               // hoisted for save/use sandbox template tools
	if cfg.ExecutionResources != nil {
		r := cfg.ExecutionResources
		if cfg.CodeMode || r.Prepared || (r.Backend == nil) != (r.Pool == nil) {
			return nil, fmt.Errorf("invalid borrowed execution infrastructure")
		}
		if r.Pool != nil {
			identity, ok := r.Pool.(interface{ GetBackend() sandbox.Backend })
			if !ok || identity.GetBackend() != r.Backend {
				return nil, fmt.Errorf("borrowed pool/backend mismatch")
			}
			if cfg.SessionWorkspaceBinding != nil {
				if err := bindChatWorkspace(r.Pool, *cfg.SessionWorkspaceBinding, cfg.SessionWorkspaceMountPath); err != nil {
					return nil, err
				}
			}
			coreTools = sandbox.WrapToolsWithPool(coreTools, r.Pool)
			credToolsSlice = sandbox.WrapToolsWithPool(credToolsSlice, r.Pool)
			schedToolsSlice = sandbox.WrapToolsWithPool(schedToolsSlice, r.Pool)
			distillToolsSlice = sandbox.WrapToolsWithPool(distillToolsSlice, r.Pool)
			emailToolsSlice = sandbox.WrapToolsWithPool(emailToolsSlice, r.Pool)
			for _, lt := range lazyToolsets {
				wireMCPToolset(lt, r.Pool)
			}
		}
		backendSandboxPool, backendSandbox = r.Pool, r.Backend
		backendSessRegistry, sandboxTplRegistry = r.SessionRegistry, r.TemplateRegistry
	} else if cfg.AppConfig != nil && sandbox.IsSandboxEnabled(&cfg.AppConfig.Sandbox) {
		sandbox.SetSandboxConfig(&cfg.AppConfig.Sandbox)
		kind := sandbox.BackendKind(cfg.AppConfig.Sandbox.BackendKind())

		switch kind {
		case sandbox.BackendKindDocker, sandbox.BackendKindK8s, sandbox.BackendKindMock, sandbox.BackendKindOpenShell:
			// --- Backend-agnostic chat path (Phase F) ---
			// Minimal feature set:
			//   - tool wrapping via BackendPool + WrapToolsWithPool
			//   - per-session pod created lazily on first tool call
			//   - cleanup destroys pods on shutdown
			//
			// NOT wired on K8s (deferred to Phase G):
			//   - idle watchdog (BackendPool has no equivalent yet)
			//   - prune-on-startup (no analogue for stale pods today)
			//   - async template refresh
			//   - save/use/list_sandbox_template tools (Incus image-clone)
			//   - MCP stdio servers inside sandbox (host fallback OK)

			// In platform mode, use the tenant-scoped DB session registry.
			// Never fall back to the unscoped process-global JSON file in platform mode.
			var sessRegistry *sandbox.SessionRegistry
			if cfg.PlatformMode {
				if svc := store.FromContext(ctx); svc != nil && svc.Platform != nil {
					provider, ok := svc.Platform.(store.SandboxSessionProvider)
					if !ok {
						return nil, fmt.Errorf("sandbox session provider unavailable in platform mode")
					}
					orgSlug := store.OrgSlugFromContext(ctx)
					teamSlug := store.TeamSlugFromContext(ctx)
					if orgSlug == "" {
						orgSlug = cfg.AppConfig.Storage.Auth.GetDefaultOrgSlug()
					}
					if teamSlug == "" {
						teamSlug = "general"
					}
					var defaultStore store.SandboxSessionStore
					if orgSlug != "" && teamSlug != "" {
						defaultStore = provider.SandboxSessionsForTeam(ctx, orgSlug, teamSlug)
					}
					sessRegistry = sandbox.NewResolverSessionRegistry(defaultStore, func(orgSlug, teamSlug string) store.SandboxSessionStore {
						if orgSlug == "" || teamSlug == "" {
							return nil
						}
						return provider.SandboxSessionsForTeam(ctx, orgSlug, teamSlug)
					})
				} else {
					sessRegistry = sandbox.NewResolverSessionRegistry(nil, nil)
				}
			} else if sessRegistry == nil {
				var regErr error
				sessRegistry, regErr = sandbox.NewSessionRegistry()
				if regErr != nil {
					return nil, fmt.Errorf("sandbox is enabled but session registry failed: %w", regErr)
				}
			}

			b, backendCleanup, berr := sandbox.BackendFromAppConfigWithSessions(cfg.AppConfig, sessRegistry)
			if berr != nil {
				return nil, fmt.Errorf("sandbox is enabled but the %s backend is not available: %w\n\nTo disable sandbox, set 'sandbox.enabled: false' in ~/.config/astonish/config.yaml", kind, berr)
			}

			tplRegistry, tplErr := sandbox.NewTemplateRegistry()
			if tplErr != nil && cfg.DebugMode {
				slog.Warn("failed to create template registry", "error", tplErr)
			}

			limits := sandbox.EffectiveLimits(&cfg.AppConfig.Sandbox)
			pool := sandbox.NewBackendPool(b, sandbox.ToResourceLimits(limits), sessRegistry)

			// Wrap all tool category slices with pool-backed proxies.
			// Browser tools are NOT wrapped as Node tools; they call the
			// Manager directly, and the Manager is wired below to launch
			// Chromium inside the sandbox when supported.
			coreTools = sandbox.WrapToolsWithPool(coreTools, pool)
			if len(credToolsSlice) > 0 {
				credToolsSlice = sandbox.WrapToolsWithPool(credToolsSlice, pool)
			}
			if len(schedToolsSlice) > 0 {
				schedToolsSlice = sandbox.WrapToolsWithPool(schedToolsSlice, pool)
			}
			if len(distillToolsSlice) > 0 {
				distillToolsSlice = sandbox.WrapToolsWithPool(distillToolsSlice, pool)
			}
			if len(emailToolsSlice) > 0 {
				emailToolsSlice = sandbox.WrapToolsWithPool(emailToolsSlice, pool)
			}
			// Skill tools manage/read the configured host-side skill roots and must
			// not be sandbox-wrapped; wrapping would reinterpret those paths inside
			// the sandbox and create scaffolds in the wrong filesystem.
			// Note: browserToolsSlice NOT wrapped — browser tools call the
			// Manager directly (which connects to Chromium in the sandbox via CDP).

			// Wire browser-in-sandbox for OpenShell. Chromium + KasmVNC
			// are pre-installed in the sandbox image; we just need to launch
			// them and tunnel the CDP connection through the gateway exec API.
			if kind == sandbox.BackendKindOpenShell {
				if osb, ok := b.(*openshell.OpenShellBackend); ok && osb.Gateway() != nil {
					gw := osb.Gateway()
					sessReg := osb.Sessions()
					if WireOpenShellBrowserManager(browserMgr, gw, sessReg, sessReg.TouchActivity) {
						browserMgr.ContainerEnsureReadyFunc = func(ctx context.Context, sessionID string) error {
							client := sandbox.GetPoolClientFromContext(ctx, pool, sessionID)
							if client == nil {
								return fmt.Errorf("no sandbox client for session %q", sessionID)
							}
							return client.EnsureReady(sessionID)
						}

						// Register the dial func for the VNC proxy handler so it
						// can tunnel HTTP/WebSocket to KasmVNC inside the sandbox.
						api.SetVNCContainerDialFunc(browserMgr.ContainerDialFunc)

						// Register callbacks for the PDF browser manager so PDF
						// export uses the same sandbox Chrome (OpenShell path).
						// The PDF resolve func ensures a sandbox exists (re-creates
						// it if pruned), mirroring the Incus EnsureSessionContainer
						// behaviour. This is different from the browse resolve (which
						// only does a lookup) because PDF export can be triggered long
						// after the sandbox was pruned by the orphan reconciler.
						pdfResolve := func(sessionID string) (string, string, error) {
							rec, err := sessReg.GetSession(sessionID)
							if err == nil && rec != nil && rec.PodName != "" {
								return rec.PodName, "127.0.0.1", nil
							}

							slog.Info("PDF resolve: sandbox not found, creating",
								"component", "chat-factory", "sessionID", sessionID)
							ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
							defer cancel()

							if _, err := osb.CreateSession(ctx, sandbox.SessionSpec{
								SessionID:  sessionID,
								TemplateID: sandbox.BaseTemplateID,
							}); err != nil {
								return "", "", fmt.Errorf("PDF resolve: create session: %w", err)
							}
							if err := osb.StartSession(ctx, sessionID); err != nil {
								return "", "", fmt.Errorf("PDF resolve: start session: %w", err)
							}
							if err := osb.WaitForSessionReady(ctx, sessionID); err != nil {
								return "", "", fmt.Errorf("PDF resolve: wait for ready: %w", err)
							}

							rec, err = sessReg.GetSession(sessionID)
							if err != nil || rec == nil || rec.PodName == "" {
								return "", "", fmt.Errorf("PDF resolve: session still not found after create")
							}
							return rec.PodName, "127.0.0.1", nil
						}

						api.SetPDFBrowserCallbacksForBackend(
							string(sandbox.BackendKindOpenShell),
							pdfResolve,
							browserMgr.ContainerStartBrowserFunc,
							browserMgr.ContainerDialFunc,
						)

						slog.Info("browser-in-sandbox enabled for OpenShell",
							"component", "chat-factory")
					}
				}
			}

			if kind == sandbox.BackendKindK8s || kind == sandbox.BackendKindDocker {
				if sandbox.WireBackendBrowserManager(browserMgr, b, sessRegistry, pool, sessRegistry.TouchActivity) {
					api.SetVNCContainerDialFunc(browserMgr.ContainerDialFunc)

					pdfResolve := newBackendPDFResolveFunc(b, sessRegistry)
					api.SetPDFBrowserCallbacksForBackend(
						string(kind),
						pdfResolve,
						browserMgr.ContainerStartBrowserFunc,
						browserMgr.ContainerDialFunc,
					)

					slog.Info("browser-in-sandbox enabled",
						"component", "chat-factory", "backend", string(kind))
				}
			}

			// Lazy MCP toolsets: wire the pool so stdio MCP servers start
			// inside the session's sandbox (same as Incus path). SSE
			// transports are unaffected (isSSETransport check inside).
			for _, lt := range lazyToolsets {
				wireMCPToolset(lt, pool)
			}
			if len(lazyToolsets) > 0 {
				slog.Info("sandbox MCP routing enabled for backend",
					"component", "chat-factory", "backend", string(kind), "toolsets", len(lazyToolsets))
			}

			// Hoist pool, backend, and registries for sub-agent aliasing
			// and save/use/list_sandbox_template tools.
			if cfg.SessionWorkspaceBinding != nil {
				binder, ok := pool.(sandbox.SessionWorkspaceBinder)
				if !ok {
					return nil, fmt.Errorf("shared session workspace unsupported by sandbox pool")
				}
				var bindErr error
				if cfg.SessionWorkspaceMountPath != "" {
					at, supported := pool.(interface {
						BindSessionWorkspaceAt(string, store.FileStorageBinding, string) error
					})
					if !supported {
						return nil, fmt.Errorf("configured shared workspace path unsupported")
					}
					bindErr = at.BindSessionWorkspaceAt(cfg.SessionWorkspaceBinding.ResourceID, *cfg.SessionWorkspaceBinding, cfg.SessionWorkspaceMountPath)
				} else {
					bindErr = binder.BindSessionWorkspace(cfg.SessionWorkspaceBinding.ResourceID, *cfg.SessionWorkspaceBinding)
				}
				if err := bindErr; err != nil {
					return nil, err
				}
			}
			backendSandboxPool = pool
			backendSessRegistry = sessRegistry
			backendSandbox = b
			sandboxTplRegistry = tplRegistry

			cleanups = append(cleanups, func() {
				pool.Cleanup()
			})
			if backendCleanup != nil {
				bc := backendCleanup // capture
				cleanups = append(cleanups, func() {
					bc()
				})
			}

			slog.Info("sandbox wired to backend-agnostic pool for chat",
				"component", "chat-factory", "backend", string(kind))

		default:
			return nil, fmt.Errorf("sandbox: unsupported backend kind %q", kind)
		}
	}

	logChatFactoryPhase(phaseStarted, "sandbox")
	phaseStarted = time.Now()

	// --- 4. Create session service ---
	// Platform mode: sessions are persisted in the DB per-request.
	// Use in-memory as the factory-level default; actual persistence is
	// handled by context-injected stores at the API/channel layer.
	// Callers may inject a session service (e.g. code mode passes a
	// persistent FileStore) to override the in-memory default.
	sessionService := cfg.SessionService
	if sessionService == nil {
		sessionService = session.InMemoryService()
		if cfg.DebugMode {
			slog.Debug("session storage: in-memory (platform mode, DB per-request)", "component", "chat-factory")
		}
	} else if cfg.DebugMode {
		slog.Debug("session storage: caller-provided service", "component", "chat-factory")
	}

	catalogCfg := *cfg
	catalogCfg.CatalogResources = &ChatCatalogResources{Prepared: true,
		CoreTools: coreTools, CredentialTools: credToolsSlice, SchedulerTools: schedToolsSlice,
		SlideTools: slideToolsSlice, DistillTools: distillToolsSlice, BrowserTools: browserToolsSlice,
		EmailTools: emailToolsSlice, SkillTools: skillToolSlice, SubAgentManager: subAgentMgr}
	catalog, err := BuildChatCatalog(ctx, nil, &catalogCfg)
	if err != nil {
		return nil, err
	}
	mainThreadTools, toolGroups := catalog.MainThreadTools, catalog.Groups

	// MCP servers remain catalog groups for delegation in every mode. Code mode
	// also exposes their sanitized toolsets directly to the main agent.
	var codeModeMainThreadToolsets []tool.Toolset
	for _, lt := range lazyToolsets {
		sanitized := agent.NewSanitizedToolset(lt, cfg.DebugMode)
		groupName := "mcp:" + lt.Name()
		serverDesc := fmt.Sprintf("MCP server: %s (%d tools)", lt.Name(), lt.ToolCount())
		toolGroups[groupName] = &agent.ToolGroup{
			Name:        groupName,
			Description: serverDesc,
			Toolsets:    []tool.Toolset{sanitized},
		}
		if cfg.CodeMode {
			codeModeMainThreadToolsets = append(codeModeMainThreadToolsets, sanitized)
		}
	}

	// --- 4c. A2A agent tools (discoverable via ToolIndex, not on main thread) ---
	// A2A agents configured in Settings become callable tools. They are registered
	// as a tool group so the ToolIndex can discover them on-demand (via search_tools
	// or hybrid search) without bloating the system prompt.
	if a2aTools := a2aclient.GetA2ATools(ctx, cfg.PlatformMode); len(a2aTools) > 0 {
		toolGroups["a2a"] = &agent.ToolGroup{
			Name:        "a2a",
			Description: "Remote A2A agent skills (invoke external agents via the A2A protocol)",
			Tools:       a2aTools,
		}
		if cfg.DebugMode {
			slog.Debug("A2A agent tools registered", "component", "chat-factory", "tools", len(a2aTools))
		}
	}

	if cfg.DebugMode {
		totalTools := 0
		for _, g := range toolGroups {
			totalTools += len(g.Tools)
		}
		slog.Debug("tool groups configured", "component", "chat-factory",
			"groups", len(toolGroups), "totalTools", totalTools, "mainThreadTools", len(mainThreadTools))
	}

	// --- 5. Build system prompt ---
	workspaceDir := cfg.WorkspaceDir
	if workspaceDir == "" {
		if wd, wdErr := os.Getwd(); wdErr != nil {
			slog.Warn("failed to get working directory for system prompt", "error", wdErr)
		} else {
			workspaceDir = wd
		}
	}

	// The prompt builder uses all tools for capability detection.
	// It receives sorted tool groups for the delegation guidance section.
	var allToolsForPrompt []tool.Tool
	var allToolsetsForPrompt []tool.Toolset
	sortedGroups := make([]*agent.ToolGroup, 0, len(toolGroups))
	for _, g := range toolGroups {
		allToolsForPrompt = append(allToolsForPrompt, g.Tools...)
		allToolsetsForPrompt = append(allToolsetsForPrompt, g.Toolsets...)
		sortedGroups = append(sortedGroups, g)
	}
	sort.Slice(sortedGroups, func(i, j int) bool {
		return sortedGroups[i].Name < sortedGroups[j].Name
	})

	promptBuilder := &agent.SystemPromptBuilder{
		Tools:        allToolsForPrompt,
		Toolsets:     allToolsetsForPrompt,
		WorkspaceDir: workspaceDir,
		Catalog:      sortedGroups,
	}

	// Code mode: wrap the base builder with CodeSystemPromptBuilder which owns
	// all code-specific sections (project guidance, code-nav rules, PLAN.md,
	// and authorization gates). The base struct is kept
	// so all subsequent per-request field mutations (sandbox, web tools, etc.)
	// continue to work on the same pointer held by ChatAgent.SystemPrompt.
	if cfg.CodeMode {
		codeBuilder := agent.NewCodeSystemPromptBuilder(promptBuilder)
		codeBuilder.PlanFilePersistence = true
		if !cfg.AutoApprove {
			codeBuilder.EnforceAuthorization = true
		}
		if cfg.LoadProjectContext {
			if ctxContent := agent.LoadProjectContext(workspaceDir); ctxContent != "" {
				codeBuilder.ProjectContext = ctxContent
				if cfg.DebugMode {
					slog.Debug("loaded project guidance", "component", "chat-factory", "bytes", len(ctxContent))
				}
			}
		}
	}

	// Sandbox workspace guidance
	if cfg.AppConfig != nil && sandbox.IsSandboxEnabled(&cfg.AppConfig.Sandbox) {
		promptBuilder.SandboxEnabled = true
		promptBuilder.SandboxWorkspaceDir = chatSandboxWorkspaceDir(cfg)
	}

	// Advertise the General-selected web search/extract tools to the prompt.
	// Use the factory AppConfig (platform cascade), not LoadAppConfig() alone —
	// file config.yaml is empty for web tools in platform mode.
	namedLazy := make([]namedToolset, 0, len(lazyToolsets))
	for _, lt := range lazyToolsets {
		namedLazy = append(namedLazy, lt)
	}
	if searchName := selectedWebSearchToolName(cfg.AppConfig, namedLazy); searchName != "" {
		promptBuilder.WebSearchAvailable = true
		promptBuilder.WebSearchToolName = searchName
	}
	if extractName := selectedWebExtractToolName(cfg.AppConfig, namedLazy); extractName != "" {
		promptBuilder.WebExtractAvailable = true
		promptBuilder.WebExtractToolName = extractName
	}

	// Check browser availability (native browser tools)
	if browserErr == nil && len(browserToolsSlice) > 0 {
		promptBuilder.BrowserAvailable = true
	}

	// Populate agent identity from config (for web portal interactions)
	if cfg.AppConfig != nil && cfg.AppConfig.AgentIdentity.IsConfigured() {
		id := &cfg.AppConfig.AgentIdentity
		identityEmail := id.Email
		// Fall back to the channel email address if identity email is not set
		if identityEmail == "" && cfg.AppConfig.Channels.Email.Address != "" {
			identityEmail = cfg.AppConfig.Channels.Email.Address
		}
		promptBuilder.Identity = &agent.AgentIdentity{
			Name:     id.Name,
			Username: id.Username,
			Email:    identityEmail,
			Bio:      id.Bio,
			Website:  id.Website,
			Locale:   id.Locale,
			Timezone: id.Timezone,
		}
	}

	// Check memory search availability
	if memorySearchAvailable {
		promptBuilder.MemorySearchAvailable = true
	}

	// Resolve timezone: general.timezone -> agent_identity.timezone -> system default
	if cfg.AppConfig != nil {
		tz := cfg.AppConfig.General.Timezone
		if tz == "" && cfg.AppConfig.AgentIdentity.Timezone != "" {
			tz = cfg.AppConfig.AgentIdentity.Timezone
		}
		if tz != "" {
			promptBuilder.Timezone = tz
		}
	}

	// Set skill index for system prompt
	if skillIndex != "" {
		promptBuilder.SkillIndex = skillIndex
	}

	// Platform mode: custom instructions are stored per-team in the DB
	// and injected via the request context. No filesystem INSTRUCTIONS.md/SELF.md needed.

	// Load custom prompt from app config
	if cfg.AppConfig != nil && cfg.AppConfig.Chat.SystemPrompt != "" {
		promptBuilder.CustomPrompt = cfg.AppConfig.Chat.SystemPrompt
	}

	// Reconcile flow knowledge docs — disabled: flows are now executed
	// on-demand via run_flow tool, not injected as knowledge.
	flowsDir, _ := flowstore.GetFlowsDir()

	// --- 5b. Initialize fleet registry ---
	// Fleet data lives in the database (per-team).
	// Register fleet tools (they use context-based stores at runtime)
	// and fleet-only tools for sub-agents.
	if cfg.AppConfig != nil && cfg.AppConfig.SubAgents.IsSubAgentsEnabled() {
		var ftErr error
		fleetOnlyTools, ftErr = tools.GetFleetTools()
		if ftErr != nil {
			if cfg.DebugMode {
				slog.Warn("failed to create fleet internal tools", "error", ftErr)
			}
		}
	}

	if err := addChatExtendedGroups(cfg, toolGroups, backendSandboxPool, sandboxNodePool, backendSandbox,
		sandboxTplRegistry, backendSessRegistry, browserMgr, llm); err != nil {
		return nil, err
	}

	redactor := credentials.NewRedactor()
	credentialResolver := optionalCredentialResolver(credStore)
	if credentialResolver != nil {
		redactor = credStore.Redactor()
	}
	catalog.MainThreadTools, catalog.Groups = mainThreadTools, toolGroups
	runtimeDeps := ChatRuntimeDependencies{
		Config: cfg, LLM: llm, Sessions: sessionService, Catalog: catalog,
		Prompt: promptBuilder, Toolsets: codeModeMainThreadToolsets,
		Redactor: redactor, Credentials: credentialResolver,
		FleetTools: fleetOnlyTools, Cleanup: cleanup,
	}
	// Legacy host registrations below capture this pointer; scoped construction
	// does not install globals. No callback executes during bootstrap.
	var chatAgent *agent.ChatAgent
	var registerLegacyPlanCallbacks func()

	if subAgentMgr != nil {
		// Wire MCP group fallback resolver to handle the race condition where
		// async MCP discovery completes after the chat agent was initialized.
		// When a sub-agent requests "mcp:<server>" but it wasn't in ToolGroups
		// at init time, this resolver attempts to create the group on-the-fly
		// from newly-cached tools in the DB.
		if mcpCfg != nil {
			capturedMCPCfg := mcpCfg
			capturedDebugMode := cfg.DebugMode
			capturedPool := backendSandboxPool
			if sandboxNodePool != nil {
				capturedPool = sandbox.AsNodePool(sandboxNodePool)
			}
			capturedCredStore := optionalCredentialResolver(credStore)
			runtimeDeps.MCPGroupResolver = func(ctx context.Context, serverName string) *agent.ToolGroup {
				serverCfg, exists := capturedMCPCfg.MCPServers[serverName]
				if !exists || !serverCfg.IsEnabled() {
					return nil
				}
				// Check access control
				if !config.IsStandardServerInstalled(serverName) {
					// For non-standard servers, check platform stores
					mcpStores := store.MCPServerStoresFromContext(ctx)
					if mcpStores != nil {
						accessible := false
						if mcpStores.Platform != nil {
							if s, _ := mcpStores.Platform.Get(ctx, serverName); s != nil && s.IsEnabled() {
								accessible = true
							}
						}
						if !accessible && mcpStores.Org != nil {
							if s, _ := mcpStores.Org.Get(ctx, serverName); s != nil && s.IsEnabled() {
								accessible = true
							}
						}
						if !accessible && mcpStores.Team != nil {
							if s, _ := mcpStores.Team.Get(ctx, serverName); s != nil && s.IsEnabled() {
								accessible = true
							}
						}
						if !accessible {
							return nil
						}
					}
				}
				// Try to get cached tools from the DB (they may have been
				// populated by async discovery since our init time).
				cachedTools := getPlatformCachedTools(ctx, serverName)
				if len(cachedTools) == 0 {
					return nil
				}
				// Filter out excluded tools
				if excluded := config.GetExcludedTools(serverName); excluded != nil {
					filtered := make([]cache.ToolEntry, 0, len(cachedTools))
					for _, t := range cachedTools {
						if !excluded[t.Name] {
							filtered = append(filtered, t)
						}
					}
					cachedTools = filtered
				}
				if len(cachedTools) == 0 {
					return nil
				}
				// Build the ToolGroup on-the-fly
				return newDelegateMCPGroup(serverName, cachedTools, serverCfg, capturedDebugMode, capturedCredStore, capturedPool, mcpCleanups)
			}
		}

		registerLegacyPlanCallbacks = func() {
			// Wire plan tools: announce_plan emits events through
			// the same ChatAgent.SubTaskProgressCallback pipeline.
			tools.SetPlanProgressCallback(func(evt agent.SubTaskProgressEvent) {
				if chatAgent.SubTaskProgressCallback != nil {
					chatAgent.SubTaskProgressCallback(evt)
				}
			})
			// Wire plan state storage so AfterToolCallback can auto-progress steps.
			tools.SetPlanStateCallback(func(goal string, doc agent.PlanDocumentInfo, steps []agent.PlanStepInfo) bool {
				plan := agent.NewPlanState(goal, doc, steps)
				return chatAgent.TrySetActivePlan(plan)
			})
			// Wire explicit model-driven plan updates (update_plan tool) onto the
			// active plan. This drives PLAN.md rewrites for main-thread work and
			// suppresses the end-of-turn bulk-complete sweep.
			tools.SetPlanStepUpdateCallback(func(step, status string) agent.PlanStepApplyResult {
				return chatAgent.ApplyPlanStepUpdate(step, status)
			})
			tools.SetPlanCompletionCallback(func(outcomeObserved, unverified string) agent.PlanCompletionResult {
				return chatAgent.AnnounceCompletion(outcomeObserved, unverified)
			})
			tools.SetPlanKnownStepsCallback(func() []string {
				plan := chatAgent.GetActivePlan()
				if plan == nil {
					return nil
				}
				return plan.StepNames()
			})
			tools.SetGraphPlanAdvanceCallback(func(to agent.GraphPlanPhase) error {
				gp := chatAgent.GetActiveGraphPlan()
				if gp == nil {
					return fmt.Errorf("no active graph plan")
				}
				gp.Advance(to)
				return nil
			})
			tools.SetGraphPlanAcceptanceCallback(func(acceptance string) error {
				gp := chatAgent.GetActiveGraphPlan()
				if gp == nil {
					return fmt.Errorf("no active graph plan")
				}
				gp.SetAcceptance(acceptance)
				return nil
			})
			tools.SetGraphPlanAcceptanceLookup(func() string {
				gp := chatAgent.GetActiveGraphPlan()
				if gp == nil {
					return ""
				}
				return gp.Acceptance()
			})
		}
		// Alias sub-agent sessions to the parent's sandbox container so they
		// share the same container instead of each creating a new one.
		if sandboxNodePool != nil {
			pool := sandboxNodePool
			bmgr := browserMgr // capture for closure
			sessReg := sandboxSessRegistry
			runtimeDeps.OnChildSession = func(parentSessionID, childSessionID string) {
				pool.Alias(childSessionID, parentSessionID)
				bmgr.AliasSession(childSessionID, parentSessionID)
				// Register the child session in the sandbox session registry so
				// Backend.ExecStreaming (used by MCP servers) can resolve it to
				// the same container as the parent.
				if sessReg != nil {
					if entry := sessReg.Get(parentSessionID); entry != nil {
						_ = sessReg.Put(childSessionID, entry.ContainerName, entry.TemplateName)
					}
				}
			}
		} else if backendSandboxPool != nil {
			pool := backendSandboxPool
			bmgr := browserMgr
			runtimeDeps.OnChildSession = func(parentSessionID, childSessionID string) {
				aliasBackendChildSession(pool, bmgr, parentSessionID, childSessionID)
			}
		}
	}

	// --- 6b. Initialize Flow Registry ---
	registryPath, regErr := agent.DefaultRegistryPath()
	if regErr == nil {
		registry, regLoadErr := agent.NewFlowRegistry(registryPath)
		if regLoadErr != nil {
			if cfg.DebugMode {
				slog.Warn("failed to load flow registry", "error", regLoadErr)
			}
		} else {
			runtimeDeps.FlowRegistry = registry

			// Wire flow registry into search_flows / run_flow tools
			tools.SetFlowRegistry(registry)

			if flowsDir != "" {
				added, syncErr := registry.SyncFromDirectory(flowsDir)
				if syncErr != nil {
					if cfg.DebugMode {
						slog.Warn("flow registry sync failed", "error", syncErr)
					}
				} else if added > 0 && cfg.DebugMode {
					slog.Debug("auto-registered new flows", "count", added, "dir", flowsDir)
				}
			}
		}
	}

	// Wire interactive flow runner for the run_flow tool
	flowRunner := NewInteractiveFlowRunner(cfg.AppConfig, cfg.ProviderName, cfg.ModelName, cfg.DebugMode)
	tools.SetFlowRunnerAccess(flowRunner)

	// --- 6b2. Wire request-scoped knowledge retrieval ---
	if memorySearchAvailable {
		runtimeDeps.KnowledgeRetrieval = prepareKnowledgeRetrieval
		if cfg.DebugMode {
			slog.Debug("auto knowledge retrieval: enabled")
		}
	}

	// Supply the host flow executor; shared composition owns distillation wiring.
	runtimeDeps.FlowRunner = func(ctx context.Context, yamlContent string, params map[string]string) (*agent.DryRunExecResult, error) {
		sessionKey := fmt.Sprintf("__distill_dryrun__%d", time.Now().UnixNano())
		defer flowRunner.CleanupSession(sessionKey)

		result, err := flowRunner.RunFlowFromYAML(ctx, yamlContent, "distill-dry-run", params, "", sessionKey)
		if err != nil {
			return &agent.DryRunExecResult{
				Success: false,
				Error:   err.Error(),
			}, nil
		}

		switch result.Status {
		case "completed":
			return &agent.DryRunExecResult{
				Success:      true,
				Output:       result.Output,
				NodesVisited: result.NodesVisited,
			}, nil
		case "waiting_for_input":
			// Flow paused on input node — for dry-run this means we couldn't
			// supply a required parameter. Report which one.
			return &agent.DryRunExecResult{
				Success:      false,
				Output:       result.Output,
				Error:        fmt.Sprintf("flow paused on input node %q (prompt: %s) — parameter value not available", result.InputNode, result.InputPrompt),
				NodesVisited: result.NodesVisited,
			}, nil
		case "error":
			return &agent.DryRunExecResult{
				Success:      false,
				Output:       result.Output,
				Error:        result.Message,
				NodesVisited: result.NodesVisited,
			}, nil
		default:
			return &agent.DryRunExecResult{
				Success:      false,
				Output:       result.Output,
				Error:        fmt.Sprintf("unexpected flow status: %s — %s", result.Status, result.Message),
				NodesVisited: result.NodesVisited,
			}, nil
		}
	}

	// Resolve capacity at bootstrap only; scoped construction must never discover
	// a provider or silently borrow a host model's context window.
	if cfg.AppConfig.Sessions.Compaction.IsCompactionEnabled() {
		runtimeDeps.ContextWindow = provider.ResolveContextWindowCached(ctx, cfg.ProviderName, cfg.ModelName, cfg.AppConfig)
	}

	// --- 6d. Wire memory and flow context ---
	// Use PlatformReflector which writes to team memory store via context
	// injection. It also runs extraction/consolidation after each turn
	// to keep session memories well-organized.
	runtimeDeps.Reflector = &agent.PlatformReflector{
		LLM:       llm,
		DebugMode: cfg.DebugMode,
	}

	runtime, err := NewScopedChatRuntime(ctx, runtimeDeps, ChatRuntimeHooks{})
	if err != nil {
		return nil, err
	}
	chatAgent = runtime.ChatAgent
	if registerLegacyPlanCallbacks != nil {
		registerLegacyPlanCallbacks()
	}
	if subAgentMgr != nil {
		tools.SetSubAgentManager(subAgentMgr)
	}
	logChatFactoryPhase(phaseStarted, "tool-index-sync")

	// Build ShutdownSandbox callback (nil when sandbox is not enabled)
	var shutdownSandbox func()
	if sandboxNodePool != nil {
		pool := sandboxNodePool
		shutdownSandbox = func() {
			pool.CleanupForShutdown()
		}
	}

	var resultPool sandbox.ToolNodePool
	if backendSandboxPool != nil {
		resultPool = backendSandboxPool
	} else if sandboxNodePool != nil {
		resultPool = sandbox.AsNodePool(sandboxNodePool)
	}

	// Add host bootstrap metadata without reconstructing execution objects.
	runtime.ProviderConfigured = providerConfigured
	runtime.MemorySearchAvailable = memorySearchAvailable
	runtime.StartupNotices = startupNotices
	runtime.CredentialStore = credStore
	runtime.FilesystemSkills = append([]skills.Skill(nil), filesystemSkills...)
	runtime.ShutdownSandbox = shutdownSandbox
	runtime.SandboxPool = resultPool
	if cfg.PlatformMode && !cfg.CodeMode {
		runtime.SharedResources = &ChatCatalogResources{
			Pool: resultPool, Backend: backendSandbox, BrowserManager: browserMgr,
			TemplateRegistry: sandboxTplRegistry, SessionRegistry: backendSessRegistry,
			BrowserTools: browserToolsSlice, FilesystemSkills: filesystemSkills,
		}
		runtime.RuntimeFactory = newStudioChatRuntimeFactory(*cfg, *runtime.SharedResources, runtimeDeps.OnChildSession)
	} else if !cfg.CodeMode && resultPool != nil && backendSandbox != nil {
		// Personal Studio: ordinary Chat keeps the bootstrap agent, but Code
		// Cloud (app astonish_cloud) turns always use the scoped factory so
		// the code agent executes inside the session container. The borrowed
		// resources are not published as SharedResources (bots unchanged).
		runtime.RuntimeFactory = newStudioChatRuntimeFactory(*cfg, ChatCatalogResources{
			Pool: resultPool, Backend: backendSandbox, BrowserManager: browserMgr,
			TemplateRegistry: sandboxTplRegistry, SessionRegistry: backendSessRegistry,
			BrowserTools: browserToolsSlice, FilesystemSkills: filesystemSkills,
		}, runtimeDeps.OnChildSession)
	}
	return runtime, nil
}

// makeLLMFunc creates a simple LLM call function suitable for FlowDistiller /
// Compactor. Prefer per-request LLM override (team-specific model in platform
// mode) over the factory-time default.
func makeLLMFunc(llm model.LLM) func(ctx context.Context, prompt string) (string, error) {
	return func(ctx context.Context, prompt string) (string, error) {
		effectiveLLM := agent.LLMFromContext(ctx)
		if effectiveLLM == nil {
			effectiveLLM = llm
		}

		req := &model.LLMRequest{
			Contents: []*genai.Content{
				{
					Parts: []*genai.Part{{Text: prompt}},
					Role:  "user",
				},
			},
		}
		var text string
		for resp, err := range effectiveLLM.GenerateContent(ctx, req, false) {
			if err != nil {
				return text, err
			}
			if resp.Content != nil {
				for _, p := range resp.Content.Parts {
					if p.Text != "" {
						text += p.Text
					}
				}
			}
		}
		if text == "" {
			return "", fmt.Errorf("empty response from LLM")
		}
		return text, nil
	}
}

// MakeLLMFunc creates a simple prompt->response function from an LLM.
// Exported for use by the channel manager and other callers.
func MakeLLMFunc(llm model.LLM) func(ctx context.Context, prompt string) (string, error) {
	return makeLLMFunc(llm)
}

// browserToolsForFactory keeps the loopback exception exclusive to host Code mode.
func browserToolsForFactory(cfg *ChatFactoryConfig, mgr *browser.Manager) ([]tool.Tool, error) {
	if cfg.AppConfig != nil && sandbox.IsSandboxEnabled(&cfg.AppConfig.Sandbox) {
		return tools.GetBrowserToolsForSandbox(mgr)
	}
	if cfg.CodeMode {
		return tools.GetBrowserToolsForCode(mgr)
	}
	return tools.GetBrowserTools(mgr)
}

// browserConfigFromApp builds a browser.BrowserConfig by merging user settings
// from AppConfig with sensible defaults from browser.DefaultConfig().
func browserConfigFromApp(appCfg *config.AppConfig) browser.BrowserConfig {
	if appCfg == nil {
		return browser.DefaultConfig()
	}
	b := &appCfg.Browser
	return browser.OverrideConfig(browser.ConfigOverrides{
		Headless:           b.Headless,
		ViewportWidth:      b.ViewportWidth,
		ViewportHeight:     b.ViewportHeight,
		NoSandbox:          b.NoSandbox,
		ChromePath:         b.ChromePath,
		UserDataDir:        b.UserDataDir,
		NavigationTimeout:  b.NavigationTimeout,
		Proxy:              b.Proxy,
		RemoteCDPURL:       b.RemoteCDPURL,
		HandoffBindAddress: b.HandoffBindAddress,
		HandoffPort:        b.HandoffPort,
		KasmVNCPort:        b.KasmVNCPort,
		KasmVNCPassword:    b.KasmVNCPassword,
		SessionIdleMinutes: b.SessionIdleMinutes,
	})
}

// loadMCPConfig loads MCP server configurations based on deployment mode.
// In personal mode, reads from the local mcp_config.json file.
// In platform mode, reads from the context's platform+org+team MCP server stores
// and builds a config.MCPConfig with the merged (team overrides org overrides
// platform) view. Platform-tier servers are inherited by every org/team — this
// is the documented inheritance model for standard servers like Tavily that are
// installed at scope=platform.
func loadMCPConfig(ctx context.Context, platformMode bool, appCfg *config.AppConfig) (*config.MCPConfig, error) {
	if !platformMode {
		// Load the raw mcp_config.json then merge standard servers using the
		// caller's AppConfig. This ensures General.WebSearchTool from config.yaml
		// is respected, so the selected web search provider (Tavily, Brave,
		// Firecrawl) is injected into the MCP config for code/personal mode.
		cfg, err := config.LoadMCPConfigRaw()
		if err != nil {
			return nil, err
		}
		config.MergeStandardServersWithConfig(cfg, appCfg)
		return cfg, nil
	}

	// Platform mode: build MCPConfig from context stores.
	// First try the dedicated MCPServerStores context key (set by InjectMCPServerStores).
	mcpStores := store.MCPServerStoresFromContext(ctx)

	// If not set, extract from the Services in context (set by TenantMiddleware).
	if mcpStores == nil {
		svc := store.FromContext(ctx)
		if svc != nil && (svc.PlatformMCPServers != nil || svc.MCPServers != nil || svc.TeamMCPServers != nil) {
			mcpStores = &store.MCPServerStores{
				Platform: svc.PlatformMCPServers,
				Org:      svc.MCPServers,
				Team:     svc.TeamMCPServers,
			}
		}
	}

	if mcpStores == nil {
		// No DB stores available — still expose config-file (mcp_config.json)
		// servers plus standard servers so file-declared servers remain usable.
		cfg := &config.MCPConfig{MCPServers: config.FileMCPServers()}
		config.MergeStandardServersWithConfig(cfg, api.EffectiveAppConfigFromContext(ctx, true))
		return cfg, nil
	}

	merged := make(map[string]config.MCPServerConfig)

	// 0. Config-file base (mcp_config.json). Servers declared in the local config
	//    file are the cascade root in platform mode, mirroring how file-based
	//    providers are the base for provider resolution. DB tiers below override
	//    these by name. This keeps parity with loadMCPConfigForRequest in pkg/api.
	for name, s := range config.FileMCPServers() {
		merged[name] = s
	}

	// 1. Load platform-level servers as base (cascade root).
	if mcpStores.Platform != nil {
		platformServers, err := mcpStores.Platform.List(ctx)
		if err != nil {
			slog.Warn("failed to load platform MCP servers", "error", err)
		} else {
			for _, s := range platformServers {
				merged[s.Name] = storeMCPServerToConfig(&s)
			}
		}
	}

	// 2. Org servers override platform by name.
	if mcpStores.Org != nil {
		orgServers, err := mcpStores.Org.List(ctx)
		if err != nil {
			slog.Warn("failed to load org MCP servers", "error", err)
		} else {
			for _, s := range orgServers {
				merged[s.Name] = storeMCPServerToConfig(&s)
			}
		}
	}

	// 3. Team servers override org+platform by name.
	if mcpStores.Team != nil {
		teamServers, err := mcpStores.Team.List(ctx)
		if err != nil {
			slog.Warn("failed to load team MCP servers", "error", err)
		} else {
			for _, s := range teamServers {
				merged[s.Name] = storeMCPServerToConfig(&s)
			}
		}
	}

	cfg := &config.MCPConfig{MCPServers: merged}

	// 4. Merge standard servers (Tavily, Brave, etc.) that are configured via
	// config.yaml / credential store. These are never stored in the DB but
	// should be available in platform mode just as they are in personal mode.
	// Pass the effective app config so team-level WebSearchTool is honored.
	config.MergeStandardServersWithConfig(cfg, api.EffectiveAppConfigFromContext(ctx, true))

	// 5. The requesting user's enabled Agent Plugins (never override names).
	pluginsvc.MergeMCP(cfg, launchPluginContributions(ctx, appCfg))

	return cfg, nil
}

// launchPluginContributions returns the plugin contributions on ctx, or builds
// them from the Services on ctx. Failures are logged and yield nil.
func launchPluginContributions(ctx context.Context, appCfg *config.AppConfig) *pluginsvc.Contributions {
	if c := pluginsvc.ContributionsFromContext(ctx); c != nil {
		return c
	}
	svc := store.FromContext(ctx)
	if svc == nil || svc.PluginEnablements == nil {
		return nil
	}
	sandboxEnabled := false
	if appCfg != nil {
		sandboxEnabled = sandbox.IsSandboxEnabled(&appCfg.Sandbox)
	}
	c, err := pluginsvc.BuildContributions(ctx, svc, pluginsvc.RuntimeOptions{SandboxEnabled: sandboxEnabled})
	if err != nil {
		slog.Warn("plugins: building contributions failed", "error", err)
	}
	if c.Empty() {
		return nil
	}
	return c
}

// namedToolset is the minimal surface selectedWeb* needs from lazy MCP toolsets.
type namedToolset interface {
	Name() string
}

func shouldRegisterFactoryPerplexity(cfg *ChatFactoryConfig) bool {
	return cfg != nil && cfg.CodeMode && cfg.AppConfig != nil &&
		isSelectedWebSearchServer(cfg.AppConfig, "perplexity") &&
		cfg.AppConfig.PerplexityWebSearch.Provider != "" &&
		cfg.AppConfig.PerplexityWebSearch.Model != ""
}

func isSelectedWebSearchServer(appCfg *config.AppConfig, serverID string) bool {
	if appCfg == nil || appCfg.General.WebSearchTool == "" {
		return false
	}
	parts := strings.SplitN(appCfg.General.WebSearchTool, ":", 2)
	return len(parts) >= 1 && parts[0] == serverID
}

// selectedWebSearchToolName returns the General-selected web search tool name
// when that provider is actually available (installed credentials / Perplexity config / lazy toolset).
func selectedWebSearchToolName(appCfg *config.AppConfig, lazyToolsets []namedToolset) string {
	ok, serverName, toolName := api.IsWebSearchConfiguredWith(appCfg)
	if !ok || toolName == "" {
		return ""
	}
	toolName = strings.ReplaceAll(toolName, "-", "_")

	lazyByName := map[string]bool{}
	for _, lt := range lazyToolsets {
		lazyByName[lt.Name()] = true
	}

	if serverName == "perplexity" {
		if appCfg != nil && appCfg.PerplexityWebSearch.Provider != "" && appCfg.PerplexityWebSearch.Model != "" {
			return toolName
		}
		return ""
	}
	if config.IsStandardServerInstalled(serverName) || lazyByName[serverName] {
		return toolName
	}
	return ""
}

// selectedWebExtractToolName returns the General-selected web extract tool name when available.
func selectedWebExtractToolName(appCfg *config.AppConfig, lazyToolsets []namedToolset) string {
	ok, serverName, toolName := api.IsWebExtractConfiguredWith(appCfg)
	if !ok || toolName == "" {
		return ""
	}
	toolName = strings.ReplaceAll(toolName, "-", "_")

	lazyByName := map[string]bool{}
	for _, lt := range lazyToolsets {
		lazyByName[lt.Name()] = true
	}
	if config.IsStandardServerInstalled(serverName) || lazyByName[serverName] {
		return toolName
	}
	return ""
}

// storeMCPServerToConfig converts a store.MCPServer to config.MCPServerConfig.
func storeMCPServerToConfig(s *store.MCPServer) config.MCPServerConfig {
	return config.MCPServerConfig{
		Command:   s.Command,
		Args:      s.Args,
		Env:       s.Env,
		Transport: s.Transport,
		URL:       s.URL,
		Enabled:   s.Enabled,
	}
}

// discoverAndCacheHostMCPTools starts an MCP server on the host, lists its
// tools, and persists them to the file-based tools cache. It is used in
// standalone (personal / Astonish Code) mode so config-file MCP servers are
// usable immediately, without a running daemon and without a manual refresh.
//
// Returns the discovered tools (also written to the cache), or nil on failure.
// Failures are logged, not fatal — a broken MCP server must not block chat.
func discoverAndCacheHostMCPTools(ctx context.Context, serverName string, serverCfg config.MCPServerConfig, resolver *credentials.Store, debug bool) []cache.ToolEntry {
	mgr := mcp.NewManagerFromConfig(&config.MCPConfig{
		MCPServers: map[string]config.MCPServerConfig{serverName: serverCfg},
	})
	if resolver != nil {
		mgr.SetCredentialResolver(resolver)
	}
	defer mgr.Cleanup()

	named, err := mgr.InitializeSingleToolset(ctx, serverName)
	if err != nil || named == nil {
		slog.Warn("standalone MCP discovery failed to start server", "server", serverName, "error", err)
		return nil
	}

	minCtx := &minimalReadonlyContext{Context: ctx}
	liveTools, err := named.Toolset.Tools(minCtx)
	if err != nil {
		slog.Warn("standalone MCP discovery failed to list tools", "server", serverName, "error", err)
		return nil
	}

	entries := make([]cache.ToolEntry, 0, len(liveTools))
	for _, t := range liveTools {
		var schema json.RawMessage
		type toolWithDeclaration interface {
			Declaration() *genai.FunctionDeclaration
		}
		if declTool, ok := t.(toolWithDeclaration); ok {
			if decl := declTool.Declaration(); decl != nil {
				// Try ParametersJsonSchema first (used by ADK MCP tools),
				// fall back to the older typed Parameters field.
				if decl.ParametersJsonSchema != nil {
					if b, mErr := json.Marshal(decl.ParametersJsonSchema); mErr == nil {
						schema = b
					}
				} else if decl.Parameters != nil {
					if b, mErr := json.Marshal(decl.Parameters); mErr == nil {
						schema = b
					}
				}
			}
		}
		entries = append(entries, cache.ToolEntry{
			Name:        t.Name(),
			Description: t.Description(),
			Source:      serverName,
			InputSchema: schema,
		})
	}
	if len(entries) == 0 {
		return nil
	}

	checksum := cache.ComputeServerChecksum(serverCfg.Command, serverCfg.Args, serverCfg.Env)
	cache.AddServerTools(serverName, entries, checksum)
	if err := cache.SaveCache(); err != nil {
		slog.Warn("standalone MCP discovery: failed to save tools cache", "server", serverName, "error", err)
	}
	if debug {
		slog.Debug("standalone MCP discovery cached tools", "component", "chat-factory", "server", serverName, "tools", len(entries))
	} else {
		slog.Info("discovered MCP server tools", "server", serverName, "tools", len(entries))
	}
	return entries
}

// getPlatformCachedTools extracts cached tool declarations from the MCP server
// stores in the context. Walks team → org → platform in that order, returning
// the first tier that has cached_tools for the given server name (matches the
// override semantics of loadMCPConfig: team beats org beats platform).
func getPlatformCachedTools(ctx context.Context, serverName string) []cache.ToolEntry {
	if pluginsvc.IsPluginServerName(serverName) {
		// Plugin servers are never stored in the MCP tables; their discovered
		// tools live on the plugin catalog entry.
		if pluginsvc.ContributionsFromContext(ctx) == nil {
			if c := launchPluginContributions(ctx, nil); c != nil {
				ctx = pluginsvc.WithContributions(ctx, c)
			}
		}
		return chatruntime.PluginCachedTools(ctx, serverName)
	}
	mcpStores := store.MCPServerStoresFromContext(ctx)

	// If not set via dedicated key, try Services from context
	if mcpStores == nil {
		svc := store.FromContext(ctx)
		if svc != nil && (svc.PlatformMCPServers != nil || svc.MCPServers != nil || svc.TeamMCPServers != nil) {
			mcpStores = &store.MCPServerStores{
				Platform: svc.PlatformMCPServers,
				Org:      svc.MCPServers,
				Team:     svc.TeamMCPServers,
			}
		}
	}

	if mcpStores == nil {
		return nil
	}

	// Try team first (highest precedence).
	if mcpStores.Team != nil {
		srv, err := mcpStores.Team.Get(ctx, serverName)
		if err == nil && srv != nil && len(srv.CachedTools) > 0 {
			return parseCachedToolsJSON(srv.CachedTools)
		}
	}

	// Fall back to org.
	if mcpStores.Org != nil {
		srv, err := mcpStores.Org.Get(ctx, serverName)
		if err == nil && srv != nil && len(srv.CachedTools) > 0 {
			return parseCachedToolsJSON(srv.CachedTools)
		}
	}

	// Fall back to platform (cascade root for standard servers like Tavily).
	if mcpStores.Platform != nil {
		srv, err := mcpStores.Platform.Get(ctx, serverName)
		if err == nil && srv != nil && len(srv.CachedTools) > 0 {
			return parseCachedToolsJSON(srv.CachedTools)
		}
	}

	return nil
}

// parseCachedToolsJSON parses the cached_tools JSONB column into cache.ToolEntry slice.
func parseCachedToolsJSON(data []byte) []cache.ToolEntry {
	// The cached_tools column stores an array of tool declarations
	// compatible with the MCPDiscoveredTool struct from the API:
	// [{"name": "...", "description": "...", "inputSchema": {...}}, ...]
	type discoveredTool struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		InputSchema json.RawMessage `json:"inputSchema,omitempty"`
	}

	var tools []discoveredTool
	if err := json.Unmarshal(data, &tools); err != nil {
		slog.Warn("failed to parse cached MCP tools", "error", err)
		return nil
	}

	entries := make([]cache.ToolEntry, 0, len(tools))
	for _, t := range tools {
		entries = append(entries, cache.ToolEntry{
			Name:        t.Name,
			Description: t.Description,
			InputSchema: t.InputSchema,
		})
	}
	return entries
}

// forwardPlanDelegateProgress keeps delegate lifecycle mutations on the same
// durable runtime as direct tools. Original worker events are always forwarded.
func forwardPlanDelegateProgress(chatAgent *agent.ChatAgent, evt agent.SubTaskProgressEvent) {
	// task_joined is manager bookkeeping, not a public presentation event.
	if evt.Type != string(agent.TaskJoined) {
		defer chatAgent.EmitSubTaskProgress(evt.SessionID, evt)
	}
	plan := chatAgent.GetActivePlan()
	runtime, bound := chatAgent.SessionPlanRuntime(evt.SessionID)
	if bound {
		if runtime == nil {
			return
		}
		plan = runtime.PlanState()
	}
	if plan == nil {
		return
	}
	if bound && runtime.CodeExecutionEnabled() {
		return // Code uses ID-owned admission/join, never legacy callbacks.
	}
	joined := evt.Type == string(agent.TaskJoined)
	failed := evt.Type == "task_failed"
	if evt.Type != "task_start" && evt.Type != "task_complete" && !failed && !joined {
		return
	}
	identified := evt.BatchID != "" && evt.TaskID != ""
	if identified && (failed || evt.Type == "task_complete") {
		return // Attempt events can be followed by a retry; wait for manager join.
	}
	if joined && !identified {
		return
	}
	taskKey := evt.TaskName
	if identified {
		// Distinguish concurrent batches and same-named siblings. Attempts share
		// one registration until the manager has joined their complete chain.
		taskKey = "delegate:" + evt.BatchID + ":" + evt.TaskID
	}
	step := plan.ResolveStepName(evt.PlanStep, evt.TaskName)
	if step == "" {
		return
	}
	emitError := func(code, message string) {
		chatAgent.EmitSubTaskProgress(evt.SessionID, agent.SubTaskProgressEvent{Type: "plan_step_update", SessionID: evt.SessionID, StepName: step, Error: message, Reason: code})
	}
	if bound {
		var err error
		if evt.Type == "task_start" {
			_, err = runtime.RegisterDelegate(step, taskKey)
		} else {
			var ready string
			ready, err = runtime.FinishDelegate(step, taskKey)
			if err == nil && ready != "" && !failed && !joined {
				result := runtime.UpdateStep(ready, "complete")
				if result.Code != agent.PlanStepOK {
					emitError(result.Code, result.Message)
				}
			}
		}
		if err != nil {
			emitError(agent.PlanRuntimeErrorCode(err), err.Error())
		}
		return // Runtime publishes its snapshot only after persistence succeeds.
	}
	if evt.Type == "task_start" {
		if started := plan.StartStep(step, taskKey); started != "" {
			chatAgent.EmitSubTaskProgress(evt.SessionID, agent.SubTaskProgressEvent{Type: "plan_step_update", SessionID: evt.SessionID, StepName: started, StepStatus: "running"})
		}
	} else if ready := plan.CompleteTask(step, taskKey); ready != "" && !failed && !joined {
		result := chatAgent.ApplyPlanStepUpdate(ready, "complete")
		status := result.Applied
		if status == "" {
			status = "running"
		}
		chatAgent.EmitSubTaskProgress(evt.SessionID, agent.SubTaskProgressEvent{Type: "plan_step_update", SessionID: evt.SessionID, StepName: ready, StepStatus: status, Error: result.Message})
	}
}
