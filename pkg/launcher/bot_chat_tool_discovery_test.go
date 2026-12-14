package launcher

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/store"
)

func TestBotChatToolResourceDiscoveryImmutableAndFresh(t *testing.T) {
	settings := &botChatResourceSettings{disabled: []string{"core/read_file", "web/web_fetch", "shell_command", "mcp:adapter/old"}}
	mcp := &botChatResourceMCPStore{servers: []store.MCPServer{{Name: "adapter", CachedTools: json.RawMessage(`[{"name":"old"}]`)}}}
	svc := &store.Services{Settings: settings, MCPServers: mcp}
	cfg := &config.AppConfig{}
	first, err := DiscoverBotChatToolResources(context.Background(), svc, cfg)
	if err != nil {
		t.Fatal(err)
	}
	baseline := []string{"read_file", "web_fetch", "shell_command", "mcp:adapter/old", "write_file", "network:public", "bot_control:own", "bot_extension"}
	want := slices.Clone(baseline[4:])
	filtered := first.Filter(baseline)
	if !slices.Equal(filtered, want) {
		t.Fatalf("disabled baselines: %v", filtered)
	}
	filtered[0] = "mutated"
	if !slices.Equal(first.Filter(baseline), want) || baseline[4] != "write_file" {
		t.Fatal("filter aliases caller input or result")
	}
	available := first.Available()
	if len(available) == 0 {
		t.Fatal("missing first party declarations")
	}
	original := slices.Clone(available)
	available[0] = "mutated"
	if !slices.Equal(first.Available(), original) {
		t.Fatal("available aliases discovery")
	}
	for _, name := range baseline[:4] {
		if slices.Contains(original, name) {
			t.Fatalf("disabled tool available: %s", name)
		}
	}
	// A result is invocation-local: it retains its own denies, while the next
	// discovery must read current policy and cached integration declarations.
	settings.disabled = []string{"core/write_file"}
	mcp.servers[0].CachedTools = json.RawMessage(`[{"name":"new"}]`)
	second, err := DiscoverBotChatToolResources(context.Background(), svc, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(first.Filter(baseline), want) {
		t.Fatal("prior invocation changed")
	}
	next := second.Available()
	if !slices.Contains(next, "read_file") || !slices.Contains(next, "mcp:adapter/new") || slices.Contains(next, "mcp:adapter/old") || slices.Contains(next, "write_file") {
		t.Fatalf("next discovery stale: %v", next)
	}
	if slices.Contains(second.Filter(baseline), "write_file") {
		t.Fatal("next invocation ignored new disable")
	}
}
