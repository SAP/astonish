package api

import (
	"context"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"google.golang.org/adk/session"
	"google.golang.org/genai"
)

type draftTranscript struct{ rows []store.BotTranscriptEvent }

func (d draftTranscript) ReadBotTranscript(_ context.Context, _ uuid.UUID, cursor int64, limit int) ([]store.BotTranscriptEvent, error) {
	var out []store.BotTranscriptEvent
	for _, row := range d.rows {
		if row.Cursor > cursor && len(out) < limit {
			out = append(out, row)
		}
	}
	return out, nil
}

func draftEvent(id, role string, parts ...*genai.Part) *session.Event {
	e := session.NewEvent("inv")
	e.ID = id
	e.Content = &genai.Content{Role: role, Parts: parts}
	return e
}

// Live regression (session 5902d51f): after compaction the Employee lost the
// narration the owner approved and spent ~20 model calls reconstructing it.
func TestBotQuestionDraftSurvivesCompaction(t *testing.T) {
	ctx, req, _ := botChatTestRequest(t)
	req.Work = store.NewBotAgentWorkState(store.BotWorkContract{BotID: req.Bot.ID, RunID: req.Run.ID, Version: req.Run.Version, Instructions: req.Instructions, Charter: req.Version.Charter})
	narration := "Scene 1 narration: Qwen 3.5 arrives — " + strings.Repeat("ü", 100)
	oversize := strings.Repeat("x", botQuestionDraftMaxBytes+10)
	ask := func(id, qid string) []*session.Event {
		return []*session.Event{
			draftEvent(id+"-call", "model", &genai.Part{FunctionCall: &genai.FunctionCall{ID: id, Name: "ask_user", Args: map[string]any{"prompt": "OK?"}}}),
			draftEvent(id+"-resp", "user", &genai.Part{FunctionResponse: &genai.FunctionResponse{ID: id, Name: "ask_user", Response: map[string]any{"status": "ok", "questionId": qid}}}),
		}
	}
	var events []*session.Event
	events = append(events, draftEvent("t1", "model", genai.NewPartFromText(narration)))
	events = append(events, ask("call-1", "q1")...)
	events = append(events, draftEvent("answer", "user", genai.NewPartFromText(`{"type":"bot_owner_answer"}`)))
	// A non-question tool call with text yields no draft.
	events = append(events,
		draftEvent("w-call", "model", genai.NewPartFromText("searching"), &genai.Part{FunctionCall: &genai.FunctionCall{ID: "web", Name: "web_fetch", Args: map[string]any{}}}),
		draftEvent("w-resp", "user", &genai.Part{FunctionResponse: &genai.FunctionResponse{ID: "web", Name: "web_fetch", Response: map[string]any{"status": "ok"}}}),
	)
	big := ask("call-2", "q2")
	big[0].Content.Parts = append([]*genai.Part{genai.NewPartFromText(oversize)}, big[0].Content.Parts...)
	events = append(events, big...)
	// Many later events: the model window was compacted, the transcript was not.
	for i := 0; i < 150; i++ {
		events = append(events, draftEvent(uuid.NewString(), "model", genai.NewPartFromText("later work")))
	}
	var rows []store.BotTranscriptEvent
	for i, e := range events {
		rows = append(rows, store.BotTranscriptEvent{Cursor: int64(i + 1), Event: e})
	}
	ws := &workMemoryStore{state: req.Work.Clone()}
	svc := &botAgentWorkService{req: req, questionAnswered: true, resources: &BotChatResources{Work: ws, EvidenceReader: draftTranscript{rows: rows}}}
	read, err := svc.Read(ctx, bot.BotWorkReadRequest{Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(read.QuestionDrafts) != 2 || read.QuestionDrafts[0].QuestionID != "q1" || read.QuestionDrafts[0].Ref != "draft:call-1" || read.QuestionDrafts[1].QuestionID != "q2" {
		t.Fatalf("question drafts not listed: %+v", read.QuestionDrafts)
	}
	if read.QuestionDrafts[0].Digest != botAgentDigest([]byte(narration)) || read.QuestionDrafts[0].Excerpt != narration || read.QuestionDrafts[0].Truncated {
		t.Fatalf("draft ref mismatch: %+v", read.QuestionDrafts[0])
	}
	if !read.QuestionDrafts[1].Truncated || len(read.QuestionDrafts[1].Excerpt) > botQuestionDraftExcerptBytes {
		t.Fatalf("oversize excerpt not bounded: %d", len(read.QuestionDrafts[1].Excerpt))
	}
	full, err := svc.Evidence(ctx, bot.BotEvidenceReadRequest{CallID: "draft:call-1", Limit: 16384})
	if err != nil || full.Content != narration || full.Truncated || full.Reference.Digest != read.QuestionDrafts[0].Digest {
		t.Fatalf("exact draft bytes not returned: %+v %v", full, err)
	}
	huge, err := svc.Evidence(ctx, bot.BotEvidenceReadRequest{CallID: "draft:call-2", Limit: 16384})
	if err != nil || huge.TotalBytes != botQuestionDraftMaxBytes+len(botQuestionDraftTruncation) || !strings.HasSuffix(huge.Content, "x") {
		t.Fatalf("oversize draft not bounded: %d %v", huge.TotalBytes, err)
	}
	tail, err := svc.Evidence(ctx, bot.BotEvidenceReadRequest{CallID: "draft:call-2", Offset: huge.TotalBytes - len(botQuestionDraftTruncation), Limit: 16384})
	if err != nil || tail.Content != botQuestionDraftTruncation {
		t.Fatalf("truncation marker missing: %q %v", tail.Content, err)
	}
	if _, err := svc.Evidence(ctx, bot.BotEvidenceReadRequest{CallID: "draft:web"}); err == nil {
		t.Fatal("non-question tool call produced a draft")
	}
	ordinary := &botAgentWorkService{req: req, resources: svc.resources}
	if plain, err := ordinary.Read(ctx, bot.BotWorkReadRequest{Limit: 5}); err != nil || len(plain.QuestionDrafts) != 0 {
		t.Fatalf("drafts listed without an owner answer: %+v %v", plain, err)
	}
}
