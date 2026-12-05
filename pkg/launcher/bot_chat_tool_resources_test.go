package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/SAP/astonish/pkg/a2a"
	"github.com/SAP/astonish/pkg/a2aclient"
	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/chatruntime"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/tools"
)

// BenchmarkBotChatToolResourcesRepeat includes fresh scoped settings and caches.
func BenchmarkBotChatToolResourcesRepeat(b *testing.B) {
	svc := &store.Services{
		Settings:   botChatResourceSettings{},
		MCPServers: botChatResourceMCPStore{servers: []store.MCPServer{{Name: "adapter", CachedTools: json.RawMessage(`[{"name":"action","inputSchema":{"type":"object"}}]`)}}},
		A2AAgents:  botChatResourceA2AStore{agents: []store.A2AAgent{{Name: "remote", CachedCard: json.RawMessage(`{"skills":[{"id":"action","name":"Action"}]}`)}}},
	}
	cfg := &config.AppConfig{}
	if _, err := BotChatToolResources(context.Background(), svc, cfg); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		got, err := BotChatToolResources(context.Background(), svc, cfg)
		if err != nil || len(got) == 0 {
			b.Fatalf("catalog lookup: %v %v", got, err)
		}
	}
}

type botChatResourceMCPStore struct {
	store.MCPServerStore
	servers         []store.MCPServer
	listErr, getErr error
}

func (s botChatResourceMCPStore) List(context.Context) ([]store.MCPServer, error) {
	return s.servers, s.listErr
}
func (s botChatResourceMCPStore) Get(_ context.Context, name string) (*store.MCPServer, error) {
	if s.getErr != nil {
		return nil, s.getErr
	}
	for _, server := range s.servers {
		if server.Name == name {
			return &server, nil
		}
	}
	return nil, nil
}

type botChatResourceSettings struct {
	store.SettingsStore
	disabled []string
	err      error
}

func (s botChatResourceSettings) Get(context.Context) (*store.TeamSettings, error) {
	return &store.TeamSettings{DisabledTools: s.disabled}, s.err
}

type botChatResourceA2AStore struct {
	store.A2AAgentStore
	agents []store.A2AAgent
	err    error
}

func (s botChatResourceA2AStore) List(context.Context) ([]store.A2AAgent, error) {
	return s.agents, s.err
}

func TestBotChatToolResourcesSharedCatalogNoStartup(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	marker := filepath.Join(dir, "mcp-started")
	svc := &store.Services{Mode: store.ModePlatform, Credentials: struct{ store.CredentialStore }{},
		MCPServers: botChatResourceMCPStore{servers: []store.MCPServer{{Name: "arbitrary-adapter", Command: "sh", Args: []string{"-c", "touch " + marker}, Env: map[string]string{"TOKEN": "{{CREDENTIAL:never-resolve:token}}"}, CachedTools: json.RawMessage(`[{"name":"custom_action","description":"Configured action","inputSchema":{"type":"object"}}]`)}}}}
	got, err := BotChatToolResources(context.Background(), svc, &config.AppConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.IsSorted(got) {
		t.Fatal("resources must be sorted")
	}
	for i := 1; i < len(got); i++ {
		if got[i] == got[i-1] {
			t.Fatalf("duplicate %s", got[i])
		}
	}
	for _, name := range []string{"shell_command", "process_read", "process_write", "process_list", "process_kill", "skill_lookup", "delegate_tasks", "announce_plan", "mcp:arbitrary-adapter/custom_action"} {
		if !slices.Contains(got, name) {
			t.Errorf("missing shared Chat tool %s", name)
		}
	}
	browser, err := tools.GetBrowserTools(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range browser {
		if !slices.Contains(got, tool.Name()) {
			t.Errorf("missing browser declaration %s", tool.Name())
		}
	}
	email, err := tools.GetEmailToolsForClient(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range email {
		if !slices.Contains(got, tool.Name()) {
			t.Errorf("missing email declaration %s", tool.Name())
		}
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("MCP command was started: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("metadata construction wrote host files: %v", entries)
	}
}

func TestBotChatToolResourcesDisabledAndOptional(t *testing.T) {
	no := false
	cached := json.RawMessage(`[{"name":"shared_action"},{"name":"other_action"}]`)
	svc := &store.Services{Settings: botChatResourceSettings{disabled: []string{"shell_command", "browser/browser_click", "mcp:one/shared_action", "other_action"}},
		MCPServers:     botChatResourceMCPStore{servers: []store.MCPServer{{Name: "one", CachedTools: cached}, {Name: "disabled", CachedTools: cached}, {Name: "uncached"}}},
		TeamMCPServers: botChatResourceMCPStore{servers: []store.MCPServer{{Name: "disabled", Enabled: &no}}}}
	cfg := &config.AppConfig{}
	cfg.SubAgents.Enabled, cfg.Skills.Enabled = &no, &no
	got, err := BotChatToolResources(context.Background(), svc, cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"shell_command", "browser_click", "mcp:one/shared_action", "mcp:one/other_action", "delegate_tasks", "skill_lookup"} {
		if slices.Contains(got, name) {
			t.Errorf("disabled tool admitted: %s", name)
		}
	}
	for _, name := range got {
		if strings.HasPrefix(name, "mcp:disabled/") || strings.HasPrefix(name, "mcp:uncached/") {
			t.Errorf("unavailable server admitted: %s", name)
		}
	}
}

func TestBotChatToolResourcesCachedA2A(t *testing.T) {
	no := false
	svc := &store.Services{A2AAgents: botChatResourceA2AStore{agents: []store.A2AAgent{
		{Name: "remote-agent", URL: "http://127.0.0.1:1", CredentialName: "never-resolve", CachedCard: json.RawMessage(`{"skills":[{"id":"arbitrary-skill","name":"Action"}]}`)},
		{Name: "disabled", CachedCard: json.RawMessage(`{}`)}, {Name: "uncached"},
	}}, TeamA2AAgents: botChatResourceA2AStore{agents: []store.A2AAgent{{Name: "disabled", Enabled: &no}}}}
	got, err := BotChatToolResources(context.Background(), svc, &config.AppConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(got, "a2a/a2a_remote_agent_arbitrary_skill") {
		t.Fatal("missing generated A2A identity")
	}
	for _, name := range got {
		if strings.Contains(name, "a2a_disabled") || strings.Contains(name, "a2a_uncached") {
			t.Errorf("unavailable A2A admitted: %s", name)
		}
	}
}

func TestBotChatToolResourcesCachedA2AInterfaceParity(t *testing.T) {
	for _, tc := range []struct {
		name       string
		interfaces string
		wantError  bool
	}{
		{"unsupported GRPC", `[{"protocolBinding":"GRPC","url":"http://127.0.0.1:1"}]`, true},
		{"compatible JSONRPC", `[{"protocolBinding":"GRPC"},{"protocolBinding":"JSONRPC","url":"http://127.0.0.1:1","protocolVersion":"1.0"}]`, false},
		{"compatible case insensitive", `[{"protocolBinding":" jsonrpc "}]`, false},
		{"legacy", `[]`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cached := json.RawMessage(`{"skills":[{"id":"action","name":"Action"}],"supportedInterfaces":` + tc.interfaces + `}`)
			var card a2a.AgentCard
			if err := json.Unmarshal(cached, &card); err != nil {
				t.Fatal(err)
			}
			// Executable cached Chat validates through ApplyAgentCard. This
			// reference client never sends a request or resolves credentials.
			client := a2aclient.NewClient(a2aclient.A2AAgentConfig{URL: "http://127.0.0.1:1"}, nil)
			executableErr := client.ApplyAgentCard(&card)
			if (executableErr != nil) != tc.wantError {
				t.Fatalf("executable validation: %v", executableErr)
			}
			svc := &store.Services{Credentials: struct{ store.CredentialStore }{},
				A2AAgents: botChatResourceA2AStore{agents: []store.A2AAgent{{Name: "remote", URL: "http://127.0.0.1:1", CredentialName: "never-resolve", CachedCard: cached}}}}
			got, err := BotChatToolResources(context.Background(), svc, &config.AppConfig{})
			if tc.wantError {
				if !errors.Is(err, a2a.ErrNoCompatibleAgentInterface) || got != nil {
					t.Fatalf("incompatible card must fail closed like execution: resources=%v err=%v", got, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, tool := range a2aclient.GenerateTools("remote", &card, client) {
				if !slices.Contains(got, agent.BotToolIdentity("a2a", tool.Name())) {
					t.Fatalf("compatible executable tool missing: %s", tool.Name())
				}
			}
		})
	}
	// JSON null is intentionally absent metadata, not a card to validate.
	svc := &store.Services{A2AAgents: botChatResourceA2AStore{agents: []store.A2AAgent{{Name: "remote", CachedCard: json.RawMessage(`null`)}}}}
	got, err := BotChatToolResources(context.Background(), svc, &config.AppConfig{})
	if err != nil {
		t.Fatal(err)
	}
	for _, identity := range got {
		if strings.HasPrefix(identity, "a2a/") {
			t.Fatalf("null card admitted %s", identity)
		}
	}
}

func TestBotChatToolResourcesFailClosed(t *testing.T) {
	boom := errors.New("store unavailable")
	for _, tc := range []struct {
		name string
		svc  *store.Services
	}{
		{"settings", &store.Services{Settings: botChatResourceSettings{err: boom}}},
		{"mcp list", &store.Services{MCPServers: botChatResourceMCPStore{listErr: boom}}},
		{"mcp cache read", &store.Services{MCPServers: botChatResourceMCPStore{servers: []store.MCPServer{{Name: "broken"}}, getErr: boom}}},
		{"mcp cache malformed", &store.Services{MCPServers: botChatResourceMCPStore{servers: []store.MCPServer{{Name: "broken", CachedTools: json.RawMessage(`not json`)}}}}},
		{"a2a list", &store.Services{A2AAgents: botChatResourceA2AStore{err: boom}}},
		{"a2a card malformed", &store.Services{A2AAgents: botChatResourceA2AStore{agents: []store.A2AAgent{{Name: "broken", CachedCard: json.RawMessage(`not json`)}}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := BotChatToolResources(context.Background(), tc.svc, &config.AppConfig{})
			if err == nil || got != nil {
				t.Fatalf("must fail closed: %v %v", got, err)
			}
		})
	}
	if got, err := BotChatToolResources(context.Background(), nil, &config.AppConfig{}); err == nil || got != nil {
		t.Fatal("missing services must fail")
	}
	if got, err := BotChatToolResources(context.Background(), &store.Services{}, nil); err == nil || got != nil {
		t.Fatal("missing config must fail")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := BotChatToolResources(ctx, &store.Services{}, &config.AppConfig{}); !errors.Is(err, context.Canceled) || got != nil {
		t.Fatal("cancellation must fail closed")
	}
}

func TestBotChatToolResourcesTemplateDeclarations(t *testing.T) {
	got, err := BotChatToolResources(context.Background(), &store.Services{}, &config.AppConfig{})
	if err != nil {
		t.Fatal(err)
	}
	save, err := tools.NewSaveSandboxTemplateToolFromBackend(nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	list, err := tools.NewListSandboxTemplatesTool(nil)
	if err != nil {
		t.Fatal(err)
	}
	use, err := tools.NewUseSandboxTemplateToolFromBackend(nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{save.Name(), list.Name(), use.Name()} {
		if !slices.Contains(got, name) {
			t.Errorf("missing template declaration %s", name)
		}
	}
}

func TestFilterDisabledBotChatToolResourcesComposedBaselines(t *testing.T) {
	svc := &store.Services{Settings: botChatResourceSettings{disabled: []string{"web/web_fetch", "core/read_file", "sandbox_templates/use_sandbox_template", "shell_command"}}}
	baseline := []string{"web_fetch", "read_file", "use_sandbox_template", "shell_command", "write_file", "network:public", "https://example.com", "http://example.com", "bot_control:own", "bot_extension"}
	got, err := FilterDisabledBotChatToolResources(context.Background(), svc, &config.AppConfig{}, baseline)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, baseline[4:]) {
		t.Fatalf("composed baseline disables: %v", got)
	}
	available, err := BotChatToolResources(context.Background(), svc, &config.AppConfig{})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range baseline[:4] {
		if slices.Contains(available, name) {
			t.Errorf("disabled metadata admitted %s", name)
		}
	}
	// Revalidation uses current disables and cannot restore a stale baseline.
	svc.Settings = botChatResourceSettings{disabled: []string{"core/write_file"}}
	got, err = FilterDisabledBotChatToolResources(context.Background(), svc, &config.AppConfig{}, got)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, baseline[5:]) {
		t.Fatalf("new disable did not shrink resources: %v", got)
	}
}

func TestBotChatToolResourcesStaticSchemaConstructionOnce(t *testing.T) {
	var cache botChatMetadataCache
	var builds atomic.Int32
	build := func(cfg *config.AppConfig) ([]botChatToolMetadata, error) {
		builds.Add(1)
		return buildBotChatFirstPartyMetadata(cfg)
	}
	cfg := &config.AppConfig{}
	first, err := cache.get(cfg, build)
	if err != nil || len(first) == 0 {
		t.Fatalf("first catalog: %v %v", first, err)
	}
	first[0] = botChatToolMetadata{"corrupted", "corrupted"}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := cache.get(&config.AppConfig{}, build)
			if err != nil || slices.Contains(got, first[0]) {
				t.Errorf("cache alias or error: %v", err)
			}
		}()
	}
	wg.Wait()
	if got := builds.Load(); got != 1 {
		t.Fatalf("static schemas reconstructed %d times, want 1", got)
	}
	no := false
	cfg.Skills.Enabled, cfg.SubAgents.Enabled = &no, &no
	metadata, err := cache.get(cfg, build)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range metadata {
		if entry.name == "skill_lookup" || entry.name == "delegate_tasks" {
			t.Fatalf("feature-disabled declaration retained: %v", entry)
		}
	}
	// The four membership combinations are independent cache keys.
	for _, flags := range [][2]bool{{true, false}, {false, true}} {
		cfg.Skills.Enabled, cfg.SubAgents.Enabled = &flags[0], &flags[1]
		got, err := cache.get(cfg, build)
		if err != nil {
			t.Fatal(err)
		}
		hasSkill, hasDelegate := false, false
		for _, entry := range got {
			hasSkill = hasSkill || entry.name == "skill_lookup"
			hasDelegate = hasDelegate || entry.name == "delegate_tasks"
		}
		if hasSkill != flags[0] || hasDelegate != flags[1] {
			t.Fatalf("feature key mixed catalogs: %v skill=%v delegate=%v", flags, hasSkill, hasDelegate)
		}
	}
	if builds.Load() != 4 {
		t.Fatalf("want four membership catalogs, got %d", builds.Load())
	}
	// Limits cannot invalidate identity metadata or retain scope-bearing config.
	cfg.Skills.Enabled, cfg.SubAgents.Enabled = &no, &no
	cfg.SubAgents.MaxDepth, cfg.SubAgents.MaxConcurrent = 99, 99
	if _, err := cache.get(cfg, build); err != nil || builds.Load() != 4 {
		t.Fatalf("non-membership config rebuilt schemas: %d %v", builds.Load(), err)
	}
}

func TestBotChatToolResourcesCompleteFirstPartyIdentityParity(t *testing.T) {
	var cache botChatMetadataCache
	no := false
	for _, flags := range [][2]bool{{false, false}, {false, true}, {true, false}, {true, true}} {
		t.Run(fmt.Sprintf("skills=%v/subagents=%v", flags[0], flags[1]), func(t *testing.T) {
			cfg := &config.AppConfig{}
			cfg.Skills.Enabled, cfg.SubAgents.Enabled = &flags[0], &flags[1]
			// Exercise invocation-only values removed by cache normalization.
			cfg.Skills.UserDir = "/must-not-read-host-skills"
			cfg.SubAgents.MaxDepth, cfg.SubAgents.MaxConcurrent, cfg.SubAgents.TaskTimeoutSec = 99, 99, 123
			// The isolated declaration catalog intentionally does not load host
			// CodeIntel configuration or cache its library path/enable setting.
			cfg.CodeIntel.Enabled, cfg.CodeIntel.LibraryPath = &no, "/must-not-load-host-library"
			direct, err := buildBotChatFirstPartyMetadata(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if len(direct) == 0 {
				t.Fatal("empty direct declaration catalog")
			}
			// Compare every group/name pair, not just skill_lookup and
			// delegate_tasks: delegation also controls plan/result tools.
			sortMetadata := func(metadata []botChatToolMetadata) {
				slices.SortFunc(metadata, func(a, b botChatToolMetadata) int {
					if n := strings.Compare(a.group, b.group); n != 0 {
						return n
					}
					return strings.Compare(a.name, b.name)
				})
			}
			sortMetadata(direct)
			for _, variant := range []*config.AppConfig{cfg, {Skills: config.SkillsConfig{Enabled: &flags[0]}, SubAgents: config.SubAgentAppConfig{Enabled: &flags[1]}}} {
				cached, err := cache.get(variant, buildBotChatFirstPartyMetadata)
				if err != nil {
					t.Fatal(err)
				}
				sortMetadata(cached)
				if !slices.Equal(cached, direct) {
					t.Fatalf("normalized declarations differ from full-config constructors:\ncached=%v\ndirect=%v", cached, direct)
				}
				want := make([]string, 0, len(direct))
				for _, entry := range direct {
					want = append(want, agent.BotToolIdentity(entry.group, entry.name))
				}
				slices.Sort(want)
				want = slices.Compact(want)
				got, err := BotChatToolResources(context.Background(), &store.Services{}, variant)
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(got, want) {
					t.Fatalf("complete first-party resource identities differ:\n got=%v\nwant=%v", got, want)
				}
				for _, name := range []string{"repo_map", "code_definition", "code_references"} {
					if !slices.Contains(got, name) {
						t.Errorf("isolated declaration missing %s", name)
					}
				}
			}
			t.Logf("verified %d direct group/name declarations", len(direct))
		})
	}
}

func TestBotChatToolResourcesStaticErrorsNotCached(t *testing.T) {
	var cache botChatMetadataCache
	calls := 0
	boom := errors.New("schema failure")
	build := func(*config.AppConfig) ([]botChatToolMetadata, error) {
		calls++
		if calls == 1 {
			return []botChatToolMetadata{{"core", "partial"}}, boom
		}
		return []botChatToolMetadata{{"core", "complete"}}, nil
	}
	if got, err := cache.get(&config.AppConfig{}, build); !errors.Is(err, boom) || got != nil {
		t.Fatalf("partial cached: %v %v", got, err)
	}
	got, err := cache.get(&config.AppConfig{}, build)
	if err != nil || calls != 2 || got[0].name != "complete" {
		t.Fatalf("error not retried: %v %v calls=%d", got, err, calls)
	}
}

func TestBotChatToolResourcesFreshPolicyAndDiscovery(t *testing.T) {
	no := false
	mcp := &botChatResourceMCPStore{servers: []store.MCPServer{{Name: "adapter", CachedTools: json.RawMessage(`[{"name":"old","inputSchema":{"type":"object"}}]`)}}}
	a2aStore := &botChatResourceA2AStore{agents: []store.A2AAgent{{Name: "Remote---Agent", CachedCard: json.RawMessage(`{"skills":[{"id":"old-action","name":"Old"}]}`)}}}
	settings := &botChatResourceSettings{}
	svc := &store.Services{MCPServers: mcp, A2AAgents: a2aStore, Settings: settings}
	cfg := &config.AppConfig{}
	lookup := func() []string {
		t.Helper()
		got, err := BotChatToolResources(context.Background(), svc, cfg)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	first := lookup()
	if !slices.Contains(first, "mcp:adapter/old") || !slices.Contains(first, "a2a/a2a_remote_agent_old_action") {
		t.Fatalf("initial discovery missing: %v", first)
	}
	settings.disabled = []string{"core/read_file", "mcp:adapter/old"}
	if got := lookup(); slices.Contains(got, "read_file") || slices.Contains(got, "mcp:adapter/old") {
		t.Fatal("warm catalog ignored fresh disables")
	}
	settings.disabled = nil
	mcp.servers[0].CachedTools = json.RawMessage(`[{"name":"new"},{"name":""}]`)
	a2aStore.agents[0].CachedCard = json.RawMessage(`{"skills":[{"id":"NEW...action","name":"New"}]}`)
	got := lookup()
	if slices.Contains(got, "mcp:adapter/old") || slices.Contains(got, "a2a/a2a_remote_agent_old_action") || !slices.Contains(got, "read_file") {
		t.Fatal("warm catalog retained old discovery/disables")
	}
	// Assert direct identities match the executable shared parser/generator,
	// including arbitrary skill punctuation and unnamed MCP metadata.
	mc, err := chatruntime.LoadMCPConfigChecked(context.Background(), svc, cfg, chatruntime.FallbackForbidden)
	if err != nil {
		t.Fatal(err)
	}
	groups, err := chatruntime.BuildMCPToolGroupsChecked(context.Background(), svc, mc, nil, nil, false, chatruntime.FallbackForbidden)
	if err != nil {
		t.Fatal(err)
	}
	for _, group := range groups {
		for _, ts := range group.Toolsets {
			tools, err := ts.Tools(nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, tool := range tools {
				if tool.Name() != "" && !slices.Contains(got, agent.BotToolIdentity(group.Name, tool.Name())) {
					t.Fatalf("MCP identity diverged: %s", tool.Name())
				}
			}
		}
	}
	var card *a2a.AgentCard
	if err := json.Unmarshal(a2aStore.agents[0].CachedCard, &card); err != nil {
		t.Fatal(err)
	}
	for _, tool := range a2aclient.GenerateTools(a2aStore.agents[0].Name, card, nil) {
		if !slices.Contains(got, agent.BotToolIdentity("a2a", tool.Name())) {
			t.Fatalf("A2A identity diverged: %s", tool.Name())
		}
	}
	// Higher-priority empty cache/card must shadow lower-priority discoveries.
	svc.TeamMCPServers = botChatResourceMCPStore{servers: []store.MCPServer{{Name: "adapter"}}}
	svc.TeamA2AAgents = botChatResourceA2AStore{agents: []store.A2AAgent{{Name: "Remote---Agent"}}}
	for _, name := range lookup() {
		if strings.HasPrefix(name, "mcp:adapter/") || strings.HasPrefix(name, "a2a/") {
			t.Fatalf("lower cache borrowed: %s", name)
		}
	}
	svc.TeamMCPServers = botChatResourceMCPStore{servers: []store.MCPServer{{Name: "adapter", Enabled: &no, CachedTools: json.RawMessage(`not json`)}}}
	svc.TeamA2AAgents = botChatResourceA2AStore{agents: []store.A2AAgent{{Name: "Remote---Agent", Enabled: &no, CachedCard: json.RawMessage(`not json`)}}}
	lookup() // Disabled malformed metadata is not active authority.
	svc.TeamMCPServers, svc.TeamA2AAgents = nil, nil
	mcp.servers[0].CachedTools = json.RawMessage(`not json`)
	if got, err := BotChatToolResources(context.Background(), svc, cfg); err == nil || got != nil {
		t.Fatal("warm malformed MCP must fail closed")
	}
	mcp.servers[0].CachedTools = json.RawMessage(`[]`)
	a2aStore.agents[0].CachedCard = json.RawMessage(`not json`)
	if got, err := BotChatToolResources(context.Background(), svc, cfg); err == nil || got != nil {
		t.Fatal("warm malformed A2A must fail closed")
	}
	a2aStore.agents[0].CachedCard = json.RawMessage(`{}`)
	lookup() // Discovery failures must not be cached.
}
