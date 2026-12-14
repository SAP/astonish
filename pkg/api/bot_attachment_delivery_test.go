package api

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"google.golang.org/adk/model"
	"google.golang.org/adk/session"
	"google.golang.org/genai"
)

// A large Markdown skill reaches the agent as complete text, while images stay
// inline media; the history projection shows both as attachments of the user
// message instead of standalone (broken) image events.
func TestBotLargeTextAttachmentDeliveredAndProjectedAsFile(t *testing.T) {
	skill := "---\nname: video\n---\n" + strings.Repeat("Step: storyboard the scene.\n", 12000)
	png := []byte("\x89PNG\r\n\x1a\nfake")
	content := botAttachmentContent("Use the attached skill", []store.ChatFile{{Filename: "SKILL.md", MimeType: "text/markdown", Data: []byte(skill)}, {Filename: "shot.png", MimeType: "image/png", Data: png}})
	var text string
	inline := 0
	for _, p := range content.Parts {
		text += p.Text
		if p.InlineData != nil {
			inline++
			if p.InlineData.MIMEType != "image/png" {
				t.Fatalf("text attachment sent as opaque media: %s", p.InlineData.MIMEType)
			}
		}
	}
	if inline != 1 || !strings.Contains(text, "[Attached file: SKILL.md (text/markdown)]") || !strings.Contains(text, skill) {
		t.Fatal("complete skill text not delivered to the agent")
	}

	md := genai.NewPartFromBytes([]byte(skill), "text/markdown")
	md.InlineData.DisplayName = "SKILL.md"
	img := genai.NewPartFromBytes(png, "image/png")
	img.InlineData.DisplayName = "shot.png"
	event := &session.Event{ID: "bot-message:" + uuid.NewString(), Author: "user", LLMResponse: model.LLMResponse{Content: &genai.Content{Role: "user", Parts: []*genai.Part{genai.NewPartFromText("Use the attached skill"), md, img}}}}
	p := &SessionEventProjector{BotID: uuid.New(), SessionID: uuid.New()}
	out, err := p.ProjectBot(t.Context(), store.BotTranscriptEvent{Cursor: 1, Event: event}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Events) != 1 || out.Events[0].Type != "user_message" {
		t.Fatalf("want one user_message with attachments, got %+v", out.Events)
	}
	atts, _ := out.Events[0].Data["attachments"].([]map[string]any)
	if len(atts) != 2 || atts[0]["filename"] != "SKILL.md" || atts[0]["data"] != nil || atts[0]["size"] != len(skill) || atts[1]["data"] != base64.StdEncoding.EncodeToString(png) {
		t.Fatalf("attachments not projected as file chips: %+v", atts)
	}
}
