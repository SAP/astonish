package launcher

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
)

func TestChatDeclarationObserverLocalNestedTypes(t *testing.T) {
	local, err := functiontool.New(functiontool.Config{Name: "secret_tool_payload"}, func(tool.Context, struct{}) (map[string]any, error) { t.Fatal("handler called"); return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	wrapper := &botOptionalSchemaTool{botRunnableTool: local.(botRunnableTool)}
	var names []string
	ctx := WithChatDeclarationObserver(t.Context(), func(name string, pure bool) {
		if !pure {
			t.Fatalf("pure processor rejected: %s", name)
		}
		names = append(names, name)
	})
	owner := copyChatConstructionObserver(context.Background(), ctx)
	observe, ok := owner.Value(chatDeclarationObserverKey{}).(func(string, bool))
	if !ok {
		t.Fatal("observer not copied to owner")
	}
	if !pureToolDeclarationObserved(wrapper, 0, observe) {
		t.Fatal("pure wrapper rejected")
	}
	want := []string{fmt.Sprintf("%T", local), "*launcher.botOptionalSchemaTool"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("types=%v want=%v", names, want)
	}
	if context.Background().Value(chatDeclarationObserverKey{}) != nil {
		t.Fatal("observer escaped context")
	}
	unknown := &declarationUnknownWrapper{botRunnableTool: local.(botRunnableTool)}
	var rejected []string
	if pureToolDeclarationObserved(&botTaskTool{botRunnableTool: unknown}, 0, func(name string, pure bool) {
		if pure {
			t.Fatal("unknown source marked pure")
		}
		rejected = append(rejected, name)
	}) {
		t.Fatal("unknown processor trusted")
	}
	if !reflect.DeepEqual(rejected, []string{"*launcher.declarationUnknownWrapper", "*launcher.botTaskTool"}) {
		t.Fatalf("rejected nested identities=%v", rejected)
	}
}
