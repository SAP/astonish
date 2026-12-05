package launcher

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/adk/model"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
)

// Work/skill extensions are absent from the minimal catalog fixture. Exercise
// their actual schema wrapper across repeated model preparation turns.
func TestOptionalSchemaDeclarationGuardAmplification(t *testing.T) {
	f := newBotFactoryFixture(t)
	checks := 0
	b := &botFactoryBinding{owner: store.WithServices(f.ctx, f.services), req: f.req, verifyIsolation: func(context.Context) error { checks++; return nil }}
	binding := &chatRuntimeBinding{hooks: ChatRuntimeHooks{Context: botSharedBinding{b}}}
	ctx := botFactoryToolContext{base: f.ctx}
	for turn := 0; turn < 10; turn++ {
		req := &model.LLMRequest{}
		for i := 0; i < 8; i++ {
			local, err := functiontool.New(functiontool.Config{Name: fmt.Sprintf("optional_%d", i)}, func(tool.Context, struct{}) (map[string]any, error) { t.Fatal("packing ran handler"); return nil, nil })
			if err != nil {
				t.Fatal(err)
			}
			optional, err := newBotOptionalSchemaTool(local, b, true)
			if err != nil {
				t.Fatal(err)
			}
			wrapped := &chatRuntimeTool{chatRuntimeRunnable: optional.(chatRuntimeRunnable), binding: binding}
			if err := wrapped.ProcessRequest(ctx, req); err != nil {
				t.Fatal(err)
			}
			if req.Tools[wrapped.Name()] != wrapped {
				t.Fatal("dispatch guard receiver lost")
			}
		}
	}
	if checks != 0 {
		t.Fatalf("optional schema packing repeated %d live checks", checks)
	}
	// Packing purity is not execution authority: revoke after declaration and
	// ensure the unchanged optional Run guard stops before validation/handler.
	denied := errors.New("revoked after declaration")
	b.verifyIsolation = func(context.Context) error { checks++; return denied }
	local, err := functiontool.New(functiontool.Config{Name: "optional_revoked"}, func(tool.Context, struct{}) (map[string]any, error) {
		t.Fatal("revoked optional handler ran")
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	optional, err := newBotOptionalSchemaTool(local, b, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := optional.(chatRuntimeRunnable).Run(ctx, map[string]any{}); !errors.Is(err, denied) {
		t.Fatalf("Run revocation = %v", err)
	}
}

func TestPureOptionalAndProtectedSourcesStayClosed(t *testing.T) {
	local, err := functiontool.New(functiontool.Config{Name: "pure"}, func(tool.Context, struct{}) (map[string]any, error) { return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	unknown := &runtimeLifetimeTool{chatRuntimeRunnable: local.(chatRuntimeRunnable), check: func(context.Context) {}}
	for _, source := range []chatRuntimeRunnable{local.(chatRuntimeRunnable), unknown} {
		for _, target := range []tool.Tool{&botOptionalSchemaTool{botRunnableTool: source}, &agent.ProtectedTool{Tool: source}} {
			if got := pureToolDeclaration(target); got != (source != unknown) {
				t.Fatalf("%T source=%T pure=%t", target, source, got)
			}
		}
	}
	if pureToolDeclaration((*botOptionalSchemaTool)(nil)) || pureToolDeclaration((*agent.ProtectedTool)(nil)) {
		t.Fatal("nil adapter trusted")
	}
}
