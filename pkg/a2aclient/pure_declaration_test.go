package a2aclient

import (
	"reflect"
	"testing"

	"google.golang.org/adk/model"
	"google.golang.org/adk/tool"
	"google.golang.org/genai"
)

type unknownA2ADeclarationWrapper struct{ tool.Tool }

func (*unknownA2ADeclarationWrapper) IsPureDeclarationTool() bool { return true }

func TestPureDeclarationAdapterClosedRecognition(t *testing.T) {
	native := ToADKTool(&A2ATool{name: "cached", description: "cached card"})
	if !IsPureDeclarationTool(native) {
		t.Fatal("native adapter rejected")
	}
	for _, target := range []tool.Tool{nil, (*adkA2ATool)(nil), &adkA2ATool{}, ToADKTool(nil), &unknownA2ADeclarationWrapper{Tool: native}} {
		if IsPureDeclarationTool(target) {
			t.Errorf("unproven %T accepted", target)
		}
	}
	// A nil client and nil context prove registration cannot require invocation
	// capabilities. Schemas are fresh, while duplicate/merge behavior is unchanged.
	runnable := native.(*adkA2ATool)
	request := &model.LLMRequest{Config: &genai.GenerateContentConfig{Tools: []*genai.Tool{nil, {FunctionDeclarations: []*genai.FunctionDeclaration{}}}}}
	if err := runnable.ProcessRequest(nil, request); err != nil {
		t.Fatal(err)
	}
	if request.Tools[native.Name()] != native || len(request.Config.Tools[1].FunctionDeclarations) != 1 {
		t.Fatal("packing contract lost")
	}
	declared := request.Config.Tools[1].FunctionDeclarations[0]
	if !reflect.DeepEqual(declared, runnable.Declaration()) {
		t.Fatal("declaration changed")
	}
	declared.Parameters.Properties["message"].Description = "mutated"
	if runnable.Declaration().Parameters.Properties["message"].Description == "mutated" {
		t.Fatal("shared mutable schema")
	}
	if err := runnable.ProcessRequest(nil, request); err == nil || err.Error() != `duplicate tool: "cached"` {
		t.Fatalf("duplicate=%v", err)
	}
}
