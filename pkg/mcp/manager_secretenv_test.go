package mcp

import (
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/SAP/astonish/pkg/config"
)

// Host-side stdio MCP servers (Code mode, discovery) inherit the daemon
// environment; the file-service signing key must never reach them, with or
// without server-specific variables.
func TestStdioTransportNeverInheritsSigningKey(t *testing.T) {
	t.Setenv("ASTONISH_FILE_SERVICE_KEY", "leak-canary")
	for _, env := range []map[string]string{nil, {"MCP_SETTING": "1"}} {
		tr, _, err := createStdioTransport(config.MCPServerConfig{Command: "true", Env: env})
		if err != nil {
			t.Fatal(err)
		}
		cmd := tr.(*sdk.CommandTransport).Command
		if cmd.Env == nil {
			t.Fatal("nil Env inherits the full daemon environment")
		}
		for _, kv := range cmd.Env {
			if strings.HasPrefix(kv, "ASTONISH_FILE_SERVICE_KEY=") {
				t.Fatalf("stdio MCP environment contains the signing key (env=%v)", env)
			}
		}
		if env != nil && !strings.Contains(strings.Join(cmd.Env, "\n"), "MCP_SETTING=1") {
			t.Fatal("server variables dropped")
		}
	}
}
