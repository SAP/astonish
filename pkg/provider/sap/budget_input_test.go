package sap

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"

	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

func TestSAPImageBudgetEstimate(t *testing.T) {
	for _, name := range []string{"anthropic--claude-4.6-sonnet", "gemini-2.5-pro", "gpt-4o", "gpt-5.6-terra"} {
		for _, media := range []string{"image/png", "image/jpeg"} {
			t.Run(name+"/"+media, func(t *testing.T) {
				var data bytes.Buffer
				img := image.NewRGBA(image.Rect(0, 0, 1024, 768))
				var err error
				if media == "image/png" {
					err = png.Encode(&data, img)
				} else {
					err = jpeg.Encode(&data, img, nil)
				}
				if err != nil {
					t.Fatal(err)
				}
				req := &model.LLMRequest{Contents: []*genai.Content{{Role: "user", Parts: []*genai.Part{{Text: strings.Repeat("text", 400)}, {InlineData: &genai.Blob{MIMEType: media, Data: data.Bytes()}}}}}, Config: &genai.GenerateContentConfig{SystemInstruction: genai.NewContentFromText("system", "user")}}
				before, _ := json.Marshal(req)
				got, err := (&Provider{modelName: name}).EstimateInputTokens(context.Background(), req)
				if err != nil {
					t.Fatal(err)
				}
				minimum, err := sapRasterTokens(name, 1024, 768)
				if err != nil || got < minimum+1600 {
					t.Fatalf("undercharged: %d minimum %d %v", got, minimum, err)
				}
				after, _ := json.Marshal(req)
				if !bytes.Equal(before, after) {
					t.Fatal("request media mutated")
				}
				req.Contents = append(req.Contents, req.Contents[0])
				twice, err := (&Provider{modelName: name}).EstimateInputTokens(context.Background(), req)
				if err != nil || twice < got+minimum+1600 {
					t.Fatal("second image not charged", twice, got, err)
				}
			})
		}
	}
}
func TestSAPImageBudgetFailsClosed(t *testing.T) {
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 16, 16))); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"unknown-model", "unknown-claude", "future-claude", "unsupported", "invalid", "remote", "cached", "cancelled", "nil"} {
		t.Run(mode, func(t *testing.T) {
			p := &Provider{modelName: "gpt-4o"}
			ctx := context.Background()
			req := &model.LLMRequest{Contents: []*genai.Content{{Parts: []*genai.Part{{InlineData: &genai.Blob{MIMEType: "image/png", Data: data.Bytes()}}}}}}
			switch mode {
			case "unknown-model":
				p.modelName = "unknown"
			case "unknown-claude":
				p.modelName = "anthropic--claude-unknown"
			case "future-claude":
				p.modelName = "anthropic--claude-99-sonnet"
			case "unsupported":
				req.Contents[0].Parts[0].InlineData.MIMEType = "audio/wav"
			case "invalid":
				req.Contents[0].Parts[0].InlineData.Data = []byte("png")
			case "remote":
				req.Contents[0].Parts[0] = &genai.Part{FileData: &genai.FileData{MIMEType: "image/png", FileURI: "https://example.test/image.png"}}
			case "cached":
				req.Config = &genai.GenerateContentConfig{CachedContent: "remote"}
			case "cancelled":
				c, cancel := context.WithCancel(ctx)
				cancel()
				ctx = c
			case "nil":
				req = nil
			}
			if _, err := p.EstimateInputTokens(ctx, req); err == nil {
				t.Fatal("accepted unsupported input")
			}
		})
	}
}
