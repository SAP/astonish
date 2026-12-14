package api

import (
	"context"
	"strings"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/common"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"google.golang.org/adk/session"
)

// A draft the Employee presented together with an owner question lives only in
// conversation text. Context compaction can drop it from the model window, but
// the durable transcript keeps the exact model event. These helpers re-derive
// that text from the immutable transcript; they grant no authority and copy
// nothing into mutable work state.
const (
	botQuestionDraftPrefix        = "draft:"
	botQuestionDraftMaxBytes      = 256 << 10
	botQuestionDraftExcerptBytes  = 8 << 10
	botQuestionDraftListLimit     = 5
	botQuestionDraftTruncation    = "\n[draft truncated at 256 KiB]"
	botQuestionDraftResumeContext = "OWNER QUESTION DRAFTS: The exact text you presented together with an owner question is preserved from the durable transcript. If the owner's answer refers to a draft, narration or proposal you showed, read it with bot_work_read (question_drafts) and bot_evidence_read using its ref; do not reconstruct or search for it."
)

type botQuestionDraft struct {
	QuestionID string
	CallID     string
	EventID    string
	Text       string
	Digest     string
	Bytes      int
	Truncated  bool
}

func (d botQuestionDraft) ref() bot.BotQuestionDraftRef {
	excerpt, truncated := botTruncateUTF8(d.Text, botQuestionDraftExcerptBytes)
	return bot.BotQuestionDraftRef{QuestionID: d.QuestionID, Ref: botQuestionDraftPrefix + d.CallID, Digest: d.Digest, Bytes: d.Bytes, Excerpt: excerpt, Truncated: truncated || d.Truncated}
}

// botQuestionDraftScanner correlates a model ask_user call with its successful
// question response. Text produced in the same model turn (the calling event
// and contiguous preceding model text events) is the presented draft.
type botQuestionDraftScanner struct {
	pendingText strings.Builder
	calls       map[string]botQuestionDraft
	drafts      []botQuestionDraft
}

func (s *botQuestionDraftScanner) feed(e *session.Event) {
	if e == nil || e.Partial || e.Content == nil {
		return
	}
	if e.Content.Role != "model" {
		s.pendingText.Reset()
		for _, p := range e.Content.Parts {
			if p == nil || p.FunctionResponse == nil {
				continue
			}
			r := p.FunctionResponse
			pending, ok := s.calls[r.ID]
			if !ok {
				continue
			}
			delete(s.calls, r.ID)
			questionID, _ := r.Response["questionId"].(string)
			if questionID == "" || r.Response["status"] != "ok" {
				continue
			}
			pending.QuestionID = questionID
			s.drafts = append(s.drafts, pending)
		}
		return
	}
	var text strings.Builder
	var asks []string
	called := false
	for _, p := range e.Content.Parts {
		if p == nil {
			continue
		}
		if p.FunctionCall != nil {
			called = true
			name := p.FunctionCall.Name
			if name == common.ExecuteToolName {
				if target, _, err := common.NormalizeExecuteToolArgs(p.FunctionCall.Args); err == nil {
					name = target
				}
			}
			if name == "ask_user" && p.FunctionCall.ID != "" {
				asks = append(asks, p.FunctionCall.ID)
			}
			continue
		}
		if !p.Thought {
			text.WriteString(p.Text)
		}
	}
	if !called {
		if s.pendingText.Len() <= botQuestionDraftMaxBytes {
			s.pendingText.WriteString(text.String())
		}
		return
	}
	full := s.pendingText.String() + text.String()
	s.pendingText.Reset()
	if strings.TrimSpace(full) == "" {
		return
	}
	bounded, truncated := botTruncateUTF8(full, botQuestionDraftMaxBytes)
	if truncated {
		bounded += botQuestionDraftTruncation
	}
	for _, id := range asks {
		if s.calls == nil {
			s.calls = make(map[string]botQuestionDraft)
		}
		s.calls[id] = botQuestionDraft{CallID: id, EventID: e.ID, Text: bounded, Digest: botAgentDigest([]byte(bounded)), Bytes: len(bounded), Truncated: truncated}
	}
}

// botQuestionDrafts scans the durable session transcript in bounded pages.
func botQuestionDrafts(ctx context.Context, reader store.BotTranscriptReader, sessionID uuid.UUID) ([]botQuestionDraft, error) {
	if reader == nil {
		return nil, store.ErrBotUnsupported
	}
	var scanner botQuestionDraftScanner
	var cursor int64
	for page := 0; page < 100; page++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rows, err := reader.ReadBotTranscript(ctx, sessionID, cursor, 100)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			scanner.feed(row.Event)
		}
		if len(rows) < 100 {
			return scanner.drafts, nil
		}
		next := rows[len(rows)-1].Cursor
		if next <= cursor {
			return nil, store.ErrBotInvalid
		}
		cursor = next
	}
	return scanner.drafts, nil
}

func botTruncateUTF8(s string, limit int) (string, bool) {
	if len(s) <= limit {
		return s, false
	}
	cut := limit
	for cut > 0 && cut < len(s) && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut], true
}
