package agent

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/SAP/astonish/pkg/cache"
	"github.com/SAP/astonish/pkg/config"
	"google.golang.org/adk/model"
	"google.golang.org/adk/tool"
	"google.golang.org/genai"
)

type pureDeclarationContextSpy struct {
	tool.Context
	reads int
}

func (s *pureDeclarationContextSpy) Value(any) any {
	s.reads++
	return nil
}

type customDeclarationSpy struct {
	tool.Tool
	ctx   *pureDeclarationContextSpy
	calls int
}

func (*customDeclarationSpy) Name() string                { return "custom" }
func (*customDeclarationSpy) BotMetadataOnly() bool       { return true }
func (*customDeclarationSpy) IsPureDeclarationTool() bool { return true }
func (s *customDeclarationSpy) Declaration() *genai.FunctionDeclaration {
	s.calls++
	s.ctx.Value("side-effect")
	return &genai.FunctionDeclaration{Name: s.Name()}
}

type customMetadataWrapper struct{ tool.Tool }

func (*customMetadataWrapper) BotMetadataOnly() bool { return true }

func TestIsPureDeclarationToolClosedRecognition(t *testing.T) {
	lazy := NewLazyMCPToolset("cached", []cache.ToolEntry{{Name: "cached_tool"}}, config.MCPServerConfig{}, false)
	proxies, err := lazy.Tools(nil)
	if err != nil {
		t.Fatal(err)
	}
	wrapped, err := NewSanitizedToolset(lazy, false).Tools(nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := &pureDeclarationContextSpy{}
	custom := &customDeclarationSpy{ctx: ctx}
	var nilSanitized *sanitizedTool
	var nilProxy *lazyProxyTool
	cycle := &sanitizedTool{}
	cycle.Tool = cycle
	for _, tt := range []struct {
		name string
		tool tool.Tool
		want bool
	}{
		{"lazy proxy", proxies[0], true},
		{"sanitized lazy proxy", wrapped[0], true},
		{"nested sanitizers", &sanitizedTool{Tool: wrapped[0]}, true},
		{"custom declaration", custom, false},
		{"sanitized custom declaration", &sanitizedTool{Tool: custom}, false},
		{"nested custom declaration", &sanitizedTool{Tool: &sanitizedTool{Tool: custom}}, false},
		{"custom wrapper around lazy", &customMetadataWrapper{Tool: proxies[0]}, false},
		{"sanitized custom wrapper", &sanitizedTool{Tool: &customMetadataWrapper{Tool: proxies[0]}}, false},
		{"nil", nil, false},
		{"typed nil sanitizer", nilSanitized, false},
		{"typed nil proxy", nilProxy, false},
		{"empty sanitizer", &sanitizedTool{}, false},
		{"empty proxy", &lazyProxyTool{}, false},
		{"cyclic sanitizer", cycle, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsPureDeclarationTool(tt.tool); got != tt.want {
				t.Fatalf("IsPureDeclarationTool() = %v, want %v", got, tt.want)
			}
		})
	}
	if custom.calls != 0 || ctx.reads != 0 {
		t.Fatalf("classification invoked custom metadata: calls=%d context reads=%d", custom.calls, ctx.reads)
	}
	// Demonstrate that the rejected tool really has side-effecting metadata.
	if err := (&sanitizedTool{Tool: custom}).ProcessRequest(ctx, &model.LLMRequest{}); err != nil {
		t.Fatal(err)
	}
	if custom.calls != 1 || ctx.reads != 1 {
		t.Fatalf("custom declaration spy was not exercised: calls=%d reads=%d", custom.calls, ctx.reads)
	}
}

func TestPureSanitizedMCPDeclarationPackingParity(t *testing.T) {
	for _, tt := range []struct {
		name   string
		schema string
		want   string
	}{
		{"nested fixes", `{"type":"object","properties":{"object":{"type":"object"},"label":{"description":"label"},"choice":{"anyOf":[{"type":"string"},{"type":"null"}]},"list":{"type":"array","items":{"type":"object"}}},"additionalProperties":{"type":"object"}}`, `{"type":"object","properties":{"object":{"type":"object","properties":{}},"label":{"description":"label","type":"string"},"choice":{"anyOf":[{"type":"string"},{"type":"null"}]},"list":{"type":"array","items":{"type":"object","properties":{}}}},"additionalProperties":{"type":"object","properties":{}}}`},
		{"missing schema", "", `{"type":"object","properties":{}}`},
		{"invalid schema", "not-json", `{"type":"object","properties":{}}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			entries := []cache.ToolEntry{{Name: "cached_tool", Description: "cached description", InputSchema: json.RawMessage(tt.schema)}}
			lazy := NewLazyMCPToolset("cached", entries, config.MCPServerConfig{Command: "must-not-start"}, false)
			// Constructor-owned bytes must not alias mutable caller metadata.
			entries[0].Name = "caller_mutation"
			for i := range entries[0].InputSchema {
				entries[0].InputSchema[i] = 'x'
			}
			tools, err := NewSanitizedToolset(lazy, false).Tools(nil)
			if err != nil {
				t.Fatal(err)
			}
			st := tools[0].(*sanitizedTool)
			if !IsPureDeclarationTool(st) {
				t.Fatal("actual sanitized lazy MCP proxy not attested")
			}
			var want any
			if err := json.Unmarshal([]byte(tt.want), &want); err != nil {
				t.Fatal(err)
			}
			decl := st.Declaration()
			if decl.Name != "cached_tool" || decl.Description != "cached description" || !reflect.DeepEqual(decl.ParametersJsonSchema, want) {
				t.Fatalf("unexpected sanitized declaration: %#v schema=%#v", decl, decl.ParametersJsonSchema)
			}
			decl.ParametersJsonSchema.(map[string]any)["mutated"] = true
			if !reflect.DeepEqual(st.Declaration().ParametersJsonSchema, want) || string(lazy.entries[0].InputSchema) != tt.schema {
				t.Fatal("declaration mutation or sanitization changed cached schema")
			}
			ctx := &pureDeclarationContextSpy{}
			other := &genai.FunctionDeclaration{Name: "existing"}
			functionTool := &genai.Tool{FunctionDeclarations: []*genai.FunctionDeclaration{other}}
			req := &model.LLMRequest{Config: &genai.GenerateContentConfig{Tools: []*genai.Tool{nil, functionTool}}}
			if err := st.ProcessRequest(ctx, req); err != nil {
				t.Fatal(err)
			}
			if ctx.reads != 0 || lazy.started || lazy.manager != nil || lazy.perSession != nil {
				t.Fatal("declaration packing accessed context or initialized MCP")
			}
			if req.Tools[st.Name()] != st || len(req.Config.Tools) != 2 || len(functionTool.FunctionDeclarations) != 2 || functionTool.FunctionDeclarations[0] != other {
				t.Fatal("packing did not preserve executable identity and existing declarations")
			}
			if !reflect.DeepEqual(functionTool.FunctionDeclarations[1].ParametersJsonSchema, want) {
				t.Fatal("packing did not use sanitized schema")
			}
			if err := st.ProcessRequest(ctx, req); err == nil || err.Error() != `duplicate tool: "cached_tool"` {
				t.Fatalf("duplicate error = %v", err)
			}
			if len(functionTool.FunctionDeclarations) != 2 || req.Tools[st.Name()] != st {
				t.Fatal("duplicate packing modified request")
			}
			fresh := &model.LLMRequest{}
			if err := st.ProcessRequest(nil, fresh); err != nil || fresh.Config == nil || len(fresh.Config.Tools) != 1 {
				t.Fatalf("empty request packing failed: %v", err)
			}
		})
	}
}
