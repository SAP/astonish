package launcher

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/adk/model"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
	"google.golang.org/genai"
)

func TestPureDeclarationPackingDoesNotRepeatLiveChecks(t *testing.T) {
	for _, nested := range []bool{false, true} {
		t.Run(fmt.Sprintf("bot_wrapped_%t", nested), func(t *testing.T) {
			f := newBotFactoryFixture(t)
			checks := 0
			b := &botFactoryBinding{owner: store.WithServices(f.ctx, f.services), req: f.req, verifyIsolation: func(context.Context) error { checks++; return nil }}
			binding := &chatRuntimeBinding{hooks: ChatRuntimeHooks{Context: botSharedBinding{b}}}
			ctx := botFactoryToolContext{base: f.ctx}
			request := &model.LLMRequest{}
			for i := 0; i < 300; i++ {
				local, err := functiontool.New(functiontool.Config{Name: fmt.Sprintf("pure_%d", i)}, func(tool.Context, struct{}) (map[string]any, error) {
					t.Fatal("declaration invoked handler")
					return nil, nil
				})
				if err != nil {
					t.Fatal(err)
				}
				if nested {
					local, err = newBotBoundTool(local, b)
					if err != nil {
						t.Fatal(err)
					}
				}
				wrapped, err := binding.wrap(local, nil)
				if err != nil {
					t.Fatal(err)
				}
				if err := wrapped.(chatRuntimeRunnable).ProcessRequest(ctx, request); err != nil {
					t.Fatal(err)
				}
				if request.Tools[wrapped.Name()] != wrapped {
					t.Fatal("executable wrapper lost")
				}
			}
			if checks != 0 {
				t.Fatalf("pure declarations performed %d live isolation checks; want zero", checks)
			}
			if len(request.Tools) != 300 || len(request.Config.Tools) != 1 || len(request.Config.Tools[0].FunctionDeclarations) != 300 {
				t.Fatal("declarations not consolidated")
			}
		})
	}
}

func TestPureDeclarationPackingMatchesNativeProcessor(t *testing.T) {
	local, err := functiontool.New(functiontool.Config{Name: "pure", Description: "fixture", IsLongRunning: true}, func(tool.Context, struct{ Value string }) (map[string]any, error) { return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	wrapped := &chatRuntimeTool{chatRuntimeRunnable: local.(chatRuntimeRunnable), binding: &chatRuntimeBinding{}}
	ctx := botFactoryToolContext{base: t.Context()}
	for _, configured := range []bool{false, true} {
		original, actual := &model.LLMRequest{}, &model.LLMRequest{}
		if configured {
			original.Config = &genai.GenerateContentConfig{Tools: []*genai.Tool{nil, {GoogleSearch: &genai.GoogleSearch{}}, {FunctionDeclarations: []*genai.FunctionDeclaration{}}}}
			actual.Config = &genai.GenerateContentConfig{Tools: []*genai.Tool{nil, {GoogleSearch: &genai.GoogleSearch{}}, {FunctionDeclarations: []*genai.FunctionDeclaration{}}}}
		}
		if err := local.(chatRuntimeRunnable).ProcessRequest(ctx, original); err != nil {
			t.Fatal(err)
		}
		if err := wrapped.ProcessRequest(ctx, actual); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(original.Config, actual.Config) || actual.Tools[local.Name()] != wrapped {
			t.Fatal("packing semantics changed")
		}
		if err := wrapped.ProcessRequest(ctx, actual); err == nil || err.Error() != `duplicate tool: "pure"` {
			t.Fatalf("duplicate = %v", err)
		}
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := wrapped.ProcessRequest(botFactoryToolContext{base: cancelled}, &model.LLMRequest{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation = %v", err)
	}
	if err := wrapped.ProcessRequest(nil, &model.LLMRequest{}); err == nil {
		t.Fatal("nil context accepted")
	}
}

func TestPureDeclarationUnknownProcessorStillGuarded(t *testing.T) {
	denied := errors.New("revoked")
	checks, processed := 0, 0
	local, err := functiontool.New(functiontool.Config{Name: "pure"}, func(tool.Context, struct{}) (map[string]any, error) { return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	unknown := &runtimeLifetimeTool{chatRuntimeRunnable: local.(chatRuntimeRunnable), check: func(context.Context) { processed++ }}
	binding := &chatRuntimeBinding{hooks: ChatRuntimeHooks{Context: runtimeBindingFunc(func(context.Context) (context.Context, error) { checks++; return nil, denied })}}
	wrapped := &chatRuntimeTool{chatRuntimeRunnable: unknown, binding: binding}
	if err := wrapped.ProcessRequest(botFactoryToolContext{base: t.Context()}, &model.LLMRequest{}); !errors.Is(err, denied) {
		t.Fatalf("guard = %v", err)
	}
	if checks != 1 || processed != 0 {
		t.Fatalf("checks=%d processed=%d", checks, processed)
	}
}

func TestPureProposalDeclarationPackingDoesNotRepeatLiveChecks(t *testing.T) {
	f := newBotFactoryFixture(t)
	checks := 0
	b := &botFactoryBinding{owner: store.WithServices(f.ctx, f.services), req: f.req, verifyIsolation: func(context.Context) error { checks++; return nil }}
	local, err := functiontool.New(functiontool.Config{Name: agent.BotProposalCaptureName}, func(tool.Context, struct{}) (map[string]any, error) { return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	local, err = newBotBoundTool(local, b)
	if err != nil {
		t.Fatal(err)
	}
	local, err = agent.NewBotProposalCaptureTool(local)
	if err != nil {
		t.Fatal(err)
	}
	wrapped := &chatRuntimeTool{chatRuntimeRunnable: local.(chatRuntimeRunnable), binding: &chatRuntimeBinding{hooks: ChatRuntimeHooks{Context: botSharedBinding{b}}}}
	request := &model.LLMRequest{}
	if err := wrapped.ProcessRequest(botFactoryToolContext{base: f.ctx}, request); err != nil {
		t.Fatal(err)
	}
	if checks != 0 || request.Tools[wrapped.Name()] != wrapped {
		t.Fatalf("checks=%d executable=%T", checks, request.Tools[wrapped.Name()])
	}
}

func TestPureDeclarationClassificationRejectsPreprocessingAndMalformedTools(t *testing.T) {
	local, err := functiontool.New(functiontool.Config{Name: agent.BotProposalCaptureName}, func(tool.Context, struct{}) (map[string]any, error) { return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	unknown := &runtimeLifetimeTool{chatRuntimeRunnable: local.(chatRuntimeRunnable), check: func(context.Context) {}}
	sealed, err := agent.NewBotProposalCaptureTool(unknown)
	if err != nil {
		t.Fatal(err)
	}
	node := sandbox.NewNodeToolWithPool(local, nil)
	if !pureToolDeclaration(node) {
		t.Fatal("native NodeTool declaration not classified pure")
	}
	for _, candidate := range []tool.Tool{nil, (*botBoundTool)(nil), &botBoundTool{}, unknown, sealed, (*sandbox.NodeTool)(nil), &sandbox.NodeTool{}, sandbox.NewNodeToolWithPool(unknown, nil), sandbox.NewNodeToolWithPool(sealed, nil), &unknownNodeDeclarationTool{NodeTool: node}} {
		if pureToolDeclaration(candidate) {
			t.Fatalf("unproven processor %T classified pure", candidate)
		}
	}
}

type unknownNodeDeclarationTool struct{ *sandbox.NodeTool }

type observedNodeDeclarationTool struct {
	chatRuntimeRunnable
	declarations *int
}

func (t *observedNodeDeclarationTool) Declaration() *genai.FunctionDeclaration {
	*t.declarations++
	return t.chatRuntimeRunnable.Declaration()
}

func TestPureNodeDeclarationPackingAndUnknownSourceGuard(t *testing.T) {
	local, err := functiontool.New(functiontool.Config{Name: "node_pure"}, func(tool.Context, struct{}) (map[string]any, error) { return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	f := newBotFactoryFixture(t)
	checks := 0
	b := &botFactoryBinding{owner: store.WithServices(f.ctx, f.services), req: f.req, verifyIsolation: func(context.Context) error { checks++; return nil }}
	for _, nested := range []bool{false, true} {
		var source tool.Tool = sandbox.NewNodeToolWithPool(local, nil)
		if nested {
			source, err = newBotBoundTool(source, b)
			if err != nil {
				t.Fatal(err)
			}
		}
		wrapped := &chatRuntimeTool{chatRuntimeRunnable: source.(chatRuntimeRunnable), binding: &chatRuntimeBinding{hooks: ChatRuntimeHooks{Context: botSharedBinding{b}}}}
		request := &model.LLMRequest{}
		if err := wrapped.ProcessRequest(botFactoryToolContext{base: f.ctx}, request); err != nil {
			t.Fatal(err)
		}
		if checks != 0 || request.Tools[wrapped.Name()] != wrapped {
			t.Fatalf("checks=%d executable=%T", checks, request.Tools[wrapped.Name()])
		}
	}
	declarations := 0
	unknown := &observedNodeDeclarationTool{chatRuntimeRunnable: local.(chatRuntimeRunnable), declarations: &declarations}
	denied := errors.New("revoked")
	binding := &chatRuntimeBinding{hooks: ChatRuntimeHooks{Context: runtimeBindingFunc(func(context.Context) (context.Context, error) { checks++; return nil, denied })}}
	wrapped := &chatRuntimeTool{chatRuntimeRunnable: sandbox.NewNodeToolWithPool(unknown, nil), binding: binding}
	if err := wrapped.ProcessRequest(botFactoryToolContext{base: t.Context()}, &model.LLMRequest{}); !errors.Is(err, denied) {
		t.Fatalf("unknown source guard = %v", err)
	}
	if checks != 1 || declarations != 0 {
		t.Fatalf("checks=%d declarations=%d", checks, declarations)
	}
}

func TestPureDeclarationRevocationBeforeModelAndEffect(t *testing.T) {
	for _, mode := range []string{"lease", "isolation", "between_model_checks"} {
		t.Run(mode, func(t *testing.T) {
			f := newBotFactoryFixture(t)
			revoked := false
			checks, effects := 0, 0
			b := &botFactoryBinding{owner: store.WithServices(f.ctx, f.services), req: f.req, verifyIsolation: func(context.Context) error {
				checks++
				if revoked {
					return store.ErrBotForbidden
				}
				if mode == "between_model_checks" {
					revoked = true
				}
				return nil
			}}
			local, err := functiontool.New(functiontool.Config{Name: "pure"}, func(tool.Context, struct{}) (map[string]any, error) { effects++; return nil, nil })
			if err != nil {
				t.Fatal(err)
			}
			wrapped := &chatRuntimeTool{chatRuntimeRunnable: local.(chatRuntimeRunnable), binding: &chatRuntimeBinding{hooks: ChatRuntimeHooks{Context: botSharedBinding{b}}}}
			ctx := botFactoryToolContext{base: f.ctx}
			request := &model.LLMRequest{}
			if err := wrapped.ProcessRequest(ctx, request); err != nil {
				t.Fatal(err)
			}
			if checks != 0 {
				t.Fatal("declaration ran live guard")
			}
			if mode == "lease" {
				f.req.Run.Lease.Fence++
			} else if mode == "isolation" {
				revoked = true
			}
			raw := &botFactoryTestModel{}
			llm := &botFactoryLLM{LLM: raw, binding: b, researchOnly: true}
			denied := false
			for _, err := range llm.GenerateContent(f.ctx, request, false) {
				if err != nil {
					denied = true
				}
			}
			if !denied || raw.calls != 0 {
				t.Fatalf("denied=%t provider calls=%d", denied, raw.calls)
			}
			if _, err := wrapped.Run(ctx, map[string]any{}); err == nil {
				t.Fatal("revoked effect accepted")
			}
			if effects != 0 {
				t.Fatal("revoked handler ran")
			}
		})
	}
}
