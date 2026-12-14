package agent

import "google.golang.org/adk/tool"

// PureDeclarationSource exposes only closed internal metadata-forwarding
// adapters. Purity of the returned source must be proved separately by callers.
func PureDeclarationSource(t tool.Tool) (tool.Tool, bool) {
	switch t := t.(type) {
	case *ProtectedTool:
		// ProcessRequest forwards metadata; approval and State/Agent access
		// happen only in Run. Do not attest the supplied source itself.
		if t != nil {
			return t.Tool, true
		}
	case *sanitizedTool:
		if t != nil {
			return t.Tool, true
		}
	case *botProposalCapture:
		if t != nil {
			return t.proposalCaptureRunnable, true
		}
	case *botDiscoveryTool:
		if t != nil {
			return t.proposalCaptureRunnable, true
		}
	case *botEmployeeChatTool:
		if t != nil {
			return t.proposalCaptureRunnable, true
		}
	case *botEmployeeArtifactInspectionTool:
		if t != nil {
			return t.proposalCaptureRunnable, true
		}
	case *botSelfFilesTool:
		if t != nil {
			return t.proposalCaptureRunnable, true
		}
	}
	return nil, false
}

// IsPureDeclarationToolset is intentionally narrower than BotMetadataOnly:
// implementable safety claims cannot bypass binding. These exact constructors
// enumerate cached metadata only and never consult the discovery context.
func IsPureDeclarationToolset(ts tool.Toolset) bool {
	return pureDeclarationToolsetDepth(ts, 0)
}

func pureDeclarationToolsetDepth(ts tool.Toolset, depth int) bool {
	if depth > 64 {
		return false
	}
	switch ts := ts.(type) {
	case *LazyMCPToolset:
		return ts != nil
	case *SanitizedToolset:
		return ts != nil && pureDeclarationToolsetDepth(ts.underlying, depth+1)
	case *FilteredToolset:
		return ts != nil && pureDeclarationToolsetDepth(ts.underlying, depth+1)
	default:
		return false
	}
}
