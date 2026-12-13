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

// pureToolDeclaration recognizes processors, not tool names or claimed safety
// interfaces. ADK v1.9 functionTool.ProcessRequest is exactly PackTool: it reads
// immutable schemas/config and registers its receiver without consulting context.
// The unexported generic type cannot be named in a Go type switch; its package-
// qualified concrete type identity excludes custom implementations and wrappers.
// Keep this allowlist closed when upgrading ADK or adding preprocessing wrappers.
func pureToolDeclaration(t tool.Tool) bool {
	return pureToolDeclarationDepth(t, 0)
}

func pureToolDeclarationDepth(t tool.Tool, depth int) bool {
	return pureToolDeclarationObserved(t, depth, nil)
}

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
		if concrete == nil || concrete.binding == nil {
			return false
		}
		switch concrete.binding.hooks.Context.(type) {
		case nil, botSharedBinding:
			return inner(concrete.chatRuntimeRunnable)
		default:
			return false
		}
	case *botBrowserWaitTool:
		return concrete != nil && inner(concrete.botRunnableTool)
	case *botKnowledgeRecallTool:
		// This exact marker embeds the function processor unchanged; retrieval,
		// fencing and retention accounting are confined to its Run handler.
		return concrete != nil && inner(concrete.botRunnableTool)
	case *botSkillLookupTool:
		return concrete != nil && inner(concrete.botRunnableTool)
	case *botOptionalSchemaTool:
		// Schema validation and live fencing are Run-only. Packing is the
		// embedded processor, whose purity must still be proved recursively.
		return concrete != nil && inner(concrete.botRunnableTool)
	case *botTaskTool:
		// Exact marker forwards ProcessRequest unchanged; Task storage,
		// live fencing and execution are confined to the function Run handler.
		return concrete != nil && inner(concrete.botRunnableTool)
	case *botWorkflowTool:
		return concrete != nil && inner(concrete.botRunnableTool)
	case *botProposalTool:
		return concrete != nil && inner(concrete.botRunnableTool)
	case *botPinnedSessionTool:
		return concrete != nil && inner(concrete.botRunnableTool)
	case *botUnsupportedBrowserTool:
		return concrete != nil && inner(concrete.botRunnableTool)
	case *botConfinedFileTool:
		return concrete != nil && inner(concrete.Tool)
	case *botEmailTool:
		return concrete != nil && inner(concrete.botRunnableTool)
	case *scopedChatEmailTool:
		return concrete != nil && inner(concrete.botRunnableTool)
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
	if bound, ok := t.(*botBoundTool); ok {
		return bound != nil && inner(bound.botRunnableTool)
	}
	if agent.IsPureDeclarationTool(t) || a2aclient.IsPureDeclarationTool(t) {
		return true
	}
	if source, ok := agent.BotProposalDeclarationSource(t); ok {
		return inner(source)
	}
	typ := reflect.TypeOf(t)
	return typ.Kind() == reflect.Pointer && !reflect.ValueOf(t).IsNil() &&
		typ.Elem().PkgPath() == "google.golang.org/adk/tool/functiontool" &&
		strings.HasPrefix(typ.Elem().Name(), "functionTool[")
}

// pureToolsetDeclaration recognizes only context-free catalog filters and
// cached MCP enumerators; a user-implementable BotMetadataOnly claim is not proof.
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
// fences packing, including the captured Bot owner's lifetime. Unknown context
// hooks keep their full Bind contract even for a pure tool.
func (b *chatRuntimeBinding) pureDeclarationContext(ctx context.Context) (bool, error) {
	if err := ctx.Err(); err != nil {
		return true, err
	}
	switch hook := b.hooks.Context.(type) {
	case nil:
		return true, nil
	case botSharedBinding:
		return true, hook.b.owner.Err()
	default:
		return false, nil
	}
}
