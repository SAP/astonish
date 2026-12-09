package launcher

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SAP/astonish/pkg/a2a"
	"github.com/SAP/astonish/pkg/a2aclient"
	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/chatruntime"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/tools"
	"google.golang.org/adk/tool"
)

// BotChatToolResourceDiscovery is an immutable, invocation-local view of current
// declarations and disables. Do not cache it across authorization boundaries;
// discover again for every mandate-policy resolution. Its zero value contributes
// no declarations and does not filter resources.
type BotChatToolResourceDiscovery struct {
	available []string
	denied    map[string]bool
}

// DiscoverBotChatToolResources enumerates metadata and current disables once.
// Only immutable first-party declarations are shared across calls; scoped settings
// and optional integration metadata are read afresh by every discovery.
func DiscoverBotChatToolResources(ctx context.Context, services *store.Services, cfg *config.AppConfig) (BotChatToolResourceDiscovery, error) {
	available, denied, err := botChatToolResources(ctx, services, cfg)
	if err != nil {
		return BotChatToolResourceDiscovery{}, err
	}
	return BotChatToolResourceDiscovery{available: available, denied: denied}, nil
}

// Available returns a defensive copy of sorted, deduplicated resource identities.
func (d BotChatToolResourceDiscovery) Available() []string {
	return slices.Clone(d.available)
}

// Filter applies this invocation's disables after mandate baselines/extensions
// have been composed, without rediscovering metadata or aliasing the input.
func (d BotChatToolResourceDiscovery) Filter(resources []string) []string {
	out := make([]string, 0, len(resources))
	for _, resource := range resources {
		if !d.denied[resource] {
			out = append(out, resource)
		}
	}
	return out
}

// BotChatToolResources enumerates concrete Chat identities for trusted production
// mandate admission. It derives first-party identities once from shared declarations
// and reads scoped dynamic metadata each call: no model, sandbox, browser,
// MCP process, network discovery, host configuration or credential resolution.
// Missing cached optional integrations contribute no authority; malformed metadata
// or scoped-store errors fail closed. The result is sorted and deduplicated.
func BotChatToolResources(ctx context.Context, services *store.Services, cfg *config.AppConfig) ([]string, error) {
	discovery, err := DiscoverBotChatToolResources(ctx, services, cfg)
	if err != nil {
		return nil, err
	}
	return discovery.Available(), nil
}

// FilterDisabledBotChatToolResources applies current disables after all mandate
// baselines and Bot extensions have been composed. Qualified first-party disables
// are resolved against the declaration catalog, not guessed from resource strings;
// network origins, bot_control resources and unknown extensions are preserved.
func FilterDisabledBotChatToolResources(ctx context.Context, services *store.Services, cfg *config.AppConfig, resources []string) ([]string, error) {
	discovery, err := DiscoverBotChatToolResources(ctx, services, cfg)
	if err != nil {
		return nil, err
	}
	return discovery.Filter(resources), nil
}

// chatToolDisabled is shared by executable and metadata catalogs.
func chatToolDisabled(disabled map[string]bool, group, name string) bool {
	return disabled[name] || disabled[group+"/"+name] || disabled[agent.BotToolIdentity(group, name)]
}

func botChatToolResources(ctx context.Context, services *store.Services, cfg *config.AppConfig) ([]string, map[string]bool, error) {
	if services == nil || cfg == nil {
		return nil, nil, fmt.Errorf("Bot Chat resources require scoped services and configuration")
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	disabled := map[string]bool{}
	for _, name := range store.DisabledToolsFromContext(ctx) {
		disabled[name] = true
	}
	if services.Settings != nil {
		settings, err := services.Settings.Get(ctx)
		if err != nil {
			return nil, nil, fmt.Errorf("Bot Chat team settings: %w", err)
		}
		if settings != nil {
			for _, name := range settings.DisabledTools {
				disabled[name] = true
			}
		}
	}
	metadata, err := botChatFirstPartyMetadata.get(cfg, buildBotChatFirstPartyMetadata)
	if err != nil {
		return nil, nil, err
	}
	// Configured search is invocation-local, not part of the static feature cache.
	// Match scoped Chat's server selection without constructing a provider/tool.
	selection := strings.SplitN(cfg.General.WebSearchTool, ":", 2)
	if selection[0] == "perplexity" && len(selection) == 2 {
		metadata = append(metadata, botChatToolMetadata{"configured_search", "perplexity_web_search"})
	}
	mcpConfig, err := chatruntime.LoadMCPConfigChecked(ctx, services, cfg, chatruntime.FallbackForbidden)
	if err != nil {
		return nil, nil, err
	}
	for name, server := range mcpConfig.MCPServers {
		if !server.IsEnabled() {
			continue
		}
		// Use the exact scoped Chat parser/precedence. Lazy MCP proxies expose
		// these names unchanged and SanitizedToolset currently accepts all schemas.
		entries, err := chatruntime.CachedToolsForMCPServerChecked(ctx, services, name, chatruntime.FallbackForbidden)
		if err != nil {
			return nil, nil, err
		}
		for _, entry := range entries {
			metadata = append(metadata, botChatToolMetadata{"mcp:" + name, entry.Name})
		}
	}
	a2aMetadata, err := botChatCachedA2AMetadata(ctx, services)
	if err != nil {
		return nil, nil, err
	}
	metadata = append(metadata, a2aMetadata...)
	seen := map[string]bool{}
	denied := map[string]bool{}
	// Bare disables also cover Bot-only tools outside the Chat catalog. Never
	// interpret structured network/control resources as executable tool names.
	for name := range disabled {
		if !strings.ContainsAny(name, "/:") {
			denied[name] = true
		}
	}
	for _, entry := range metadata {
		if entry.name == "" {
			continue
		}
		identity := agent.BotToolIdentity(entry.group, entry.name)
		if !chatToolDisabled(disabled, entry.group, entry.name) {
			seen[identity] = true
		} else {
			denied[identity] = true
			denied[entry.group+"/"+entry.name] = true
			if entry.group == "configured_search" {
				denied[entry.name] = true
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	result := make([]string, 0, len(seen))
	for identity := range seen {
		result = append(result, identity)
	}
	sort.Strings(result)
	return result, denied, nil
}

// Only immutable declaration identities are shared, never tools, request scope,
// configuration, credentials, disables, or dynamic discovery. Platform metadata
// membership depends only on these two feature flags (CodeMode is always false).
type botChatToolMetadata struct {
	group, name string
}

type botChatMetadataKey struct {
	skills, subAgents bool
}

type botChatMetadataCache struct {
	mu      sync.Mutex
	entries map[botChatMetadataKey][]botChatToolMetadata
}

var botChatFirstPartyMetadata botChatMetadataCache

func (c *botChatMetadataCache) get(cfg *config.AppConfig, build func(*config.AppConfig) ([]botChatToolMetadata, error)) ([]botChatToolMetadata, error) {
	key := botChatMetadataKey{cfg.Skills.IsSkillsEnabled(), cfg.SubAgents.IsSubAgentsEnabled()}
	c.mu.Lock()
	defer c.mu.Unlock()
	if metadata, ok := c.entries[key]; ok {
		return slices.Clone(metadata), nil
	}
	// Normalize config to identity-affecting flags only. Limits and timeouts
	// affect invocation, not declaration membership, and are not retained.
	declarations := &config.AppConfig{}
	declarations.Skills.Enabled, declarations.SubAgents.Enabled = &key.skills, &key.subAgents
	metadata, err := build(declarations)
	if err != nil {
		return nil, err // Retry rather than retaining a failed/partial catalog.
	}
	if c.entries == nil {
		c.entries = make(map[botChatMetadataKey][]botChatToolMetadata)
	}
	c.entries[key] = slices.Clone(metadata)
	return slices.Clone(metadata), nil
}

func buildBotChatFirstPartyMetadata(cfg *config.AppConfig) ([]botChatToolMetadata, error) {
	factory := &ChatFactoryConfig{AppConfig: cfg, PlatformMode: true}
	core, err := tools.GetIsolatedInternalTools()
	if err != nil {
		return nil, err
	}
	resources, err := buildChatBaseWithTools(factory, core)
	if err != nil {
		return nil, err
	}
	resources.Prepared = true
	resources.BrowserTools, err = tools.GetBrowserTools(nil)
	if err != nil {
		return nil, err
	}
	resources.EmailTools, err = tools.GetEmailToolsForClient(nil)
	if err != nil {
		return nil, err
	}
	if cfg.Skills.IsSkillsEnabled() {
		lookup, err := tools.NewSkillLookupTool(nil, tools.SkillLookupModePlatform)
		if err != nil {
			return nil, err
		}
		resources.SkillTools = []tool.Tool{lookup}
	}
	factory.CatalogResources = resources
	catalog, err := buildChatCatalog(context.Background(), nil, factory, false)
	if err != nil {
		return nil, err
	}
	if err := addChatExtendedGroups(factory, catalog.Groups, nil, nil, nil, nil, nil, nil, nil); err != nil {
		return nil, err
	}
	// The declaration constructors do not use dependencies until invocation.
	saveTemplate, err := tools.NewSaveSandboxTemplateToolFromBackend(nil, nil, nil)
	if err != nil {
		return nil, err
	}
	listTemplates, err := tools.NewListSandboxTemplatesTool(nil)
	if err != nil {
		return nil, err
	}
	useTemplate, err := tools.NewUseSandboxTemplateToolFromBackend(nil, nil, nil)
	if err != nil {
		return nil, err
	}
	catalog.Groups["sandbox_templates"] = &agent.ToolGroup{Name: "sandbox_templates", Tools: []tool.Tool{saveTemplate, listTemplates, useTemplate}}
	var result []botChatToolMetadata
	for _, group := range catalog.Groups {
		for _, t := range group.Tools {
			if t != nil && t.Name() != "" {
				result = append(result, botChatToolMetadata{group.Name, t.Name()})
			}
		}
	}
	return result, nil
}

// Use the same A2A skill-to-tool generator as scoped Chat, but only persisted
// agent cards. In particular, never initialize a manager (which fetches cards).
func botChatCachedA2AMetadata(ctx context.Context, services *store.Services) ([]botChatToolMetadata, error) {
	merged := map[string]store.A2AAgent{}
	for _, tier := range []store.A2AAgentStore{services.PlatformA2AAgents, services.A2AAgents, services.TeamA2AAgents} {
		if tier == nil {
			continue
		}
		agents, err := tier.List(ctx)
		if err != nil {
			return nil, fmt.Errorf("Bot Chat A2A config: %w", err)
		}
		for _, entry := range agents {
			merged[entry.Name] = entry
		}
	}
	var result []botChatToolMetadata
	for name, entry := range merged {
		if !entry.IsEnabled() {
			continue
		}
		if entry.Timeout != "" {
			if _, err := time.ParseDuration(entry.Timeout); err != nil {
				return nil, fmt.Errorf("Bot Chat A2A %q timeout: %w", name, err)
			}
		}
		if len(entry.CachedCard) == 0 {
			continue
		}
		var card *a2a.AgentCard
		if err := json.Unmarshal(entry.CachedCard, &card); err != nil {
			return nil, fmt.Errorf("Bot Chat A2A %q cached card: %w", name, err)
		}
		if card == nil {
			continue // JSON null contributes no tools, matching cached execution.
		}
		// Apply the same pure interface validation as Client.ApplyAgentCard,
		// without creating a client or resolving credentials for metadata.
		if _, err := card.SelectCompatibleInterface(); err != nil {
			return nil, fmt.Errorf("Bot Chat A2A %q cached card interface: %w", name, err)
		}
		for _, t := range a2aclient.GenerateTools(name, card, nil) {
			result = append(result, botChatToolMetadata{"a2a", t.Name()})
		}
	}
	return result, nil
}
