package tools

import "google.golang.org/adk/tool"

// PureDeclarationSource unwraps only exact internal adapters whose declaration
// processors delegate or pack metadata. It never grants Run authority or invokes
// user-implementable accessors. The caller must prove the returned source pure.
func PureDeclarationSource(t tool.Tool) (tool.Tool, bool) {
	switch t := t.(type) {
	case *fileArgumentTool:
		if t != nil {
			return t.Tool, true
		}
	case *scopedBotControlTool:
		if t != nil {
			return t.Tool, true
		}
	case *unconfiguredEmailTool:
		if t != nil {
			return t.Tool, true
		}
	}
	return nil, false
}
