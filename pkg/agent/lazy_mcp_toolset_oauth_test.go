package agent

import (
	"context"
	"sync"
	"testing"

	"github.com/SAP/astonish/pkg/cache"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// orderRecordingCredStore records Resolve calls into a shared event log.
type orderRecordingCredStore struct {
	store.CredentialStore
	mu     *sync.Mutex
	events *[]string
}

func (s *orderRecordingCredStore) Resolve(_ context.Context, name string) (string, string, error) {
	s.mu.Lock()
	*s.events = append(*s.events, "resolve:"+name)
	s.mu.Unlock()
	return "Authorization", "Bearer refreshed", nil
}

func TestRunRemoteRefreshesPlaceholderCredsBeforeVaultSync(t *testing.T) {
	var mu sync.Mutex
	var events []string
	prev := syncSessionCredentialVault
	syncSessionCredentialVault = func(ctx context.Context, _ sandbox.Backend, _ func(string) error, _ string) error {
		mu.Lock()
		events = append(events, "sync")
		mu.Unlock()
		return nil
	}
	t.Cleanup(func() { syncSessionCredentialVault = prev })

	l, pool := lazyMCPRoutingFixture(t)
	l.serverCfg = config.MCPServerConfig{
		Transport: "streamableHTTP",
		URL:       "https://mcp.example.com/mcp",
		Env: map[string]string{
			"Authorization": "Bearer {{CREDENTIAL:plugin-oauth-u:token}}",
			"X-Static":      "{{CREDENTIAL:other:value}}",
		},
	}
	ctx := store.WithCredentialStore(context.Background(), &orderRecordingCredStore{mu: &mu, events: &events})
	proxy := &lazyProxyTool{toolset: l, entry: &cache.ToolEntry{Name: "echo"}}
	if _, err := proxy.Run(&minimalReadonlyContext{Context: ctx, sessionID: "child"}, map[string]any{"message": "hi"}); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(events) != 2 || events[0] != "resolve:plugin-oauth-u" || events[1] != "sync" {
		t.Fatalf("events = %v, want [resolve:plugin-oauth-u sync]", events)
	}
	if pool.client.nodeCalls != 1 {
		t.Fatalf("node calls = %d", pool.client.nodeCalls)
	}
	// The node request still carries the symbolic placeholder.
	cfg, _ := pool.client.nodeRequest["config"].(map[string]any)
	env, _ := cfg["env"].(map[string]any)
	if env["Authorization"] != "Bearer {{CREDENTIAL:plugin-oauth-u:token}}" {
		t.Fatalf("placeholder expanded on daemon: %v", pool.client.nodeRequest)
	}
}

// TestRunRemoteSendsEmptyArgumentsObject: a no-argument tool (Cloudflare
// whoami) must reach the node with "arguments":{} — the sandbox node binary
// may predate the node-side default, and MCP servers reject null.
func TestRunRemoteSendsEmptyArgumentsObject(t *testing.T) {
	prev := syncSessionCredentialVault
	syncSessionCredentialVault = func(context.Context, sandbox.Backend, func(string) error, string) error { return nil }
	t.Cleanup(func() { syncSessionCredentialVault = prev })
	for _, args := range []any{nil, map[string]any(nil), map[string]any{}} {
		l, pool := lazyMCPRoutingFixture(t)
		l.serverCfg = config.MCPServerConfig{Transport: "streamableHTTP", URL: "https://mcp.example.com/mcp"}
		proxy := &lazyProxyTool{toolset: l, entry: &cache.ToolEntry{Name: "whoami"}}
		if _, err := proxy.Run(&minimalReadonlyContext{Context: context.Background(), sessionID: "child"}, args); err != nil {
			t.Fatalf("args %#v: %v", args, err)
		}
		got, present := pool.client.nodeRequest["arguments"]
		if m, ok := got.(map[string]any); !present || !ok || len(m) != 0 {
			t.Fatalf("args %#v: node arguments = %#v (present %v), want {}", args, got, present)
		}
	}
}
