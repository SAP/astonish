package launcher

import (
	"context"
	"encoding/json"
	"iter"
	"testing"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

// codeRuntimeOwner is the minimal authenticated owner a Studio runtime test
// needs: one principal and an empty scoped service container.
type codeRuntimeOwner struct {
	req      struct{ Principal execution.Principal }
	services *store.Services
}

func newCodeRuntimeOwner(t *testing.T) *codeRuntimeOwner {
	t.Helper()
	f := &codeRuntimeOwner{services: &store.Services{}}
	f.req.Principal = execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: uuid.NewString(), OrgSlug: "owner-org", TeamSlug: "owner-team", Authenticated: true}
	return f
}

type catalogueClient struct {
	calls   int
	session string
}

func (*catalogueClient) BindSession(string)       {}
func (*catalogueClient) EnsureReady(string) error { return nil }
func (c *catalogueClient) Call(id, n string, a map[string]any) (json.RawMessage, error) {
	c.calls++
	c.session = id
	return json.RawMessage(`{"result":"ok"}`), nil
}

type productionCapabilityPool struct {
	sandbox.ToolNodePool
	backend sandbox.Backend
	client  sandbox.ToolNodeClient
}

func (p productionCapabilityPool) GetBackend() sandbox.Backend               { return p.backend }
func (p productionCapabilityPool) GetOrCreate(string) sandbox.ToolNodeClient { return p.client }
func (p productionCapabilityPool) SetSessionScope(string, string, string)    {}

type scriptedTestModel struct {
	calls    int
	contexts []context.Context
	requests []*model.LLMRequest
}

func (*scriptedTestModel) Name() string { return "pinned-model" }
func (m *scriptedTestModel) GenerateContent(ctx context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		m.calls++
		m.contexts = append(m.contexts, ctx)
		m.requests = append(m.requests, req)
		yield(&model.LLMResponse{Content: genai.NewContentFromText("controlled result", "model"), TurnComplete: true}, nil)
	}
}
