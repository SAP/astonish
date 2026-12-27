package openai

import (
	"testing"

	"github.com/sashabaranov/go-openai"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

func TestToOpenAIMessagesToolResultImage(t *testing.T) {
	p := &Provider{model: "test"}
	req := &model.LLMRequest{
		Contents: []*genai.Content{
			{Role: "user", Parts: []*genai.Part{{Text: "look at it"}}},
			{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "call_1", Name: "view_image", Args: map[string]any{"path": "a.jpg"}}}}},
			{Role: "user", Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{
				ID: "call_1", Name: "view_image", Response: map[string]any{"images": 1},
				Parts: []*genai.FunctionResponsePart{
					{InlineData: &genai.FunctionResponseBlob{MIMEType: "image/jpeg", Data: []byte{1, 2, 3}}},
					{InlineData: &genai.FunctionResponseBlob{MIMEType: "text/plain", Data: []byte("x")}},
				},
			}}}},
		},
		Config: &genai.GenerateContentConfig{},
	}
	messages := p.toOpenAIMessages(req)
	if len(messages) != 4 {
		t.Fatalf("expected user, assistant, tool, user(image) messages; got %d: %+v", len(messages), messages)
	}
	tool := messages[2]
	if tool.Role != openai.ChatMessageRoleTool || tool.ToolCallID != "call_1" || tool.Content != `{"images":1}` {
		t.Fatalf("unexpected tool message: %+v", tool)
	}
	img := messages[3]
	if img.Role != openai.ChatMessageRoleUser || len(img.MultiContent) != 2 {
		t.Fatalf("expected user message with text + image parts: %+v", img)
	}
	if img.MultiContent[0].Type != openai.ChatMessagePartTypeText || img.MultiContent[0].Text != "Image(s) returned by tool view_image:" {
		t.Fatalf("unexpected text part: %+v", img.MultiContent[0])
	}
	part := img.MultiContent[1]
	if part.Type != openai.ChatMessagePartTypeImageURL || part.ImageURL == nil || part.ImageURL.URL != "data:image/jpeg;base64,AQID" || part.ImageURL.Detail != openai.ImageURLDetailAuto {
		t.Fatalf("unexpected image part: %+v", part)
	}
}

func TestToOpenAIMessagesToolResultWithoutImage(t *testing.T) {
	p := &Provider{model: "test"}
	req := &model.LLMRequest{
		Contents: []*genai.Content{
			{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "call_1", Name: "read_file"}}}},
			{Role: "user", Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{ID: "call_1", Name: "read_file", Response: map[string]any{"ok": true}}}}},
		},
		Config: &genai.GenerateContentConfig{},
	}
	messages := p.toOpenAIMessages(req)
	if len(messages) != 2 || messages[1].Role != openai.ChatMessageRoleTool || len(messages[1].MultiContent) != 0 {
		t.Fatalf("no image message expected: %+v", messages)
	}
}

// TestToOpenAIMessagesParallelToolImagesAfterAllResults: with parallel tool
// calls whose results arrive as separate contents, the image message comes
// after every tool result of the batch, never between them.
func TestToOpenAIMessagesParallelToolImagesAfterAllResults(t *testing.T) {
	p := &Provider{model: "test"}
	img := func(id string) *genai.Content {
		return &genai.Content{Role: "user", Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{
			ID: id, Name: "view_image", Response: map[string]any{"images": 1},
			Parts: []*genai.FunctionResponsePart{{InlineData: &genai.FunctionResponseBlob{MIMEType: "image/png", Data: []byte{1}}}},
		}}}}
	}
	req := &model.LLMRequest{
		Contents: []*genai.Content{
			{Role: "user", Parts: []*genai.Part{{Text: "look"}}},
			{Role: "model", Parts: []*genai.Part{
				{FunctionCall: &genai.FunctionCall{ID: "c1", Name: "view_image"}},
				{FunctionCall: &genai.FunctionCall{ID: "c2", Name: "view_image"}},
			}},
			img("c1"),
			img("c2"),
			{Role: "model", Parts: []*genai.Part{{Text: "I see both"}}},
		},
		Config: &genai.GenerateContentConfig{},
	}
	messages := p.toOpenAIMessages(req)
	var roles []string
	for _, m := range messages {
		roles = append(roles, m.Role)
	}
	want := []string{"user", "assistant", "tool", "tool", "user", "assistant"}
	if len(roles) != len(want) {
		t.Fatalf("roles %v, want %v", roles, want)
	}
	for i := range want {
		if roles[i] != want[i] {
			t.Fatalf("roles %v, want %v", roles, want)
		}
	}
	if n := len(messages[4].MultiContent); n != 3 { // label + two images
		t.Fatalf("one image message for the batch, got %d parts", n)
	}
}
