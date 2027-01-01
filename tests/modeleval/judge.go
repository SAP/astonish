package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// Judge scores open-ended results with a pinned judge model.
type Judge struct {
	Client *Client
	Model  ModelSpec
}

// Verdict is the judge's JSON reply.
type Verdict struct {
	Score   float64 `json:"score"`
	Verdict string  `json:"verdict"`
	Notes   string  `json:"notes"`
}

var validVerdicts = map[string]bool{"pass": true, "fail": true, "gave_up": true, "asked_user": true}

func judgePrompt(sc Scenario, transcript string) string {
	return "You are grading an AI assistant's work. Do not use any tools.\n\nRubric:\n" + sc.Rubric +
		"\n\nTranscript:\n" + transcript +
		"\n\nReply with JSON only: {\"score\": <0..1>, \"verdict\": \"pass|fail|gave_up|asked_user\", \"notes\": \"<one or two sentences>\"}"
}

// parseVerdict reads the first {...} object of text.
func parseVerdict(text string) (Verdict, error) {
	i, j := strings.Index(text, "{"), strings.LastIndex(text, "}")
	if i < 0 || j <= i {
		return Verdict{}, fmt.Errorf("no JSON object in judge reply %q", clip(text, 200))
	}
	var v Verdict
	if err := json.Unmarshal([]byte(text[i:j+1]), &v); err != nil {
		return Verdict{}, fmt.Errorf("judge reply is not valid JSON: %v", err)
	}
	v.Verdict = strings.ToLower(strings.TrimSpace(v.Verdict))
	if !validVerdicts[v.Verdict] {
		return Verdict{}, fmt.Errorf("unknown judge verdict %q", v.Verdict)
	}
	v.Score = min(max(v.Score, 0), 1)
	return v, nil
}

// Score asks the judge model to grade transcript against sc.Rubric. It
// retries once in the same session when the reply is not valid JSON.
func (j *Judge) Score(ctx context.Context, sc Scenario, transcript string) (Verdict, error) {
	req := ChatRequest{Message: judgePrompt(sc, transcript), Provider: j.Model.Provider, Model: j.Model.Model, AutoApprove: true}
	var sessions []string
	defer func() {
		for _, id := range sessions {
			cctx, cancel := cleanupCtx(ctx)
			_ = j.Client.DeleteSession(cctx, id, appChat)
			cancel()
		}
	}()
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		res, err := j.Client.Chat(ctx, req, nil)
		if res.SessionID != "" && (len(sessions) == 0 || sessions[len(sessions)-1] != res.SessionID) {
			sessions = append(sessions, res.SessionID)
		}
		if err != nil {
			return Verdict{}, fmt.Errorf("judge chat: %w", err)
		}
		if res.Err != "" {
			return Verdict{}, fmt.Errorf("judge chat: %s", res.Err)
		}
		text := ""
		if res.SessionID != "" {
			if d, derr := j.Client.SessionDetail(ctx, res.SessionID, appChat); derr == nil {
				text = d.FinalText()
			}
		}
		if text == "" {
			text = textFromEvents(res.Events)
		}
		v, perr := parseVerdict(text)
		if perr == nil {
			return v, nil
		}
		lastErr = perr
		req = ChatRequest{SessionID: res.SessionID, Message: "Reply with only the JSON object.", Provider: j.Model.Provider, Model: j.Model.Model, AutoApprove: true}
	}
	return Verdict{}, lastErr
}
