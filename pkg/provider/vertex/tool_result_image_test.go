package vertex

import (
	"encoding/json"
	"testing"

	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

func TestConvertRequestFunctionResponseImage(t *testing.T) {
	req := &model.LLMRequest{Contents: []*genai.Content{
		{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "t1", Name: "view_image", Args: map[string]any{"path": "a.jpg"}}}}},
		{Role: "user", Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{
			ID: "t1", Name: "view_image", Response: map[string]any{"images": 1},
			Parts: []*genai.FunctionResponsePart{
				{InlineData: &genai.FunctionResponseBlob{MIMEType: "image/jpeg", Data: []byte{1, 2, 3}}},
				{InlineData: &genai.FunctionResponseBlob{MIMEType: "text/plain", Data: []byte("x")}},
			},
		}}}},
	}}
	vertexReq, err := ConvertRequest(req, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(vertexReq.Contents) != 2 {
		t.Fatalf("expected 2 contents, got %d", len(vertexReq.Contents))
	}
	parts := vertexReq.Contents[1].Parts
	if len(parts) != 2 || parts[0].FunctionResponse == nil || parts[0].FunctionResponse.Name != "view_image" {
		t.Fatalf("expected functionResponse then image: %+v", parts)
	}
	if parts[1].InlineData == nil || parts[1].InlineData.MimeType != "image/jpeg" || parts[1].InlineData.Data != "AQID" || parts[1].FunctionResponse != nil {
		t.Fatalf("unexpected image part: %+v", parts[1])
	}

	// Without images the parts are unchanged.
	req.Contents[1].Parts[0].FunctionResponse.Parts = nil
	plain, err := ConvertRequest(req, 0)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(plain.Contents[1])
	if want := `{"role":"user","parts":[{"functionResponse":{"name":"view_image","response":{"images":1}}}]}`; string(data) != want {
		t.Fatalf("got %s, want %s", data, want)
	}
}
