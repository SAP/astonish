package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/sandbox/mock"
	"github.com/SAP/astonish/pkg/sandbox/sessioncreds"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/tools"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// bearerMCPServer is a real streamable-HTTP MCP server that requires
// "Authorization: Bearer <token>" and answers 401 with a Bearer challenge
// otherwise (like mcp.cloudflare.com).
func bearerMCPServer(t *testing.T, token string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	server := sdk.NewServer(&sdk.Implementation{Name: "fake-remote", Version: "1"}, nil)
	server.AddTool(&sdk.Tool{Name: "list_zones", Description: "List DNS zones", InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "ok"}}}, nil
		})
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, &sdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	var authorized atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.Header().Set("WWW-Authenticate", `Bearer realm="OAuth", resource_metadata="`+"http://"+r.Host+`/.well-known/oauth-protected-resource/mcp"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		authorized.Add(1)
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, &authorized
}

// nodeExecBackend is a mock sandbox whose Exec runs the real sandbox node
// tool dispatch in-process: it reads the NDJSON request from stdin, loads
// the credential vault pushed into the session and calls tools.ExecuteTool,
// exactly like `astonish node` inside a container.
func nodeExecBackend(t *testing.T) *mock.MockBackend {
	t.Helper()
	b := mock.New()
	// Real nodes are separate processes; the in-process emulation shares
	// tools' process globals, so node runs are serialized.
	var nodeMu sync.Mutex
	b.ExecResultFn = func(sessionID string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		nodeMu.Lock()
		defer nodeMu.Unlock()
		if len(spec.Command) < 2 || spec.Command[1] != "node" {
			return &sandbox.ExecResult{ExitCode: 0}, nil
		}
		line, err := bufio.NewReader(spec.Stdin).ReadBytes('\n')
		if err != nil && err != io.EOF {
			return nil, err
		}
		var req struct {
			ID   string         `json:"id"`
			Tool string         `json:"tool"`
			Args map[string]any `json:"args"`
		}
		if err := json.Unmarshal(line, &req); err != nil {
			return nil, err
		}
		ctx := context.Background()
		for _, c := range b.PushFileCalls() {
			if c.SessionID == sessionID && c.Path == sessioncreds.VaultPath {
				vault, err := sessioncreds.Parse(c.Content)
				if err != nil {
					return nil, err
				}
				ctx = store.WithCredentialStore(context.Background(), vault)
			}
		}
		result, err := tools.ExecuteTool(ctx, req.Tool, req.Args, "")
		resp := map[string]any{"id": req.ID}
		if err != nil {
			resp["error"] = err.Error()
		} else {
			resp["result"] = result
		}
		var out bytes.Buffer
		out.WriteString("{\"ready\":true}\n")
		_ = json.NewEncoder(&out).Encode(resp)
		return &sandbox.ExecResult{ExitCode: 0, Stdout: out.Bytes()}, nil
	}
	return b
}

func withRemoteDiscoverySandbox(t *testing.T, b sandbox.Backend) {
	t.Helper()
	tools.SetAllowPrivateNetworks(true) // httptest servers listen on loopback
	prevSandboxed, prevBackend, prevChain := remoteMCPDiscoverySandboxed, remoteMCPDiscoveryBackend, remoteMCPDiscoveryLayerChain
	remoteMCPDiscoverySandboxed = func() bool { return true }
	remoteMCPDiscoveryBackend = func(*sandbox.SessionRegistry) (sandbox.Backend, func(), error) { return b, nil, nil }
	remoteMCPDiscoveryLayerChain = func(context.Context) []string { return nil }
	t.Cleanup(func() {
		tools.SetAllowPrivateNetworks(false)
		remoteMCPDiscoverySandboxed, remoteMCPDiscoveryBackend, remoteMCPDiscoveryLayerChain = prevSandboxed, prevBackend, prevChain
	})
}

// TestRemoteMCPDiscoveryThroughSandboxWithUserToken is the plugin OAuth tool
// discovery path end to end: the server config carries the user's
// Authorization placeholder, discovery runs through the sandbox node, which
// expands it from the pushed vault and lists the remote tools.
func TestRemoteMCPDiscoveryThroughSandboxWithUserToken(t *testing.T) {
	srv, authorized := bearerMCPServer(t, "user-access-token")
	b := nodeExecBackend(t)
	withRemoteDiscoverySandbox(t, b)

	cs := sessioncreds.NewStore(map[string]*store.Credential{
		"plugin-cloudflare-openai-curated-oauth-cloudflare-api": {
			Type: store.CredOAuthAuthCode, AccessToken: "user-access-token",
			TokenExpiry: time.Now().Add(time.Hour).Format(time.RFC3339), TokenURL: "https://example.invalid/token", ClientID: "c",
		},
	})
	ctx := store.WithCredentialStore(context.Background(), cs)
	cfg := config.MCPServerConfig{
		Transport: "streamableHTTP", URL: srv.URL + "/mcp",
		Env: map[string]string{"Authorization": "Bearer {{CREDENTIAL:plugin-cloudflare-openai-curated-oauth-cloudflare-api:token}}"},
	}
	data := discoverMCPToolsForPlatform(ctx, "plg_cloudflare_cloudflare_api", map[string]config.MCPServerConfig{"plg_cloudflare_cloudflare_api": cfg}, nil)
	if data == nil {
		t.Fatal("no tools discovered")
	}
	var list []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(data, &list); err != nil || len(list) != 1 || list[0].Name != "list_zones" {
		t.Fatalf("tools = %s (%v)", data, err)
	}
	if authorized.Load() == 0 {
		t.Fatal("server never saw the user's bearer token")
	}
	for _, c := range b.PushFileCalls() {
		if strings.Contains(string(c.Content), "{{CREDENTIAL") {
			t.Fatal("placeholder leaked into vault")
		}
	}
	// The pinned node client re-issues the idempotent CreateSession for the
	// same disposable session; no second session ID may appear.
	for _, c := range b.CreateSessionCalls() {
		if !strings.HasPrefix(c.Spec.SessionID, "mcp-discover-plg-cloudflare-cloudflare-api") {
			t.Fatalf("unexpected session %q", c.Spec.SessionID)
		}
	}
}

// TestRemoteMCPDiscoveryWithoutTokenFails proves the 401 server is not
// silently treated as tool-less when the user has no credential.
func TestRemoteMCPDiscoveryWithoutTokenFails(t *testing.T) {
	srv, authorized := bearerMCPServer(t, "user-access-token")
	withRemoteDiscoverySandbox(t, nodeExecBackend(t))
	ctx := store.WithCredentialStore(context.Background(), sessioncreds.NewStore(nil))
	cfg := config.MCPServerConfig{Transport: "streamableHTTP", URL: srv.URL + "/mcp"}
	if data := discoverMCPToolsForPlatform(ctx, "plg_x", map[string]config.MCPServerConfig{"plg_x": cfg}, nil); data != nil {
		t.Fatalf("discovered without token: %s", data)
	}
	if authorized.Load() != 0 {
		t.Fatal("unauthorized request accepted")
	}
}

func TestIsRemoteMCPTransportSpellings(t *testing.T) {
	for _, tr := range []string{"sse", "streamable-http", "streamableHTTP"} {
		if !isRemoteMCPTransport(tr) {
			t.Errorf("%q not remote", tr)
		}
	}
	for _, tr := range []string{"", "stdio"} {
		if isRemoteMCPTransport(tr) {
			t.Errorf("%q remote", tr)
		}
	}
	if canonicalRemoteMCPTransport("streamable-http") != "streamableHTTP" || canonicalRemoteMCPTransport("sse") != "sse" {
		t.Error("canonical transport")
	}
}

// TestRemoteMCPDiscoveryIsolatesConcurrentUsers: plugin server and
// credential names are the same for every user, so two users discovering the
// same plugin server at once must get separate sessions; each session's
// vault holds only its own user's token.
func TestRemoteMCPDiscoveryIsolatesConcurrentUsers(t *testing.T) {
	const credName = "plugin-cloudflare-openai-curated-oauth-cloudflare-api"
	srvA, _ := bearerMCPServer(t, "token-user-a")
	srvB, _ := bearerMCPServer(t, "token-user-b")
	b := nodeExecBackend(t)
	withRemoteDiscoverySandbox(t, b)
	run := func(token, url string) json.RawMessage {
		cs := sessioncreds.NewStore(map[string]*store.Credential{
			credName: {Type: store.CredOAuthAuthCode, AccessToken: token, TokenExpiry: time.Now().Add(time.Hour).Format(time.RFC3339)},
		})
		cfg := config.MCPServerConfig{Transport: "streamableHTTP", URL: url + "/mcp",
			Env: map[string]string{"Authorization": "Bearer {{CREDENTIAL:" + credName + ":token}}"}}
		return discoverMCPToolsForPlatform(store.WithCredentialStore(context.Background(), cs), "plg_cloudflare_cloudflare_api",
			map[string]config.MCPServerConfig{"plg_cloudflare_cloudflare_api": cfg}, nil)
	}
	results := make(chan json.RawMessage, 2)
	go func() { results <- run("token-user-a", srvA.URL) }()
	go func() { results <- run("token-user-b", srvB.URL) }()
	for i := 0; i < 2; i++ {
		if r := <-results; r == nil {
			t.Fatal("a concurrent discovery failed (shared session destroyed or wrong vault)")
		}
	}
	sessions := map[string]bool{}
	for _, c := range b.CreateSessionCalls() {
		sessions[c.Spec.SessionID] = true
	}
	if len(sessions) != 2 {
		t.Fatalf("sessions = %v, want one per discovery", sessions)
	}
	for _, c := range b.PushFileCalls() {
		if c.Path != sessioncreds.VaultPath {
			continue
		}
		if strings.Contains(string(c.Content), "token-user-a") && strings.Contains(string(c.Content), "token-user-b") {
			t.Fatal("one vault carries both users' tokens")
		}
	}
}
