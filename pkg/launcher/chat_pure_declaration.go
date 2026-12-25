package launcher

import (
	"context"
	"fmt"
	"reflect"
	"strings"

	"github.com/SAP/astonish/pkg/a2aclient"
	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/tools"
	"google.golang.org/adk/tool"
)

func pureToolDeclarationObserved(t tool.Tool, depth int, observe func(string, bool)) (pure bool) {
	if observe != nil {
		defer func() { observe(fmt.Sprintf("%T", t), pure) }()
	}
	// Refuse malformed cycles without calling any tool methods.
	if depth > 64 || t == nil {
		return false
	}
	inner := func(source tool.Tool) bool { return pureToolDeclarationObserved(source, depth+1, observe) }
	switch concrete := t.(type) {
	case *chatRuntimeTool:
		if concrete == nil || concrete.binding == nil || concrete.binding.hooks.Context != nil {
			return false
		}
		return inner(concrete.chatRuntimeRunnable)
	case *scopedChatFlowTool:
		return concrete != nil && inner(concrete.chatRuntimeRunnable)
	}
	if source, ok := tools.PureDeclarationSource(t); ok {
		return inner(source)
	}
	if source, ok := agent.PureDeclarationSource(t); ok {
		return inner(source)
	}
	if node, ok := t.(*sandbox.NodeTool); ok {
		// Only the exact proxy is trusted: its packing has no sandbox effects,
		// but Declaration/Name still dispatch to the underlying tool.
		return node != nil && inner(node.Tool)
	}
	if agent.IsPureDeclarationTool(t) || a2aclient.IsPureDeclarationTool(t) {
		return true
	}
	typ := reflect.TypeOf(t)
	return typ.Kind() == reflect.Pointer && !reflect.ValueOf(t).IsNil() &&
		typ.Elem().PkgPath() == "google.golang.org/adk/tool/functiontool" &&
		strings.HasPrefix(typ.Elem().Name(), "functionTool[")
}

// pureToolsetDeclaration recognizes only context-free catalog filters and
// cached MCP enumerators; a user-implementable metadata-only claim is not proof.
func pureToolsetDeclaration(ts tool.Toolset) bool {
	for depth := 0; depth < 64; depth++ {
		if filtered, ok := ts.(*chatCatalogFilteredToolset); ok {
			if filtered == nil {
				return false
			}
			ts = filtered.Toolset
			continue
		}
		return agent.IsPureDeclarationToolset(ts)
	}
	return false
}

// Pure processors do not receive bound capabilities at all. Cancellation still
// fences packing. Unknown context
// hooks keep their full Bind contract even for a pure tool.
func (b *chatRuntimeBinding) pureDeclarationContext(ctx context.Context) (bool, error) {
	if err := ctx.Err(); err != nil {
		return true, err
	}
	if b.hooks.Context == nil {
		return true, nil
	}
	return false, nil
}
