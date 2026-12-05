package chatruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"google.golang.org/adk/tool"

	"github.com/SAP/astonish/pkg/a2a"
	"github.com/SAP/astonish/pkg/a2aclient"
	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
)

func strictA2ATools(ctx context.Context, s *store.Services, resolver credentials.CredentialResolver) ([]tool.Tool, error) {
	if _, botRun := execution.BotRunIdentityFromContext(ctx); botRun {
		return cachedBotA2ATools(ctx, s, resolver)
	}
	merged := map[string]a2aclient.A2AAgentConfig{}
	for _, tier := range []store.A2AAgentStore{s.PlatformA2AAgents, s.A2AAgents, s.TeamA2AAgents} {
		if tier == nil {
			continue
		}
		agents, err := tier.List(ctx)
		if err != nil {
			return nil, fmt.Errorf("scoped A2A config: %w", err)
		}
		for _, a := range agents {
			// A disabled higher-tier entry must suppress the inherited agent.
			if !a.IsEnabled() {
				delete(merged, a.Name)
				continue
			}
			timeout := 30 * time.Second
			if a.Timeout != "" {
				timeout, err = time.ParseDuration(a.Timeout)
				if err != nil {
					return nil, fmt.Errorf("A2A %q timeout: %w", a.Name, err)
				}
			}
			merged[a.Name] = a2aclient.A2AAgentConfig{Name: a.Name, URL: a.URL, CredentialName: a.CredentialName, AuthType: a.AuthType, Enabled: a.Enabled, Headers: a.Headers, Timeout: timeout}
		}
	}
	if len(merged) == 0 {
		return nil, nil
	}
	mgr := a2aclient.NewManager(&a2aclient.A2AClientConfig{Agents: merged})
	mgr.SetCredentialResolver(resolver)
	if err := mgr.Initialize(ctx); err != nil {
		return nil, fmt.Errorf("scoped A2A initialization: %w", err)
	}
	var tools []tool.Tool
	for name := range merged {
		card, err := mgr.GetAgentCard(name)
		if err != nil {
			continue // optional discovery: explicit invocation has no tool to select
		}
		client, err := mgr.GetClient(name)
		if err != nil {
			continue
		}
		for _, t := range a2aclient.GenerateTools(name, card, client) {
			tools = append(tools, a2aclient.ToADKTool(t))
		}
	}
	return tools, nil
}

// cachedBotA2ATools mirrors launcher.botChatCachedA2ATools' persisted-card
// catalog and precedence, but binds clients for execution. Bot construction must
// never discover cards: live discovery could change the authorized tool schema.
func cachedBotA2ATools(ctx context.Context, s *store.Services, resolver credentials.CredentialResolver) ([]tool.Tool, error) {
	merged := map[string]store.A2AAgent{}
	for _, tier := range []store.A2AAgentStore{s.PlatformA2AAgents, s.A2AAgents, s.TeamA2AAgents} {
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
	var tools []tool.Tool
	for name, entry := range merged {
		if !entry.IsEnabled() {
			continue
		}
		timeout := 30 * time.Second
		if entry.Timeout != "" {
			var err error
			timeout, err = time.ParseDuration(entry.Timeout)
			if err != nil {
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
			continue // JSON null produces no metadata tools either.
		}
		client := a2aclient.NewClient(a2aclient.A2AAgentConfig{
			Name: name, URL: entry.URL, CredentialName: entry.CredentialName,
			AuthType: entry.AuthType, Enabled: entry.Enabled, Headers: entry.Headers, Timeout: timeout,
		}, resolver)
		if err := client.ApplyAgentCard(card); err != nil {
			return nil, fmt.Errorf("Bot Chat A2A %q cached card interface: %w", name, err)
		}
		for _, t := range a2aclient.GenerateTools(name, card, client) {
			tools = append(tools, a2aclient.ToADKTool(t))
		}
	}
	return tools, nil
}
