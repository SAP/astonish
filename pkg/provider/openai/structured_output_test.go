package openai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	openailib "github.com/sashabaranov/go-openai"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

func TestExplicitResponseJSONSchemaMapping(t *testing.T) {
	for _, mode := range []string{"schema", "mime-only", "ordinary", "tools", "unsupported"} {
		t.Run(mode, func(t *testing.T) {
			cfg := &genai.GenerateContentConfig{ResponseMIMEType: "application/json", ResponseJsonSchema: map[string]any{"type": "object", "properties": map[string]any{"ok": map[string]any{"type": "boolean"}}, "required": []string{"ok"}, "additionalProperties": false}, MaxOutputTokens: 23}
			switch mode {
			case "mime-only":
				cfg.ResponseJsonSchema = nil
			case "ordinary":
				cfg.ResponseJsonSchema = nil
				cfg.ResponseMIMEType = ""
			case "tools":
				cfg.Tools = []*genai.Tool{{FunctionDeclarations: []*genai.FunctionDeclaration{{Name: "test_tool"}}}}
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var got openailib.ChatCompletionRequest
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
					t.Error(err)
				}
				switch mode {
				case "schema":
					if got.ResponseFormat == nil || got.ResponseFormat.Type != openailib.ChatCompletionResponseFormatTypeJSONSchema || got.ResponseFormat.JSONSchema == nil || !got.ResponseFormat.JSONSchema.Strict {
						t.Errorf("schema not mapped: %+v", got.ResponseFormat)
					}
				case "mime-only":
					if got.ResponseFormat == nil || got.ResponseFormat.Type != openailib.ChatCompletionResponseFormatTypeJSONObject {
						t.Errorf("MIME behavior changed: %+v", got.ResponseFormat)
					}
				default:
					if got.ResponseFormat != nil {
						t.Errorf("ordinary/tool/unsupported behavior changed: %+v", got.ResponseFormat)
					}
				}
				if got.MaxCompletionTokens != 23 {
					t.Errorf("limit changed: %d", got.MaxCompletionTokens)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"{}"},"finish_reason":"stop"}]}`))
			}))
			defer server.Close()
			cc := openailib.DefaultConfig("test-only")
			cc.BaseURL = server.URL
			p := NewProvider(openailib.NewClientWithConfig(cc), "test", mode != "unsupported")
			req := &model.LLMRequest{Contents: []*genai.Content{genai.NewContentFromText("JSON", "user")}, Config: cfg}
			for _, err := range p.GenerateContent(context.Background(), req, false) {
				if err != nil {
					t.Fatal(err)
				}
			}
			// Responses uses the same explicit opt-in, independently of MIME-only mode.
			if mode != "tools" && mode != "unsupported" {
				got := toResponsesRequest(req, "gpt-6", nil, nil, 23)
				if mode == "schema" && (got.Text == nil || got.Text.Format.Type != "json_schema" || !got.Text.Format.Strict || got.Text.Format.Schema == nil) {
					t.Fatalf("Responses lost schema: %+v", got.Text)
				}
				if mode == "mime-only" && (got.Text == nil || got.Text.Format.Type != "json_object") {
					t.Fatalf("Responses MIME changed: %+v", got.Text)
				}
				if mode == "ordinary" && got.Text != nil {
					t.Fatalf("Responses ordinary changed: %+v", got.Text)
				}
			}
		})
	}
}

// Reproduce a flow whose JSON directive exists only in system instructions.
// The Responses endpoint validates input messages separately from instructions.
func TestResponsesJSONOnlySystemInstructionWire(t *testing.T) {
	for _, streaming := range []bool{false, true} {
		name := "nonstreaming"
		if streaming {
			name = "streaming"
		}
		t.Run(name, func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				var got struct {
					Instructions string          `json:"instructions"`
					Input        json.RawMessage `json:"input"`
					Text         struct {
						Format struct {
							Type string `json:"type"`
						} `json:"format"`
					} `json:"text"`
				}
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path != "/responses" || got.Text.Format.Type != "json_object" {
					t.Errorf("unexpected request: path=%s format=%s", r.URL.Path, got.Text.Format.Type)
				}
				if !strings.Contains(strings.ToLower(string(got.Input)), "json") {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":{"message":"Response input messages must contain the word 'json' in some form to use 'text.format' of type 'json_object'.","type":"invalid_request_error"}}`))
					return
				}
				if got.Instructions != "Return ONLY the JSON object." || !strings.Contains(string(got.Input), "Format the directory listing.") {
					t.Error("original instructions or prompt were lost")
				}
				response := `{"id":"resp_test","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"{\"files\":[]}"}]}]}`
				if streaming {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = w.Write([]byte("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":" + response + "}\n\n"))
				} else {
					_, _ = w.Write([]byte(response))
				}
			}))
			defer server.Close()
			cc := openailib.DefaultConfig("test-only")
			cc.BaseURL = server.URL
			p := NewOpenAIProvider(openailib.NewClientWithConfig(cc), "gpt-6.1-sol", true)
			req := &model.LLMRequest{
				Contents: []*genai.Content{genai.NewContentFromText("Format the directory listing.", "user")},
				Config: &genai.GenerateContentConfig{
					SystemInstruction: genai.NewContentFromText("Return ONLY the JSON object.", "system"),
					ResponseMIMEType:  "application/json",
				},
			}
			completed := false
			for resp, err := range p.GenerateContent(context.Background(), req, streaming) {
				if err != nil {
					t.Fatal(err)
				}
				if resp != nil && resp.TurnComplete && resp.Content != nil {
					for _, part := range resp.Content.Parts {
						completed = completed || part.Text == `{"files":[]}`
					}
				}
			}
			if !completed || calls != 1 {
				t.Fatalf("expected one successful JSON completion, completed=%v calls=%d", completed, calls)
			}
		})
	}
}

func TestResponsesJSONDirectiveScope(t *testing.T) {
	for _, mode := range []string{"json-object", "schema", "ordinary", "tools"} {
		t.Run(mode, func(t *testing.T) {
			cfg := &genai.GenerateContentConfig{ResponseMIMEType: "application/json"}
			var tools []openailib.Tool
			switch mode {
			case "schema":
				cfg.ResponseJsonSchema = map[string]any{"type": "object"}
			case "ordinary":
				cfg.ResponseMIMEType = ""
			case "tools":
				tools = []openailib.Tool{{Type: openailib.ToolTypeFunction, Function: &openailib.FunctionDefinition{Name: "list_files"}}}
			}
			messages := []openailib.ChatCompletionMessage{{Role: "user", Content: "Format the listing."}}
			got := toResponsesRequest(&model.LLMRequest{Config: cfg}, "gpt-6", messages, tools, 23)
			input := got.Input.([]any)
			wantLen := 1
			if mode == "json-object" {
				wantLen = 2
				first, ok := input[0].(openailib.ResponseInputMessage)
				if !ok || first.Role != "developer" || !strings.Contains(first.Content.(string), "JSON") {
					t.Errorf("missing developer JSON instruction: %+v", input[0])
				}
			}
			if len(input) != wantLen {
				t.Errorf("input length=%d, want %d", len(input), wantLen)
			}
			if messages[0].Content != "Format the listing." {
				t.Error("conversion mutated caller messages")
			}
		})
	}
}
