package tools

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/adk/agent"
	"google.golang.org/adk/memory"
	"google.golang.org/adk/session"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/toolconfirmation"
	"google.golang.org/genai"
)

// ---------------------------------------------------------------------------
// Test helpers: in-memory FlowStore and minimal tool.Context mock
// ---------------------------------------------------------------------------

// memFlowStore is a minimal in-memory implementation of store.FlowStore for tests.
type memFlowStore struct {
	mu    sync.Mutex
	flows map[string]string // name -> yaml content
	types map[string]string // name -> flow type (parsed from yaml)
}

func newMemFlowStore() *memFlowStore {
	return &memFlowStore{
		flows: make(map[string]string),
		types: make(map[string]string),
	}
}

func (m *memFlowStore) ListAllFlows(_ context.Context) []store.FlowSummary {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []store.FlowSummary
	for name := range m.flows {
		out = append(out, m.flowSummary(name))
	}
	return out
}

func (m *memFlowStore) ListFlowsByType(_ context.Context, types []string) []store.FlowSummary {
	m.mu.Lock()
	defer m.mu.Unlock()
	typeSet := make(map[string]bool, len(types))
	for _, t := range types {
		typeSet[t] = true
	}
	var out []store.FlowSummary
	for name := range m.flows {
		if typeSet[m.types[name]] {
			out = append(out, m.flowSummary(name))
		}
	}
	return out
}

func (m *memFlowStore) GetFlow(_ context.Context, name string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if yaml, ok := m.flows[name]; ok {
		return yaml, nil
	}
	return "", fmt.Errorf("flow %q not found", name)
}

func (m *memFlowStore) SaveFlow(_ context.Context, name string, yamlContent string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.flows[name] = yamlContent
	// Extract type from YAML (crude but sufficient for tests).
	for _, line := range strings.Split(yamlContent, "\n") {
		if strings.HasPrefix(line, "type:") {
			m.types[name] = strings.TrimSpace(strings.TrimPrefix(line, "type:"))
			break
		}
	}
	return nil
}

func (m *memFlowStore) DeleteFlow(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.flows[name]; !ok {
		return fmt.Errorf("flow %q not found", name)
	}
	delete(m.flows, name)
	delete(m.types, name)
	return nil
}

func (m *memFlowStore) GetTaps(_ context.Context) []store.FlowTap { return nil }
func (m *memFlowStore) AddTap(_ context.Context, _ string, _ string) (string, error) {
	return "", nil
}
func (m *memFlowStore) RemoveTap(_ context.Context, _ string) error { return nil }
func (m *memFlowStore) GetStoreDir(_ context.Context) string        { return "" }

// flowSummary builds a FlowSummary from stored data (must hold lock).
func (m *memFlowStore) flowSummary(name string) store.FlowSummary {
	yaml := m.flows[name]
	summary := store.FlowSummary{
		Name: name,
		Type: m.types[name],
	}
	// Extract description and suite from YAML.
	for _, line := range strings.Split(yaml, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "description:") {
			summary.Description = strings.TrimSpace(strings.TrimPrefix(line, "description:"))
		}
		if strings.HasPrefix(line, "suite:") {
			summary.Suite = strings.TrimSpace(strings.TrimPrefix(line, "suite:"))
		}
	}
	return summary
}

// mockToolCtx is a minimal implementation of tool.Context for unit tests.
// It delegates context.Context methods to a wrapped context and stubs all
// ADK-specific methods.
type mockToolCtx struct {
	context.Context
}

var _ tool.Context = (*mockToolCtx)(nil)

func (m *mockToolCtx) UserContent() *genai.Content          { return nil }
func (m *mockToolCtx) InvocationID() string                 { return "test" }
func (m *mockToolCtx) AgentName() string                    { return "test" }
func (m *mockToolCtx) ReadonlyState() session.ReadonlyState { return nil }
func (m *mockToolCtx) UserID() string                       { return "" }
func (m *mockToolCtx) AppName() string                      { return "" }
func (m *mockToolCtx) SessionID() string                    { return "" }
func (m *mockToolCtx) Branch() string                       { return "" }
func (m *mockToolCtx) Artifacts() agent.Artifacts           { return nil }
func (m *mockToolCtx) State() session.State                 { return nil }
func (m *mockToolCtx) FunctionCallID() string               { return "" }
func (m *mockToolCtx) Actions() *session.EventActions       { return nil }
func (m *mockToolCtx) SearchMemory(_ context.Context, _ string) (*memory.SearchResponse, error) {
	return nil, nil
}
func (m *mockToolCtx) ToolConfirmation() *toolconfirmation.ToolConfirmation { return nil }
func (m *mockToolCtx) RequestConfirmation(_ string, _ any) error            { return nil }
