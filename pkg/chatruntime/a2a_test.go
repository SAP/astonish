package chatruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/a2a"
	"github.com/SAP/astonish/pkg/a2aclient"
	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/adk/tool"
	"google.golang.org/genai"
)

type unavailableA2AStore struct{ agent store.A2AAgent }

func (s unavailableA2AStore) List(context.Context) ([]store.A2AAgent, error) {
	return []store.A2AAgent{s.agent}, nil
}
func (unavailableA2AStore) Get(context.Context, string) (*store.A2AAgent, error) { return nil, nil }
func (unavailableA2AStore) Save(context.Context, *store.A2AAgent) error          { return nil }
func (unavailableA2AStore) Delete(context.Context, string) error                 { return nil }
func (unavailableA2AStore) UpdateCachedCard(context.Context, string, json.RawMessage, json.RawMessage) error {
	return nil
}

func TestBotA2AToolsCachedSchemaWithoutDiscovery(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		http.Error(w, "discovery must not run", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	for _, card := range []a2a.AgentCard{
		{Name: "remote", Description: "Generic cached agent"},
		{Name: "remote", Description: "Cached skill agent", Skills: []a2a.Skill{{ID: "cached-skill", Name: "Cached skill", Description: "Cached description"}}},
	} {
		t.Run(card.Description, func(t *testing.T) {
			cached, err := json.Marshal(card)
			if err != nil {
				t.Fatal(err)
			}
			svc := &store.Services{TeamA2AAgents: unavailableA2AStore{agent: store.A2AAgent{Name: "remote", URL: server.URL, CachedCard: cached}}}
			ctx := execution.WithBotRunIdentity(t.Context(), execution.BotRunIdentity{})
			got, err := strictA2ATools(ctx, svc, nil)
			if err != nil {
				t.Fatal(err)
			}
			// Launcher metadata uses this same generator with a nil client.
			want := a2aclient.GenerateTools("remote", &card, nil)
			if len(got) != len(want) {
				t.Fatalf("cached tools = %d, want %d", len(got), len(want))
			}
			for i := range want {
				expected := a2aclient.ToADKTool(want[i]).(interface {
					Declaration() *genai.FunctionDeclaration
				}).Declaration()
				actual := got[i].(interface {
					Declaration() *genai.FunctionDeclaration
				}).Declaration()
				if !reflect.DeepEqual(actual, expected) {
					t.Fatalf("execution declaration differs from cached metadata: got %+v, want %+v", actual, expected)
				}
			}
		})
	}
	if requests.Load() != 0 {
		t.Fatalf("Bot construction performed %d discovery requests", requests.Load())
	}
}

func TestBotA2AToolsCachedPrecedenceAndFailure(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_ = json.NewEncoder(w).Encode(a2a.AgentCard{Name: "live", Skills: []a2a.Skill{{ID: "live"}}})
	}))
	defer server.Close()
	disabled := false
	base := store.A2AAgent{Name: "remote", URL: server.URL, CachedCard: json.RawMessage(`{"skills":[{"id":"platform"}]}`)}
	for _, tc := range []struct {
		name      string
		org, team *store.A2AAgent
		want      string
		wantErr   string
	}{
		{name: "platform cached", want: "a2a_remote_platform"},
		{name: "org overrides platform", org: &store.A2AAgent{Name: "remote", CachedCard: json.RawMessage(`{"skills":[{"id":"org"}]}`)}, want: "a2a_remote_org"},
		{name: "team overrides org", org: &store.A2AAgent{Name: "remote", CachedCard: json.RawMessage(`{"skills":[{"id":"org"}]}`)}, team: &store.A2AAgent{Name: "remote", CachedCard: json.RawMessage(`{"skills":[{"id":"team"}]}`)}, want: "a2a_remote_team"},
		{name: "uncached override suppresses inherited card", team: &store.A2AAgent{Name: "remote", URL: server.URL}},
		{name: "disabled override suppresses inherited card", team: &store.A2AAgent{Name: "remote", Enabled: &disabled, Timeout: "invalid", CachedCard: json.RawMessage(`{`)}},
		{name: "disabled org can be reenabled by team", org: &store.A2AAgent{Name: "remote", Enabled: &disabled}, team: &store.A2AAgent{Name: "remote", CachedCard: json.RawMessage(`{"skills":[{"id":"team"}]}`)}, want: "a2a_remote_team"},
		{name: "overridden malformed platform ignored", org: &store.A2AAgent{Name: "remote", Timeout: "invalid", CachedCard: json.RawMessage(`{`)}, team: &store.A2AAgent{Name: "remote", CachedCard: json.RawMessage(`{"skills":[{"id":"team"}]}`)}, want: "a2a_remote_team"},
		{name: "malformed cached card", team: &store.A2AAgent{Name: "remote", CachedCard: json.RawMessage(`{`)}, wantErr: "cached card"},
		{name: "invalid timeout even without card", team: &store.A2AAgent{Name: "remote", Timeout: "invalid"}, wantErr: "timeout"},
		{name: "null cached card is absent", team: &store.A2AAgent{Name: "remote", CachedCard: json.RawMessage(`null`)}},
		{name: "incompatible card fails closed", team: &store.A2AAgent{Name: "remote", CachedCard: json.RawMessage(`{"supportedInterfaces":[{"protocolBinding":"GRPC"}]}`)}, wantErr: "interface"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &store.Services{PlatformA2AAgents: unavailableA2AStore{agent: base}}
			if tc.org != nil {
				svc.A2AAgents = unavailableA2AStore{agent: *tc.org}
			}
			if tc.team != nil {
				svc.TeamA2AAgents = unavailableA2AStore{agent: *tc.team}
			}
			ctx := execution.WithBotRunIdentity(t.Context(), execution.BotRunIdentity{})
			got, err := strictA2ATools(ctx, svc, nil)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || len(got) != 0 {
					t.Fatalf("tools=%v error=%v, want fail closed with %q", got, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == "" {
				if len(got) != 0 {
					t.Fatalf("unexpected tools: %v", got)
				}
			} else if len(got) != 1 || got[0].Name() != tc.want {
				t.Fatalf("tools=%v, want %s", got, tc.want)
			}
		})
	}
	if requests.Load() != 0 {
		t.Fatalf("Bot construction performed %d discovery requests", requests.Load())
	}
}

type botA2ACredentialResolver struct{ calls atomic.Int32 }

func (*botA2ACredentialResolver) Get(string) *credentials.Credential { return nil }
func (r *botA2ACredentialResolver) Resolve(name string) (string, string, error) {
	r.calls.Add(1)
	if name != "tenant-agent" {
		return "", "", fmt.Errorf("unexpected credential %q", name)
	}
	return "Authorization", "Bearer tenant-token", nil
}
func (*botA2ACredentialResolver) Reload() error { return nil }

type botA2AToolContext struct {
	tool.Context
	bound context.Context
}

func (c botA2AToolContext) Deadline() (time.Time, bool) { return c.bound.Deadline() }
func (c botA2AToolContext) Done() <-chan struct{}       { return c.bound.Done() }
func (c botA2AToolContext) Err() error                  { return c.bound.Err() }
func (c botA2AToolContext) Value(key any) any           { return c.bound.Value(key) }

func TestBotA2AToolsInvokesCachedEndpointWithScopedCredentials(t *testing.T) {
	var discovery, invocations atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/cached-rpc" {
			discovery.Add(1)
			http.Error(w, "unexpected discovery or endpoint", http.StatusNotFound)
			return
		}
		invocations.Add(1)
		if r.Header.Get("Authorization") != "Bearer tenant-token" || r.Header.Get("X-Tenant") != "team" {
			t.Errorf("scoped authentication/custom headers missing: %v", r.Header)
		}
		var req a2a.JSONRPCRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		if req.Method != "SendMessage" || r.Header.Get("A2A-Version") != "1.0" {
			t.Errorf("cached protocol not applied: method=%q headers=%v", req.Method, r.Header)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(a2a.JSONRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"task": map[string]any{"id": "cached-task", "status": map[string]any{"state": "TASK_STATE_COMPLETED"}}}})
	}))
	defer server.Close()
	card, err := json.Marshal(a2a.AgentCard{URL: server.URL + "/wrong", SupportedInterfaces: []a2a.AgentInterface{{URL: server.URL + "/cached-rpc", ProtocolBinding: "JSONRPC", ProtocolVersion: "1.0"}}, Skills: []a2a.Skill{{ID: "cached"}}})
	if err != nil {
		t.Fatal(err)
	}
	resolver := &botA2ACredentialResolver{}
	svc := &store.Services{TeamA2AAgents: unavailableA2AStore{agent: store.A2AAgent{Name: "remote", URL: server.URL + "/discovery", CredentialName: "tenant-agent", Headers: map[string]string{"X-Tenant": "team"}, Timeout: "2s", CachedCard: card}}}
	ctx := execution.WithBotRunIdentity(t.Context(), execution.BotRunIdentity{})
	got, err := strictA2ATools(ctx, svc, resolver)
	if err != nil || len(got) != 1 {
		t.Fatalf("cached tool construction: tools=%v err=%v", got, err)
	}
	if discovery.Load() != 0 || invocations.Load() != 0 || resolver.calls.Load() != 0 {
		t.Fatal("construction performed network or credential resolution")
	}
	result, err := got[0].(interface {
		Run(tool.Context, any) (map[string]any, error)
	}).Run(botA2AToolContext{bound: ctx}, map[string]any{"message": "hello"})
	if err != nil || result["status"] != "completed" || result["task_id"] != "cached-task" {
		t.Fatalf("cached invocation result=%v err=%v", result, err)
	}
	if discovery.Load() != 0 || invocations.Load() != 1 || resolver.calls.Load() != 1 {
		t.Fatalf("discovery=%d invocation=%d credential resolutions=%d", discovery.Load(), invocations.Load(), resolver.calls.Load())
	}
}

func TestStrictA2AToolsSkipsUnavailableOptionalCard(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "offline", http.StatusServiceUnavailable) }))
	defer server.Close()
	enabled := true
	svc := &store.Services{A2AAgents: unavailableA2AStore{agent: store.A2AAgent{Name: "SCI Autonomous Operation", URL: server.URL, Enabled: &enabled}}}
	tools, err := strictA2ATools(t.Context(), svc, nil)
	if err != nil || len(tools) != 0 {
		t.Fatalf("optional unavailable A2A card broke scoped Chat construction: tools=%d err=%v", len(tools), err)
	}
}
