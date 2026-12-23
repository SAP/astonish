package launcher

import (
	"errors"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/cache"
	"github.com/SAP/astonish/pkg/chatruntime"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/sandbox/mock"
	"google.golang.org/adk/session"
	"google.golang.org/adk/tool"
)

// codeCloudRuntimeFixture builds one Studio factory attempt for appName over a
// mock sandbox backend whose session already exists.
func codeCloudRuntimeFixture(t *testing.T, appName string, autoApprove bool) (*api.StudioChatRuntime, *mock.MockBackend, string) {
	t.Helper()
	return codeCloudRuntimeFixtureWithSecrets(t, appName, autoApprove, nil)
}

func codeCloudRuntimeFixtureWithSecrets(t *testing.T, appName string, autoApprove bool, secrets map[string]string) (*api.StudioChatRuntime, *mock.MockBackend, string) {
	t.Helper()
	f := newBotFactoryFixture(t)
	cfg := &config.AppConfig{}
	inputs, err := chatruntime.Build(t.Context(), chatruntime.BuildOptions{Principal: f.req.Principal, Services: f.services, ResourceScope: chatruntime.ResourceScopePersonal, AppConfig: cfg})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inputs.Close() })
	sessionID := "cloud-" + strings.ReplaceAll(t.Name(), "/", "-")
	backend := mock.New()
	if _, err := backend.CreateSession(t.Context(), sandbox.SessionSpec{SessionID: sessionID, TemplateID: "base"}); err != nil {
		t.Fatal(err)
	}
	backend.ExecResultFn = func(string, sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		return &sandbox.ExecResult{ExitCode: 0}, nil // index already present
	}
	// Backend stays nil on the borrowed resources (no scoped browser/email
	// transport in this fixture); the pool exposes the mock backend.
	pool := productionCapabilityPool{backend: backend, client: &catalogueClient{}}
	factory := newStudioChatRuntimeFactory(ChatFactoryConfig{AppConfig: cfg}, ChatCatalogResources{Pool: pool}, nil)
	ctx, err := execution.WithPrincipal(t.Context(), f.req.Principal)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := factory(ctx, api.StudioChatRuntimeRequest{
		Inputs: inputs, AppConfig: cfg, LLM: provider.NewPlaceholderLLM(), SessionService: session.InMemoryService(),
		SessionID: sessionID, UserID: f.req.Principal.Subject, AppName: appName, AutoApprove: autoApprove,
		Secrets: secrets,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runtime.Cleanup)
	return runtime, backend, sessionID
}

func TestCodeCloudRuntimeUsesCodeModeWithoutHostFolderGate(t *testing.T) {
	for _, autoApprove := range []bool{false, true} {
		runtime, backend, sessionID := codeCloudRuntimeFixture(t, api.CodeCloudAppName, autoApprove)
		chat := runtime.ChatAgent
		if chat.EnforceAuthorization {
			t.Fatalf("autoApprove=%v: sandboxed code installed the host folder gate", autoApprove)
		}
		p := chat.SystemPrompt
		if p == nil || !p.CodeMode {
			t.Fatal("Code Cloud runtime did not use the code-mode system prompt")
		}
		if !p.SandboxEnabled || p.WorkspaceDir != "/root/workspace" || p.SandboxWorkspaceDir != "/root/workspace" {
			t.Fatalf("workspace not in container: enabled=%v dir=%q sandboxDir=%q", p.SandboxEnabled, p.WorkspaceDir, p.SandboxWorkspaceDir)
		}
		if len(runtime.Notices) != 0 {
			t.Fatalf("unexpected notices: %v", runtime.Notices)
		}
		found := false
		for _, call := range backend.ExecCalls() {
			if call.SessionID == sessionID && strings.Contains(strings.Join(call.Spec.Command, " "), "test -f '/root/workspace/.codegraph/codegraph.db'") {
				found = true
			}
			if call.Spec.WorkDir != "" {
				t.Fatalf("codegraph exec set WorkDir %q", call.Spec.WorkDir)
			}
		}
		if !found {
			t.Fatalf("codegraph index not checked inside the container: %+v", backend.ExecCalls())
		}
	}
}

func TestCodeCloudRuntimeSurfacesCodegraphNotice(t *testing.T) {
	runtime, _, _ := codeCloudRuntimeFixtureFailingInit(t)
	if len(runtime.Notices) != 1 || !strings.Contains(runtime.Notices[0], "gplan_gaps") {
		t.Fatalf("notices = %v, want codegraph init notice", runtime.Notices)
	}
}

func codeCloudRuntimeFixtureFailingInit(t *testing.T) (*api.StudioChatRuntime, *mock.MockBackend, string) {
	t.Helper()
	f := newBotFactoryFixture(t)
	cfg := &config.AppConfig{}
	inputs, err := chatruntime.Build(t.Context(), chatruntime.BuildOptions{Principal: f.req.Principal, Services: f.services, ResourceScope: chatruntime.ResourceScopePersonal, AppConfig: cfg})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inputs.Close() })
	backend := mock.New()
	if _, err := backend.CreateSession(t.Context(), sandbox.SessionSpec{SessionID: "cloud-fail", TemplateID: "base"}); err != nil {
		t.Fatal(err)
	}
	backend.ExecResultFn = func(string, sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		return &sandbox.ExecResult{ExitCode: 1, Stderr: []byte("boom")}, nil
	}
	factory := newStudioChatRuntimeFactory(ChatFactoryConfig{AppConfig: cfg}, ChatCatalogResources{Pool: productionCapabilityPool{backend: backend, client: &catalogueClient{}}}, nil)
	ctx, _ := execution.WithPrincipal(t.Context(), f.req.Principal)
	runtime, err := factory(ctx, api.StudioChatRuntimeRequest{Inputs: inputs, AppConfig: cfg, LLM: provider.NewPlaceholderLLM(), SessionService: session.InMemoryService(), SessionID: "cloud-fail", UserID: f.req.Principal.Subject, AppName: api.CodeCloudAppName})
	if err != nil {
		t.Fatalf("codegraph failure must be non-fatal: %v", err)
	}
	t.Cleanup(runtime.Cleanup)
	return runtime, backend, "cloud-fail"
}

func TestStudioRuntimeKeepsChatModeForOtherApps(t *testing.T) {
	for _, app := range []string{"", "astonish", "astonish_code"} {
		runtime, backend, _ := codeCloudRuntimeFixture(t, app, false)
		p := runtime.ChatAgent.SystemPrompt
		if p == nil || p.CodeMode {
			t.Fatalf("app %q: ordinary Studio chat switched to code mode", app)
		}
		if p.WorkspaceDir != "/root" {
			t.Fatalf("app %q: workspace = %q, want /root", app, p.WorkspaceDir)
		}
		if len(backend.ExecCalls()) != 0 || len(runtime.Notices) != 0 {
			t.Fatalf("app %q: ran Code Cloud preparation: %+v %v", app, backend.ExecCalls(), runtime.Notices)
		}
	}
}

func TestCodeCloudRuntimeRoutesMCPToSandboxPool(t *testing.T) {
	lazy := agent.NewLazyMCPToolset("codegraph", []cache.ToolEntry{{Name: "codegraph_explore", Source: "codegraph"}}, config.MCPServerConfig{Command: "npx", Args: []string{"@colbymchenry/codegraph", "serve", "--mcp"}}, false)
	remote := agent.NewLazyMCPToolset("remote", []cache.ToolEntry{{Name: "r", Source: "remote"}}, config.MCPServerConfig{Transport: "sse", URL: "https://example.invalid"}, false)
	groups := map[string]*agent.ToolGroup{
		"mcp:codegraph": {Name: "mcp:codegraph", Toolsets: []tool.Toolset{agent.NewSanitizedToolset(lazy, false)}},
		"mcp:remote":    {Name: "mcp:remote", Toolsets: []tool.Toolset{remote}},
		"empty":         nil,
	}
	pool := productionCapabilityPool{backend: mock.New(), client: &catalogueClient{}}
	if n := routeMCPToolsetsToPool(groups, pool); n != 2 {
		t.Fatalf("routed %d toolsets, want 2", n)
	}
	if lazy.SandboxPool() != sandbox.ToolNodePool(pool) {
		t.Fatal("wrapped stdio MCP server (codegraph) not routed to the session sandbox pool")
	}
	if remote.SandboxPool() != sandbox.ToolNodePool(pool) {
		t.Fatal("unwrapped MCP toolset not routed")
	}
}

// Credentialed MCP servers must not receive resolved secrets inside the
// Code Cloud container; servers without credentials start normally.
func TestCodeCloudRuntimeWithholdsMCPCredentials(t *testing.T) {
	secret := agent.NewLazyMCPToolset("mail", []cache.ToolEntry{{Name: "send", Source: "mail"}}, config.MCPServerConfig{Command: "mail-mcp", Env: map[string]string{"TOKEN": "{{CREDENTIAL:mail:token}}"}}, false)
	plain := agent.NewLazyMCPToolset("codegraph", []cache.ToolEntry{{Name: "codegraph_explore", Source: "codegraph"}}, config.MCPServerConfig{Command: "npx"}, false)
	groups := map[string]*agent.ToolGroup{
		"mcp:mail":      {Name: "mcp:mail", Toolsets: []tool.Toolset{secret}},
		"mcp:codegraph": {Name: "mcp:codegraph", Toolsets: []tool.Toolset{plain}},
	}
	routeMCPToolsetsToPool(groups, productionCapabilityPool{backend: mock.New(), client: &catalogueClient{}})
	if !secret.NeedsCredentials() || plain.NeedsCredentials() {
		t.Fatal("credential detection wrong")
	}
	if !secret.WithholdsCredentials() || !plain.WithholdsCredentials() {
		t.Fatal("Code Cloud routing must withhold MCP credentials")
	}
}

func TestCodeCloudRuntimeRedactsProjectSecrets(t *testing.T) {
	secrets := map[string]string{"smoke-key/value": "sk-live-1234567890abcdef", "smoke-file/content": "{\n  \"client_secret\": \"cs-0987654321zyxw\"\n}"}
	runtime, _, _ := codeCloudRuntimeFixtureWithSecrets(t, api.CodeCloudAppName, false, secrets)
	red := runtime.ChatAgent.Redactor
	if red == nil {
		t.Fatal("no redactor")
	}
	out := red.Redact("key=sk-live-1234567890abcdef line=\"client_secret\": \"cs-0987654321zyxw\"")
	if strings.Contains(out, "sk-live-1234567890abcdef") || strings.Contains(out, "cs-0987654321zyxw") {
		t.Fatalf("secret not redacted: %s", out)
	}
}

// ownedClient is a pool client that belongs to another (owner) session, as
// a Factory role session's alias of the main session's client does.
type ownedClient struct {
	catalogueClient
	owner string
}

func (c *ownedClient) SandboxSessionID() string { return c.owner }

// TestCodeCloudRuntimeRoleTurnChecksOwnerContainer: a role turn's session id
// has no container of its own; the codegraph check must address the owner's
// container, and so finds the index instead of reporting "init failed".
func TestCodeCloudRuntimeRoleTurnChecksOwnerContainer(t *testing.T) {
	f := newBotFactoryFixture(t)
	cfg := &config.AppConfig{}
	inputs, err := chatruntime.Build(t.Context(), chatruntime.BuildOptions{Principal: f.req.Principal, Services: f.services, ResourceScope: chatruntime.ResourceScopePersonal, AppConfig: cfg})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inputs.Close() })
	backend := mock.New()
	if _, err := backend.CreateSession(t.Context(), sandbox.SessionSpec{SessionID: "main-session", TemplateID: "base"}); err != nil {
		t.Fatal(err)
	}
	backend.ExecResultFn = func(id string, _ sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		if id != "main-session" {
			return nil, errors.New(`sandbox: session "` + id + `" is not registered`)
		}
		return &sandbox.ExecResult{ExitCode: 0}, nil // index present in the owner's container
	}
	pool := productionCapabilityPool{backend: backend, client: &ownedClient{owner: "main-session"}}
	factory := newStudioChatRuntimeFactory(ChatFactoryConfig{AppConfig: cfg}, ChatCatalogResources{Pool: pool}, nil)
	ctx, _ := execution.WithPrincipal(t.Context(), f.req.Principal)
	runtime, err := factory(ctx, api.StudioChatRuntimeRequest{Inputs: inputs, AppConfig: cfg, LLM: provider.NewPlaceholderLLM(), SessionService: session.InMemoryService(), SessionID: "role-session", UserID: f.req.Principal.Subject, AppName: api.CodeCloudAppName})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runtime.Cleanup)
	if len(runtime.Notices) != 0 {
		t.Fatalf("role turn got notices %v, want none (index exists in the owner's container)", runtime.Notices)
	}
	for _, call := range backend.ExecCalls() {
		if call.SessionID != "main-session" {
			t.Fatalf("codegraph exec addressed %q, want the owner main-session", call.SessionID)
		}
	}
}
