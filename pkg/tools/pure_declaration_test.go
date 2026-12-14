package tools

import (
	"google.golang.org/adk/tool"
	"testing"
)

type unknownFileDeclarationWrapper struct{ *fileArgumentTool }

func TestPureDeclarationSourceClosedWrappers(t *testing.T) {
	var source tool.Tool = &fileRequestDispatchSpy{}
	for _, wrapper := range []tool.Tool{&fileArgumentTool{Tool: source}, &scopedBotControlTool{Tool: source}, &unconfiguredEmailTool{Tool: source}} {
		got, ok := PureDeclarationSource(wrapper)
		if !ok || got != source {
			t.Fatalf("%T source=%T ok=%t", wrapper, got, ok)
		}
	}
	for _, wrapper := range []tool.Tool{nil, (*fileArgumentTool)(nil), (*scopedBotControlTool)(nil), (*unconfiguredEmailTool)(nil), &unknownFileDeclarationWrapper{&fileArgumentTool{Tool: source}}, source} {
		if _, ok := PureDeclarationSource(wrapper); ok {
			t.Fatalf("unknown %T trusted", wrapper)
		}
	}
}
