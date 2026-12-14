package agent

import (
	"github.com/SAP/astonish/pkg/cache"
	"github.com/SAP/astonish/pkg/config"
	"google.golang.org/adk/model"
	"google.golang.org/adk/tool"
	"testing"
)

type unknownMetadataSet struct{ tool.Toolset }

func (*unknownMetadataSet) BotMetadataOnly() bool { return true }
func TestPureDeclarationToolsetClosedRecognition(t *testing.T) {
	lazy := NewLazyMCPToolset("cached", []cache.ToolEntry{{Name: "cached"}}, config.MCPServerConfig{Command: "must-not-start"}, false)
	for _, ts := range []tool.Toolset{lazy, NewSanitizedToolset(lazy, false), &FilteredToolset{underlying: lazy}} {
		if !IsPureDeclarationToolset(ts) {
			t.Fatalf("cached %T not recognized", ts)
		}
	}
	cycle := &SanitizedToolset{}
	cycle.underlying = cycle
	for _, ts := range []tool.Toolset{nil, (*LazyMCPToolset)(nil), (*SanitizedToolset)(nil), &unknownMetadataSet{Toolset: lazy}, NewSanitizedToolset(&unknownMetadataSet{Toolset: lazy}, false), cycle} {
		if IsPureDeclarationToolset(ts) {
			t.Fatalf("unknown %T trusted", ts)
		}
	}
}
func TestPureExecuteBridgeDeclaration(t *testing.T) {
	bridge := &executeToolBridge{}
	if !IsPureDeclarationTool(bridge) || IsPureDeclarationTool((*executeToolBridge)(nil)) {
		t.Fatal("exact bridge classification")
	}
	req := &model.LLMRequest{}
	if err := bridge.ProcessRequest(nil, req); err != nil || req.Tools[bridge.Name()] != bridge {
		t.Fatalf("static bridge packing: %v", err)
	}
}

func TestPureDeclarationSourceClosedRecognition(t *testing.T) {
	source := &customDeclarationSpy{}
	for _, wrapped := range []tool.Tool{&sanitizedTool{Tool: source}, &ProtectedTool{Tool: source}, &botDiscoveryTool{proposalCaptureRunnable: nil}, &botEmployeeChatTool{}, &botEmployeeArtifactInspectionTool{}, &botProposalCapture{}} {
		if _, ok := PureDeclarationSource(wrapped); !ok {
			t.Fatalf("exact %T not unwrapped", wrapped)
		}
	}
	for _, wrapped := range []tool.Tool{nil, (*sanitizedTool)(nil), source, &customMetadataWrapper{Tool: source}} {
		if _, ok := PureDeclarationSource(wrapped); ok {
			t.Fatalf("unknown %T unwrapped", wrapped)
		}
	}
}
