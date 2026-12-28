package agent

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
)

type emptyMCPStore struct{}

func (emptyMCPStore) List(context.Context) ([]store.MCPServer, error)                  { return nil, nil }
func (emptyMCPStore) Get(context.Context, string) (*store.MCPServer, error)            { return nil, nil }
func (emptyMCPStore) Save(context.Context, *store.MCPServer) error                     { return nil }
func (emptyMCPStore) Delete(context.Context, string) error                             { return nil }
func (emptyMCPStore) UpdateCachedTools(context.Context, string, json.RawMessage) error { return nil }

// TestPluginMCPGroupAccessibleInPlatformMode reproduces the chat where the
// user's connected Cloudflare plugin was mounted (mcp:plg_…) but search_tools
// hid it: plugin servers are not in the MCP tables, so the platform access
// filter dropped them.
func TestPluginMCPGroupAccessibleInPlatformMode(t *testing.T) {
	whoami, err := functiontool.New(functiontool.Config{Name: "whoami", Description: "Return the Cloudflare account"}, func(_ tool.Context, _ map[string]any) (map[string]any, error) {
		return map[string]any{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := store.WithMCPServerStores(context.Background(), &store.MCPServerStores{Platform: emptyMCPStore{}, Org: emptyMCPStore{}, Team: emptyMCPStore{}})
	if !IsMCPGroupInaccessible(ctx, "mcp:plg_cloudflare_cloudflare_api") {
		t.Fatal("a plugin server not contributed to this request must stay inaccessible")
	}
	ctx = WithRequestMCPGroups(ctx, map[string]*ToolGroup{
		"mcp:plg_cloudflare_cloudflare_api": {Name: "mcp:plg_cloudflare_cloudflare_api", Tools: []tool.Tool{whoami}},
	})
	if IsMCPGroupInaccessible(ctx, "mcp:plg_cloudflare_cloudflare_api") {
		t.Fatal("request plugin server filtered out")
	}
	matches := FilterAccessibleToolMatches(ctx, []ToolMatch{{ToolName: "whoami", GroupName: "mcp:plg_cloudflare_cloudflare_api"}, {ToolName: "x", GroupName: "mcp:other"}})
	if len(matches) != 1 || matches[0].GroupName != "mcp:plg_cloudflare_cloudflare_api" {
		t.Fatalf("matches = %+v", matches)
	}
	// Name prefix alone grants nothing: an unregistered plg_ server is denied.
	if !IsMCPGroupInaccessible(ctx, "mcp:plg_someone_else") {
		t.Fatal("unregistered plugin server accessible")
	}
}
