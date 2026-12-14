package agent

import (
	"testing"

	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
)

func TestBotProposalDeclarationSourceSealedIdentity(t *testing.T) {
	raw, err := functiontool.New(functiontool.Config{Name: BotProposalCaptureName}, func(tool.Context, struct{}) (map[string]any, error) { return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := BotProposalDeclarationSource(raw); ok {
		t.Fatal("same-name raw tool attested")
	}
	if _, ok := BotProposalDeclarationSource((*botProposalCapture)(nil)); ok {
		t.Fatal("nil adapter attested")
	}
	sealed, err := NewBotProposalCaptureTool(raw)
	if err != nil {
		t.Fatal(err)
	}
	if source, ok := BotProposalDeclarationSource(sealed); !ok || source != raw {
		t.Fatal("nested executable identity lost")
	}
}
