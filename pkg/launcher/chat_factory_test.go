package launcher

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/browser"
	"github.com/SAP/astonish/pkg/cache"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/sandbox"
	astonishtools "github.com/SAP/astonish/pkg/tools"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
	"google.golang.org/genai"
)

func TestLogChatFactoryInitialization(t *testing.T) {
	tests := []struct {
		name     string
		result   *ChatFactoryResult
		err      error
		contains []string
		excludes []string
	}{
		{
			name:   "success",
			result: &ChatFactoryResult{ProviderName: "vertex", ModelName: "gemini"},
			contains: []string{
				"msg=\"chat agent initialized\"", "component=chat-factory", "elapsed=", "platform=true", "code_mode=false", "daemon=true", "provider=vertex", "model=gemini",
			},
		},
		{
			name: "failure",
			err:  errors.New("provider unavailable"),
			contains: []string{
				"msg=\"chat agent initialization failed\"", "component=chat-factory", "elapsed=", "error=\"provider unavailable\"",
			},
			excludes: []string{"provider=", "model="},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
			defer slog.SetDefault(old)

			logChatFactoryInitialization(time.Now(), &ChatFactoryConfig{PlatformMode: true, IsDaemon: true}, tt.result, tt.err)
			got := buf.String()
			for _, want := range tt.contains {
				if !strings.Contains(got, want) {
					t.Errorf("log %q does not contain %q", got, want)
				}
			}
			for _, unwanted := range tt.excludes {
				if strings.Contains(got, unwanted) {
					t.Errorf("log %q unexpectedly contains %q", got, unwanted)
				}
			}
		})
	}
}

func TestShouldRegisterFactoryPerplexity(t *testing.T) {
	appCfg := &config.AppConfig{}
	appCfg.General.WebSearchTool = "perplexity:perplexity_web_search"
	appCfg.PerplexityWebSearch.Provider = "provider"
	appCfg.PerplexityWebSearch.Model = "sonar"

	if shouldRegisterFactoryPerplexity(&ChatFactoryConfig{AppConfig: appCfg, PlatformMode: true}) {
		t.Fatal("platform shared agent must use request-scoped Perplexity only")
	}
	if shouldRegisterFactoryPerplexity(&ChatFactoryConfig{AppConfig: appCfg}) {
		t.Fatal("Studio personal-mode shared agent must use request-scoped Perplexity only")
	}
	if !shouldRegisterFactoryPerplexity(&ChatFactoryConfig{AppConfig: appCfg, CodeMode: true}) {
		t.Fatal("local Code mode should register its factory-scoped Perplexity tool")
	}
}

func TestSubAgentCredentialStoreWiring(t *testing.T) {
	t.Run("nil store remains a nil interface", func(t *testing.T) {
		var store *credentials.Store
		resolver := optionalCredentialResolver(store)
		if resolver != nil {
			t.Fatalf("optionalCredentialResolver(nil) = %#v, want nil interface", resolver)
		}
	})

	t.Run("available store is wired as resolver", func(t *testing.T) {
		store, err := credentials.Open(t.TempDir())
		if err != nil {
			t.Fatalf("open credential store: %v", err)
		}

		resolver := optionalCredentialResolver(store)
		if resolver == nil {
			t.Fatal("optionalCredentialResolver(store) returned nil")
		}
		if got := resolver.Get("missing"); got != nil {
			t.Fatalf("resolver.Get(missing) = %#v, want nil", got)
		}
		if resolver != store {
			t.Fatal("resolver does not preserve the opened credential store")
		}
	})
}

func TestMainThreadToolAllowlistByMode(t *testing.T) {
	platformAllow := mainThreadToolAllowlist(false)
	if len(platformAllow) != 7 || !platformAllow["delegate_tasks"] || !platformAllow["view_image"] || !platformAllow["skill_lookup"] {
		t.Fatalf("platform/chat main-thread allowlist = %#v, want delegate_tasks, four basic file tools, view_image and skill_lookup", platformAllow)
	}

	allow := mainThreadToolAllowlist(true)
	for _, name := range []string{"read_file", "write_file", "shell_command", "announce_plan", "announce_completion", "codegraph_explore", "delegate_tasks", "view_image"} {
		if !allow[name] {
			t.Errorf("code-mode main-thread allowlist is missing %q", name)
		}
	}
	for _, name := range []string{"search_tools", "describe_tools", "execute_tool"} {
		if allow[name] {
			t.Errorf("code-mode main-thread allowlist unexpectedly exposes bridge tool %q", name)
		}
	}
}

func TestBasicFileToolSchemasDirectByMode(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	coreTools, err := astonishtools.GetInternalTools()
	if err != nil {
		t.Fatal(err)
	}
	fileNames := []string{"read_file", "write_file", "edit_file", "load_file"}
	for _, tc := range []struct {
		name     string
		codeMode bool
	}{
		{name: "Studio"},
		{name: "Code", codeMode: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			allow := mainThreadToolAllowlist(tc.codeMode)
			var preferred []tool.Tool
			for _, candidate := range coreTools {
				if allow[candidate.Name()] {
					preferred = append(preferred, candidate)
				}
			}
			providerTools, err := providerToolsForMode(tc.codeMode, agent.NewLexicalToolIndex(), preferred, []*agent.ToolGroup{{Name: "core", Tools: coreTools}})
			if err != nil {
				t.Fatal(err)
			}
			visible := make(map[string]tool.Tool)
			for _, candidate := range providerTools {
				if visible[candidate.Name()] != nil {
					t.Errorf("duplicate provider declaration for %q", candidate.Name())
				}
				visible[candidate.Name()] = candidate
			}
			for _, name := range fileNames {
				if !allow[name] {
					t.Errorf("main-thread allowlist is missing %q", name)
				}
				declared, ok := visible[name].(interface {
					Declaration() *genai.FunctionDeclaration
				})
				if !ok || declared.Declaration() == nil || declared.Declaration().ParametersJsonSchema == nil {
					t.Errorf("%q is missing its direct provider-visible schema", name)
				}
			}
			if !tc.codeMode {
				for _, name := range []string{"shell_command", "grep_search", "find_files", "web_fetch", "http_request"} {
					if allow[name] || visible[name] != nil {
						t.Errorf("Studio must keep unrelated tool %q deferred", name)
					}
				}
				for _, name := range []string{"search_tools", "describe_tools", "execute_tool"} {
					if visible[name] == nil {
						t.Errorf("Studio is missing deferred-tool bridge %q", name)
					}
				}
			}
		})
	}
}

func TestDirectCodeToolsExposeConcreteToolsWithoutBridge(t *testing.T) {
	newTool := func(name string) tool.Tool {
		t.Helper()
		got, err := functiontool.New(functiontool.Config{Name: name, Description: name}, func(_ tool.Context, _ map[string]any) (map[string]any, error) {
			return nil, nil
		})
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		return got
	}

	readFile := newTool("read_file")
	writeFile := newTool("write_file")
	direct := directCodeTools([]tool.Tool{readFile}, []*agent.ToolGroup{
		{Name: "core", Tools: []tool.Tool{readFile, writeFile}},
	})
	if len(direct) != 2 {
		t.Fatalf("direct code tools count = %d, want 2", len(direct))
	}
	if direct[0].Name() != "read_file" || direct[1].Name() != "write_file" {
		t.Fatalf("direct code tools = [%s %s], want [read_file write_file]", direct[0].Name(), direct[1].Name())
	}
	for _, got := range direct {
		if got.Name() == "execute_tool" {
			t.Fatal("code mode must not expose execute_tool")
		}
	}
}

func TestProviderToolsForCodeModeOmitsBridge(t *testing.T) {
	readFile, err := functiontool.New(functiontool.Config{Name: "read_file", Description: "read"}, func(_ tool.Context, _ map[string]any) (map[string]any, error) {
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	providerTools, err := providerToolsForMode(true, agent.NewLexicalToolIndex(), nil, []*agent.ToolGroup{{Name: "core", Tools: []tool.Tool{readFile}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(providerTools) != 1 || providerTools[0].Name() != "read_file" {
		t.Fatalf("code provider tools = %#v, want only read_file", providerTools)
	}
}

func TestProviderToolsForChatModeIncludesDirectDelegateSchema(t *testing.T) {
	delegate, err := astonishtools.GetDelegateTasksTool()
	if err != nil {
		t.Fatal(err)
	}
	providerTools, err := providerToolsForMode(false, agent.NewLexicalToolIndex(), []tool.Tool{delegate}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if providerTools[0].Name() != "delegate_tasks" {
		t.Fatalf("first direct chat tool = %q, want delegate_tasks", providerTools[0].Name())
	}
	type declaredTool interface {
		Declaration() *genai.FunctionDeclaration
	}
	declared, ok := providerTools[0].(declaredTool)
	if !ok || declared.Declaration() == nil || declared.Declaration().ParametersJsonSchema == nil {
		t.Fatal("direct delegate_tasks tool is missing its provider-visible schema")
	}
}

// TestBotProviderToolsBindBuiltinGroupsDirectly: a Bot turn calls the
// built-in tools (web, browser, configured search, skills, files, shell)
// directly, like Code Cloud; MCP tools stay behind the discovery bridge.
func TestBotProviderToolsBindBuiltinGroupsDirectly(t *testing.T) {
	groups := []*agent.ToolGroup{
		{Name: "browser", Tools: []tool.Tool{teamTestTool(t, "browser_navigate")}},
		{Name: "configured_search", Tools: []tool.Tool{teamTestTool(t, "perplexity_web_search")}},
		{Name: "core", Tools: []tool.Tool{teamTestTool(t, "read_file"), teamTestTool(t, "shell_command")}},
		{Name: "mcp:jira", Tools: []tool.Tool{teamTestTool(t, "jira_search")}},
		{Name: "skill", Tools: []tool.Tool{teamTestTool(t, "skill_lookup")}},
		{Name: "web", Tools: []tool.Tool{teamTestTool(t, "web_fetch"), teamTestTool(t, "http_request")}},
	}
	got, err := botProviderTools(agent.NewLexicalToolIndex(), []tool.Tool{teamTestTool(t, "write_file")}, groups)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tl := range got {
		names[tl.Name()] = true
	}
	for _, want := range []string{"write_file", "read_file", "shell_command", "web_fetch", "http_request", "browser_navigate",
		"perplexity_web_search", "skill_lookup", "search_tools", "describe_tools", "execute_tool"} {
		if !names[want] {
			t.Fatalf("Bot provider tools lack %s: %v", want, names)
		}
	}
	if names["jira_search"] {
		t.Fatal("MCP tools must stay deferred behind search_tools for Bots")
	}
	if _, err := botProviderTools(nil, nil, groups); err == nil {
		t.Fatal("a nil tool index must be refused")
	}
}

func TestFixedProviderToolsContract(t *testing.T) {
	providerTools, err := providerToolsForMode(false, agent.NewLexicalToolIndex(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"search_tools", "describe_tools", "execute_tool"}
	if len(providerTools) != len(want) {
		t.Fatalf("provider-visible tools = %d, want %d", len(providerTools), len(want))
	}
	for i, name := range want {
		if got := providerTools[i].Name(); got != name {
			t.Fatalf("provider-visible tool %d = %q, want %q", i, got, name)
		}
	}
}

func TestDelegateSandboxAlias_BeforeBind(t *testing.T) {
	pool := sandbox.NewBackendPool(&delegateMCPTestBackend{}, sandbox.ResourceLimits{})
	mgr := browser.NewManager(browser.DefaultConfig())
	aliasBackendChildSession(pool, mgr, "parent", "child")
	parent, child := pool.GetOrCreate("parent"), pool.GetOrCreate("child")
	if child != parent || sandbox.CanonicalSessionID(child, "child") != "parent" {
		t.Fatal("unbound child must share the parent-owned client")
	}
}

func TestNestedBrowserUsesCanonicalOwner(t *testing.T) {
	pool := sandbox.NewBackendPool(&delegateMCPTestBackend{}, sandbox.ResourceLimits{})
	mgr := browser.NewManager(browser.DefaultConfig())
	aliasBackendChildSession(pool, mgr, "parent", "child")
	aliasBackendChildSession(pool, mgr, "child", "grandchild")
	mgr.EnsureSessionID("grandchild")
	if mgr.SessionID() != "parent" {
		t.Fatalf("browser owner = %q, want parent", mgr.SessionID())
	}
}

type delegateMCPTestContext struct {
	tool.Context
	ctx context.Context
}

func (c delegateMCPTestContext) Deadline() (time.Time, bool) { return c.ctx.Deadline() }
func (c delegateMCPTestContext) Done() <-chan struct{}       { return c.ctx.Done() }
func (c delegateMCPTestContext) Err() error                  { return c.ctx.Err() }
func (c delegateMCPTestContext) Value(key any) any           { return c.ctx.Value(key) }

func (delegateMCPTestContext) SessionID() string { return "delegate" }

type delegateMCPReadyClient struct {
	sandbox.ToolNodeClient
	calls int
}

func (c *delegateMCPReadyClient) EnsureReady(id string) error {
	c.calls++
	return errors.New("factory sandbox readiness probe")
}

type delegateMCPTestBackend struct{ sandbox.Backend }

func TestDelegateMCPGroupResolver_WiresSandboxPool(t *testing.T) {
	client := &delegateMCPReadyClient{}
	pool := sandbox.NewSingleClientPool(client, &delegateMCPTestBackend{})
	registry := &mcpCleanupRegistry{}
	defer registry.Cleanup()
	group := newDelegateMCPGroup("factory-probe", []cache.ToolEntry{{Name: "probe"}}, config.MCPServerConfig{Command: "must-not-start-on-host"}, false, nil, pool, registry)
	if group == nil || group.Name != "mcp:factory-probe" {
		t.Fatal("missing group")
	}
	ts, err := group.Toolsets[0].Tools(nil)
	if err != nil || len(ts) != 1 {
		t.Fatalf("Tools = %v, %v", ts, err)
	}
	runner := ts[0].(interface {
		Run(tool.Context, any) (map[string]any, error)
	})
	ctx := delegateMCPTestContext{ctx: context.Background()}
	result, err := runner.Run(ctx, map[string]any{})
	if client.calls == 0 {
		t.Fatalf("dynamic group did not use sandbox pool: result=%v err=%v", result, err)
	}
}

func TestDelegateMCPGroupResolver_NoSandboxPreservation(t *testing.T) {
	registry := &mcpCleanupRegistry{}
	defer registry.Cleanup()
	group := newDelegateMCPGroup("host", []cache.ToolEntry{{Name: "probe"}}, config.MCPServerConfig{}, false, nil, nil, registry)
	if group == nil || len(group.Toolsets) != 1 {
		t.Fatal("host group not preserved")
	}
	// Listing declarations remains lazy: no backend, process or network required.
	ts, err := group.Toolsets[0].Tools(nil)
	if err != nil || len(ts) != 1 {
		t.Fatalf("Tools = %v, %v", ts, err)
	}
}

func TestDynamicMCPCleanupClosesAll(t *testing.T) {
	registry := &mcpCleanupRegistry{}
	const count = 100
	var closed [count]atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range closed {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			registry.add(func() { closed[i].Add(1) })
		}(i)
	}
	wg.Add(1)
	go func() { defer wg.Done(); <-start; registry.Cleanup() }()
	close(start)
	wg.Wait()
	registry.Cleanup()
	for i := range closed {
		if got := closed[i].Load(); got != 1 {
			t.Fatalf("cleanup %d ran %d times", i, got)
		}
	}
	if group := newDelegateMCPGroup("late", nil, config.MCPServerConfig{}, false, nil, nil, registry); group != nil {
		t.Fatal("resolver published a group after cleanup")
	}
}

func TestDynamicMCPCleanupResolverOverlap(t *testing.T) {
	registry := &mcpCleanupRegistry{}
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	registry.add(func() { close(entered); <-release })
	go func() { registry.Cleanup(); close(done) }()
	<-entered
	var late atomic.Int32
	if registry.add(func() { late.Add(1) }) {
		t.Fatal("late registration accepted")
	}
	if late.Load() != 1 {
		t.Fatal("late cleanup was lost while shutdown was in progress")
	}
	if group := newDelegateMCPGroup("overlap", nil, config.MCPServerConfig{}, false, nil, nil, registry); group != nil {
		t.Fatal("overlapping resolver published group")
	}
	close(release)
	<-done
}

func TestSkillLookupMode(t *testing.T) {
	tests := []struct {
		name         string
		platformMode bool
		codeMode     bool
		want         string
	}{
		{name: "local", want: "local"},
		{name: "code", codeMode: true, want: "code"},
		{name: "platform", platformMode: true, want: "platform"},
		{name: "platform takes precedence", platformMode: true, codeMode: true, want: "platform"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := string(skillLookupMode(tt.platformMode, tt.codeMode)); got != tt.want {
				t.Fatalf("skillLookupMode(%v, %v) = %q, want %q", tt.platformMode, tt.codeMode, got, tt.want)
			}
		})
	}
}
