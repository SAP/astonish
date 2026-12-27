package anthropic

import (
	"encoding/json"
	"strings"
	"testing"

	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

func toolResultRequest(parts []*genai.FunctionResponsePart) *model.LLMRequest {
	return &model.LLMRequest{Contents: []*genai.Content{
		{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "t1", Name: "view_image", Args: map[string]any{"path": "a.jpg"}}}}},
		{Role: "user", Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{
			ID: "t1", Name: "view_image", Response: map[string]any{"images": 1}, Parts: parts,
		}}}},
	}}
}

func TestToAnthropicToolResultImage(t *testing.T) {
	req := toolResultRequest([]*genai.FunctionResponsePart{
		{InlineData: &genai.FunctionResponseBlob{MIMEType: "image/jpeg", Data: []byte{1, 2, 3}}},
		{InlineData: &genai.FunctionResponseBlob{MIMEType: "application/pdf", Data: []byte{4}}},
	})
	converted, err := NewProvider("", "").toAnthropicRequest(req, false)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(converted.Messages[1])
	if err != nil {
		t.Fatal(err)
	}
	var msg struct {
		Role    string `json:"role"`
		Content []struct {
			Type      string `json:"type"`
			ToolUseID string `json:"tool_use_id"`
			Content   []struct {
				Type   string `json:"type"`
				Text   string `json:"text"`
				Source *struct {
					Type      string `json:"type"`
					MediaType string `json:"media_type"`
					Data      string `json:"data"`
				} `json:"source"`
			} `json:"content"`
		} `json:"content"`
	}
	if err := json.Unmarshal(data, &msg); err != nil {
		t.Fatalf("tool_result content must be an array: %v (%s)", err, data)
	}
	if msg.Role != "user" || len(msg.Content) != 1 || msg.Content[0].Type != "tool_result" || msg.Content[0].ToolUseID != "t1" {
		t.Fatalf("unexpected message: %s", data)
	}
	inner := msg.Content[0].Content
	if len(inner) != 2 || inner[0].Type != "text" || inner[0].Text != `{"images":1}` {
		t.Fatalf("expected text then image block: %s", data)
	}
	if img := inner[1]; img.Type != "image" || img.Source == nil || img.Source.Type != "base64" || img.Source.MediaType != "image/jpeg" || img.Source.Data != "AQID" {
		t.Fatalf("unexpected image block: %s", data)
	}
}

func TestToAnthropicToolResultWithoutImageIsString(t *testing.T) {
	converted, err := NewProvider("", "").toAnthropicRequest(toolResultRequest(nil), false)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(converted.Messages[1])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"type":"tool_result","tool_use_id":"t1","content":"{\"images\":1}"`) {
		t.Fatalf("tool_result content must stay a JSON string: %s", data)
	}
}
