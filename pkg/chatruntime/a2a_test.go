package chatruntime

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/SAP/astonish/pkg/store"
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

type failingA2AStore struct{ unavailableA2AStore }

func (failingA2AStore) List(context.Context) ([]store.A2AAgent, error) {
	return nil, errors.New("db down")
}

func offlineA2AServer(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "offline", http.StatusServiceUnavailable) }))
	t.Cleanup(server.Close)
	return server
}

func TestStrictA2AToolsSkipsUnavailableOptionalCard(t *testing.T) {
	server := offlineA2AServer(t)
	enabled := true
	svc := &store.Services{A2AAgents: unavailableA2AStore{agent: store.A2AAgent{Name: "SCI Autonomous Operation", URL: server.URL, Enabled: &enabled}}}
	tools, err := strictA2ATools(t.Context(), svc, nil)
	if err != nil || len(tools) != 0 {
		t.Fatalf("optional unavailable A2A card broke scoped Chat construction: tools=%d err=%v", len(tools), err)
	}
}

// A bare number of seconds ("300") is accepted instead of failing Chat.
func TestStrictA2AToolsAcceptsBareSecondsTimeout(t *testing.T) {
	server := offlineA2AServer(t)
	enabled := true
	svc := &store.Services{A2AAgents: unavailableA2AStore{agent: store.A2AAgent{Name: "cronus_maillog_RCA", URL: server.URL, Enabled: &enabled, Timeout: "300"}}}
	if _, err := strictA2ATools(t.Context(), svc, nil); err != nil {
		t.Fatalf("bare-seconds A2A timeout broke scoped Chat construction: %v", err)
	}
}

// One malformed agent setting disables only that agent, not Chat for the scope.
func TestStrictA2AToolsSkipsAgentWithInvalidTimeout(t *testing.T) {
	server := offlineA2AServer(t)
	enabled := true
	svc := &store.Services{A2AAgents: unavailableA2AStore{agent: store.A2AAgent{Name: "bad", URL: server.URL, Enabled: &enabled, Timeout: "five minutes"}}}
	tools, err := strictA2ATools(t.Context(), svc, nil)
	if err != nil || len(tools) != 0 {
		t.Fatalf("invalid A2A timeout broke scoped Chat construction: tools=%d err=%v", len(tools), err)
	}
}

// A store read failure stays fail-closed: the scope itself cannot be trusted.
func TestStrictA2AToolsFailsClosedOnStoreError(t *testing.T) {
	svc := &store.Services{A2AAgents: failingA2AStore{}}
	if _, err := strictA2ATools(t.Context(), svc, nil); err == nil {
		t.Fatal("expected A2A store read failure to fail scoped Chat construction")
	}
}
