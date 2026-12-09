package launcher

import (
	"context"
	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/tools"
	"google.golang.org/adk/model"
	"google.golang.org/adk/tool"
	"slices"
	"testing"
)

func TestBotConfiguredPerplexityDiscoveryInvocationLocal(t *testing.T) {
	cfg := &config.AppConfig{}
	svc := &store.Services{}
	identity := agent.BotToolIdentity("configured_search", "perplexity_web_search")
	for _, configured := range []bool{false, true, false, true} {
		cfg.General.WebSearchTool = ""
		if configured {
			cfg.General.WebSearchTool = "perplexity:perplexity_web_search"
		}
		d, err := DiscoverBotChatToolResources(context.Background(), svc, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(d.Available(), identity) != configured {
			t.Fatalf("configured=%t missing invocation-local search: %v", configured, d.Available())
		}
	}
	for _, disabled := range []string{"perplexity_web_search", "configured_search/perplexity_web_search", identity} {
		svc.Settings = botChatResourceSettings{disabled: []string{disabled}}
		initialized := 0
		search, err := tools.NewPerplexityWebSearchTool(cfg, func(context.Context, string, string, *config.AppConfig) (model.LLM, error) {
			initialized++
			return nil, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		catalog, err := BuildChatCatalog(store.WithDisabledTools(context.Background(), []string{disabled}), nil, &ChatFactoryConfig{AppConfig: cfg, PlatformMode: true, CatalogResources: &ChatCatalogResources{Prepared: true, Groups: map[string]*agent.ToolGroup{"configured_search": {Name: "configured_search", Tools: []tool.Tool{search}}}}})
		if err != nil {
			t.Fatal(err)
		}
		if initialized != 0 || len(catalog.Groups["configured_search"].Tools) != 0 {
			t.Fatal("executable disable/discovery parity or provider startup violated", disabled)
		}
		d, err := DiscoverBotChatToolResources(context.Background(), svc, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(d.Available(), identity) {
			t.Fatal("disabled search discovered", disabled)
		}
		if got := d.Filter([]string{identity, "configured_search/perplexity_web_search", "perplexity_web_search", "network:https://example.com"}); !slices.Equal(got, []string{"network:https://example.com"}) {
			t.Fatalf("mandate alias survived %s: %v", disabled, got)
		}
	}
}
