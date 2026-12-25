package chatruntime

import (
	"context"
	"errors"
	"testing"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/store"
)

var strictStoreError = errors.New("scoped store offline")

type brokenMCP struct {
	store.MCPServerStore
	cache bool
}

func (s brokenMCP) List(context.Context) ([]store.MCPServer, error) {
	if s.cache {
		return []store.MCPServer{{Name: "remote", URL: "https://example.invalid"}}, nil
	}
	return nil, strictStoreError
}
func (s brokenMCP) Get(context.Context, string) (*store.MCPServer, error) {
	return nil, strictStoreError
}

type brokenSkills struct{ store.SkillStore }

func (brokenSkills) LoadAll(context.Context) ([]store.Skill, error) { return nil, strictStoreError }

type brokenSettings struct{ store.SettingsStore }

func (brokenSettings) Get(context.Context) (*store.TeamSettings, error) { return nil, strictStoreError }

type brokenA2A struct{ store.A2AAgentStore }

func (brokenA2A) List(context.Context) ([]store.A2AAgent, error) { return nil, strictStoreError }

func TestStrictScopedStoreErrors(t *testing.T) {
	for name, svc := range map[string]*store.Services{
		"mcp-config": {TeamMCPServers: brokenMCP{}}, "mcp-cache": {TeamMCPServers: brokenMCP{cache: true}},
		"skills": {TeamSkills: brokenSkills{}}, "settings": {Settings: brokenSettings{}}, "a2a": {TeamA2AAgents: brokenA2A{}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := BuildScopedChatRuntimeInputs(context.Background(), BuildOptions{Principal: testPrincipal(), Services: svc, ResourceScope: ResourceScopeTeam})
			if !errors.Is(err, strictStoreError) {
				t.Fatalf("strict lost store failure: %v", err)
			}
			_, err = Build(context.Background(), BuildOptions{Principal: testPrincipal(), Services: svc, ResourceScope: ResourceScopeTeam, FallbackPolicy: FallbackAllowed, MCPConfig: &config.MCPConfig{}})
			if err != nil {
				t.Fatalf("legacy rejected permissive fallback: %v", err)
			}
		})
	}
}

func TestStrictCachedToolsParser(t *testing.T) {
	if _, err := ParseCachedToolsJSONBytes([]byte("bad")); err == nil {
		t.Fatal("malformed cache accepted")
	}
	entries, err := ParseCachedToolsJSONBytes([]byte(`[{"name":"test","inputSchema":{"type":"object"}}]`))
	if err != nil || len(entries) != 1 || entries[0].Name != "test" {
		t.Fatalf("%v %v", entries, err)
	}
}
